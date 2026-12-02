package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestToStart(t *testing.T) {
	rc := RepoConfig{Warm: 1, Max: 4}
	cases := []struct {
		name string
		p    pool
		free int
		want int
	}{
		{"empty pool fills its warm spare", pool{}, 10, 1},
		{"warm spare ready, nothing queued", pool{Idle: 1}, 10, 0},
		{"a queued job beyond the spare", pool{Idle: 1, Queued: 2}, 10, 2},
		{"starting runners count as on their way", pool{Starting: 1, Queued: 1}, 10, 1},
		{"capped by the repo's max", pool{Busy: 3, Queued: 5}, 10, 1},
		{"capped by the total", pool{Queued: 3}, 2, 2},
		{"never negative", pool{Idle: 3}, 10, 0},
		{"no room left", pool{Busy: 4, Queued: 2}, 10, 0},
	}
	for _, c := range cases {
		if got := toStart(rc, c.p, c.free); got != c.want {
			t.Errorf("%s: toStart = %d, want %d", c.name, got, c.want)
		}
	}
}

func TestMatches(t *testing.T) {
	runner := []string{"self-hosted", "Linux", "X64", "homelab"}
	if !matches([]string{"self-hosted", "homelab"}, runner) {
		t.Error("a job asking for a subset of the labels should match")
	}
	if !matches([]string{"SELF-HOSTED", "Homelab"}, runner) {
		t.Error("labels match case-insensitively")
	}
	if matches([]string{"ubuntu-latest"}, runner) {
		t.Error("a GitHub-hosted job must not match")
	}
	if matches(nil, runner) {
		t.Error("a job with no labels must not match")
	}
}

func TestNamePrefix(t *testing.T) {
	if got := namePrefix("My.App_2"); got != "bw-my-app-2-" {
		t.Errorf("namePrefix = %q", got)
	}
	if n := newName("app"); !strings.HasPrefix(n, "bw-app-") || len(n) != len("bw-app-")+6 {
		t.Errorf("newName = %q", n)
	}
}

func TestConfig(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.yaml")
	os.WriteFile(p, []byte("owner: me\nwork_dir: /srv/w\nrepos:\n  a: {warm: 1, max: 3}\n  b: {max: 2}\n"), 0o644)
	c, err := loadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.MaxTotal != 5 || c.PollInterval.Duration != 15*time.Second || c.Image != defaultImage {
		t.Errorf("defaults: %+v", c)
	}
	os.WriteFile(p, []byte("owner: me\nwork_dir: /srv/w\nrepos:\n  a: {warm: 4, max: 3}\n"), 0o644)
	if _, err := loadConfig(p); err == nil {
		t.Error("warm above max should be refused")
	}
	os.WriteFile(p, []byte("owner: me\nwork_dir: /srv/w\nrepo:\n  a: {max: 3}\n"), 0o644)
	if _, err := loadConfig(p); err == nil {
		t.Error("an unknown key should be refused")
	}
}

// fakes

type fakeGH struct {
	public  map[string]bool
	runners map[string][]Runner
	jobs    map[string][]Job
	jits    []string
	deleted []int64
}

func (f *fakeGH) Private(_ context.Context, _, repo string) (bool, error) {
	return !f.public[repo], nil
}
func (f *fakeGH) Runners(_ context.Context, _, repo string) ([]Runner, error) {
	return f.runners[repo], nil
}
func (f *fakeGH) QueuedJobs(_ context.Context, _, repo string) ([]Job, error) {
	return f.jobs[repo], nil
}
func (f *fakeGH) JITConfig(_ context.Context, _, _, name string, _ []string, _ string) (string, error) {
	f.jits = append(f.jits, name)
	return "jit-" + name, nil
}
func (f *fakeGH) DeleteRunner(_ context.Context, _, _ string, id int64) error {
	f.deleted = append(f.deleted, id)
	return nil
}

type fakeDocker struct {
	cs      []Container
	started []string
	removed []string
}

func (f *fakeDocker) List(context.Context) ([]Container, error) { return f.cs, nil }
func (f *fakeDocker) Start(_ context.Context, _ *Config, name, repo, _, _ string) error {
	f.started = append(f.started, name)
	f.cs = append(f.cs, Container{Name: name, Repo: repo, Running: true, Created: time.Now()})
	return nil
}
func (f *fakeDocker) Remove(_ context.Context, name string) error {
	f.removed = append(f.removed, name)
	return nil
}

func newTestScaler(t *testing.T, gh *fakeGH, dk *fakeDocker) *Scaler {
	cfg := &Config{Owner: "me", WorkDir: t.TempDir(), MaxTotal: 6,
		Repos: map[string]RepoConfig{"app": {Warm: 1, Max: 3}, "open": {Warm: 1, Max: 2}}}
	if err := cfg.validate(); err != nil {
		t.Fatal(err)
	}
	s := NewScaler(cfg, gh, dk, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := s.CheckPrivate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestTickRefusesPublicRepos(t *testing.T) {
	gh := &fakeGH{public: map[string]bool{"open": true}, jobs: map[string][]Job{
		"open": {{ID: 1, Status: "queued", Labels: []string{"self-hosted"}}},
	}}
	dk := &fakeDocker{cs: []Container{{Name: "bw-open-aaaaaa", Repo: "open", Running: true, Created: time.Now()}}}
	s := newTestScaler(t, gh, dk)
	if err := s.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, n := range dk.started {
		if strings.HasPrefix(n, "bw-open-") {
			t.Fatalf("started a runner for a public repo: %s", n)
		}
	}
	if len(dk.removed) != 1 || dk.removed[0] != "bw-open-aaaaaa" {
		t.Errorf("a public repo's existing runner should be removed, removed %v", dk.removed)
	}
	if len(dk.started) != 1 {
		t.Errorf("the private repo should get its warm runner, started %v", dk.started)
	}
}

func TestTickScalesAndCleansUp(t *testing.T) {
	old := time.Now().Add(-time.Hour)
	gh := &fakeGH{
		runners: map[string][]Runner{"app": {
			{ID: 1, Name: "bw-app-busy01", Status: "online", Busy: true},
			{ID: 2, Name: "bw-app-gone01", Status: "offline"}, // its container is gone
			{ID: 3, Name: "someone-else", Status: "online"},   // not ours: left alone
		}},
		jobs: map[string][]Job{"app": {
			{ID: 10, Status: "queued", Labels: []string{"self-hosted"}},
			{ID: 11, Status: "queued", Labels: []string{"ubuntu-latest"}}, // not for us
		}},
	}
	dk := &fakeDocker{cs: []Container{
		{Name: "bw-app-busy01", Repo: "app", Running: true, Created: old},
		{Name: "bw-app-stuck1", Repo: "app", Running: true, Created: old}, // never came online
		{Name: "bw-app-done01", Repo: "app", Running: false, Created: old},
	}}
	s := newTestScaler(t, gh, dk)
	if err := s.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"bw-app-done01": true, "bw-app-stuck1": true}
	for _, n := range dk.removed {
		if !want[n] {
			t.Errorf("unexpected removal %s", n)
		}
		delete(want, n)
	}
	if len(want) != 0 {
		t.Errorf("not removed: %v", want)
	}
	if len(gh.deleted) != 1 || gh.deleted[0] != 2 {
		t.Errorf("only the stale registration should be deleted, got %v", gh.deleted)
	}
	// One queued job for us plus one warm spare, next to the busy runner: max 3 allows both.
	appStarted := 0
	for _, n := range dk.started {
		if strings.HasPrefix(n, "bw-app-") {
			appStarted++
		}
	}
	if appStarted != 2 {
		t.Errorf("app should start 2 runners, started %v", dk.started)
	}
	if !s.Healthy() {
		t.Error("healthy after a successful tick")
	}
}
