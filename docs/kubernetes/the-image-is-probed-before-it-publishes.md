# The image is probed before it publishes

Bazel builds the worker image, `//packages/daemon/image:image`, and four Bazel container tests in `packages/daemon/image/BUILD.bazel` start it, or the base it is built on, and run the probes of `packages/daemon/image/probes/` in it.
The release workflow runs two of those tests on the image it publishes, and pushes nothing when either fails.
Under the Agent Sandbox runtime, the daemon runs the image's `legion probe-image` once more at every boot, in a probe Sandbox, and does not serve an image that fails it.

The four tests are these:

- `:probes_test` runs the image's eleven probes on the image, in this order:
  `10-tar-gate.sh`, `20-base.sh`, `30-toolchain.sh`, `31-corepack.sh`, `32-bytecode.py`, `33-gomodcache.sh`, `40-webkit.sh`, `50-carry.sh`, `60-final.sh`, `70-ldd.sh` and `90-browser-free.py`.

- `:release_marker_refusal_test` runs `60-final.sh` alone on the image, with `LEGION_RELEASE_BUILD=true`, and passes only when the probe fails with the release check's line.

- `:tar_control_test` runs `tar-control.sh` on `:runtime_base`, the pulled base with the package layers and `:system` but none of the layers `:image` adds on top, so its `/usr/bin/tar` is still Debian's.

- `:postinst_parity_test` runs `postinst-parity.sh` on `//bazel/images:worker_base`, the pulled Debian trixie slim image that `:runtime_base` is built on.

Each is a `tool_harness_test` of the probe runner, `packages/daemon/image/probes/run.sh`, tagged `requires-docker`, `x86_64` and `merge-group-placement`.
A CI `test-x86_64` leg loads the image each test names into its own test Docker and runs the four on every route but a pull request, the merge group included, and the remote cache answers each test whose inputs did not change (`.github/ci-notes/ci-job-worker-image.md`, "Where CI builds the worker image").
A test that misses the cache builds the image or its base first, so `:probes_test`, `:release_marker_refusal_test` and `:tar_control_test` each have a deadline of 3600 s.
A CI leg stamps the image with `packages/daemon/image/status/status-ci.sh`, so its `legion` links the revision of 40 zeros, the daemon API's contract entries in id order and no plugin versions.
Run outside CI, the tests need that stamp too: `bazel test --stamp --workspace_status_command=packages/daemon/image/status/status-ci.sh //packages/daemon/image:probes_test`.
Without `--stamp`, the image's `legion` names no commit, and `60-final.sh`'s release check refuses it.
Two more tests check the runner and the parity script with no worker image, and pull requests run them:
`//packages/daemon/image/probes:probe_runner_test` runs the runner over a busybox test image (`run.test.sh` names each case), and `//packages/daemon/image/probes:postinst_parity_harness_test` runs `postinst-parity.sh`'s tree half over roots its harness builds.

The runner starts every probe the same way.
It copies the probes, each file a `--file` names and each directory a `--server` names into `$TEST_TMPDIR/probe`, with links dereferenced and every file readable, so a probe of any user reads them.
Then, for each probe in the order given, it creates a fresh container of the image the test loaded, with `docker create --pull=never --network=none --platform linux/amd64`, the target's `--cpus` and `--memory`, a `/tmp` of its own (`--tmpfs /tmp:exec`), each fixed variable the target gives with `--env`, and each variable a `--passthrough` names that the test's environment sets.
The container has no network, so whatever a probe downloads, its own target serves on the container's loopback.
`docker cp` puts the copy at `/probe`, since the Docker daemon reads a bind mount's source on its own host, where the test's files are not.
A probe runs as `1000:1000`, the image's `legion` user, unless its target names another with `--user <probe>=<uid>:<gid>`:
`:probes_test` runs `70-ldd.sh` and `90-browser-free.py` as root (`0:0`), so a file only root can read is read too, and `:postinst_parity_test` runs `postinst-parity.sh` as root.
The container's command is `/bin/sh /probe/run-probe.sh <probe>`, in place of the image's entrypoint, `legion`.
That script, which the runner writes, starts each server of the target on the container's loopback, waits up to 30 s for it to listen, and exports its port as `PROBE_SERVER_<NAME>`;
then it runs the probe, a `*.py` with `python3` and any other with `/bin/sh`.
A server is python3's `http.server` bound to `127.0.0.1` at a free port, or the shell command the target's `--server-command` gives, listening at a fixed port.
`:probes_test` serves two:
`npm` (`//packages/daemon/image/probes:npm_server`), the pnpm and yarn tarballs corepack ships as its defaults, each beside the version's registry document recorded from registry.npmjs.org, served by `probes/http-server.py` at port 47801, because corepack's download of yarn through Node 24's undici fails on the HTTP/1.0 response `http.server` gives by default;
and `playwright` (`//packages/daemon/image/probes:playwright_server`), the WebKit and ffmpeg builds `40-webkit.sh` installs, at the paths Playwright asks its download host for, served by `http.server`.
Every probe runs, whether or not one before it failed, and the runner removes each container it made, on every exit.
A test passes when every probe passes, or, where the target gives `--expect <line>`, when every probe but the last passes and the last fails with that line on its stderr.
Where the target gives `--output <name>`, the runner copies each container's `/probe/outputs/<name>`, passed or failed, into the test's undeclared outputs.
`:probes_test` and `:tar_control_test` also inherit `LEGION_ID_KERNEL`, a digest of the host's kernel, so a cached result holds only for the kernel it ran on:
a container runs on the host's kernel, and the tar checks' `kernel` path calls that kernel's `openat2`.

`10-tar-gate.sh` holds the image's tar to the GNU tar the build ships ([Worker image](worker-image.md#worker-image) says why the image replaces Debian's).
`/usr/bin/tar` must resolve to itself, be the first `tar` on `PATH`, and match the SHA-256 the build records of its GNU tar (`//packages/daemon/image/tar:tar_sha256`).
The dpkg database must divert Debian's `/usr/bin/tar` to `/usr/libexec/tar.debian`, a path on no `PATH`, so a later install of Debian's tar package writes its binary there and never over GNU tar.
The probe then runs `packages/daemon/docker/tar/tar-check.sh` twice, once where `openat2` answers and once under `openat2-enosys run`, where it answers `ENOSYS`.
Each run creates, extracts and lists plain and gzip archives, and tries two jail cases, in which a second archive must not write `x/f` through the link `x` that a first archive left pointing outside the extraction folder, by a relative path (`jail-rel`) or an absolute one (`jail-abs`).
Last, it runs `tar-options.sh`'s fixed option-compatibility cases under `openat2-enosys run`.

`20-base.sh` runs the real binaries behind Legion's wrappers:
it drops `/opt/legion/bin`, where the wrappers are, from the front of `PATH`, and `60-final.sh` checks the wrappers.
It runs `bun --version`, `omp --version`, `jj --version`, `gh --version`, `git --version`, `codegraph --version` and `mise --version`, with mise's cache and data directories in scratch, and requires `omp --help` to list `--session-id`, a floor on the Oh My Pi pin.
It then runs `jj git clone` of a scratch bare repository, which runs jj's `git fetch --porcelain` subprocess as `legion workspace-init` does in the init container:
a git older than 2.42 fails it (`Git does not recognize required option: porcelain`), which `legion probe-image` alone would never show, since it runs no jj.

`30-toolchain.sh` runs every toolchain command as `legion`, from the image `PATH`, with `TMPDIR`, `COREPACK_HOME`, `XDG_CONFIG_HOME`, `CLOUDSDK_CONFIG` and `AZURE_CONFIG_DIR` in a scratch directory it removes, so nothing of theirs lands in the runtime user's home (`go`, `gofmt` and `gopls` write Go telemetry counters under the user configuration directory on every run).
It runs `uv --version`, `uvx --version`, `node --version`, `npm --version`, `npx --version`, `corepack --version`, `aws --version`, `kubectl version --client`, `yq --version`, `gcloud --version`, `bq version` and `az version`.
It reads the Google Cloud SDK's two installation properties back through `gcloud config get-value`, from a configuration directory that sets neither, and requires Debian's root bundle, `/etc/ssl/certs/ca-certificates.crt`, for `core/custom_ca_certs_file` and `true` for `component_manager/disable_update_check`.
It runs `go version` with `go env GOROOT` required to be `/opt/go`, `gcc --version` (Go's cgo, and so its race detector, needs it), `go env CGO_ENABLED` with `CGO_ENABLED` removed from the environment required to be `0` (so the probe fails if `/opt/go/go.env`'s `CGO_ENABLED=0` line, the default a scrubbed environment depends on, is ever lost), and `go env GOPROXY` read the same way and required to be the `file:///home/legion/go/pkg/mod/cache/download|https://proxy.golang.org|direct` that same `go.env` carries.
The module cache that `GOPROXY` names must be the runtime user's and writable, so a role can add a module, and must carry no `@v/list` and no `@latest` file, which would answer every version query of every repository with the image's pins, since the fall-through to proxy.golang.org happens on an error alone.
It runs `gofmt` on a line from stdin, the language servers (`gopls version`, `typescript-language-server --version`, `tsc --version`, and `pyright --version` for `pyright-langserver`, which takes no `--version`) and `agent-browser --version`, and requires `agent-browser skills path core` to print `/opt/agent-browser/skill-data/core`, so an image whose binary no longer finds the skill files `ce-dogfood` loads fails; neither `agent-browser` command starts a browser.
It runs the `chromium` launcher's `--version`, which reads only `/opt/chromium-launcher/pin`, and requires that no `/usr/bin/chromium` exists.
No probe launches or downloads Chrome, so none tests Chrome's dynamic loader or its runtime libraries, and `90-browser-free.py` fails on any Chrome in the image.
It also runs these:

- `python3 --version`, and `python3 -c 'import yaml'` for its PyYAML

- `curl --version`

- `wget --version`

- `jq --version`

- `socat -V`, its version line alone

- `tmux -V`

- `busybox --help`, its first line alone

- `ssh-keygen`, on a throwaway key

- `flock --version`

- `psql --version`

- `redis-cli --version`

- `sqlite3 --version`

- `nc -h`

- `dig -v`

- `unzip -v`

- `xz --version`

- `pigz --version`

- `zstd --version`

- `bzip2 --version`, its first line alone

`ssh-keygen` takes no `--version`, so the probe generates a throwaway ed25519 key in its scratch directory and fingerprints it with `ssh-keygen -l`.
`nc` takes no `--version` either, so the probe runs `nc -h`, which prints its usage and exits 0, under the `nc` name the alternatives system installs and never `nc.openbsd`.
`dig -v` prints its version on stdout, measured in a pod of the image (`dig -v
2>/dev/null` prints `DiG 9.20.30-1~deb13u1-Debian`, `dig -v 2>&1 >/dev/null` prints nothing).
`busybox` takes no `--version`: its `--help` exits 0 and names the version on its first line, so the probe prints that line alone.
`bzip2 --version` writes its version and its license to standard error and exits 0, so the probe keeps that output in a file, prints it and fails on any other exit, and prints its first line alone.
`socat -V` prints more than its version, so the probe prints its `socat version` line alone.
The probe checks `yq` with `--version` rather than `-v`, which is mikefarah's verbose flag:
`-v` emits `level=DEBUG` lines and reads stdin rather than printing a version.
Then it checks the PostgreSQL 18 server a pod's test database runs on ([A test database in the pod](a-test-database-in-the-pod.md#a-test-database-in-the-pod)).
`postgresql.conf.sample` must carry `shared_preload_libraries = 'pg_textsearch'` and `pg_textsearch.compress_segments = off`, since `initdb` copies the sample into every cluster that names no preload of its own.
`legion-testpg check` must pass, and `legion-testpg ensure` must make a cluster in scratch and serve `postgres://legion_test@127.0.0.1:5433/legion_test?sslmode=disable`.
As that DSN's user, who is no superuser, the probe sets `session_replication_role` to `replica` and makes a database from `template1`.
There it requires the `vector` extension, `pg_textsearch` preloaded with `pg_textsearch.compress_segments` off and installed at version 1.5.1, a repeated `create extension if not exists pg_textsearch` to pass as a migration's would, and USAGE on the `pg_toast` schema.
It then stops the server, makes the server's log mode 000, as a role that remounts its view of the bound log can, and requires a second `legion-testpg ensure` to put the log back to mode 600 and serve the DSN again.

`31-corepack.sh` checks the pnpm and yarn a project with no `packageManager` gets, each at the default the image's corepack ships (`COREPACK_DEFAULT_TO_LATEST=0` is image `ENV`).
`pnpm`, `yarn`, `yarnpkg` and `pnpx` fetch it from the probe's `npm` server, at `COREPACK_NPM_REGISTRY`, where corepack reads the version's registry document for the tarball's address, downloads the tarball and holds its bytes to the hash its default names.
`pnpm --version`, `yarn --version` and `yarnpkg --version` must answer the versions of the `corepack_pnpm` and `corepack_yarn` rows of `packages/daemon/image/image.MODULE.bazel`, and `pnpx`, which is `pnpm dlx` and takes no `--version`, must name pnpm's version on its help's first line.
`COREPACK_HOME`, `TMPDIR` and `XDG_CONFIG_HOME` are in scratch, so nothing lands in the home.

`32-bytecode.py` checks the bytecode the build compiles into the Google Cloud SDK and azure-cli trees, as unchecked-hash `.pyc` files, which Python reads without looking at the source.
`/opt` is read-only in a pod, so Python cannot write bytecode there at run time, and bytecode Python rejects or cannot find costs a call the compile of every module it imports:
measured in a pod of 2 vCPU under gVisor, a `gcloud compute regions list` took 2.7 to 2.9 s of CPU with its bytecode against 5.0 to 7.1 s without, and an `az rest` 1.0 s against 2.0 s.
The probe runs `gcloud compute regions list` and `az rest --method get --url http://127.0.0.1:1/`, each failing at its connection to a closed loopback port after loading its modules, once as shipped and once with `PYTHONPYCACHEPREFIX` at an empty directory, where Python finds no bytecode and compiles every module again.
Each shipped run's CPU time must be at most 0.8 of its recompiling run's, and the probe prints each ratio.

`33-gomodcache.sh` checks that the warm module cache serves a `go` whose `GOMODCACHE` is the image's own, as a `docker run` with no pod's `GOMODCACHE` has it, though the cache holds each module's `.mod`, `.zip` and `.info` alone and no `.ziphash` beside its zip.
In a scratch module that requires one cached module that requires no other, offline (`GOPROXY=off`, and `GOSUMDB=off`, since a `go` with the image's `GOMODCACHE` asks sum.golang.org for a checksum its `go.sum` lacks), `go list -m all` must list it, and `go mod download` of it must hash its zip into `go.sum` as a build does.

`40-webkit.sh` launches Playwright's WebKit on the image, as `legion`.
It first requires the revisions the `playwright` server serves to be the WebKit and ffmpeg revisions that `browsers.json` names in the `playwright-core` of the Playwright `packages/dispatch` locks, so the download is the one Playwright asks for.
It installs that WebKit build from the server (`PLAYWRIGHT_DOWNLOAD_HOST`), into a scratch directory, and launches it once, headless, through Playwright's own host validation (`packages/daemon/docker/webkit-launch.mjs`), whose one line must start with `webkit: Playwright`.
So a change that moves `packages/dispatch` to a Playwright whose WebKit needs a library the image lacks fails `//packages/daemon/image:probes_test` in its merge group.
The probe's container is thrown away, so nothing that download writes reaches the image.

`50-carry.sh` runs `packages/daemon/docker/legion-carry-check/check.sh`:
the image's own `legion-carry`, found on `PATH` at `/opt/legion/bin/legion-carry`, must carry a branch across a split and a rename, in a scratch repository that the check removes with its Go build cache and user caches on every exit.

`60-final.sh` checks the finished image, as `legion`.
It first runs the release check (the release-marker refusal below).
It then requires the Oh My Pi profile's `agent/agent.db`, which the image's Oh My Pi home layer (`:home_omp`) holds from Oh My Pi's first run, to be in the image and not empty, since Oh My Pi holds a create race on that file (18 failures in 300 starts in a fresh home, 0 in 300 when it exists).
The `package.json` of each plugin root, `/opt/legion/pi-envoy` and `/opt/legion/pi-legion`, must name this checkout's manifest version, or the release's where the build stamped the release's plugin pair.
`/opt/legion`, its `bin/` and `githooks/`, and `/var/run/legion` with its `gh`, `private`, `state` and `agent-secrets` mount points must be root's with mode 0755, the mount points empty.
`/var/run/legion/testpg.log` must be root's, mode 0444 and empty, and the hooks `pre-push`, `prepush-check` and `prepush-work` root's, mode 0755.
pg_textsearch's files must be root's, mode 0644, and everything under `/opt/legion/pi-envoy`, `/opt/legion/pi-legion`, `/opt/legion/claude-envoy` and `/opt/legion/gh-extensions` root's and writable by no one else.
Nothing under `/usr/lib/openssh`, nor `/usr/bin/ssh-agent`, may carry a set-id bit.
`/etc/gitconfig` must hold `core.packedGitWindowSize=32m`, `core.packedGitLimit=256m`, `pack.windowMemory=64m` and `core.deltaBaseCacheLimit=64m`.
`git`, `jj` and `gh` must resolve to Legion's wrappers in `/opt/legion/bin`, each real binary behind one (`/usr/bin/git`, `/usr/local/bin/jj`, `/usr/local/bin/gh`) must run, and a commit through the git wrapper must carry its `Omp-Session` and `Legion-Role` trailers.
The real `gh` must run `gh stack --version` from a data directory laid out as the shim lays a role's, at the version the gh-stack row pins.
`flock`, `nc`, `tar`, `patch` (GNU's), `npm`, `legion`, `agent-secrets` and `bazel` must each be at the path the installs and wrappers call them by:
`/usr/bin/flock`, `/usr/bin/nc`, `/usr/bin/tar`, `/usr/bin/patch`, `/usr/local/bin/npm`, `/opt/legion/bin/legion`, `/opt/legion/bin/agent-secrets`, and `/usr/local/bin/bazel`, a link to `bazelisk`.
bazelisk's files must be root's alone, and `bazel --version`, with every proxy at a closed port, must answer `.bazelversion`'s Bazel from bazelisk's home.
The Envoy plugin's `dispatch` shim (`/opt/legion/pi-envoy/bin/dispatch --help`, which needs its bundled `dist/dispatch.js` and the image's Bun) must print its usage, and `agent-secrets --help` must run.
`legion version` must name the stamped commit and, where the build stamped the plugin pair, the pair (`plugins @sjawhar/pi-legion <version> @sjawhar/pi-envoy <version>`).
`legion version --contracts` must list the daemon API's contract entries in the stamped merge order, numbered on from the last released contract (`packages/contracts/fixtures/daemon-api/released-contracts.json`).
The probe reads the stamped values from `stamp.env`, which `//packages/daemon/image/probes:probe_stamp` writes from the same build status the image's `legion` links.
Then it runs `legion probe-image --plugin-root /opt/legion/pi-legion --envoy-plugin-root /opt/legion/pi-envoy --claude-root /opt/legion/claude-envoy --claude-code-pin /opt/legion/claude-code --skip-agent-models`, which must pass.
The daemon refuses to serve unless two probes pass (`pluginGate.verify`, `packages/daemon/internal/daemon/bootgate.go`).
The contract probe holds `pi-legion` to the daemon's contract.
The plugin load probe requires that its OMP loads `pi-legion` with `pi-envoy` beside it, the two at one plugin interface version and without the pre-split package.
`legion probe-image` makes the same two probes, run by the daemon's own code, plus three that the daemon's probe Sandbox below does not make
— the `pi.agents` probe, which requires that the image's OMP exposes `pi.agents`, the session-storage probe, which prints `session-storage=probed` on the OK line ([The image guard](the-image-guard.md#the-image-guard)), and the Claude lane, on `--claude-root /opt/legion/claude-envoy` and `--claude-code-pin /opt/legion/claude-code` (the image's own paths, which the flags default to):
that root's built channel server (`dist/envoy-channel.js`) and each role's generated plugins (`legion/roles/<role>/<plugin>/.claude-plugin/plugin.json` for `legion`, `superpowers` and `compound-engineering`), each a regular file, and the daemon API contract the root's own manifest declares, which the image's build of it wrote;
and Claude Code's pin, which must name one exact version and lock that release and the per-platform package whose binary a pod's install runs on the machine the probe runs on (`linux-x64` on amd64, `linux-arm64` on arm64), at that version with the `sha512` integrity `npm ci` holds each tarball to.
The lane reads the pin and fetches nothing:
installing from it would need the npm registry, which a probe's container cannot reach, and could not promise a pod's later fetch anyway, so the image proves it is self-consistent and the fetch is proved where it happens, by each Claude launch's start script (`verifyClaude`, `packages/daemon/internal/daemon/bootgate.go`).
Each of the lane's refusals names a build of the image from this daemon's commit.
The two probes the daemon shares hold the Legion plugin to the daemon's own contract number ([Contract discipline](contract-discipline.md#contract-discipline)), the Envoy plugin's interface to the one the Legion plugin speaks, and resolve every task agent and skill Legion's prompts name (`task(agent="…")`, `skill://…`) by name through the same launch (the agents and skills each plugin ships are listed below), so an image whose OMP or plugins are broken fails `:probes_test` instead of publishing.

The Legion plugin ships these in `agents/`:

- `deep-worker`

- `thermonuclear-deep-review`

- `thermonuclear-code-quality`

- the architect's `design-outsider`

- the planner's `plan-reviewer`

- the architect's `goal-red-team`

- the architect's `spec-reviewer`

- `fresh-reader`, a fresh reader for a cross-check

All task agents ship in the canonical `agents/` directory.
It ships the Legion skills that rows of `packages/pi-shared/src/role-skills.json` name in its `dist/skills`: `legion-fast-feedback`, `legion-plan-review`, `legion-pr-state`, `legion-retro` and `legion-stalled-work`.
It bundles the community skill packages `superpowers` and `compound-engineering`, each at the release its manifest pins.
Each role gets the skills of its row of the role skill table, so only the architect sees `brainstorming`.
The launch probes resolve every skill some row names.

The Envoy plugin ships these skills in its `dist/skills`:

- `agent-secrets`

- `asd-ste100`

- `asking-well`

- `dispatch-first`

- `dispatch-writing-specs`

- `envoy`

- `plain-words`

- the reviewer's pair, `thermonuclear-code-quality` and `thermonuclear-deep-review`, which both
  harnesses install

- `using-dispatch`

`60-final.sh`'s run has none of the operator's model configuration, so it leaves those agents' models unresolved (`--skip-agent-models`).
It then checks every image-site row of the capability table (`packages/daemon/internal/capabilities`) against the image, as a worker's Oh My Pi would find each
— `omp setup python --check`, the `chromium` on `PATH` (or the browser a `PUPPETEER_EXECUTABLE_PATH` in the pod's env names) run with `--version`, the three language servers on `PATH`, the CodeGraph CLI with its plugin enabled in the profile's lock, the tools listed below on `PATH` with `go version` running, and the `claude-code` row's claude-envoy root and Claude Code pin (the root's channel server and the manifest of each role's three generated plugins, `legion`, `superpowers` and `compound-engineering`, and the pin, as the Claude lane reads them, but not the root's contract), with the `npm` that installs from the pin and the `node` that checks the installed version on `PATH`.
The tools on `PATH` are these:

- `go`

- `gcc`

- `curl`

- `wget`

- `python3`

- `node`

- `bun`

- `uv`

- `kubectl`

- `jq`

- `ssh-keygen`

- `flock`

- `psql`

- `redis-cli`

- `sqlite3`

- `nc`

- `dig`

It then prints the table, one `probe-image: capability <name>: <status> (<detail>)` line per row, before the OK line:
`probe-image: OK (/opt/omp/bin/omp) session-storage=probed extensions=discovered agent-models=skipped capabilities=checked model-fallback=on omp-version=omp/18.18.6 omp-session-id=<state> omp-resume-in-cwd=<state> daemon-api-version=<N>` (`model-fallback=on` is Oh My Pi's own default for `retry.modelFallback`:
the image's own run is under no operator overlay, where a probe pod reads the operator's value;
the mark reads `unread` when the probe could not read `retry.modelFallback` under the pod's Oh My Pi settings
— the probe pod's log says why — and the daemon's report shows the row open).
`omp-version` is the first non-blank line that the image's `omp --version` prints, with each run of whitespace in it written as `_`.
`omp-session-id` and `omp-resume-in-cwd` are the two states read from one `omp --help`.
Each is `taken`, `absent`, or `unread` when that help read failed before the probe's deadline.
The probe pod's log says why a read failed.
`omp-version` reads `unread` the same way.
A help read cut by the deadline has no verdict, so the probe prints no OK line and exits 75.
An image row the image carries prints `present` with its evidence (`codegraph`'s:
the CLI on PATH and the plugin enabled in the profile's lock, which a pod's launch loads with extension discovery on).
A live row prints `reported` (``a claimed session reports it while it runs, so the probe cannot check it; `legion state` renders it: <summary>``:
the probe proves nothing of it; [The deployment's capability report](the-deployments-capability-report.md#the-deployments-capability-report) says what each session measures), a deployment row `reported` too, naming what the daemon measures that row from (`the daemon reports it from <source>: <summary>`, where `<source>` is the row's own, such as `the deployment's configuration` for `resource-limits` and `each repository cache's last health read` for `repository-cache-room`), a withheld row `withheld` with its decision, and an image row the image lacks `missing` with why.
An image that lacks a capability fails `:probes_test`, the probe naming every missing one.

`70-ldd.sh` runs as root, so a file only root can read is read too, and requires every ELF file of the package layer (`//packages/daemon/image/apt:debs`) to resolve each library it needs.
The loader finds them through `/etc/ld.so.cache`, which dpkg's `ldconfig` trigger writes and rules_distroless never runs, so the image carries the cache among the install scripts' captured effects (`packages/daemon/image/postinst/`, below), and this probe shows that the cache serves the layer.
It reads the layer's paths from `//packages/daemon/image/probes:debs_paths`, runs `ldd` on each ELF file, and fails on each library `ldd` cannot find, or when the layer holds no ELF file at all.

`90-browser-free.py` runs last, as root, so an unreadable root-owned cache cannot hide a browser.
It reads the finished filesystem and runs no browser.
It walks `/`, all but `/proc`, `/sys` and `/dev`, and fails on a browser tree or cache by its path (`/opt/chromium`, `/usr/lib/chromium`, a `chrome-linux64`, `widevinecdm`, `ms-playwright` or `legion-chrome-for-testing` component, `/.agent-browser/browsers`, `/.cache/puppeteer`).
It fails on a file named as one of Chrome's payloads (`chrome_crashpad_handler`, `chrome_sandbox`, `libwidevinecdm.so`, `resources.pak`, `chrome_100_percent.pak`, `chrome_200_percent.pak`, `icudtl.dat`, `v8_context_snapshot.bin`), on an ELF file that holds the `ChromeMain` symbol the pinned Linux Chrome exports, under any path, and on a ZIP archive that holds a `chrome-linux64/` or `widevinecdm/` entry.
A filesystem error it does not expect fails it too.
Each probe has a fresh container, so the WebKit that `40-webkit.sh` downloads is not in the filesystem this probe reads.

The release check, `packages/daemon/docker/release-revision-check.sh`, which `60-final.sh` runs first, reads the commit on the first line of `legion version` and fails where it is no 40-hex commit id.
With `LEGION_RELEASE_BUILD=true`, it also refuses the 40 zeros every CI build stamps, its last line `release-revision-check: a release build carries the CI build's fixed revision`.
The release stamps the real commit (`packages/daemon/image/status/status-release.sh`) and sets the variable, so an image stamped as CI stamps it fails the release.
The runner hands the variable from the test's environment to the probe's container only because `:probes_test` and `:release_marker_refusal_test` name it in their passthrough list (`_PROBE_PASSTHROUGH` in `packages/daemon/image/BUILD.bazel`), which also puts its value in their cache keys (`env_inherit`).
`:release_marker_refusal_test` sets `LEGION_RELEASE_BUILD=true` in its own environment, on the CI-stamped image, and passes only when `60-final.sh` fails with that line (`--expect`), so a name deleted from the passthrough list fails it.

`:tar_control_test` is the tar checks' negative control: it shows that the checks `10-tar-gate.sh` runs can fail.
On `:runtime_base`, whose `/usr/bin/tar` is Debian's, `tar-control.sh` runs as `1000:1000`, prints `dpkg-query -W tar` and `sha256sum /usr/bin/tar`, and runs `tar-check.sh` on Debian's tar where `openat2` answers (`debian-kernel`) and under `openat2-enosys run` (`debian-enosys`).
Trixie's tar passes the tar commands on both paths and writes `outside/f` in both jail cases, so each run's lines are `pass` for every case but `jail-rel` and `jail-abs`, which are `escaped`.
The test then prints `tar-control: Debian's tar escapes the jail case: the control can fail` and passes.
A base whose Debian tar refuses the traversal passes every case on both paths, and the test prints `tar-control: Debian's tar refuses the jail case` and still passes:
`scripts/e2e/tar-pin.sh`, which `e2e.yaml` runs each night, fails when the stock tar of Debian 13 no longer needs replacing.
Any other result fails the test: a `tar-check.sh` run that exits 3, whose `openat2` probe did not answer as its path needs and so proves nothing, or any other shape of lines.

`:postinst_parity_test` checks the effects that the packages' install scripts and dpkg triggers leave beside the packages' data.
rules_distroless runs no maintainer script, so the image takes those effects from `packages/daemon/image/postinst/`, whose `effects.mtree` the `:system` layer carries and whose `modes.tsv` the package layer reads for the owners and modes the scripts give.
In a container of `//bazel/images:worker_base`, as root and with no network, `postinst-parity.sh` packs each package of the set (`//packages/daemon/image/apt:parity_set`) into a `.deb` and installs exactly those with `apt-get install --no-install-recommends`, which refuses a set whose dependencies the set and the base do not meet, or whose packages conflict.
It then takes the steps the image takes after its install:
the locale; the deletion of the cluster `postgresql-18` makes with a random system identifier, of ssl-cert's random key pair and of the links that leaves dangling; the two chmods; and the `legion` group and user.
It compares the installed packages and versions with those that the status `//packages/daemon/image/apt:dpkg_db` writes lists as installed.
It makes the root comparable: one fixed id in `/etc/machine-id` and `/var/lib/dbus/machine-id`, no files under `/var/cache/fontconfig` or at `/var/cache/ldconfig/aux-cache`, and each `/etc/shadow` line's last change set to the root line's day.
From that root it writes the captured tree to `/probe/outputs/postinst`:
`effects.mtree`, a line for each path that no package ships, that the install created or changed and that no rule of the script excludes, with a file named by its SHA-256 for each regular file;
and `modes.tsv`, a line for each path a package ships whose owner or mode the install changed.
It fails where that tree differs from the committed one, naming each path that differs and both of its values.
It fails where a package other than a diversion's own ships the diverted path or the path it is diverted to, since dpkg would put that file elsewhere, while the layer holds every file where its data tar names it.
It fails, naming the path, where the install removed a path of the base or of a package, left a path no layer can carry (a socket, a device), or left any ssl-cert snakeoil path: a layer adds paths and cannot remove one, and the image carries no private key.
The runner copies the tree out (`--output postinst`), passed or failed, into the test's undeclared outputs' `postinst/`, which a relock takes as its refresh (`bazel/image/relock/relock.sh`):
the relock commits what the test writes, never a hand edit.
The script exits 0 where the tree is the committed one and every comparison holds, 1 on a difference, and 2 on input it cannot read.

The release workflow, `.github/workflows/worker-image.yaml`, tests and builds the image in its build job.
A publishing call whose commit's `sha-` tag already names an image keeps that image, and runs no test and no build.
Otherwise, its step "Test and build the release image" stamps the build with `packages/daemon/image/status/status-release.sh`, which links the built commit, the contract entries in main's merge order and the plugin pair the release resolved.
The step runs `bazel test --test_env=LEGION_RELEASE_BUILD=true` of `//packages/daemon/image:probes_test` and `//packages/daemon/image:tar_control_test`, the two tests that start the image the release ships, or its base.
It runs neither of the other two: `:release_marker_refusal_test` fails on a release-stamped image by design, and `:postinst_parity_test` checks the captured tree against the base and the packages, not the shipped image (`.github/ci-notes/ci-job-worker-image.md`, "What the release step tests, builds and hands on").
Where the call publishes, the step then runs `bazel build //packages/daemon/image:image` with the same stamp and flags, and writes the image's OCI layout as the archive the push job pushes.
A failed test ends the step before that build, so the push job pushes nothing.
The build job reads and writes no remote cache, so no result that a run outside `main` wrote answers the release's tests.

The daemon's Agent Sandbox runtime runs `legion probe-image` in a probe Sandbox, `legion-probe-<project>-<digest12>`, with its own contract, under the operator's pod, at every boot, and requires `agent-models=resolved`:
each agent's model resolves, with a working key, as the task tool resolves a subagent's (`packages/daemon/internal/runtime/sandbox/probe.go`).
The probe Sandbox's container carries `LEGION_IMAGE_PROBE_RUN=boot`, last in its env, which tells the image's `legion probe-image` that it is the daemon's boot run (`bootprobe.ImageProbeRunVariable`).
Of the launch probes, the boot run makes only the contract probe and the plugin load probe, with the task agents and skills Legion's prompts name and the agents' models.
It does not make the `pi.agents` probe, the session-storage probe or the Claude lane: their results depend only on what the image carries, and `:probes_test` made all three on the image that the daemon runs.
For a derived image ([Per-deployment toolchains layer on top](per-deployment-toolchains-layer-on-top.md#per-deployment-toolchains-layer-on-top)), the derived image's own build makes them, not the published image's `:probes_test`.
Every check after the launch probes runs as in `60-final.sh`'s run: the capability table with its `claude-code` row, the read of `retry.modelFallback`, the reads of `omp --version` and `omp --help`, and the roles' overlays.
Its OK line says `session-storage=skipped`:
`probe-image: OK (/opt/omp/bin/omp) session-storage=skipped extensions=discovered agent-models=resolved capabilities=checked model-fallback=<state> omp-version=<version> omp-session-id=<state> omp-resume-in-cwd=<state> daemon-api-version=<N>`.
Any other value of `LEGION_IMAGE_PROBE_RUN` makes the command exit 2 before any check runs, with `legion probe-image: LEGION_IMAGE_PROBE_RUN is "<value>": it takes only boot, which the daemon's probe Sandbox sets, or no value`.
The variable is the daemon's alone: `CheckPod` refuses the name in `runtime.kubernetes.pod.env` and as a `provider_keys` variable (`packages/daemon/internal/runtime/sandbox/operatorpod.go`).
A daemon whose build predates the variable sets none, and an image whose `legion` predates it ignores it.
In either case the image makes all three launch probes and prints `session-storage=probed`, and the daemon passes that line too.
Before the launch probes the probe Sandbox's command adds `--role-namespaces /var/run/legion/role-probe`, a disk `emptyDir` (`role-probe`) the probe pod mounts there as an issue pod mounts `role-homes`:
the probe first runs one role generation through `legion launcher role-init` as an issue pod's launcher runs every role, over a layout of its own in that directory and with its own `legion version` as the shim, and exits 1 with `legion probe-image: role namespaces: <why>` when the runtime or node refuses what that generation makes (`launcher.CheckRoleNamespaces`):
user, mount, PID and IPC namespaces of its own;
its gh, private and state directories bound at the fixed paths, and a test database's log file bound read-only at its own fixed path, as every role of a pod that serves the pod's test database gets it;
an overlay whose lower layer is an empty home directory on the probe's own `emptyDir`;
its own `/tmp` and `/var/tmp`, memory filesystems at `/run/lock` and `/dev/shm`, a devpts at `/dev/pts` and an mqueue at `/dev/mqueue`;
the covers and its own `/proc`; and `legion version` started as uid 1000 in a nested user namespace, which must exit 0.
So such a cluster fails the daemon's boot rather than every role's start.
The probe pod always runs under gVisor ("What stays in gVisor" in [Pods in microVMs](pods-in-microvms.md#pods-in-microvms)), so it proves a gVisor role's namespaces alone.
A microVM role runs with no PID namespace and no `/proc` of its own and with its home layer on a memory filesystem ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)), which no probe tries: the first microVM pod that runs a role is the first proof of that path.
The probe does not test the overlay over the image's own `/home/legion`, whose lower layer is on the container's root filesystem, the home's volumes bound back on top of it, or the copy of the role's own config home:
those run first when a role starts in an issue pod.
`60-final.sh` passes no `--role-namespaces`, since a probe's container may not make the namespaces.
The runtime requires `capabilities=checked` too:
an image whose `legion` predates the capability check prints no such mark and is refused naming that (`Succeeded without checking the capability list (its legion CLI predates the
check): build the image from this daemon's commit`), a line that carries `capabilities=browser-skipped` (a probe run with `--skip-browser`, which the daemon's probe never passes) is refused naming that mark, and a probe pod that exits 1 on a missing capability is refused with its log tail, which names it (`capability <name> is missing: <detail>` under the table's `missing` row;
the stage 4a harness's `image-probe-capability-negative` check drives that with an operator pod env `PUPPETEER_EXECUTABLE_PATH=/nonexistent/chromium`).
With `runtime.kubernetes.agent_secrets.exchange_audience` set, the runtime requires `omp-session-id=taken`, because it starts each new Oh My Pi role of a pod that carries the exchange identity with `--session-id <id>`; under [`controller_only_exchange`](the-controllers-own-dispatch-credential-controller_only_exchange.md#the-controllers-own-dispatch-credential-controller_only_exchange) without `dispatch_token_broker`, that is the controller's pod alone.
It refuses `absent`, `unread`, or no `omp-session-id` mark, and names the Oh My Pi version where the line carries one.
The first cybermonklabs/oh-my-pi release that takes that flag is `v18.18.6-sami.20261117-074351`; the version does not distinguish fork revisions, because each release of the fork's 18.18.6 line prints `omp/18.18.6`.
An older worker `legion` is refused first for its daemon API contract.
Without an exchange audience, the runtime does not judge `omp-session-id`.
The runtime also requires `omp-resume-in-cwd=taken` whenever a role of the deployment runs on Oh My Pi.
Every deployment has one, since the architect runs on Oh My Pi alone.
It refuses `absent`, `unread`, or no `omp-resume-in-cwd` mark, and names the Oh My Pi version where the line carries one.
Every Oh My Pi resume carries `--resume-in-cwd`, and an Oh My Pi without the flag stops at it, so no resumed role would start.
The first cybermonklabs/oh-my-pi release that takes the flag is `v18.18.6-sami.20261203-024609`, and the Oh My Pi that this release's `.omp-pin` names takes it.
A daemon built before the mark reads a line that carries it as before: each mark reader looks only at the line's end.
The pass log names the version and both flag marks: `sandbox runtime: the worker image passed its probe`.
A probe pod whose container exits 75 (`bootprobe.NoVerdictExit`) is a transient attempt, not a refusal: the daemon logs `boot probe failed transiently; waiting to run it again` with the detail `pod <name> exited 75 with no verdict: …`, and runs a new probe pod after the retry's wait, 10 s doubling, within the six attempts.
After the sixth such attempt the boot exits with `the worker image probe never completed within its retry budget (6 attempts): pod <name> exited 75 with no verdict: …`, which names each step with no verdict.
Any other exit of the probe container, exit 1 included, is the image's refusal.
A daemon of an earlier release reads exit 75 as a refusal, as it reads exit 1, and the `legion` of an earlier worker image exits 1 where this one exits 75, so a slow first run is waited out only where both the daemon and the worker image carry this release.
An image the kubelet cannot use refuses the boot at once, from the probe pod's status: a container waiting `InvalidImageName` or `ErrImageNeverPull`.
A pull the registry refused because it does not have the image refuses it once the kubelet has met that answer on two pulls:
a container waiting `ErrImagePull` or `ImagePullBackOff` whose whole message, after the back-off's `Back-off pulling image "<ref>":
ErrImagePull: ` when it carries one, is containerd's answer that the registry had no manifest for the reference, naming that one reference throughout (`rpc error: code = NotFound desc = failed to
pull and unpack image "<ref>": failed to resolve reference "<ref>": <ref>: not found` on a local pull, or `… failed to resolve image: <ref>: not found` through containerd's transfer service, the default pull from containerd 2.1), with the pod's `Failed` events (`Failed to pull image "<ref>":
<that answer>`) counting two pulls or more.
One answer is no proof: containerd 2 resolves a digest as a manifest and then as a blob, and reports the blob request's 404
— which a registry such as GHCR answers for a manifest it holds — over a manifest request the network cut.
The kubelet pulls again about ten seconds after the first failure, and the daemon reads the events at most every 15 s, so the refusal comes within about half a minute of the first pull (on kubelet 1.32 and later, whose `ImagePullBackOff` message carries the failed pull's error;
an older kubelet's carries none, so the refusal waits for a read that finds the container waiting `ErrImagePull`, later but within the attempt): `worker image sha256:<digest>
failed its probe: the registry does not have image <image>: …`, quoting the kubelet.
Every other failed pull — credentials the registry refused (`pull access denied`, `401`, `403`;
Docker Hub answers a repository it does not have this way), a registry the node cannot reach (`i/o timeout`, `connection refused`, `connection reset by
peer`), a rate limit (`429`, `toomanyrequests`), a server error, containerd's other not-found answers (`no resolve hosts`, a manifest past its size limit, a manifest or layer the registry named and then did not serve), and a manifest-404 met on one pull
— may pass on a later attempt, and stays under the six-attempt budget.
One exception follows from containerd 2 reporting a 404 over a failed request:
on a node whose containerd tries a mirror before the registry (`hosts.toml`), a mirror without the image is refused as a missing image while the registry behind it stays unreachable or keeps refusing the node's credentials.
A volume of the operator's pod block (`runtime.kubernetes.pod.volumes`) that a `volume_mounts` entry mounts, naming a ConfigMap or Secret that does not exist in the daemon's namespace, or asking a key it lacks, leaves the probe pod `Pending` with the kubelet's `FailedMount` (`configmap "<name>" not found` or `configmaps "<name>" not
found`, `secret "<name>" not found` or `secrets "<name>" not found`, `configmap references
non-existent config key: <key>`, `references non-existent secret key: <key>`;
the kubelet attempts no volume that no container mounts, so an unmounted one produces no event and no refusal);
the daemon reads the pod's events once the pod is scheduled, at most every 15 s (`mountRecheck`), and refuses on the first such event, with no retry, naming the probe pod, the volume, the object the pod block gives it from and the kubelet's message — `the probe pod <name>
cannot mount volume "<volume>", which runtime.kubernetes.pod.volumes gives it from ConfigMap "<name>":
<kubelet message>` (or `Secret "<name>"`, `PersistentVolumeClaim "<name>"`, `NFS export
<server>:<path>`; a `projected` volume lists each ConfigMap and Secret source joined with `and`;
a volume the block does not name reads `the probe pod <name> cannot mount volume
"<volume>", which runtime.kubernetes.pod.volumes does not name: <kubelet message>`;
a share's own refusals, a claim the scheduler cannot find, a mount the node ran and that failed, and gVisor's failed start over a share it cannot read, are under [Network shares](network-shares.md#network-shares))
— within one event read (15 s plus the wait loop's 500 ms tick) of the kubelet's first `FailedMount`, minutes into the boot rather than after the six attempts of the retry budget (about 71 minutes at the production budget), so a daemon under its Deployment's startup probe refuses, exits and is restarted with its usual back-off, each restart's probe refusing the same way in the log, until the object exists.
A container waiting `CreateContainerConfigError` whose message names such an object (one its environment reads:
`couldn't find key <key> in ConfigMap <ns>/<name>` or `… in Secret <ns>/<name>`, or the not-found forms above) is refused the same way from the pod's status: `the probe pod <name>
cannot configure its container probe (waiting: CreateContainerConfigError), a ConfigMap or Secret it
reads being missing: <kubelet message>`.
The `FailedMount` forms the kubelet retries itself and heals (`failed to sync configmap cache: timed out waiting for the condition` and the secret form, `object
"<ns>"/"<name>" not registered`, `Unable to attach or mount volumes … timed out waiting for the
condition`) stay under the six-attempt budget, and the providers Secret, which every pod mounts, keeps its own earlier rule and wording (`cannot mount the providers Secret …`);
the stage 4a harness's `image-probe-missing-volume-negative` check drives the refusal with a volume `operator-missing` from a ConfigMap `<operator ConfigMap>-missing` that does not exist, mounted at `/etc/legion-operator-missing`.
The runtime keeps the line's `model-fallback` mark for the deployment's capability report ([The deployment's capability report](the-deployments-capability-report.md#the-deployments-capability-report)).
To run it yourself: `docker run --rm ghcr.io/cybermonklabs/legion-worker@sha256:… probe-image --plugin-root /opt/legion/pi-legion --envoy-plugin-root /opt/legion/pi-envoy --skip-agent-models` (both roots are required:
the Legion and Envoy plugin roots a Sandbox pod loads the plugins from, so the probe loads them the same way;
`--claude-root` and `--claude-code-pin` default to the image's own `/opt/legion/claude-envoy` and `/opt/legion/claude-code`;
without `--skip-agent-models` it also resolves each agent's model, which needs the operator's model roles).
`--skip-browser` leaves the browser row unchecked, for the build of an image meant for a deployment that turns Oh My Pi's browser off (`browser.enabled: false`) and so carries no Chromium:
that row reads `unchecked`, and the OK line carries `capabilities=browser-skipped` in place of `capabilities=checked`.
The daemon's probe never passes the flag and refuses that line, so such an image runs only where no probe runs, under `runtime: tmux`.
Oh My Pi downloads Chrome for Testing on first use when it finds no browser, so the deployment's own overlay must turn the browser off.
To check a published image's toolchain end to end, a project Python install included:

```sh
docker run --rm --entrypoint sh ghcr.io/cybermonklabs/legion-worker@sha256:… -c '
  uv --version &&
  node --version &&
  npm --version &&
  aws --version &&
  kubectl version --client &&
  yq --version &&
  gcloud --version &&
  bq version &&
  az version &&
  mise --version &&
  go version &&
  go env GOPROXY &&
  gcc --version &&
  gopls version &&
  python3 --version &&
  python3 -c "import yaml" &&
  jq --version &&
  flock --version &&
  psql --version &&
  redis-cli --version &&
  sqlite3 --version &&
  nc -h &&
  dig -v &&
  unzip -v &&
  xz --version &&
  bzip2 --version &&
  pigz --version &&
  zstd --version &&
  tmux -V &&
  busybox --help >/dev/null &&
  ssh-keygen -t ed25519 -N "" -f /tmp/k &&
  chromium --version &&
  agent-browser --version &&
  agent-browser skills path core &&
  uv python install 3.13 &&
  uv run --python 3.13 python -c "print(1)"'
```
