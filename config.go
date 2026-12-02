package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is benchwarmer's config file (see config.example.yaml).
type Config struct {
	// Owner is the account or organization that owns the repos.
	Owner string `yaml:"owner"`
	// Repos maps a repo name (without the owner) to its pool.
	Repos map[string]RepoConfig `yaml:"repos"`
	// MaxTotal caps runners across all repos.
	MaxTotal int `yaml:"max_total"`
	// Labels are added to every runner, after self-hosted, Linux and X64.
	Labels []string `yaml:"labels"`
	// Image is the runner image; it must have run.sh in its working directory, like the official one.
	Image string `yaml:"image"`
	// WorkDir is the folder on the Docker host for runners' work folders. Each runner's folder is mounted at the same
	// path inside its container, so containers a job starts through the host's Docker can mount the checkout.
	WorkDir string `yaml:"work_dir"`
	// Volumes and Env are passed to every runner container (docker run -v / -e).
	Volumes []string          `yaml:"volumes"`
	Env     map[string]string `yaml:"env"`
	// PollInterval is how often queued jobs are checked.
	PollInterval Duration `yaml:"poll_interval"`
	// StartTimeout is how long a new runner may take to come online before it's replaced.
	StartTimeout Duration `yaml:"start_timeout"`
	// Listen is the address of the health endpoint (/healthz); empty turns it off.
	Listen string `yaml:"listen"`
}

// RepoConfig is one repo's pool: Warm idle runners kept ready, at most Max runners in all (idle, busy and starting).
type RepoConfig struct {
	Warm   int      `yaml:"warm"`
	Max    int      `yaml:"max"`
	Labels []string `yaml:"labels"`
}

// Duration reads "15s", "2m" and the like.
type Duration struct{ time.Duration }

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	v, err := time.ParseDuration(n.Value)
	if err != nil {
		return fmt.Errorf("duration %q: %w", n.Value, err)
	}
	d.Duration = v
	return nil
}

const defaultImage = "ghcr.io/actions/actions-runner:2.338.2"

func loadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c := &Config{}
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, c.validate()
}

func (c *Config) validate() error {
	if c.Image == "" {
		c.Image = defaultImage
	}
	if c.PollInterval.Duration == 0 {
		c.PollInterval.Duration = 15 * time.Second
	}
	if c.StartTimeout.Duration == 0 {
		c.StartTimeout.Duration = 3 * time.Minute
	}
	if c.Owner == "" {
		return fmt.Errorf("owner is required")
	}
	if len(c.Repos) == 0 {
		return fmt.Errorf("repos: at least one is required")
	}
	if c.WorkDir == "" || !filepath.IsAbs(c.WorkDir) {
		return fmt.Errorf("work_dir must be an absolute path on the Docker host")
	}
	sum := 0
	for name, r := range c.Repos {
		if strings.Contains(name, "/") {
			return fmt.Errorf("repos.%s: name the repo without its owner", name)
		}
		if r.Max <= 0 {
			return fmt.Errorf("repos.%s: max must be at least 1", name)
		}
		if r.Warm < 0 || r.Warm > r.Max {
			return fmt.Errorf("repos.%s: warm must be between 0 and max", name)
		}
		sum += r.Max
	}
	if c.MaxTotal <= 0 {
		c.MaxTotal = sum
	}
	return nil
}

// repoNames is the repos in a stable order.
func (c *Config) repoNames() []string {
	names := make([]string, 0, len(c.Repos))
	for n := range c.Repos {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// runnerLabels is what a repo's runners register with.
func (c *Config) runnerLabels(repo string) []string {
	l := []string{"self-hosted", "Linux", "X64"}
	l = append(l, c.Labels...)
	return append(l, c.Repos[repo].Labels...)
}
