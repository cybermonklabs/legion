# What each tool prints for an answer no retry changes, and for one a retry can

Each file is the verbatim standard error of one failed run of the tool its name begins with, so the retry paths of dispatch://INFRA-1545 (R1) are driven with what the tools print rather than with a guess at it.
A `.permanent.stderr` file is an answer no retry changes: retry_fetch's default pattern (`.github/scripts/ci-retry.sh`) and the `permanent` pattern of each inline `retry()` of the Dockerfiles that runs the tool must end the ladder at it.
A `.transient.stderr` file is a fault a retry can outlast, or an error the tool does not distinguish from such a fault: neither may end the ladder at it.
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

## Captured on this issue's pod on 2026-12-06

Go 1.27.3 matches `packages/daemon/docker/worker.Dockerfile#ARG GO_VERSION` and the golang row of `.github/ci-images.yaml`.
Every Go capture in this section used `GOPROXY='https://proxy.golang.org|direct'`, as the Go workflows and the three Go Dockerfiles do, `GOFLAGS=-modcacherw`, `GOWORK=off`, and a fresh `GOMODCACHE` under a scratch directory.
`<module>` below is a scratch module whose `go.mod` requires the module and version the row names; it holds no `go.sum` unless the row says so.
Go's git subprocess used `/usr/bin/git` 2.47.3, without the pod's injected credential configuration.
For the faulted runs, both `https_proxy` and `HTTPS_PROXY` named `.github/scripts/ci-fault-proxy.py --mode fail --hosts ''`; both `no_proxy` and `NO_PROXY` were unset.
For the healthy runs the same proxy used `--hosts never.invalid`, so it passed every connection and counted CONNECT requests.
These counts are proxy requests, not HTTP requests inside encrypted tunnels, which the proxy cannot count.

| File | Tool | Command, answer, observed requests and exit |
| --- | --- | --- |
| `go-unknown-revision.permanent.stderr` | go 1.27.3 | `go -C <module> mod download`, requiring `github.com/nats-io/nats-server/v2 v2.99.99`: the public proxy answers 404, then direct's git finds no revision; two CONNECT requests, one each to proxy.golang.org and github.com; exit 1 |
| `go-download-unknown-revision.permanent.stderr` | go 1.27.3 | `go mod download github.com/nats-io/nats-server/v2@v2.99.99` from a directory with no go.mod, the command forced-order.sh uses with `-json`: the public proxy answers 404, then direct's git finds no revision; the same two CONNECT requests; exit 1 |
| `go-install-unknown-revision.permanent.stderr` | go 1.27.3 | `go install golang.org/x/tools/gopls@v0.99.99`: the public proxy answers 404, direct finds no revision `gopls/v0.99.99`; 11 CONNECT requests (four proxy.golang.org, four golang.org, one each go.dev, go.googlesource.com and pkg.go.dev); exit 1 |
| `go-404.permanent.stderr` | go 1.27.3 | `go -C <module> mod download`, requiring `golang.org/x/no-such-module v1.0.0`: the public proxy answers 404, direct's `https://golang.org/x/no-such-module?go-get=1` answers 404; two CONNECT requests, one each proxy.golang.org and golang.org; exit 1 |
| `go-410.permanent.stderr` | go 1.27.3 | the same, requiring `httpbin.org/status/410 v1.0.0`: the public proxy answers 404, direct's `https://httpbin.org/status/410?go-get=1` answers 410; two CONNECT requests, one each proxy.golang.org and httpbin.org; exit 1 |
| `go-504.transient.stderr` | go 1.27.3 | `go -C <module> mod download`, requiring `github.com/nats-io/nats-server/v2 v2.15.1`: the fault proxy answers both CONNECT requests 504 (proxy.golang.org and github.com); direct's git cannot reach the source; exit 1 |
| `go-download-504.transient.stderr` | go 1.27.3 | `go mod download github.com/nats-io/nats-server/v2@v2.15.1` from a directory with no go.mod: the fault proxy answers the same two CONNECT requests 504; go's `invalid version:` is followed by git's error, not `unknown revision`; exit 1 |
| `go-install-504.transient.stderr` | go 1.27.3 | `go install golang.org/x/tools/gopls@v0.21.1`: the fault proxy answers all 16 CONNECT requests 504, eight to proxy.golang.org and eight to golang.org; direct's go-get read fails; exit 1 |
| `go-get-504.transient.stderr` | go 1.27.3 | `go -C <module> mod download`, requiring `httpbin.org/status/504 v1.0.0`: the public proxy answers 404, direct's `https://httpbin.org/status/504?go-get=1` answers 504; two CONNECT requests, one each proxy.golang.org and httpbin.org; exit 1 |
| `go-refused.transient.stderr` | go 1.27.3 | `go -C <module> mod download`, requiring `github.com/nats-io/nats-server/v2 v2.15.1`, with both HTTPS proxy variables naming `http://127.0.0.1:1`, a port with no listener: both the proxy and direct fail to connect; no HTTP request reaches a server; exit 1 |
| `go-checksum-mismatch.permanent.stderr` | go 1.27.3 | retained from 2026-12-05: `go mod download example.com/x` against a stand-in proxy, with a wrong go.sum hash. Rechecked under CI's GOPROXY with `go -C <module> mod download`, requiring `github.com/nats-io/nats-server/v2 v2.15.1` and a wrong `v2.15.1/go.mod h1:AAAA…=` hash: one CONNECT request to proxy.golang.org, exit 1. The `verifying …: checksum mismatch` and `SECURITY ERROR` lines are unchanged apart from the module name and hashes |
| `elan-no-such-release.permanent.stderr` | elan 4.2.4 | `ELAN_HOME=<scratch> elan toolchain install leanprover/lean4:v4.99.0`: a release that does not exist; two passed CONNECT requests, one each github.com (self-update check) and release.lean-lang.org; exit 1 |
| `elan-504.transient.stderr` | elan 4.2.4 | `ELAN_HOME=<scratch> elan toolchain install leanprover/lean4:v4.35.0`, the toolchain CI's lean-toolchain names: the fault proxy answers both CONNECT requests 504, one each github.com and release.lean-lang.org; exit 1 |
| `mise-404.permanent.stderr` | mise 2026.8.12 | `mise install github:sjawhar/jj@0.0.0-no-such-release`: api.github.com answers 404 for the missing release tag; one passed CONNECT request; encrypted HTTP request count unobserved; exit 1 |
| `mise-401.permanent.stderr` | mise 2026.8.12 | `MISE_GITHUB_TOKEN=<invalid token> mise install github:sjawhar/jj@0.46.0-sami.20261128-120945`, CI's `ARG JJ_TOOL`: api.github.com answers 401; one passed CONNECT request; encrypted HTTP request count unobserved; exit 1 |
| `mise-504.transient.stderr` | mise 2026.8.12 | `mise install github:sjawhar/jj@0.46.0-sami.20261128-120945`: the fault proxy answers all 16 CONNECT requests to api.github.com 504; exit 1 |
| `mise-api-url-504.transient.stderr` | mise 2026.8.12 | `mise install 'github:sjawhar/jj[api_url=http://127.0.0.1:<port>]@0.46.0-sami.20261128-120945'`: the backend's own api_url setting sends its requests to a local stand-in answering 504; 16 GET requests (eight for the tag, eight for the release list); exit 1 |
| `mise-api-url-403.transient.stderr` | mise 2026.8.12 | the same api_url command, the stand-in answering 403: four GET requests (two for the tag, two for the release list); exit 1. This remains retried because api.github.com's rate limit can answer 403 |
| `gcloud-install-404.permanent.stderr` | Google Cloud SDK 594.0.0 | `CLOUDSDK_CONFIG=<scratch> CLOUDSDK_COMPONENT_MANAGER_SNAPSHOT_URL=http://127.0.0.1:<port>/components-2.json CLOUDSDK_CORE_VERBOSITY=debug <sdk>/install.sh --quiet --usage-reporting false --path-update false --command-completion false`, the RUN's flags and verbosity: the snapshot stand-in answers 404; four GET requests, each logged `DEBUG: http://127.0.0.1:<port> "GET /components-2.json HTTP/1.1" 404 40`; exit 1 |
| `gcloud-install-504.transient.stderr` | Google Cloud SDK 594.0.0 | the same command with a configuration directory of its own, the stand-in answering 504; one GET request, logged `DEBUG: http://127.0.0.1:<port> "GET /components-2.json HTTP/1.1" 504 40`; exit 1 |

elan's 4.2.4 archive was downloaded from the primary URL of `.github/ci-tools.yaml`'s elan row and checked against its SHA-256, `42b94d4244e8353142c456ec0e4ca6528fd898a6c604d4059f494e706e431f63`.
It was installed under scratch with `elan-init -y --no-modify-path --default-toolchain none`, the flags `.github/actions/install-elan/install.sh` uses.
mise is the pod's 2026.8.12, the version both the mise row and `ARG MISE_VERSION` pin.
Every mise run set `CI=true`, used fresh scratch data, cache, state and configuration directories, and ran `mise install`, not `mise x`, as `.github/actions/install-jj/action.yml` does.
The real 404 and 504 runs used `MISE_GITHUB_TOKEN` as that action does; the 401 run used an invalid token and the 403 stand-in needed no credential.

`<sdk>` was a copy of an installed 594.0.0 whose installation `properties` set `core/disable_usage_reporting`, `core/custom_ca_certs_file`, `core/disable_file_logging` and `component_manager/disable_update_check`, as this pod's `/opt/google-cloud-sdk` does.
install.sh prints the same `ERROR: (gcloud.components.list) Failed to fetch component listing from server. Check your network settings and try again.` for the 404 and the 504; under `CLOUDSDK_CORE_VERBOSITY=debug` its `DEBUG:` request line names each status.
The SDK's bundled `lib/third_party/urllib3/connectionpool.py` writes that line from the response's status and size, never its body, and `lib/googlecloudsdk/core/updater/snapshots.py` logs the HTTP error at debug before it reports the generic one.
In both runs the stand-in's body was the 40 bytes `body-only-marker HTTP/1.1 404 Not Found` and a newline: neither stderr holds it, and no request carried an `Authorization` or `Proxy-Authorization` header.
`CLOUDSDK_CORE_LOG_HTTP`, which would print headers and bodies, was not set.
401, 403 and 410 use that same status field, which urllib3 writes for any response.
A healthy run against the production snapshot exited 0 and logged `DEBUG: https://dl.google.com:443 "GET /dl/cloudsdk/channels/rapid/components-2.json HTTP/1.1" 200 26275`.

The former `go-504-body.transient.stderr` capture is removed: it used a local GOPROXY without direct, so it was not the error CI's GOPROXY exposes.
The new Go captures keep CI's GOPROXY; direct's error replaces the proxy's error body.
The measured `go mod download -json` form prints zero bytes on stderr, with `.Error` already holding `<module>@<version>: <error>`; prefixing that value with `go: ` reproduces the non-JSON command's stderr byte for byte (checked for the missing revision, and for the 504 apart from the fresh cache's path).

## Tool-version check

The Go, Bun, uv, crane, elan and mise versions above match their CI pins.
Node 24.22.1 matches `ARG NODE_VERSION`; its npm 11.19.1 and corepack 0.36.0 match the captures.
Playwright 1.64.1 matches `bun.lock`.
The existing uv captures use Python 3.13.1 as a download target and Python 3.13.5 as the wheel installer's interpreter, not the worker's `ARG AZURE_CLI_PYTHON_VERSION=3.13.17`; uv itself is the pinned 0.13.5, and these Python versions do not change uv's HTTP-error line.
curl 8.14.1, apt 3.0.3 and git 2.47.3 are the pod's versions; apk-tools 3.0.11 is Alpine v3.24's package version.
Those tools, GNU coreutils and BusyBox have no independent version pin in these CI sites: they come from the runner, the digest-pinned base image, or an unversioned package install.
The copied Docker 28.0.4, skopeo 1.13.3 and buildx v0.39.1 captures record the runner versions, not separately pinned tool versions.
No existing tool capture with an explicit CI version pin differs from that pin; the Python-target/interpreter differences and the unpinned tool versions are not recaptured.

## Copied from cybermonklabs/legion#7157

Every `crane-*`, `docker-pull-*`, `skopeo-*` and `buildx-*` file, and `bun-frozen.permanent.stderr`, is the file of that name less `.permanent` or `.transient` under `.github/scripts/testdata/setup-fetch/` of cybermonklabs/legion#7157 (dispatch://INFRA-7846), whose README there gives each command: captured on a GitHub `ubuntu-24.04` runner on 2026-12-04 (Docker 28.0.4, skopeo 1.13.3, crane 0.22.1, buildx v0.39.1), the `docker-pull-job-*` ones read from CI job logs, and the frozen lockfile from Bun 1.4.4 in a Legion pod.
