package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// GitHub is the slice of the REST API benchwarmer needs. The token needs, on each repo: Administration read/write
// (runners), Actions read (queued jobs) and Metadata read.
type GitHub struct {
	Token string
	Base  string // https://api.github.com
	HTTP  *http.Client
}

type Runner struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"` // online, offline
	Busy   bool   `json:"busy"`
}

type Job struct {
	ID     int64    `json:"id"`
	Status string   `json:"status"`
	Labels []string `json:"labels"`
}

func (g *GitHub) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, g.Base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+g.Token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := g.HTTP
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if res.StatusCode >= 300 {
		return fmt.Errorf("%s %s: %s: %s", method, path, res.Status, bytes.TrimSpace(b))
	}
	if out != nil && len(b) > 0 {
		return json.Unmarshal(b, out)
	}
	return nil
}

// Private reports whether owner/repo is private.
func (g *GitHub) Private(ctx context.Context, owner, repo string) (bool, error) {
	var r struct {
		Private bool `json:"private"`
	}
	err := g.do(ctx, "GET", fmt.Sprintf("/repos/%s/%s", owner, repo), nil, &r)
	return r.Private, err
}

// Runners lists the repo's self-hosted runners.
func (g *GitHub) Runners(ctx context.Context, owner, repo string) ([]Runner, error) {
	var all []Runner
	for page := 1; ; page++ {
		var r struct {
			Runners []Runner `json:"runners"`
		}
		path := fmt.Sprintf("/repos/%s/%s/actions/runners?per_page=100&page=%d", owner, repo, page)
		if err := g.do(ctx, "GET", path, nil, &r); err != nil {
			return nil, err
		}
		all = append(all, r.Runners...)
		if len(r.Runners) < 100 {
			return all, nil
		}
	}
}

// QueuedJobs lists jobs waiting for a runner: those of queued runs, and of in-progress runs (a matrix's later jobs).
func (g *GitHub) QueuedJobs(ctx context.Context, owner, repo string) ([]Job, error) {
	var jobs []Job
	for _, status := range []string{"queued", "in_progress"} {
		var runs struct {
			Runs []struct {
				ID int64 `json:"id"`
			} `json:"workflow_runs"`
		}
		path := fmt.Sprintf("/repos/%s/%s/actions/runs?status=%s&per_page=50", owner, repo, status)
		if err := g.do(ctx, "GET", path, nil, &runs); err != nil {
			return nil, err
		}
		for _, run := range runs.Runs {
			var r struct {
				Jobs []Job `json:"jobs"`
			}
			path := fmt.Sprintf("/repos/%s/%s/actions/runs/%d/jobs?filter=latest&per_page=100", owner, repo, run.ID)
			if err := g.do(ctx, "GET", path, nil, &r); err != nil {
				return nil, err
			}
			for _, j := range r.Jobs {
				if j.Status == "queued" {
					jobs = append(jobs, j)
				}
			}
		}
	}
	return jobs, nil
}

// JITConfig registers a just-in-time runner (one job, then gone) and returns its encoded config for run.sh --jitconfig.
func (g *GitHub) JITConfig(ctx context.Context, owner, repo, name string, labels []string, workFolder string) (string, error) {
	var r struct {
		Config string `json:"encoded_jit_config"`
	}
	body := map[string]any{"name": name, "runner_group_id": 1, "labels": labels, "work_folder": workFolder}
	err := g.do(ctx, "POST", fmt.Sprintf("/repos/%s/%s/actions/runners/generate-jitconfig", owner, repo), body, &r)
	return r.Config, err
}

// DeleteRunner removes a runner's registration.
func (g *GitHub) DeleteRunner(ctx context.Context, owner, repo string, id int64) error {
	return g.do(ctx, "DELETE", fmt.Sprintf("/repos/%s/%s/actions/runners/%d", owner, repo, id), nil, nil)
}
