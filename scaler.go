package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

type gitHubAPI interface {
	Private(ctx context.Context, owner, repo string) (bool, error)
	Runners(ctx context.Context, owner, repo string) ([]Runner, error)
	QueuedJobs(ctx context.Context, owner, repo string) ([]Job, error)
	JITConfig(ctx context.Context, owner, repo, name string, labels []string, workFolder string) (string, error)
	DeleteRunner(ctx context.Context, owner, repo string, id int64) error
}

type dockerAPI interface {
	List(ctx context.Context) ([]Container, error)
	Start(ctx context.Context, c *Config, name, repo, jit, workFolder string) error
	Remove(ctx context.Context, name string) error
}

// Scaler keeps each repo's pool at its size: Warm idle runners plus one per queued job, within Max and MaxTotal.
type Scaler struct {
	cfg *Config
	gh  gitHubAPI
	dk  dockerAPI
	log *slog.Logger
	now func() time.Time

	// public holds repos found public: self-hosted runners there would run anyone's pull request, so they get none.
	public       map[string]bool
	checkedAt    time.Time
	lastTickUnix atomic.Int64
}

func NewScaler(cfg *Config, gh gitHubAPI, dk dockerAPI, log *slog.Logger) *Scaler {
	return &Scaler{cfg: cfg, gh: gh, dk: dk, log: log, now: time.Now, public: map[string]bool{}}
}

// pool is one repo's runners right now.
type pool struct{ Idle, Busy, Starting, Queued int }

// toStart is how many runners to start for a repo: enough for its queued jobs plus its warm spares, counting those
// idle or on their way, within the repo's max and what's left of the total.
func toStart(rc RepoConfig, p pool, freeTotal int) int {
	n := p.Queued + rc.Warm - (p.Idle + p.Starting)
	n = min(n, rc.Max-(p.Idle+p.Busy+p.Starting), freeTotal)
	return max(n, 0)
}

// matches reports whether a runner with these labels can take a job asking for jobLabels (case-insensitive).
func matches(jobLabels, runnerLabels []string) bool {
	if len(jobLabels) == 0 {
		return false
	}
	have := map[string]bool{}
	for _, l := range runnerLabels {
		have[strings.ToLower(l)] = true
	}
	for _, l := range jobLabels {
		if !have[strings.ToLower(l)] {
			return false
		}
	}
	return true
}

// namePrefix is what a repo's runner and container names start with.
func namePrefix(repo string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(repo) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteRune('-')
		}
	}
	s := b.String()
	if len(s) > 40 {
		s = s[:40]
	}
	return "bw-" + s + "-"
}

func newName(repo string) string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return namePrefix(repo) + hex.EncodeToString(b)
}

func (s *Scaler) workFolder(name string) string { return filepath.Join(s.cfg.WorkDir, name) }

// CheckPrivate looks each repo up and stops serving any that's public. It returns the first lookup error.
func (s *Scaler) CheckPrivate(ctx context.Context) error {
	var first error
	for _, repo := range s.cfg.repoNames() {
		private, err := s.gh.Private(ctx, s.cfg.Owner, repo)
		if err != nil {
			s.log.Error("repo lookup failed", "repo", repo, "err", err)
			if first == nil {
				first = err
			}
			continue
		}
		if !private && !s.public[repo] {
			s.log.Error("repo is public: no self-hosted runners for it (they would run anyone's pull request)", "repo", repo)
		}
		s.public[repo] = !private
	}
	s.checkedAt = s.now()
	return first
}

// Served reports how many configured repos get runners.
func (s *Scaler) Served() int {
	n := 0
	for repo := range s.cfg.Repos {
		if !s.public[repo] {
			n++
		}
	}
	return n
}

func (s *Scaler) remove(ctx context.Context, name string) {
	if err := s.dk.Remove(ctx, name); err != nil {
		s.log.Warn("remove container", "name", name, "err", err)
	}
	if err := os.RemoveAll(s.workFolder(name)); err != nil {
		s.log.Warn("remove work folder", "name", name, "err", err)
	}
}

// Tick reconciles once: clears finished and stuck runners and stale registrations, then starts what each pool needs.
func (s *Scaler) Tick(ctx context.Context) error {
	if s.now().Sub(s.checkedAt) > 10*time.Minute {
		_ = s.CheckPrivate(ctx)
	}
	cs, err := s.dk.List(ctx)
	if err != nil {
		return err
	}
	byRepo := map[string][]Container{}
	total := 0
	for _, c := range cs {
		_, known := s.cfg.Repos[c.Repo]
		switch {
		case !c.Running:
			s.remove(ctx, c.Name) // its job is done (a just-in-time runner exits after one)
		case !known || s.public[c.Repo]:
			s.log.Info("removing runner of a repo no longer served", "name", c.Name, "repo", c.Repo)
			s.remove(ctx, c.Name)
		default:
			byRepo[c.Repo] = append(byRepo[c.Repo], c)
			total++
		}
	}
	for _, repo := range s.cfg.repoNames() {
		if s.public[repo] {
			continue
		}
		total += s.tickRepo(ctx, repo, byRepo[repo], total)
	}
	s.lastTickUnix.Store(s.now().Unix())
	return nil
}

// tickRepo reconciles one repo and returns the change in running containers.
func (s *Scaler) tickRepo(ctx context.Context, repo string, cs []Container, total int) int {
	owner, rc := s.cfg.Owner, s.cfg.Repos[repo]
	log := s.log.With("repo", repo)
	runners, err := s.gh.Runners(ctx, owner, repo)
	if err != nil {
		log.Error("list runners", "err", err)
		return 0
	}
	prefix := namePrefix(repo)
	regs := map[string]Runner{}
	for _, r := range runners {
		if strings.HasPrefix(r.Name, prefix) {
			regs[r.Name] = r
		}
	}
	var p pool
	change := 0
	live := map[string]bool{}
	for _, c := range cs {
		r, ok := regs[c.Name]
		switch {
		case ok && r.Status == "online" && r.Busy:
			p.Busy++
		case ok && r.Status == "online":
			p.Idle++
		case s.now().Sub(c.Created) < s.cfg.StartTimeout.Duration:
			p.Starting++
		default:
			log.Warn("runner never came online: replacing it", "name", c.Name)
			s.remove(ctx, c.Name)
			change--
			continue
		}
		live[c.Name] = true
	}
	// Registrations left behind by containers that are gone (removed above, or lost in a crash or restart).
	for name, r := range regs {
		if !live[name] {
			if err := s.gh.DeleteRunner(ctx, owner, repo, r.ID); err != nil {
				log.Warn("delete stale runner", "name", name, "err", err)
			}
		}
	}
	jobs, err := s.gh.QueuedJobs(ctx, owner, repo)
	if err != nil {
		log.Error("list queued jobs", "err", err)
		return change
	}
	labels := s.cfg.runnerLabels(repo)
	for _, j := range jobs {
		if matches(j.Labels, labels) {
			p.Queued++
		}
	}
	n := toStart(rc, p, s.cfg.MaxTotal-(total+change))
	for range n {
		name := newName(repo)
		wf := s.workFolder(name)
		jit, err := s.gh.JITConfig(ctx, owner, repo, name, labels, wf)
		if err != nil {
			log.Error("register runner", "err", err)
			break
		}
		if err := os.MkdirAll(wf, 0o755); err != nil {
			log.Error("work folder", "err", err)
			break
		}
		if err := s.dk.Start(ctx, s.cfg, name, repo, jit, wf); err != nil {
			log.Error("start runner", "name", name, "err", err)
			_ = os.RemoveAll(wf)
			break // its registration is cleared as stale next tick
		}
		log.Info("started runner", "name", name, "idle", p.Idle, "busy", p.Busy, "starting", p.Starting, "queued", p.Queued)
		change++
	}
	return change
}

// Healthy reports whether a tick has finished recently.
func (s *Scaler) Healthy() bool {
	last := s.lastTickUnix.Load()
	return last != 0 && s.now().Sub(time.Unix(last, 0)) < 3*s.cfg.PollInterval.Duration+30*time.Second
}
