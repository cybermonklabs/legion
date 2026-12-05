## Setup faults and who carries each fix

The classes of the spec's table "Setup faults", each with its carrier.

| Class | Removals | Carrier | On `main` |
| --- | ---: | --- | --- |
| `apt-get update` hung in "Install tmux" | 2 | cybermonklabs/legion#6900 (`install-tmux` uses the runner's tmux); this pull request replaces its `apt-get` fallback with pinned packages (`.github/scripts/install-noble-packages.sh`) | #6900 merged as 2dcdc1fc; the rest with this pull request |
| `apt-get update` exited 100 in "Install zsh" | 1 | #6900 (arm64 pins); this pull request adds the amd64 pins, for `dispatch-unit-repeat.yaml` | 2dcdc1fc; the rest with this pull request |
| ghcr.io manifest read failed in "Pull … test container images" | 4 | #6900 (`pull-test-images`); this pull request moves its body to `.github/scripts/pull-test-images.sh`, tries for 120 s and stops at once on a permanent answer, and converts the four direct pulls of `dispatch-browser.yaml` | 2dcdc1fc; the rest with this pull request |
| 500 answers to the `install-omp` download | 1 | This pull request (`.github/scripts/install-omp.sh` through `ci_tools_curl`) | with this pull request |
| 502 answers to dispatch-browser/merge's read of the run's jobs | 1 | dispatch://INFRA-7796 moves the report merge; this pull request changes `gh_read` | with this pull request (`gh_read`) |
| The runner received a shutdown signal | 1 | dispatch://INFRA-7845 | not here |
| `bun install --frozen-lockfile` hung | 1 | #6900 for claude-envoy; this pull request for every other frozen install | 2dcdc1fc; the rest with this pull request |
| `ci-filters-generate.sh` could not compute the filters | 1 | This pull request: the bounded install in `changes`, which no longer continues on error | with this pull request |

## Each fetch path

A fault of the network is a dropped connection, a timeout, a 5xx (and a 408 or 429). Each path tries again on one for 120 s from its first attempt (waits 5, 10, 20, 40, 40 s; `gh_read`'s read ladder, curl's `--retry 7 --retry-all-errors --retry-max-time 120` with no `--fail`), within its step's own limit, and stops at once on an answer a retry cannot change: a 4xx (a 404 or `manifest unknown` is one request, a denial or unauthorized one request), or a digest that does not match (no second download).

| Path | What reaches it | Its tests |
| --- | --- | --- |
| `ci_tools_curl` / `ci_tools__curl_held` (`.github/scripts/ci-tools.sh`) | every `ci_tools_fetch`, `ci_tools_fetch_fallback`, `ci_tools_fetch_primary` call: each `install-*` action, `install-elan/install.sh`, `install-model-tools/install.sh`, `setup-bun`'s npm fallback, `ci-tools-proof.sh stage`, `mirror-ci-tools.sh`; `install-noble-packages.sh` (`install-zsh`, each package fetch capped at 22 s; `install-tmux`); `install-omp.sh`; `go-install-archive.sh` (`ci.yaml#changes`, `ci-caches-changes.yaml`); `install-pgdg-key.sh`, the PostgreSQL signing key of `ci-job-daemon-go.yaml` | `ci-tools.test.sh` (the 60-s outage on the real curl, 404 one request, wrong digest one download) |
| `install-omp.sh` | `install-omp` | `setup-fetch.test.sh` |
| `pull-test-images.sh` | `pull-test-images`, and `dispatch-browser.yaml`'s four former direct pulls | `setup-fetch.test.sh` (60-s outage, EOF once, `manifest unknown` one pull, wrong digest one pull, from the runner's captured Docker answers) |
| `release-push.sh`'s `leak_engine_fetch` | the release workflows' publish jobs | `release-push.test.sh` |
| the skopeo read-back in the step's own `run:` | the three push steps of `image-candidate.yaml` and `release-envoy-listener.yaml` | `setup-fetch.test.sh` |
| `registry_read` (`.github/scripts/gh-read.sh`, crane, buildx) | `browser-image.yaml`'s decide and record steps, `mirror-ci-images.sh`; through `release-push.sh registry-read`, `release_publish`'s "Determine latest" and `worker_image_release`'s tag step | `gh-read.test.sh`, `release-push.test.sh`, `mirror-ci-images.test.sh` |
| `registry_read_py` (`.github/scripts/check-ci-images.sh`, crane config, `urlopen`) | `check-ci-images.sh package` (`ci-job-ci-images.yaml`) | `check-ci-images.test.sh` |
| the buildx read-back in the step's own `run:` | `release-envoy-listener.yaml`'s `image_index` and `merge_window_index` | `setup-fetch.test.sh` |
| `dispatch-browser-fetch-artifact.sh` | each browser job's second read | `dispatch-browser-fetch-binaries.test.sh` |
| `gh_read` | every caller its header lists (writes keep 3 attempts and stop at once on a 4xx) | `gh-read.test.sh` |
| `gh_read` for every git network read | the two-builds history fetch, each `git fetch`, `git clone` and `git ls-remote` of CI, `release-push.sh`'s fetches | `gh-read.test.sh`'s git cases |

## Reads that follow their own step's write (spec R1, decision D13)

A registry can answer `manifest unknown` or `not found` for a moment after its own write acknowledged the manifest (`.github/ci-notes/release-envoy-listener.md`). So each of these reads tries again on those answers within its window, and still stops at once on a denial, an unauthorized answer or a digest that does not match. A read before any write keeps `manifest unknown` permanent.

| Read after a write | Cases: (a) `manifest unknown` once, then the manifest: 2 reads; (b) `manifest unknown` to the end: fails at the window; (c) a denial after the write: 1 read |
| --- | --- |
| `image-candidate.yaml#listener` "Push the candidate"; `release-envoy-listener.yaml` `docker_push` and `merge_window_push` "Push the archive by its digest" (skopeo after `skopeo copy`) | `setup-fetch.test.sh`: "each push's manifest read after its copy reads again on manifest unknown, and passes with 2 reads"; "… answered manifest unknown to the end stops when its 120 s are spent" (6 reads, waits 5 10 20 40 40); "… answered a denial after its copy makes one read" |
| `release-envoy-listener.yaml` `image_index` and `merge_window_index` (`imagetools inspect` after `imagetools create`) | `setup-fetch.test.sh`: "each index step's inspect after its create reads again …", "… to the end stops when its 120 s are spent", "… a denial after its create makes one read" |
| `release.yaml#worker_image_release` tag step (`imagetools inspect` after `imagetools create`, `release-push.sh registry-read --after-write`) | `release-push.test.sh`: "worker_image_release's tag step reads its new tag again on manifest unknown, and once on a denial" (2 reads 5 s apart; 6 reads at 115 s; 1 read) |
| `browser-image.yaml#build` record step (`crane manifest` after `crane tag`, `registry_read --after-write`, window 40 s) | `setup-fetch.test.sh`: "browser-image's record step reads the image it tagged again …", "… to the end stops when its 40 s are spent" (4 reads, waits 5 10 20), "… a denial after its tag makes one read"; control: "where this run pushed nothing, makes one read on manifest unknown" |
| `mirror-ci-images.sh` `crane digest` after `crane copy` | `mirror-ci-images.test.sh`: "the read after a copy answered manifest unknown once reads again, and gets the digest", "… to the end stops when its window is spent", "… a denial makes one read" |
| `registry_read --after-write` itself | `gh-read.test.sh`: "a registry read after a write answered manifest unknown once reads again …" (crane and buildx), "… to the end stops when its window is spent", "… a denial makes one request" (three fixtures) |

Negative control (run in the pod on a copy): with `manifest unknown|` put back into `release-envoy-listener.yaml`'s push loop, case (a) fails after 1 read: `FAIL: docker_push: copies once and passes on its second read, 5 s after the first (rc|copies|reads|waits: 1|1|1|)`, and `merge_window_push` the same.

One limit: buildx prints `<ref>: not found` for a refused login too (`buildx-badlogin.stderr`), so after a write that refusal is read again until the window ends.

## Second paths (each first step, its guard and its second path)

`python3 .github/scripts/step-limits.py pairs` at the head lists 9 pairs, each first step with a limit of its own and a guard that lets the second path run only when the runner's own trace says that limit cut the first step (`.github/scripts/first-try-cut.sh`; decision D12); 51 tool-fallback installs, each with the step that reads its outcome; 0 failures. At c49a397a the same command fails 40 times: every second path ran on `outcome != 'success'`.

| Job | First step (limit) | Second path (limit) |
| --- | --- | --- |
| `ci-job-dispatch-two-builds.yaml#dispatch-two-builds` and `#dispatch-two-builds-same` | "Check out the change, first try" (2 min) | "Check out again, after a first attempt that did not complete" (2 min) |
| `dispatch-browser.yaml#shard` and `#alone` | "Download the binaries, first read" (3 min) | "Download the binaries again, …" (2 min) |
| `dispatch-browser.yaml#shard`, `#alone`, `#multiprocess`, `#embedder`, `#visual` | "Download the dashboard, first read" (2 min) | "Download the dashboard again, …" (2 min) |
