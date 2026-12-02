package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Docker runs runner containers through the docker CLI, against the host's Docker (its socket mounted in).
type Docker struct{}

// Container is a runner container benchwarmer started.
type Container struct {
	Name    string
	Repo    string
	Running bool
	Created time.Time
}

const labelManaged = "benchwarmer.managed"

func (Docker) run(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("docker %s: %w: %s", args[0], err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

// List returns benchwarmer's containers, running or exited.
func (d Docker) List(ctx context.Context) ([]Container, error) {
	out, err := d.run(ctx, "ps", "-a", "--filter", "label="+labelManaged+"=true",
		"--format", `{{.Names}}	{{.State}}	{{.Label "benchwarmer.repo"}}	{{.Label "benchwarmer.created"}}`)
	if err != nil {
		return nil, err
	}
	var cs []Container
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		f := strings.Split(sc.Text(), "\t")
		if len(f) != 4 {
			continue
		}
		sec, _ := strconv.ParseInt(f[3], 10, 64)
		cs = append(cs, Container{Name: f[0], Running: f[1] == "running" || f[1] == "created", Repo: f[2], Created: time.Unix(sec, 0)})
	}
	sort.Slice(cs, func(i, j int) bool { return cs[i].Name < cs[j].Name })
	return cs, sc.Err()
}

// Start runs a runner with its just-in-time config. The work folder is mounted at its own path.
func (d Docker) Start(ctx context.Context, c *Config, name, repo, jit, workFolder string) error {
	args := []string{"run", "-d", "--name", name, "--restart", "no",
		"--label", labelManaged + "=true", "--label", "benchwarmer.repo=" + repo,
		"--label", "benchwarmer.created=" + strconv.FormatInt(time.Now().Unix(), 10),
		// The official image runs as "runner"; root lets jobs use the mounted Docker socket and install packages.
		"--user", "root", "-e", "RUNNER_ALLOW_RUNASROOT=1", "-e", "BENCHWARMER_JIT=" + jit,
		"-v", workFolder + ":" + workFolder}
	for _, v := range c.Volumes {
		args = append(args, "-v", v)
	}
	keys := make([]string, 0, len(c.Env))
	for k := range c.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		args = append(args, "-e", k+"="+c.Env[k])
	}
	args = append(args, c.Image, "sh", "-c", `exec ./run.sh --jitconfig "$BENCHWARMER_JIT"`)
	_, err := d.run(ctx, args...)
	return err
}

// Remove deletes a container, stopping it first if needed.
func (d Docker) Remove(ctx context.Context, name string) error {
	_, err := d.run(ctx, "rm", "-f", name)
	return err
}
