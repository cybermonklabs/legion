# What each tool prints for an answer no retry changes, and for one a retry can

Each top-level `.stderr` file is the verbatim standard error of one failed run of the tool its name begins with, so the retry paths are driven with what the tools print rather than with a guess at it.
A `.permanent.stderr` file is an answer no retry changes: retry_fetch's default pattern (`.github/scripts/ci-retry.sh`) and the `permanent` pattern of each inline `retry()` of the Dockerfiles that runs the tool must end the ladder at it.
A `.transient.stderr` file is a fault a retry can outlast, or an error the tool does not distinguish from such a fault: neither may end the ladder at it.
`.github/scripts/ci-retry.test.sh` drives each top-level `.stderr` file through both.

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
| `apt-503.transient.stderr` | apt 3.0.3 | `apt-get update -o APT::Update::Error-Mode=any` with private `Dir::` options and one `deb [trusted=yes] http://127.0.0.1:<port>/debian bookworm main` source, its `E:` lines |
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

## Captured on this issue's pod on 2026-12-14

The `apt-` runs that name no other version used apt 3.0.3 with private `Dir::` options under `/tmp/apt-capture` and `Acquire::Languages "none"`; the `apt-noble-` runs did the same with apt 2.8.3 in the browser image (Ubuntu 24.04, the apt of GitHub's runners), from a builds Job.
Each `apt-get update` ran as each retried one does, `apt-get update -o APT::Update::Error-Mode=any -o Debug::pkgAcquire::Worker=1`; each `apt-install-` and `apt-noble-mirror-pool-` run first read the stand-in's index, then ran `apt-get install -y -d --no-install-recommends -o Debug::pkgAcquire::Worker=1 hello`, as every retried install does, except `apt-install-404-no-debug`, which ran without the debug option, and `apt-install-404-full`, which ran without `-d`, as the Dockerfiles' installs do.
Each file is the run's standard error alone, the worker's debug lines among it, less the `rm: cannot remove '/var/cache/apt/…'` lines each image's own `docker-clean` hook printed; apt's `Err:` blocks go to standard output, which no classifier reads.
The `apt-signed-` runs and the `apt-noble-mirror-release-` runs used sources without `[trusted=yes]`, as CI's are; the others used `deb [trusted=yes] …`, since the stand-in signs no Release file.
The `by-hash-` runs served a Release that lists one `main/binary-amd64/Packages` under `Acquire-By-Hash: yes`, so apt asks for its by-hash URL first and falls back to the plain one, which is the same with a signed source.
The `mirror-` runs used `deb mirror+file:<list> bookworm main`, the list naming two stand-ins at priorities 1 and 2, as GitHub's runners list their Ubuntu mirrors.
An attempt is an answer no retry changes only when its per-URI lines show that every URI that failed answered 401, 403, 404 or 410, each of its `E:` lines is one that a refused answer prints, and it holds no other mark of a transient fault (the `transient`, `refused` and `refused_errors` patterns of `.github/scripts/ci-retry.sh`): apt 2.8.3 prints `E: Failed to fetch <url>  404  Not Found` for the URL that answered 503 after another answered 404, a by-hash URL or another mirror, and only the 503's debug line tells the two apart.
So an attempt with no per-URI line, such as `apt-install-404-no-debug`'s, is retried, and so is one whose real failure prints none beside a 404 apt fell back from, such as `apt-by-hash-404-nosplit`'s and `apt-by-hash-404-method-died`'s.

| File | Tool | Command |
| --- | --- | --- |
| `apt-404.permanent.stderr` | apt 3.0.3 | the stand-in answering 404 for every path of a trusted source: its Release file's `URI Failure` line holds `FailReason: HttpError404` |
| `apt-signed-404.permanent.stderr` | apt 3.0.3 | the stand-in answering 404 for every path: two requests, `InRelease` then `Release`; the `E:` line is only `The repository … Release' does not have a Release file.`, and the Release file's `URI Failure` line holds `HttpError404` |
| `apt-signed-release-503.transient.stderr` | apt 3.0.3 | the stand-in answering 404 for `InRelease` and 503 for `Release`: two requests and the same `E:` line, while the Release file's `URI Failure` line holds `HttpError503` |
| `apt-signed-503.transient.stderr` | apt 3.0.3 | `InRelease` answered 503: one request, since apt asks for no `Release` after a transient failure |
| `apt-signed-inrelease-403.permanent.stderr` | apt 3.0.3 | `InRelease` answered 403: one request, and `E: Failed to fetch <url>/InRelease  403  Forbidden` |
| `apt-by-hash-404-503.transient.stderr` | apt 3.0.3 | `InRelease`, `Release.gpg` and the index's by-hash URL answered 404, `Release` 200 and the plain index 503: five requests, and `E: Failed to fetch <plain url>  503  Service Unavailable` |
| `apt-by-hash-404-mismatch.transient.stderr` | apt 3.0.3 | the same with the plain index served whole but altered: `E: Failed to fetch <plain url>  Hash Sum mismatch` |
| `apt-by-hash-404-size.transient.stderr` | apt 3.0.3 | the same with the plain index ten bytes short: `File has unexpected size (98 != 108). Mirror sync in progress?`, and the plain index's debug line holds `MaximumSizeExceeded` |
| `apt-by-hash-404-404.permanent.stderr` | apt 3.0.3 | the same with the plain index answering 404: both of the index's URLs answered 404, and no URL anything transient |
| `apt-noble-by-hash-404-503.transient.stderr` | apt 2.8.3 | the index's by-hash URL answered 404 and its plain one 503: `E: Failed to fetch <plain url>  404  Not Found`, and the plain URL's debug line holds `HttpError503` |
| `apt-noble-by-hash-404-mismatch.transient.stderr` | apt 2.8.3 | the same with the plain index served whole but altered: `E: Failed to fetch <plain url>  Hash Sum mismatch` |
| `apt-noble-mirror-pool-404-503.transient.stderr` | apt 2.8.3 | the package's `pool/` URL answered 404 on the first mirror and 503 on the second: one request each, and `E: Failed to fetch <second mirror's url>  404  Not Found [IP: <first mirror>]` |
| `apt-noble-mirror-pool-404.permanent.stderr` | apt 2.8.3 | the same, both mirrors answering 404 |
| `apt-noble-mirror-release-404-503.transient.stderr` | apt 2.8.3 | `InRelease` answered 404 on both mirrors, and `Release` 404 on the first and 503 on the second: the Release file's debug lines hold `HttpError404` and `HttpError503` |
| `apt-noble-mirror-release-404.permanent.stderr` | apt 2.8.3 | the same, `Release` answering 404 on both mirrors |
| `apt-install-404.permanent.stderr` | apt 3.0.3 | the package's `pool/` URL answered 404: one request, `E: Failed to fetch <url>/pool/…  404  Not Found`, and the URL's debug line holds `HttpError404` |
| `apt-install-403.permanent.stderr` | apt 3.0.3 | the same, answered 403 |
| `apt-install-503.transient.stderr` | apt 3.0.3 | the same, answered 503 |
| `apt-install-404-no-debug.transient.stderr` | apt 3.0.3 | the 404 run without the debug option: the same `E:` line and no per-URI line, so nothing shows how each URI failed |
| `apt-install-404-full.permanent.stderr` | apt 3.0.3 | the 404 run without `-d`: the same `E: Failed to fetch` line, then `E: Unable to fetch some archives, maybe run apt-get update or try with --fix-missing?` |
| `apt-by-hash-404-nosplit.transient.stderr` | apt 3.0.3 | two sources: a trusted one whose index's by-hash URL answered 404 and whose plain one was served, and a signed one whose `InRelease` answered 200 with an HTML page: three `HttpError404` debug lines and no other, then `E: Failed to fetch <url>/InRelease  Clearsigned file isn't valid, got 'NOSPLIT' (does the network require authentication?)` |
| `apt-by-hash-404-method-died.transient.stderr` | apt 3.0.3 | `InRelease`, `Release.gpg` and the index's by-hash URL answered 404, then the http method died when apt asked it for the plain index (`Dir::Bin::Methods` named a wrapper that kills the real method on that request): three `HttpError404` debug lines and no other, then `E: Method http has died unexpectedly!` |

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
| `go-checksum-mismatch.permanent.stderr` | go 1.27.3 | `GOSUMDB=sum.golang.org GOTOOLCHAIN=local timeout 120 go -C <module> mod download`, with CI's GOPROXY and the other environment settings above, requiring `github.com/nats-io/nats-server/v2 v2.15.1`. Its `go.sum` row is `github.com/nats-io/nats-server/v2 v2.15.1/go.mod h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=`. Exit 1, with `verifying github.com/nats-io/nats-server/v2@v2.15.1/go.mod: checksum mismatch` and `SECURITY ERROR` |
| `elan-no-such-release.permanent.stderr` | elan 4.2.4 | `ELAN_HOME=<scratch> elan toolchain install leanprover/lean4:v4.99.0`: a release that does not exist; two passed CONNECT requests, one each github.com (self-update check) and release.lean-lang.org; exit 1 |
| `elan-504.transient.stderr` | elan 4.2.4 | `ELAN_HOME=<scratch> elan toolchain install leanprover/lean4:v4.35.0`, the toolchain CI's lean-toolchain names: the fault proxy answers both CONNECT requests 504, one each github.com and release.lean-lang.org; exit 1 |
| `mise-404.permanent.stderr` | mise 2026.8.12 | `mise install github:sjawhar/jj@0.0.0-no-such-release`: api.github.com answers 404 for the missing release tag; one passed CONNECT request; encrypted HTTP request count unobserved; exit 1 |
| `mise-401.permanent.stderr` | mise 2026.8.12 | `MISE_GITHUB_TOKEN=<invalid token> mise install github:sjawhar/jj@0.46.0-sami.20261128-120945`, CI's `ARG JJ_TOOL`: api.github.com answers 401; one passed CONNECT request; encrypted HTTP request count unobserved; exit 1 |
| `mise-504.transient.stderr` | mise 2026.8.12 | `mise install github:sjawhar/jj@0.46.0-sami.20261128-120945`: the fault proxy answers all 16 CONNECT requests to api.github.com 504; exit 1 |
| `mise-api-url-504.transient.stderr` | mise 2026.8.12 | `mise install 'github:sjawhar/jj[api_url=http://127.0.0.1:<port>]@0.46.0-sami.20261128-120945'`: the backend's own api_url setting sends its requests to a local stand-in answering 504; 16 GET requests (eight for the tag, eight for the release list); exit 1 |
| `mise-api-url-403.transient.stderr` | mise 2026.8.12 | the same api_url command, the stand-in answering 403: four GET requests (two for the tag, two for the release list); exit 1. This remains retried because api.github.com's rate limit can answer 403 |
| `gcloud-install-404.permanent.stderr` | Google Cloud SDK 594.0.0 | `CLOUDSDK_CONFIG=<scratch>/config-404 CLOUDSDK_CORE_CUSTOM_CA_CERTS_FILE=<scratch CA> CLOUDSDK_CORE_VERBOSITY=debug https_proxy=http://127.0.0.1:<port> HTTPS_PROXY=http://127.0.0.1:<port> <sdk>/install.sh --quiet --usage-reporting false --path-update false --command-completion false`, with `NO_PROXY` and `no_proxy` unset. The TLS stand-in answers the production component-list URL 404. Four GET requests, each logged `DEBUG: https://dl.google.com:443 "GET /dl/cloudsdk/channels/rapid/components-2.json HTTP/1.1" 404 40`. Exit 1 |
| `gcloud-install-504.transient.stderr` | Google Cloud SDK 594.0.0 | The same command with `CLOUDSDK_CONFIG=<scratch>/config-504`, the TLS stand-in answering 504. One GET request, logged `DEBUG: https://dl.google.com:443 "GET /dl/cloudsdk/channels/rapid/components-2.json HTTP/1.1" 504 40`. Exit 1 |

elan's 4.2.4 archive was downloaded from the primary URL of `.github/ci-tools.yaml`'s elan row and checked against its SHA-256, `42b94d4244e8353142c456ec0e4ca6528fd898a6c604d4059f494e706e431f63`.
It was installed under scratch with `elan-init -y --no-modify-path --default-toolchain none`, the flags `.github/actions/install-elan/install.sh` uses.
mise is the pod's 2026.8.12, the version both the mise row and `ARG MISE_VERSION` pin.
Every mise run set `CI=true`, used fresh scratch data, cache, state and configuration directories, and ran `mise install`, not `mise x`, as `.github/actions/install-jj/action.yml` does.
The real 404 and 504 runs used `MISE_GITHUB_TOKEN` as that action does; the 401 run used an invalid token and the 403 stand-in needed no credential.

`<sdk>` was freshly unpacked from `google-cloud-cli-594.0.0-linux-x86_64.tar.gz`, downloaded from dl.google.com's rapid channel and verified against `packages/daemon/docker/worker.Dockerfile#ARG GCLOUD_SHA256`, `1f7233537c26bba94a3ea3f9085a60396745eaf44b21b8454fc6fdd15bb6fcde`.
The archive had no pre-existing installation properties, and neither command set a snapshot URL override.
The proxy answered `CONNECT dl.google.com:443` and terminated TLS with a scratch-CA-signed certificate for dl.google.com.
It answered `GET /dl/cloudsdk/channels/rapid/components-2.json`, the production component-list path.
install.sh prints the same `ERROR: (gcloud.components.list) Failed to fetch component listing from server. Check your network settings and try again.` for the 404 and the 504; under `CLOUDSDK_CORE_VERBOSITY=debug` its `DEBUG:` request line names each status.
The SDK's bundled `lib/third_party/urllib3/connectionpool.py` writes that line from the response's status and size, never its body, and `lib/googlecloudsdk/core/updater/snapshots.py` logs the HTTP error at debug before it reports the generic one.
In both runs the stand-in's body was the 40 bytes `body-only-marker HTTP/1.1 404 Not Found` and a newline: neither stderr holds it, and no request carried an `Authorization` or `Proxy-Authorization` header.
`CLOUDSDK_CORE_LOG_HTTP`, which would print headers and bodies, was not set.
401, 403 and 410 use that same status field, which urllib3 writes for any response.

Under CI's GOPROXY, direct's error replaces the proxy's error body.
The measured `go mod download -json` form prints zero bytes on stderr, with `.Error` already holding `<module>@<version>: <error>`; prefixing that value with `go: ` reproduces the non-JSON command's stderr byte for byte (checked for the missing revision, and for the 504 apart from the fresh cache's path).

## Tool-version check

The Go, Bun, uv, crane, elan and mise versions above match their CI pins.
Node 24.22.1 matches `ARG NODE_VERSION`; its npm 11.19.1 and corepack 0.36.0 match the captures.
Playwright 1.64.1 matches `bun.lock`.
The existing uv captures use Python 3.13.1 as a download target and Python 3.13.5 as the wheel installer's interpreter, not the worker's `ARG AZURE_CLI_PYTHON_VERSION=3.13.17`; uv itself is the pinned 0.13.5, and these Python versions do not change uv's HTTP-error line.
curl 8.14.1, apt 3.0.3 and git 2.47.3 are the pod's versions; apk-tools 3.0.11 is Alpine v3.24's package version.
Those tools, GNU coreutils and BusyBox have no independent version pin in these CI sites: they come from the runner, the digest-pinned base image, or an unversioned package install.
The registry captures below used Docker 28.0.4, skopeo 1.13.3 and buildx v0.39.1, the runner versions rather than separately pinned versions.
The Docker versions of the two historical jobs whose logs supplied fixtures were not established.
No existing tool capture with an explicit CI version pin differs from that pin; the Python-target/interpreter differences and the unpinned tool versions are not recaptured.

## Registry captures on 2026-12-04

These commands ran on a GitHub `ubuntu-24.04` runner, with Docker 28.0.4, skopeo 1.13.3, crane 0.22.1 and buildx v0.39.1.
Run 47365470124, job 145153985682 (`captures`), supplied the files in this table.
Every command exited 1.
`<zero>` is `sha256:0000000000000000000000000000000000000000000000000000000000000000`.
`<ci>` is `ghcr.io/cybermonklabs/legion/ci`, and `<nopkg>` is `ghcr.io/cybermonklabs/no-such-package-infra-7846`.
The local Python `http.server` on `127.0.0.1:5502` answered every request `502 Bad Gateway`.

| File | Command and fault input |
| --- | --- |
| `skopeo-manifest-unknown.permanent.stderr` | `skopeo inspect --raw docker://<ci>@<zero>` |
| `skopeo-no-package.permanent.stderr` | `skopeo inspect --raw docker://<nopkg>@<zero>` |
| `skopeo-denied-creds.permanent.stderr` | `skopeo inspect --raw --creds x:y docker://<ci>@<zero>`, with invalid credentials |
| `skopeo-502.transient.stderr` | `skopeo inspect --raw --tls-verify=false docker://127.0.0.1:5502/x@<zero>` |
| `crane-manifest-unknown.permanent.stderr` | `crane manifest <ci>@<zero>` |
| `crane-config-unknown.permanent.stderr` | `crane config <ci>@<zero>` |
| `crane-digest-unknown.permanent.stderr` | `crane digest <ci>@<zero>` |
| `crane-manifest-no-package.permanent.stderr` | `crane manifest <nopkg>@<zero>` |
| `crane-config-no-package.permanent.stderr` | `crane config <nopkg>@<zero>` |
| `crane-manifest-badlogin.permanent.stderr` | `crane manifest <ci>@<zero>`, after `crane auth login ghcr.io -u x` with a wrong password |
| `crane-manifest-502.transient.stderr` | `crane manifest --insecure 127.0.0.1:5502/x@<zero>` |
| `crane-digest-502.transient.stderr` | `crane digest --insecure 127.0.0.1:5502/x@<zero>` |
| `crane-manifest-mismatch.permanent.stderr` | `crane manifest --insecure 127.0.0.1:5000/y@sha256:266f282fabd7cd3df053ee7c658c77b42380d44344e33d16c5a4e58d0d5a77d7`, against a local `registry:2` whose manifest bytes changed on disk after the push |
| `buildx-manifest-unknown.permanent.stderr` | `docker buildx imagetools inspect --raw <ci>@<zero>` |
| `buildx-no-package.permanent.stderr` | `docker buildx imagetools inspect --raw <nopkg>@<zero>` |
| `buildx-badlogin.permanent.stderr` | `docker buildx imagetools inspect --raw <ci>@<zero>`, after `docker login ghcr.io -u x` with a wrong password |
| `buildx-502-default.transient.stderr` | `docker buildx imagetools inspect --raw 127.0.0.1:5502/x@<zero>` |
| `docker-pull-manifest-unknown.permanent.stderr` | `docker pull <ci>@<zero>` |
| `docker-pull-no-package.permanent.stderr` | `docker pull <nopkg>@<zero>`, a denial |

The next two captures used Docker 28.0.4 on the same kind of runner, with a local `registry:2` on `127.0.0.1:5000`.
Each pull exited 1 after the named blob was changed on disk after the push.
`<manifest digest>` is the manifest digest of that row's pushed image.

| File | Run, job | Command and fault input |
| --- | --- | --- |
| `docker-pull-manifest-mismatch.permanent.stderr` | 47369527190, 145168345014 (`mismatch`), 2026-12-04T16:06Z | `docker pull 127.0.0.1:5000/y@<manifest digest>`. The image was built `FROM scratch` with 2 MB of random bytes, pushed and removed from the daemon. Its manifest blob then gained a newline and a space |
| `docker-pull-layer-mismatch.permanent.stderr` | 47373701722, 145183091376 (`layer`), 2026-12-04T16:35Z | `docker pull 127.0.0.1:5000/z@<manifest digest>`. `crane append --insecure` made the image from a 3 MB random layer the daemon never held. One byte of that layer's blob was flipped |

The following files were collected from historical CI logs on 2026-12-04.
Each contains the single `Error response from daemon:` line of a failed pull of `<ci>`, with the runner's timestamp removed.
The original jobs' Docker versions were not established.

| File | Log command and extraction |
| --- | --- |
| `docker-pull-job-141735185798.transient.stderr` | `gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/141735185798/logs`. The one `Error response from daemon:` line, without its runner timestamp, reports `Client.Timeout exceeded while awaiting headers` |
| `docker-pull-job-143629030822.transient.stderr` | `gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/143629030822/logs`. The one `Error response from daemon:` line, without its runner timestamp, reports `EOF` |

## Frozen Bun lockfile on 2026-12-05

Bun 1.4.4 ran in a Legion pod with no registry.
The project's `package.json` depended on `a` as `file:./a`, and `BUN_INSTALL_CACHE_DIR=<cache> bun install` wrote its `bun.lock`.
The manifest then gained `b` as `file:./b`.

| File | Command and fault input |
| --- | --- |
| `bun-frozen.permanent.stderr` | `BUN_INSTALL_CACHE_DIR=<cache> bun install --frozen-lockfile`, using the same cache after the manifest gained `b`. Exit 1, captured as `bun-install-frozen.stderr` |

## Git fetch of a commit GitHub does not serve, on 2026-12-07

git 2.47.3 ran on its own, not as Go's subprocess, through the pod's own git wrapper.
`<scratch-repo.git>` is a scratch bare repository whose `origin` is `https://github.com/cybermonklabs/legion.git`.

| File | Tool | Command, capture time and exit |
| --- | --- | --- |
| `git-fetch-not-our-ref.permanent.stderr` | git 2.47.3 | `git -C <scratch-repo.git> fetch --quiet --no-tags --filter=blob:none origin 1111111111111111111111111111111111111111`, captured 2026-12-07T01:42:58Z; exit 128 |

## GitHub and crane captures on 2026-12-07

One case of `gh-read.test.sh` reads every file under `gh/`, one capture at a time.
A stand-in gh writes each capture of `gh run list`, `gh cache` and `gh workflow run` as gh's stderr.
For each capture of `gh api`, the real gh must write its words, and the stand-in GitHub answers each GraphQL one with its `.stdout` body, which the harness's other GraphQL cases also read.
`check-ci-images.test.sh` reads the top-level `crane-config-*` files through a stand-in crane, behind its miniature repository and TLS proxy.
`gh/` is a subdirectory because `ci-retry.test.sh` drives each top-level `*.stderr` file through `retry_fetch`'s default pattern.
gh's own stderr does not show which status gh got, so those files are not for the default pattern.

The pod's gh was 2.98.0, and the runner image `20261129.29.1` has gh 2.106.0.
The two gave the same first line, attempts and requests in each stand-in case.
crane 0.22.1 is CI's release. These captures used its x86_64 build, and the ci-images job installs the arm64 build.

In the commands, `<zero>` is `sha256:` and 64 zeros, and `<built>` is `sha256:0589687bf99e9db46c22f76eddfc090d41be20497a878f19ab07482ff97ed3f5`.
`<empty-config>` is an empty Docker configuration directory.
`<bad-login>` is a configuration that `printf %s wrong-password | crane auth login ghcr.io -u x --password-stdin` wrote.
`<invalid-token>` holds `{"auths":{"ghcr.io":{"registrytoken":"bogus-registry-token"}}}`, a credential that is not valid.
Real ghcr.io answered each bad credential with DENIED.
So the two UNAUTHORIZED files are crane's output against a stand-in registry, through `HTTPS_PROXY=http://127.0.0.1:<port>` with `SSL_CERT_FILE=<stand-in-ca>`.
The stand-in answered ghcr.io's anonymous Bearer challenge, then refused the token request or the manifest request.
A capture against real GitHub or ghcr.io counts no HTTP requests, because those requests are encrypted.

| File | Tool | Command, answer, requests, exit and capture time (UTC) |
| --- | --- | --- |
| `gh/gh-api-paginate-404.permanent.stderr` | gh 2.98.0 | `gh api --paginate 'repos/cybermonklabs/no-such-repository-acme/commits/0000000000000000000000000000000000000000/check-runs?check_name=ci-ok&filter=all&per_page=100' --jq '.check_runs[] \| "\(.id) \(.status)"'`; real GitHub 404; requests not counted; exit 1; 2026-12-07T03:21:11Z. `--paginate --slurp` wrote the same stderr. |
| `gh/gh-run-list-404.permanent.stderr` | gh 2.98.0 | `gh run list --repo cybermonklabs/no-such-repository-acme --limit 1 --json databaseId`; real GitHub 404, with the prefix `failed to get runs:`; requests not counted; exit 1; 2026-12-07T03:21:12Z. With `--workflow ci.yaml`, gh prints this prefix only when the workflow lookup succeeds and the run list answers 404. |
| `gh/gh-cache-list-404.permanent.stderr` | gh 2.98.0 | `gh cache list --repo cybermonklabs/no-such-repository-acme --key x --json id,key,ref`; real GitHub 404, with the prefix `X Failed to get caches:`; requests not counted; exit 1; 2026-12-07T03:21:12Z. |
| `gh/gh-cache-delete-404.permanent.stderr` | gh 2.98.0 | `gh cache delete 123`, with `GH_REPO=o/r` and `GH_HOST=github.localhost`, against the stand-in GitHub; the DELETE answers 404, and gh prints `X Could not find a cache matching 123 in o/r`; exit 1; 2026-12-07T01:41:15Z. No write reached real GitHub. |
| `gh/gh-workflow-dispatch-404.permanent.stderr` | gh 2.98.0 | `gh workflow run ci.yaml --repo o/r --ref main -f migration-base=0000000000000000000000000000000000000001`, against the same stand-in; the workflow lookup succeeds and the dispatch answers 404, with the prefix `could not create workflow dispatch event:`; exit 1; 2026-12-07T01:41:15Z. No write reached real GitHub. |
| `gh/gh-api-graphql-pull-not-found.permanent.stderr` | gh 2.98.0 | `gh api graphql -f 'query=query{repository(owner:"cybermonklabs",name:"legion"){pullRequest(number:999999999){number baseRefOid headRefOid}}}'`; real GraphQL 200 with a NOT_FOUND error for the pull request; requests not counted; exit 1; 2026-12-07T01:38:53Z. |
| `gh/gh-api-graphql-pull-not-found.permanent.stderr.stdout` | gh 2.98.0 | The standard output of the command above, with `errors[].type == "NOT_FOUND"`. |
| `gh/gh-api-graphql-repository-not-found.permanent.stderr` | gh 2.98.0 | `gh api graphql -f 'query=query{repository(owner:"cybermonklabs",name:"no-such-repository-acme"){pullRequests(states:OPEN,labels:["priority"],first:100){nodes{number}}}}'`; real GraphQL 200 with a NOT_FOUND error for the repository; requests not counted; exit 1; 2026-12-07T03:21:13Z. |
| `gh/gh-api-graphql-repository-not-found.permanent.stderr.stdout` | gh 2.98.0 | The standard output of the command above, with `errors[].type == "NOT_FOUND"`. |
| `crane-config-denied.permanent.stderr` | crane 0.22.1 | `DOCKER_CONFIG=<empty-config> crane config --platform linux/amd64 ghcr.io/cybermonklabs/no-such-package-acme@<zero>`; real ghcr.io answers the token read DENIED; requests not counted; exit 1; 2026-12-07T03:21:14Z. |
| `crane-config-badlogin.permanent.stderr` | crane 0.22.1 | `DOCKER_CONFIG=<bad-login> crane config --platform linux/amd64 ghcr.io/cybermonklabs/legion/ci@<zero>`; real ghcr.io answers the token read DENIED; requests not counted; exit 1; 2026-12-07T01:39:38Z. |
| `crane-config-invalid-token.permanent.stderr` | crane 0.22.1 | `DOCKER_CONFIG=<invalid-token> crane config --platform linux/amd64 ghcr.io/cybermonklabs/legion/ci@<zero>`; real ghcr.io answers the manifest read DENIED; requests not counted; exit 1; 2026-12-07T01:39:44Z. |
| `crane-config-unauthorized.permanent.stderr` | crane 0.22.1 | `DOCKER_CONFIG=<empty-config> crane config --platform linux/amd64 ghcr.io/cybermonklabs/legion/ci@<built>`, through the stand-in; the token request answers UNAUTHORIZED; two GET requests (`/v2/`, then `/token`); exit 1; 2026-12-07T01:42:57Z. |
| `crane-config-unauthorized-manifest.permanent.stderr` | crane 0.22.1 | The same command, through the stand-in; the token request succeeds, and the manifest request answers UNAUTHORIZED; three GET requests (`/v2/`, `/token`, then the manifest); exit 1; 2026-12-07T01:42:57Z. |
| `crane-config-refused.transient.stderr` | crane 0.22.1 | `HTTPS_PROXY=http://127.0.0.1:1 DOCKER_CONFIG=<empty-config> crane config --platform linux/amd64 ghcr.io/cybermonklabs/legion/ci@<built>`; no listener on the proxy port, so no request reaches a server; exit 1; 2026-12-07T01:43:14Z. |
