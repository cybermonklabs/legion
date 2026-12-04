# Fixtures for `step-limits.test.sh`

Each file under `c49a397a/` is a committed copy from cybermonklabs/legion commit `c49a397a` (the parent head of #6900), trimmed to the jobs that `step-limits.test.sh`'s offline negative-control cases read, so the harness runs without git history in CI's one-commit-deep checkout.

## Source commands

Each file was captured on 2026-12-04 from the local git store with `git show c49a397a:<path>`:

- `c49a397a/.github/actions/pull-test-images/action.yml`: whole file from `git show c49a397a:.github/actions/pull-test-images/action.yml`.

- `c49a397a/.github/workflows/image-candidate.yaml`: whole file from `git show c49a397a:.github/workflows/image-candidate.yaml` (job `listener`, holding the `skopeo inspect --raw` loop).

- `c49a397a/.github/workflows/ci-job-envoy-go.yaml`: from `git show c49a397a:.github/workflows/ci-job-envoy-go.yaml`, trimmed to jobs `envoy-go-legs`, `envoy-go-alone`, and `envoy-go-natslive` (the `Pull test container images` steps with no step limit).

- `c49a397a/.github/workflows/dispatch-browser.yaml`: from `git show c49a397a:.github/workflows/dispatch-browser.yaml`, trimmed to job `multiprocess` (direct `docker pull` step).

- `c49a397a/.github/workflows/ci-job-daemon-go.yaml`: from `git show c49a397a:.github/workflows/ci-job-daemon-go.yaml`, trimmed to job `daemon-go-race-legs` (PostgreSQL signing key `curl` step).

- `c49a397a/.github/workflows/browser-image.yaml`: from `git show c49a397a:.github/workflows/browser-image.yaml`, trimmed to job `build` (bare `crane config` and `crane manifest` steps).

- `c49a397a/.github/workflows/release-envoy-listener.yaml`: from `git show c49a397a:.github/workflows/release-envoy-listener.yaml`, trimmed to jobs `docker_push` and `image_index` (with the `strategy: &image_platforms` anchor block from lines 173-180 inlined verbatim so the trimmed YAML is self-contained; holds the `skopeo inspect --raw` loop and the bare `docker buildx imagetools inspect` step).
