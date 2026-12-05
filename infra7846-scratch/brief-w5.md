# W5: the curl fetch paths and the registry reads

## Target

Plan item W5 (plan-v13.md, section "W5. The curl fetch paths"), with section 4.2's table of fetch implementations, section 4.4's rows for `ci_tools_curl`'s flags, `release-push.sh`'s subcommands and `gh-read.sh`'s functions, and section 3's R1 rows that name `ci-tools.test.sh`, `setup-fetch.test.sh`, `release-push.test.sh`, `mirror-ci-images.test.sh`, `check-ci-images.test.sh` and `dispatch-browser-fetch-binaries.test.sh`.
Files in scope: `.github/scripts/ci-tools.sh` and `ci-tools.test.sh`, `ci-tools-proof.sh` and the budget comments W5 names (`ci-job-tool-fallback.yaml`, `ci-job-tool-fallback-arm.yaml`, `.github/ci-notes/ci-job-tool-fallback.md`), new `.github/scripts/install-omp.sh` and the `install-omp` action, new `.github/scripts/install-pgdg-key.sh` and `ci-job-daemon-go.yaml`'s PostgreSQL step, `go-install-archive.sh`, `release-push.sh` (leak-engine fetch, `registry-read`) and its test, the three push steps' `skopeo inspect --raw` loops, the registry reads of W5's list (`browser-image.yaml`, `mirror-ci-images.sh`, `check-ci-images.sh`, `release-envoy-listener.yaml`, `release.yaml`), `gh-read.sh`'s new `registry_read` and `gh_read_registry_answer` with their `gh-read.test.sh` cases, `dispatch-browser-fetch-artifact.sh` and `dispatch-browser-fetch-binaries.test.sh`, `ci-job-dispatch-two-builds.yaml`'s history fetch step, the new harness `.github/scripts/setup-fetch.test.sh` with `.github/scripts/setup-fetch-stand-in.py` and `.github/scripts/testdata/setup-fetch/` (README with each capture command), its registration (pooled step "Test the setup fetches" of `ci-job-test.yaml#test`, filter `setup_fetch_test`, gate `.github/ci-gates/test.setup_fetch_test.py`), the gates of the other changed harnesses, and `step-limits.py`'s `fetches` and `BOUNDS` tables (each converted site, and each new bounded command with its bound: `install-omp.sh` 120 s of new attempts and one last attempt of 60 s; `install-pgdg-key.sh` 120 s and one of 30 s; `go-install-archive.sh` its two ladders; the registry reads 120 s).
Not in scope: `pull-test-images` (W6), the zsh and tmux pins (W7), `bun install` (W8), the second-path guards (W8a), and every step limit (W9).

## Facts you need

- W4 already changed `gh_read` (read ladder 5, 10, 20, 40, 40 s within 120 s; permanent 4xx one request; `gh_read_git_answer`); build `registry_read` on it.
- The real skopeo, crane and buildx stderr fixtures come from a GitHub runner (W6 and W10 item 4): the implementer is capturing them on scratch run(s) and will give you the files at `/legion/scratch/tmp/infra7846-impl.NH1miS/fixtures/` (names `skopeo-*.stderr`, `crane-*.stderr`, `buildx-*.stderr`, `docker-pull-*.stderr`, with `CAPTURES.md`). Use them as they are; where one you need is missing, stop on that part and say so in your report.
- curl in the pod is 8.14.1; the runner's is 8.5.0. The real-curl 60-s cases take about 63 s each: run them at the same time where the plan says so.
- `ci-job-test.yaml` is near 64,000 bytes: keep the new pooled step small.

## Acceptance

- Every case title W5 lists for each harness exists as a `case:` line and passes by name in the pod: `ci-tools.test.sh`, `setup-fetch.test.sh` (its W5 cases), `gh-read.test.sh` (the registry cases), `release-push.test.sh`, `mirror-ci-images.test.sh`, `check-ci-images.test.sh`, `dispatch-browser-fetch-binaries.test.sh`.
- The negative controls W5 names, each run against `c49a397a`'s copy of the changed script under `$TMPDIR`: `install-omp` against 500-for-60-s fails after 4 requests in about 7 s and makes 4 requests on a 404; the PostgreSQL key's 404 makes 4 requests; `ci_tools_curl` on a 404 makes more than one request; a push step's manifest read reads a denial three times; the archive's 404 is tried at each attempt. Paste each.
- `python3 .github/scripts/step-limits.py fetches` lists no curl, skopeo, crane, buildx or urlopen line any more: paste what it still lists.
- The shared context's checks pass.

## State when you start (read this too)

- W4 is committed: `gh_read` has the read ladder (5, 10, 20, 40, 40 s within 120 s, counted with the ladder's seconds and the clock read only through `date +%s%N`, which harnesses hold still), the write rule, `gh_read_class`, `gh_read_git_answer`, and every git network read goes through it. `ci-job-dispatch-two-builds.yaml`'s history fetch is already converted (W4 did it): leave it.
- The fixtures from the GitHub runner are at `/legion/scratch/tmp/infra7846-impl.NH1miS/fixtures/` with `CAPTURES.md` naming each command and run. What they show:
  - manifest unknown: crane `MANIFEST_UNKNOWN: manifest unknown`; buildx `ERROR: <ref>: not found`; skopeo `… manifest unknown"`; docker `Error response from daemon: manifest unknown`.
  - a denial: crane `DENIED: requested access to the resource is denied` or `DENIED: denied`; buildx `… 403 Forbidden` on the token; skopeo `Requesting bearer token: invalid status code from registry 403 (Forbidden)`; docker `…: denied`.
  - a 502: crane retries three times itself then fails (its stderr holds `unexpected status code 502 Bad Gateway`); buildx `unexpected status from HEAD request to …: 502 Bad Gateway`; skopeo `received unexpected HTTP status: 502 Bad Gateway`.
  - a digest that does not match: crane `manifest digest: "sha256:…" does not match requested digest`; skopeo and buildx exit 0 and check nothing (so a caller that must check the digest computes it itself, as the push steps' loops do).
- `gh-read.sh`'s `registry_read` classifies these: the permanent ones (manifest unknown, not found, a denial, unauthorized, a digest that does not match) make one read; anything else is a fault of the network, read again on the ladder.
