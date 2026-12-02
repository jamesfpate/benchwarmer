# benchwarmer

A warm pool per repo plus on-demand runners, on one Docker host. Works with personal accounts, not just orgs.

benchwarmer keeps self-hosted GitHub Actions runners ready for your private repos: a few idle per repo so jobs start
in seconds, more while jobs are queued, each a [just-in-time runner](https://docs.github.com/en/actions/hosting-your-own-runners/managing-self-hosted-runners/autoscaling-with-self-hosted-runners#using-just-in-time-runners)
that takes one job in a fresh container and is gone. One Go binary and the Docker CLI; no Kubernetes, no cloud.

Status: early. It runs the CI of my own projects on a homelab server.

## Self-hosted runners for personal GitHub accounts

On a personal account a self-hosted runner belongs to one repo; only organizations can share runners across repos.
benchwarmer registers runners per repo, on demand, from one shared pool of capacity, so every repo you list gets
runners from the same machine without a fixed set each.

## How it works

Every `poll_interval` (15 s) it:

1. removes runners whose job is done (a just-in-time runner exits after one) and any that never came online;
2. deletes leftover registrations of runners that no longer exist;
3. counts each repo's idle, busy and starting runners and its queued jobs that these runners can take (the job's
   `runs-on` labels are all among the runner's);
4. starts enough runners for the queued jobs plus the repo's `warm` spares, within the repo's `max` and `max_total`.

A job starts in 1 to 3 seconds on a warm runner, and in about 5 to 20 seconds on a new one.

## Autoscaling GitHub Actions runners with Docker

```sh
docker run -d --name benchwarmer --restart unless-stopped \
  -e GITHUB_TOKEN \
  -v /var/run/docker.sock:/var/run/docker.sock \
  -v /srv/benchwarmer/work:/srv/benchwarmer/work \
  -v "$PWD/benchwarmer.yaml:/etc/benchwarmer/benchwarmer.yaml:ro" \
  ghcr.io/jamesfpate/benchwarmer:main
```

Start from [config.example.yaml](config.example.yaml). Mount `work_dir` at the same path it has on the host: runners'
work folders live there, and containers a job starts mount the checkout by its host path.

Workflows pick the runners by label:

```yaml
jobs:
  build:
    runs-on: [self-hosted, homelab]
```

### Token

`GITHUB_TOKEN`: a fine-grained personal access token limited to the repos you list, with **Administration: read and
write** (to register and remove runners) and **Actions: read** (to see queued jobs).

### Runner image

The default is GitHub's own `ghcr.io/actions/actions-runner`. It's small: jobs that need tools install them
(`apt-get install`, `actions/setup-*`), or set `image` to your own image based on it.

## Private repos only

A self-hosted runner runs whatever the workflow says, including a pull request from a fork on a public repo. With
the Docker socket mounted, that's root on your host. benchwarmer looks every repo up at start and every 10 minutes
and gives public repos no runners, removing any they have.

## Comparison with actions-runner-controller

| | benchwarmer | actions-runner-controller |
| --- | --- | --- |
| Runs on | one Docker host | Kubernetes |
| Scales | warm pool plus on-demand, per repo | scale sets, per repo or org |
| Personal accounts | yes, one pool for all your repos | per repo |
| Setup | a binary, a config file, a token | a cluster, Helm charts, a GitHub App |

For many machines or an organization with dozens of repos, use actions-runner-controller.

## Build

```sh
go test ./...
go build .
```

## Contributing

Issues are welcome; pull requests aren't accepted.

## License

[MIT](LICENSE)
