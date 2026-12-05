# What each tool prints for an answer no retry changes, and for one a retry can

Each file is the verbatim standard error of one failed run of the tool its name begins with, so the retry paths of dispatch://INFRA-1545 (R1) are driven with what the tools print rather than with a guess at it.
A `.permanent.stderr` file is an answer no retry changes: retry_fetch's default pattern (`.github/scripts/ci-retry.sh`) and the `permanent` pattern of each inline `retry()` of the Dockerfiles that runs the tool must end the ladder at it.
A `.transient.stderr` file is a fault a retry can outlast: neither may end the ladder at it.
`.github/scripts/ci-retry.test.sh` drives every file through both.

## Captured on this issue's pod on 2026-12-05

Each run below was against a local Python stand-in on `127.0.0.1` that answered every request of the path with the status the file's name gives, or as its row says.

| File | Tool | Command |
| --- | --- | --- |
| `curl-401.permanent.stderr` | curl 8.14.1 | `curl -fsS -o /dev/null <url>` |
| `curl-403.permanent.stderr` | curl 8.14.1 | the same |
| `curl-404.permanent.stderr` | curl 8.14.1 | the same |
| `curl-410.permanent.stderr` | curl 8.14.1 | the same |
| `curl-503.transient.stderr` | curl 8.14.1 | the same |
| `curl-7.transient.stderr` | curl 8.14.1 | one line of `curl -sS --retry 2 --retry-all-errors -o … http://127.0.0.1:1/x`, the port refusing |
| `go-404.permanent.stderr` | go 1.27.3 | `GOPROXY=http://127.0.0.1:<port> GOSUMDB=off go mod download example.com/x` in a module requiring `example.com/x v1.0.0` |
| `go-410.permanent.stderr` | go 1.27.3 | the same |
| `go-504.transient.stderr` | go 1.27.3 | the same |
| `go-504-body.transient.stderr` | go 1.27.3 | the same, the 504 carrying a `text/plain` body of three lines that copy go's 404 line and its `SECURITY ERROR`: go indents each line of a server's body with a tab |
| `go-checksum-mismatch.permanent.stderr` | go 1.27.3 | the same against a stand-in proxy that serves the module, its `go.sum` holding another `h1:` hash |
| `bun-401.permanent.stderr` | Bun 1.4.4 | `NPM_CONFIG_REGISTRY=http://127.0.0.1:<port>/ bun install --frozen-lockfile` in a project depending on `is-number` 7.0.0, its tarball answered that status: one request |
| `bun-403.permanent.stderr` | Bun 1.4.4 | the same, one request |
| `bun-404.permanent.stderr` | Bun 1.4.4 | the same, one request |
| `bun-503.transient.stderr` | Bun 1.4.4 | the same; Bun itself made six requests |
| `bun-integrity.permanent.stderr` | Bun 1.4.4 | the same, the stand-in serving a tarball of other bytes than the lockfile's integrity |
| `npm-e404.permanent.stderr` | npm 11.19.1 | `npm ci --registry http://127.0.0.1:<port>/` in the same project, the tarball answered 404, `npm error A complete log…` left out |
| `npm-e504.transient.stderr` | npm 11.19.1 | the same, the tarball answered 504 |
| `npm-eintegrity.permanent.stderr` | npm 11.19.1 | the same, the stand-in serving a tarball of other bytes than the lockfile's integrity |
| `apt-404.permanent.stderr` | apt 3.0.3 | `apt-get update -o APT::Update::Error-Mode=any` with private `Dir::` options and one `deb [trusted=yes] http://127.0.0.1:<port>/debian bookworm main` source, its `E:` lines |
| `apt-503.transient.stderr` | apt 3.0.3 | the same |
| `apt-hash-sum-mismatch.transient.stderr` | apt 3.0.3 | the same, the stand-in's `Release` naming another SHA-256 for the `Packages` it serves: a mirror caught mid-sync looks so, and a later attempt reads it whole |
| `git-401.permanent.stderr` | git 2.47.3 | `GIT_TERMINAL_PROMPT=0 git -c credential.helper= ls-remote http://127.0.0.1:<port>/o/r.git` |
| `git-403.permanent.stderr` | git 2.47.3 | the same |
| `git-404.permanent.stderr` | git 2.47.3 | the same |
| `git-410.permanent.stderr` | git 2.47.3 | the same |
| `git-503.transient.stderr` | git 2.47.3 | the same |
| `sha256sum-gnu.permanent.stderr` | GNU coreutils | `sha256sum --check` of a file against another digest |
| `sha256sum-busybox.permanent.stderr` | BusyBox | `busybox sha256sum -c` of a file against another digest |
| `apk-404.permanent.stderr` | apk-tools 3.0.11 (Alpine's `apk-tools-static`) | `apk.static --usermode --root <dir> --initdb --no-cache --allow-untrusted --arch x86_64 --repository http://127.0.0.1:<port>/alpine/v3.24/main --no-scripts add git`, the index answered 404: one request |
| `apk-504.transient.stderr` | apk-tools 3.0.11 | the same, the index answered 504 |
| `apk-package-404.permanent.stderr` | apk-tools 3.0.11 | the same command, the stand-in serving Alpine v3.24 main's own `APKINDEX.tar.gz` (downloaded once from dl-cdn.alpinelinux.org) and answering 404 for every package file: 18 requests, the index and one for each of the 17 packages |
| `apk-package-504.transient.stderr` | apk-tools 3.0.11 | the same, every package file answered 504: 18 requests |
| `uv-404.permanent.stderr` | uv 0.13.5 | `UV_PYTHON_INSTALL_MIRROR=http://127.0.0.1:<port>/py uv python install 3.13.1 --install-dir <dir>`, the archive answered 404: one request |
| `uv-504.transient.stderr` | uv 0.13.5 | the same, the archive answered 504: uv made four requests |
| `uv-pip-404.permanent.stderr` | uv 0.13.5 | `uv pip install --python env/bin/python --index-url http://127.0.0.1:<port>/simple --require-hashes --only-binary :all: --no-deps --compile-bytecode --no-cache -r <requirements>`, the azure-cli RUN's options, run from the directory holding `env`, an environment `uv venv --python /usr/bin/python3` made of the pod's Python 3.13.5; the requirements file pins `six==1.16.0` with its wheel's sha256, and the index answered 404: one request |
| `uv-pip-504.transient.stderr` | uv 0.13.5 | the same, the index answered 504: uv made four requests |
| `uv-pip-wheel-404.permanent.stderr` | uv 0.13.5 | the same, the stand-in serving the index page of `six`, which names the wheel and its sha256, and answering 404 for the wheel: two requests |
| `uv-pip-wheel-504.transient.stderr` | uv 0.13.5 | the same, the wheel answered 504: uv made five requests, the page and four of the wheel |
| `corepack-404.permanent.stderr` | corepack 0.36.0 (Node 24.22.1) | `COREPACK_NPM_REGISTRY=http://127.0.0.1:<port> COREPACK_ENABLE_DOWNLOAD_PROMPT=0 corepack pnpm@11.24.0 --version`, the registry answered 404: one request |
| `corepack-504.transient.stderr` | corepack 0.36.0 | the same, the registry answered 504 |
| `playwright-404.permanent.stderr` | Playwright 1.64.1 | `PLAYWRIGHT_DOWNLOAD_HOST=http://127.0.0.1:<port> node /tmp/playwright-core/cli.js install webkit`, the archive answered 404: Playwright made five requests; the stack lines name the module at `/tmp/playwright-core/`, where the worker image's webkit-check stage puts it, in place of the pod's own path |
| `playwright-504.transient.stderr` | Playwright 1.64.1 | the same, the archive answered 504 |

## Copied from cybermonklabs/legion#7157

Every `crane-*`, `docker-pull-*`, `skopeo-*` and `buildx-*` file, and `bun-frozen.permanent.stderr`, is the file of that name less `.permanent` or `.transient` under `.github/scripts/testdata/setup-fetch/` of cybermonklabs/legion#7157 (dispatch://INFRA-7846), whose README there gives each command: captured on a GitHub `ubuntu-24.04` runner on 2026-12-04 (Docker 28.0.4, skopeo 1.13.3, crane 0.22.1, buildx v0.39.1), the `docker-pull-job-*` ones read from CI job logs, and the frozen lockfile from Bun 1.4.4 in a Legion pod.
