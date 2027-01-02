# Declared tools and service inputs

`with_tools_test(name, test, tools)` in `//bazel/tools:defs.bzl` makes the test `name`: an `sh_test` that runs `bazel/tools/with-tools.sh`, which resolves the named tools' runfiles and then execs `test`, the wrapped test's executable, with the wrapper's `args`.
The wrapped test is in the wrapper's `data`, so its runfiles are the wrapper's; the wrapper carries the tags, `size`, `timeout`, `env` and `env_inherit` the test runs with, and the tools' data and env (`tool_attributes(names)`).
`exec` keeps the process's environment, standard output and working directory, so the wrapped test writes the `test.log` and the `XML_OUTPUT_FILE` that Bazel reads for the wrapper.
It is a target of its own, not the [`--run_under` program](running-tests-with-bazel.md) that runs around every test.
The Go `go_test`, `go_test_part` and `go_tagged_test` macros accept `tools = [...]`, and so do the Bun `bun_test` and `bun_script_test` (`bazel/bun/defs.bzl`), which then run `bazel/bun/runner.sh` under `with-tools.sh` with the target's deadline around both.
Tools, a deadline, a database-skip check and a build tag compose around one inner Go test.
With tools and a check, the runner invokes `deadline.sh` → `with-tools.sh` → `wrapper.sh` → the inner binary, then the check; the deadline bounds tool setup, the binary and the check together.
Without a deadline or tools, their runner is omitted.
A memory cap composes too: `race_memory_limit_kb`, in kB, of `go_test` and `go_test_part` has `with-tools.sh` run what it would exec under `bazel/tools/race_memory.py` (`deadline.sh` → `with-tools.sh` → `race_memory.py` → `wrapper.sh` → the inner binary), which fails the test when the largest process of its tree passes the cap, also when every test passed, and names that peak.
`with-tools.sh` starts the sampler as `python3 -I -S -B`, so the sampler imports only the standard library, not from the checkout directory that its runfile resolves to, a site directory or a directory that a `PYTHON*` variable names, while the test it runs still gets the whole environment.
The cap is in the test's environment, so in its key; with `services`, the servers are svcinit's children, outside the tree the sampler reads, and the cap reaches the test through rules_itest's `<name>.env.json` (`<name>_service.env.json` under a deadline), as the rest of a service test's `env` does.
A part takes no cap from its base.
A wrapped Go test's inner is an executable, not a second test.
Run attributes belong to the public test; the inner also keeps the original user's `env`, its arguments, data, build constraints and visibility for source collectors.
The public test sets `GO_TEST_RUN_FROM_BAZEL=1`, which rules_go's go_test sets only for its own run, so the binary changes to its package's directory.
rules_go's generated test main unsets it before any test runs, so a test that must know Bazel runs it reads `TEST_SRCDIR`, as `testdb.RequireUnderBazel` does.
A `go_test_part` reads build attributes and the user's `env` from `<of>_inner`, not the parent's generated tool variables; it takes its other run attributes and tags from `of`.
When `data` is omitted, a part takes the data of its base Go test.
Explicit `data` replaces the base's data for a non-shared part or tagged test.
A shared part runs the base's executable and can add to its runfiles, not replace them.
Tool activation is per target; each part runs only the tools it names.
`go_test_by_hand(name, of, tests, gotags)` in `bazel/go/by_hand.bzl` declares Go tests that a person runs with `bazel run`, for tests that read what no input of a test target declares: a database or a server that the shell's environment names, or a machine of a kind that no test runner is, such as a container with a memory limit or a real sudo rule.
It declares no test target: `<name>_binary` is a `go_test_binary` built from the sources, dependencies, data, `x_defs`, `gc_goopts` and `gotags` of `of`, or of `<of>_inner` where `of` is an `sh_test`, `service_test` or `timed_service_test` whose inner is tagged `ci-inner`, with the build tags of `gotags` added, and `name` is an `sh_binary` that runs it with `-test.paniconexit0 -test.v -test.run` and `anchored(tests)`.
Neither target carries a `manual`, `ci-excluded` or `ci-inner` tag: `bazel test` runs no target that is not a test, and `bazel run` gives the binary the shell's environment.
The `sh_binary` runs `bazel/go/by-hand.sh`, which sets `TEST_SRCDIR`, `TEST_WORKSPACE` and `GO_TEST_RUN_FROM_BAZEL`, so the binary runs from its package's directory as it does under `bazel test`.
The base test target `of` can leave those tests out with its `-test.skip`, as `refs_test` does with `anchored(MEASUREMENTS)`, or omit a build tag that `gotags` names, as `serversbuild_test` does with `natslive`.
It can also keep them in its ordinary selection, as `legion_test` does with `SUDO_TESTS` and `LEAK_CHECK_TESTS`.
Each test then skips without the settings it reads.
The `name` target runs the selected tests with the shell's settings.
`bazel/go/go_name_lists.py` reads `name` as the public owner of the tests it selects, so a base target's `-test.skip` of them names no test without an owner.
The daemon Go Job prints `NOT RUN BY CI` with `name` for each such test that a step runs and that no CI target selects; a test that its base target keeps in its selection is not one of them.
`bazel/go/BUILD.bazel` makes `by-hand.sh` visible to the packages under `packages/daemon` and `packages/envoy/internal/dispatch` and to `packages/envoy/cmd/dispatch` and `packages/envoy/infra/serversbuild`; a package elsewhere first widens it.
A browser or shell suite can call `with_tools_test` itself.
`tool_harness_test(name, src, tools)` runs a shell harness as `harness_test` does, under the tools wrapper.
`bazel/sh/harness.sh` copies the main runfiles tree into the test's temporary directory unless the target sets `LEGION_HARNESS_READONLY_RUNFILES=yes`.
Only use that setting when the harness needs no writes to its input tree and can read Bazel's links in place, as `//scripts:dispatch_compose_credential_live_test` does.
With `checkout = True` and the tag `no-sandbox`, a harness runs from the checkout under `bazel/sh/checkout.sh`.
`checkout.sh` puts a variable's value in the place of `${NAME}` in an argument, and fails when the variable is not set; a BUILD file writes `$${NAME}`, because Bazel expands a single `$`.
With `services`, `with_tools_test` runs through a private `<name>_run` executable.
The service test starts the servers; when a deadline is set, the public test also bounds startup and cleanup.
The tool names are the keys of `TOOLS` in `bazel/tools/defs.bzl`: each entry names the labels the wrapper puts first on `PATH` (`path`), the variables it sets to a runfile or to its directory (`files`, `dirs`), and the tool's other runfiles (`data`).
`bazel/tools/tools.MODULE.bazel` declares the other repositories with digests pinned in this checkout, such as in `.github/ci-tools.yaml`.
`bazel/tools/BUILD.bazel` selects the repository for the target platform.
`node` puts the pinned Node.js distribution first on `PATH`.
Its `npm` and `npx` run from the same distribution.
A tool whose `linux_tool` in `bazel/tools/BUILD.bazel` sets `arm64 = False` is declared only for Linux x86_64 (for example, `omp`).
A test that names it is incompatible with arm64 and carries the `x86_64` tag.
`pyyaml` is one repository for both CPU types, since PyYAML is pure Python: the wrapper sets `PYTHONPATH` to the directory that holds its pinned `yaml` package, so the runner's `python3` imports that and no host copy.
A test whose code runs `import yaml`, itself or through a script or module it runs, names `pyyaml` in `tools`.
A script that sets `PYTHONPATH` keeps the caller's paths after its own: `PYTHONPATH=bazel/go${PYTHONPATH:+:$PYTHONPATH}`.
A program that sets a child's environment, such as `env -i` or a Go `cmd.Env`, also passes `PYTHONPATH` so the child can find the declared PyYAML.
These tools are not repositories of `bazel/ci_tools.bzl`:

- `bun` declares the binary pinned by `.bun-version` and `.github/ci-tools.yaml`.

- `//packages/daemon/internal/workspace:workspace_userns_test` runs `TestVirtualWorkspaceOf` with the checksum-pinned Debian Bubblewrap package from `bazel/deb/bubblewrap.lock.json`.
  The test executes its `LEGION_TEST_BWRAP` runfile under `TEST_SRCDIR`, not a program from `PATH`.
  The package is unpacked without an installation script or sysctl changes.
  The target keeps the default Bazel sandbox.
  A refusal to create the test's namespaces fails the test.

- `bun_checkout` declares `//:bun_install_inputs` and `@bun_checkout//:install`, an archive of the existing frozen, script-free `@bun_deps` install, with sorted members and fixed mtimes and owners, its member list and SHA-256.
  Bun exits 0 when an optional package fails to download, so the install then fails if it lacks one that `bun.lock` gives for the machine, and names it.
  After Bun installs into the private `@bun_deps` tree, its creator completes missing bin links of dependencies in a dependency cycle, peers or not, from the resolved package links and their `bin` metadata.
  It preserves existing links and refuses ambiguous providers instead of resolving dependency versions again.
  Archive creation and verification never repair the input tree.
  The wrapper runs `bazel/tools/bun-checkout.sh`, which publishes missing dependency trees under a checkout-specific lock and verifies every installed tree against that archive before executing the test.
  Verification includes file bytes, links, extra entries and modes, except the directory setgid bit inherited from some build volumes.
  It still detects executable-bit changes and setgid changes on regular files.
  A stale or modified developer install is refused, not trusted or overwritten.
  A workflow whose earlier steps read `node_modules` runs the same publisher first: `bazel run //bazel/tools:publish_bun_checkout` publishes the same archive into the checkout the command runs from, and refuses as the wrapper does.
  The checkout is read-only inside the sandbox, so only a target outside it publishes there; a sandboxed test that runs what a Bun build writes takes that output as a build input instead: `bun_build` (`bazel/bun/defs.bzl`) for a package script, `bun_output` for a command that writes outside the checkout, as `//packages/pi-envoy:release`, `//packages/pi-legion:release` and `//packages/claude-envoy:plugin` do.
  A `bun_output` names in `tools` the programs of this repository's pins its command runs, which it puts first on the command's `PATH` under their own names: the two plugin packs name `//bazel/tools:jq`, so they rewrite the manifest with the pinned jq, not the host's.

- `cc` makes the pinned Zig (`bazel/archives.MODULE.bazel`) the C compiler: `CC` is `bazel/tools/zig-cc.sh`, which runs `zig cc` for the machine's CPU (against glibc 2.28 on x86_64) with Zig's caches under `$TEST_TMPDIR/zig-cache`, and the tool sets `CGO_ENABLED=1`, unless the target also names `go_stdlib` without `go`: the wrapper then sets `CGO_ENABLED=0`.

- `curl` declares Alpine 3.22's curl from `bazel/tools/alpine-tools.lock.json`, with the libcurl, TLS libraries, trust roots and musl loader that the lock already pins for Git (`bazel/tools/alpine_tools.bzl`).
  Its wrapper starts it with that loader and those libraries, so it needs no library of the machine that runs the test, an executor image without curl included.
  The wrapper is alone in the directory that the tool puts first on `PATH`, so a test that names `curl` gets no Alpine Git, and one that names `git` gets no Alpine curl.
  It always sets OpenSSL's configuration and modules to the pinned ones and clears `LD_PRELOAD`.

  - Each transfer trusts the pinned bundle (`SSL_CERT_FILE`) and the bundle's directory (`SSL_CERT_DIR`), which holds no hashed certificate, so libcurl's built-in file and directory, the machine's `/etc/ssl/cert.pem` and `/etc/ssl/certs`, add none to the verification of a server or an HTTPS proxy, unless the caller names its own `--cacert`, `--capath`, `--proxy-cacert` or `--proxy-capath` for that transfer.
    A caller's `SSL_CERT_FILE` or `SSL_CERT_DIR` replaces the matching default, and a caller's `CURL_CA_BUNDLE` replaces `SSL_CERT_FILE`.
    curl reads neither variable for a transfer that names `--cacert` or `--capath`, and never reads one for a proxy's file, so the wrapper passes them as `--cacert`, `--capath` and `--proxy-cacert` where each of curl's operations starts: after the `-q` that it passes first, so curl reads no `.curlrc`, and after each `--next` or `-:`, alone or in a group of short options (`-s:`).
    A proxy's directory is the one `--capath` names.
    It reads the arguments as curl does: an option's value is no separator (`--data --next`), a short option that takes a value ends its group, and every argument after `--` is a URL.
    The options that take a value are those that curl 8.14.1's `--help all` shows with one, and `--krb4`, which it leaves out.
    A caller's own `--cacert`, `--capath` or `--proxy-cacert` comes later in its operation and replaces the one the wrapper passed, and its `--proxy-capath` replaces the proxy's directory.

  - Before curl starts, the wrapper reads each config file that `-K` or `--config` names, and standard input for `-`, once, with the pinned curl.
    It exits 2 where `-` comes a second time, as curl would read what follows the bytes the wrapper checked.
    The shell that starts curl then creates a new file (mode 0400) in `TMPDIR`, or `/tmp`, removes its name, checks that the file has no other name and that only its owner may read it, writes the checked bytes through its descriptor, reopens it read-only as `/dev/fd/3` and up and compares it with the bytes it checked.
    So curl parses exactly those bytes, with no line ending added, no name on disk leads to them, and another option that reads the same descriptor, such as `--variable 'v[0-0]@/dev/fd/3'`, gets a position of its own in the file.
    The wrapper needs a `TMPDIR` (or `/tmp`) where it can create a file, and `rm` and `ls` on `PATH`, in `/bin` or in `/usr/bin`; where a step fails, it exits 2 before curl starts.
    It also exits 2 instead of starting curl for a config that curl cannot read, such as an absent file or a directory, or that holds a NUL byte, where curl ends a line and a shell does not; where a config line starts another operation (`next`, `--next`, `-:` or a group of short options that holds `:`), names another config file or imports a variable (`variable = %name`); and for `--expand-config` and `--expand-variable`, which curl reads only after expanding variables.
    It exits 2 for an option that skips a certificate or status check or trusts the system's roots, on the command line or in a config: `-k` (alone or in a group of short options), `--insecure`, `--proxy-insecure`, `--doh-insecure`, `--ca-native`, `--proxy-ca-native`, `--no-cert-status`, `--no-doh-cert-status`, `--ssl-no-revoke` and `--ssl-revoke-best-effort`.
    No consumer of the tool in this repository needs one.
    The shell that starts curl assigns no variable but those it exports for curl.
    The start of a shell can change one: it sets `PWD` to its working directory.
    The wrapper unsets `LD_PRELOAD`, moves a nonempty `CURL_CA_BUNDLE` to `SSL_CERT_FILE`, sets `SSL_CERT_FILE` and `SSL_CERT_DIR` to the pinned roots where they are empty, and sets OpenSSL's three variables.
    So after those changes, just before curl starts, the wrapper compares each variable that `--variable %name` imports with the environment the caller gave the shell (`/proc/<pid>/environ`), and exits 2 where they differ.

  - `//bazel/tools/curlwrapper:curlwrapper_test`, in four small shards (`curlwrapper_test_shard_1` to `_4`; `curlwrapper_test` is the suite of all four), checks these rules on supported Linux hosts: it runs the wrapper with a loader that prints the arguments and the config bytes that curl would get, compares the wrapper's options that take a value with the pinned curl's `--help all`, checks that curl reads each variable that the wrapper's script assigns as the caller set it (except `IFS` and the 7 that the wrapper sets for curl), that the wrapper refuses a missing or stale `PWD`, a changed `SSL_CERT_FILE` or `CURL_CA_BUNDLE`, a `-K` file written after it read the arguments, standard input that grows before a second `-K -`, a file put at the name of its own file, an `rm` that fails, links or makes its file writable, an `ls` or a read-back by the pinned curl that fails, and an absent `TMPDIR`, and leaves no checked config bytes; and checks that the wrapper refuses 42 other forms and that, in 24 more, each transfer reports the pinned file and then the pinned directory (or the caller's, from its variable), fails verification and gets no answer from the server; two of those forms name the server as an HTTPS proxy, with `--proxy` and with `https_proxy`, and four read a config's descriptor or standard input before curl parses the config.
    Where the machine gives a test a user and mount namespace, it also puts an issuer in `/etc/ssl/certs` there, and then in `/etc/ssl/cert.pem`, and checks curl's exit and the server's request count for each of those forms again.
    The test carries `requires-userns`, so it runs on the CI runner, whose Bazel setup fails without unprivileged user namespaces, not on a remote executor; with `GITHUB_ACTIONS=true` it fails, instead of skipping those checks, where the namespace does not start.
    `//packages/envoy/infra/gcp:gcp_test` names it, with `jq`, because its tests run the cloud-init and certificate scripts that call both; one of them passes `--config -` a header on standard input.

- `go` declares `//bazel/tools:go`, with the complete SDK selected by `go.work`, not only the `go` executable.
  The wrapper puts it first on `PATH` and sets its `GOROOT`.
  It also declares `//:go_work`, the workspace and module files its go reads; a target that runs it also declares its source inputs.
  Its modules come from `@go_module_proxy//:proxy` alone (`bazel/go/module_proxy.bzl`): the modules `go.work` and each module's `go.sum` name, downloaded and verified by go in a build action keyed on those files.
  The wrapper sets `GOPROXY=file://` that tree, `GOSUMDB=off` (its bytes are those `go.sum` pins), `GOTOOLCHAIN=local`, `GOFLAGS=-modcacherw`, and `GOMODCACHE`, `GOCACHE` and `GOPATH` under the test's `TEST_TMPDIR`, so a module the tree lacks fails to download instead of reaching the network or the runner's caches.
  The declared go's caches are the test's own, so each run compiles what it builds from nothing, except the entries a `go_stdlib` or `go_stdlib_cgo` seed holds whose cache keys match.

  The NATS configuration reloader, `go-jsonschema` and the Dispatch document comparison each build from one module.
  `pinned_go_module_proxy` (`bazel/go/module_proxy.bzl`) acquires and verifies just that module's `go.mod` and `go.sum` dependencies during Bazel repository loading.
  The build reads only the proxy extracted by the sandboxed action.
  That action runs the pinned GNU tar binary without the package's shell wrapper and keys on `host-runtime.json`, the Debian repository's record of the libraries resolved on the Bazel client.
  The execution image supplies the dynamic loader and shared libraries.

  Register `pmdoc_comparison_proxy` after the existing `use_repo_rule` declarations in `MODULE.bazel` to preserve its canonical repository name.
  Bazel 8.9 assigns those names in declaration order.
  Moving it ahead of other declarations can rename unrelated repositories and change the input paths of actions that use them.

- `go_sdk` is the same Go SDK with no module source, no `//:go_work` and no caches of its own: a target that loads or builds packages with it sets `GOCACHE`, `GOMODCACHE` and `GOPATH` under `TEST_TMPDIR`, or also names `go_stdlib`, which sets all three.
  Without them, `ci` hands the test the runner's own caches.
  A check that reads only import lines, and tolerates an import that Go cannot resolve, names `go_sdk` alone and sets `GOPROXY=off`, as `//packages/envoy/checks/subject-order` does: with `go`, each run would first unpack every module that the packages import.

- `@go_module_proxy_graph//:proxy` is no tool: it holds what Go's module commands make of the workspace files, for `//bazel/go:check_go_work_sum` alone.
  Its action runs `go mod download all` at the root, in the worker image's workspace and in each module by itself, including each module of `TIDY_MODULES_OUTSIDE_WORK` (`bazel/go/tidy_modules.bzl`), then `go mod tidy -diff` in each module that has a `go.sum` and `go work sync` over `//bazel/go:workspace_import_skeleton`.
  The skeleton takes `.go` files, including tests, and `go.mod` files, including nested module boundaries, from the workspace sources and every module in `TIDY_MODULES_OUTSIDE_WORK`.
  The action declares the workspace files, skeleton and worker workspace flags directly; unrelated tool repositories do not read them.
  `bazel test //bazel/go:check_go_work_sum` compares the results with the committed files: the root and worker image workspace checksums, whether `go work sync` would change any used module's `go.mod`, and whether `GOWORK=off go mod tidy -diff` would change a used module that commits a `go.sum` or a module of `TIDY_MODULES_OUTSIDE_WORK`.
  A command that cannot finish, or a `use` path outside the workspace, fails the action, so the test then does not start.
  The required pull-request job runs this small test for changes to the root `go.work` or `go.work.sum`, any `go.mod` or `go.sum`, or `packages/daemon/docker/worker.Dockerfile`.
  It also runs when a changed file belongs to the `bazel/go` package.
  It also runs when a change adds or removes a `.go` file, or changes which packages from outside the standard library a `.go` file imports, since either can leave a module untidy.
  An edit below a file's imports does not invalidate its result.
  `TIDY_MODULES_OUTSIDE_WORK` is a list because Bazel must know the graph action's input files before any action runs, so the contents of a `go.mod` cannot choose them.
  `bazel test //bazel/go:check_go_modules_listed` keeps that list true to the `go.mod` files.
  The workspace packages repository rule records the Git index's `go.mod` paths before analysis, and the test fails if Bazel omits a tracked manifest outside `testdata`.
  The test normalizes repository-relative paths and checks that every `go.work` member has a supplied manifest, including members under `testdata`.
  It reads each supplied `go.mod` outside `go.work` and outside `testdata` with `go mod edit -json`, and prints its class and the `replace` lines that determine it.
  A module that replaces a module with a local directory must be in the list, because a change to that directory can change what `go mod tidy` writes for it; a module in the list must have such a `replace`.
  It also fails on a listed module with no `go.mod`, a module listed twice, a module of `go.work` in the list, and when it finds no `go.mod`.
  `//bazel/go:check_go_modules_listed_test` exercises an excluded tracked manifest and alternate workspace path spellings.
  `//bazel/go:check_go_work_sum_held_module_test` runs the checksum check on a held module outside the three workspace source trees and verifies that tidy keeps the requirement used by its source.
  It first makes the graph results with the production downloader, from a small workspace and the module's `module_files` manifests alone, so a held module whose `replace` names a local directory must declare that directory's `go.mod` there as well.

- `go_legion_release` gives listings a kept module cache through `@legion_release_modules//:modcache` (`bazel/go/module_cache.bzl`).
  The wrapper sets `GOPROXY=off`, `CGO_ENABLED=0` and `GOMODCACHE` to the declared cache, so a listing fails without a fetch if a module is absent.
  The tree holds what `go list -deps` of `./cmd/legion` and `./cmd/legiond` in `packages/daemon` reads on each platform in `.github/go-release-targets.json`.
  One build action makes it over `@go_module_proxy//:proxy` and `//packages/daemon/cmd/legion:release_import_skeleton`, so an edit below a file's imports leaves it as it was, and the action fails unless each listing over the kept tree, read-only and with `GOPROXY=off`, prints what it printed over the full module cache.
  `legion_dependencies_<os>_<arch>_test` and `legiond_test` name it.
  A target that names it alongside `go` fails analysis because both tools set the same module input variable.
  A sandbox links each file of the tree into the test, and go embeds no link (`cannot embed irregular file`), so the wrapper sets `GOMODCACHE` to the directory that the tree's `legion-module-cache` file resolves to, which holds Bazel's own files; a tree without that file fails the test at once.

- `go_stdlib` and `go_stdlib_cgo` give the test's go a seed that a build action compiled (`bazel/go/stdlib_cache.bzl`), for a test that compiles a temporary module.
  The action runs once per target configuration, so once per architecture, and again on a cache miss of its key, which its inputs make: the Go SDK and the action's script; for `go_stdlib` also the packages its target names and its source program, `//tools/moves/internal/splittest:testdata/split.go`; for `go_stdlib_cgo` also Zig, its lib directory and `zig-cc.sh`.
  Each action zeroes the time field of every Go index entry, which only go's test-result expiry reads, so its output does not depend on when it ran.
  `go_stdlib`'s action also gives go a fixed `GOROOT`, `/proc/self/fd/9`, and sets the sources' modification times to 0, because go's package index is keyed by both, so two builds write the same files.
  `bazel/tools/BUILD.bazel` makes `go_stdlib`'s seed visible to its declared consumers, including `//packages/pi-legion:__pkg__`, and `go_stdlib_cgo`'s to the packages under `tools/models`; `bazel/go/internal/seedcache/BUILD.bazel` grants the corresponding access to `seedcache`.
  A test in another package first widens both visibility lists.
  `go_stdlib`'s action runs `go build` on the packages that `//bazel/tools:go_stdlib_cache` names and a `-trimpath` build of one program with `CGO_ENABLED=0`; a target that names it without `go`, which sets the module proxy, also gets `CGO_ENABLED=0` and `GOPROXY=off`.
  It also runs `go test -c` once on a standard package: the first `go test` of a fixture builds the packages of the test's own main program and vets every dependency, which took over 5 s on CI's four cores.
  A test compiles each other standard package that its temporary module imports: when a new fixture imports an expensive one, add its import path to that target.
  The action also builds `crypto/sha256`, `encoding/json` and `go/parser` with `-trimpath`, since go keeps such builds under cache keys of their own: where a new fixture builds with that flag, add its import to that line instead.
  The wrapper sets `GOCACHEPROG` to `seedcache` (`bazel/go/internal/seedcache`) with the seed's path, so go reads the seed's entries where Bazel left them and writes its new ones under `$GOCACHE/seedcache`; `GOCACHEPROG` is split by go's `cmd/internal/quoted.Split` rules, so a path holding both quote characters is refused.
  It returns the seed's files through a link under `GOCACHE`, as go moves a cached file outside `GOCACHE` that `go build -o` exports, and it keeps a new entry only when its body's SHA-256 is its output ID.
  go never changes the modification time of a path a `GOCACHEPROG` returns, so Bazel's files keep their bytes and times.
  A build action that runs go on this repository's sources reads a seed of the other modules' packages the same way, through `seedcache exec` (`go_module_seed`, `bazel/go/module_seed.bzl`).
  The standard-library listing in `tools/moves/internal/transform` keeps this `GOCACHEPROG`, which the wrapper also names in `SEEDCACHE_GOCACHEPROG`, a name without the `LEGION_` prefix because legion-carry's tests remove those variables from go's environment; it strips any other, and runs `go list` again without it on a failure.
  The seed saves only what matches its cache keys: a test still compiles `runtime/cgo`, because that package's key holds the C compiler's path, which is in the test's runfiles, and `CGO_CFLAGS`, to which the models runner adds a define per model build.

- `go_stdlib_cgo`'s action runs `go test -trimpath -count=1` on a small cgo package through `zig-cc.sh`, so it compiles only that test binary's closure, built with cgo: on go1.27.3 for linux/amd64, 131 of the 383 standard packages, without `net`, `os/user`, `net/http` or `crypto/tls`.
  Its seed keeps 130 of them, all but `runtime/cgo`.
  Its links also fill Zig's global cache with compiler_rt, the UBSan runtime and the glibc stubs; `tool_attributes` refuses a target that names it without `cc` and `go` (`tools_refusal`).
  Zig's outputs record the absolute paths of its lib directory and of its global cache, and the Go cache keys of cgo packages hold `CC`'s path, so that action builds under the fixed path `/tmp/legion-go-cgo-stdlib-cache`, which it locks with `flock` and removes, with its own copies of Zig and `zig-cc.sh`.
  It runs Zig on one CPU, because Zig names anonymous constants in the order its threads reach them.
  Under `linux-sandbox`, CI's strategy, each action has its own `/tmp`; under `processwrapper-sandbox` or `local`, `/tmp` is the host's, and builds from two output bases take turns on the lock; remote execution needs a writable `/tmp`.
  The action creates that directory with `mkdir -m 700`, without `-p`, so it stops when the path exists, a symbolic link included, and it opens the lock file for appending, so it truncates nothing; a host that sets `fs.protected_symlinks` and `fs.protected_regular` refuses the link another user would plant there in the first place.
  `flock` is advisory, so a program of the same user that does not take the lock could write into the directory while the action runs.
  The script runs `python3` and `flock` from `PATH` (`/usr/bin:/bin`), which are not declared inputs: changing them does not change the action's key, and a machine without them fails the action.
  It keeps only the Go entries that a second build used (from a moved `GOROOT`, with another `CC` path and `CGO_CFLAGS`, as a test builds); go sets a used entry's modification time only once that time is an hour old, so the action makes the first build's entries two hours old and keeps those the second build touched.

- `go_stdlib_cgo`'s action checks the seed it ships with that second build: it runs through a `-toolexec` wrapper that records each `compile`'s `-p` package and then runs the tool, reading a copy of the rewritten Zig seed at another cache path, and the action fails unless the build compiled exactly `cgo.test` and `runtime/cgo`, the two packages whose keys hold `CC`'s path and `CGO_CFLAGS`, and wrote no compiler_rt or UBSan file under the Zig cache's `o/`.
  Zig names an output directory after its key, so a rebuild writes the same name and a listing cannot see it; the check is on write times, and it allows the glibc stubs, which a seeded build rewrites in place (45 files in 30 directories on linux/amd64: `crt1.o`, `libc_nonshared.a`, the `*-2.3x.o` stubs and the `.so` stubs).
  Each time the action runs it prints one `GoCgoStdlibCache: check passed:` line per check to stderr: the packages the second build compiled, and how many of the files under Zig's `o/` it wrote; a run that finds no Zig output to check fails, so a check that saw nothing cannot read as a pass.
  It also writes those two lines to a declared output, `//bazel/tools:go_cgo_stdlib_check` (the `check` output group, `go_cgo_stdlib_cache_check.txt` in `bazel-bin/bazel/tools/`), so a run can read the verdict from a file rather than from Bazel's console; an action that fails leaves no such file.
  It keeps Zig's `b/`, `h/` and `o/`, and not the per-source ZIR (`z/`), which that check covers: the second build reads a copy of the seed as it ships.
  In each manifest entry without the metadata-only flag it zeroes the inode and modification time (the size stays), and it fails on a manifest it cannot parse, so the same key gives the same bytes in any exec root or output base; Zig hashes a file again when its stat differs from the entry's, and keeps the entry when the digest matches.
  The wrapper copies the Zig seed, links dereferenced and with `--reflink=auto`, into `$TEST_TMPDIR/zig-cache/global`, the global cache `zig-cc.sh` names, and makes the copy writable: Zig creates and rewrites manifests there, and a sandboxed test sees each file of a tree output as its own link to Bazel's read-only output.

- `zig_cache` seeds Zig's global cache as `go_stdlib_cgo` does, and gives go no seed: it sets `LEGION_ZIG_CACHE` to `//bazel/tools:go_cgo_stdlib_zig_cache`, and `tool_attributes` refuses it without `cc`.
  `bazel/tools/BUILD.bazel` makes that filegroup visible to the packages that read it, and a test in another package first widens that list.
  A cgo test whose go builds without `-trimpath` names `zig_cache` beside `go_stdlib`, as the dynamic fixture tests of `//packages/envoy/clitest` do.
  `go_stdlib_cgo`'s Go seed holds only `-trimpath` builds, which go keys apart, so such a build takes nothing from it.
  A pure-Go standard package has the same key with cgo on and off, so `go_stdlib`'s seed serves those packages to the cgo build.
  Without the Zig seed, the first external link of a clitest fixture built Zig's runtime libraries, and the build took 27 s instead of 10 s with `GOMAXPROCS=4`.

- `gofmt` declares `//bazel/tools:gofmt`, built from the source of the SDK `go.work` selects (`bazel/go/sdk_command.bzl`), which a formatting check runs in place of the runner's gofmt.
  Bazel shares the SDK's `packages.txt` across Go settings that do not affect the list (`patches/rules_go-sdk-package-list.patch`).
  The list comes from the SDK's source directories.
  Use `bazel test --config=ci --build_tests_only --test_tag_filters=envoy-gofmt //packages/envoy/...` to run Envoy's formatting checks, including its infrastructure module.
  Use `daemon-gofmt` with `//packages/daemon/...`, or `tools-gofmt` with `//tools/...`, for the other Go modules.

- `patch` and `tar` declare Ubuntu 24.04's tools from `bazel/deb/patch.lock.json` and `bazel/deb/tar.lock.json`.
  `bun_checkout` also declares `tar` to extract and archive the install.
  The Bun test macros declare `tar` when the runner filters the copied runfiles or extracts the install archive.
  If the test itself invokes `tar`, name it in `tools`.

  The `proof_sdk_offline` test has no network.
  A build action downloads the package archives that `bun.lock` names for the test's platform and checks each one against its SHA-512 there (`bazel/bun/npm-archives.ts fetch`).
  The test's installs take them from a registry on the loopback address (`npm-archives.ts serve`).

- `playwright_chromium` declares Playwright's Chromium for the Playwright of `bun.lock`, as `playwright install chromium` lays it out: Chrome for Testing, which `chromium.executablePath()` names, its headless shell, which Playwright launches for a headless page, and ffmpeg, which records a page's video, each at the revision that Playwright names.
  The module extension in `bazel/chromium.bzl` pins both Chromium archives and ffmpeg by SHA-256.
  Bazel fetches them from Playwright's download hosts or Chrome for Testing.
  The wrapper sets `PLAYWRIGHT_BROWSERS_PATH` to the repository's root, so Playwright launches the declared browser and downloads nothing.
  Bazel also fetches the Debian libraries and fonts in `bazel/chromium-runtime.lock.json` by SHA-256.
  The Chromium launchers use those runfiles without changing what other test processes load.
  Every browser launcher that `bazel/chromium.bzl` writes, Firefox's and WebKit's included, unsets `FONTCONFIG_PATH` and `FONTCONFIG_SYSROOT` and sets `FONTCONFIG_FILE` to its repository's own `fonts.conf`, so a caller's fontconfig variables reach no browser and the build machine's fonts draw no page.
  Its one exception is `LEGION_BROWSER_FONTCONFIG_FILE`: a test that draws without the declared fonts, such as the Inbox test that draws each thread type's mark in a browser with no font installed (`packages/dispatch/e2e/inbox-thread-type.e2e.ts`), names its own fontconfig file in that variable in the environment it launches the browser with, and the launcher gives the browser that file.
  The Dispatch browser tests launch that browser through one helper, `packages/dispatch/e2e/fontless.ts`.
  The name must be an absolute path to a readable file that is not empty; any other name is printed and stops the launcher with exit 2, because fontconfig given a missing, empty or relative name reads the machine's own configuration and fonts.
  The launcher does not parse the file, and fontconfig falls back the same way on one it cannot parse, so a test that names a file also checks what its browser draws, as that helper does with its probe word.
  `bazel/chromium_launcher_test.py` (`//bazel:chromium_launcher_test`) runs the launcher of that template with a stub binary and holds both readings.
  Fetching the repository needs no libraries or fonts from the build machine.
  To run Chromium, the machine still supplies Linux and its glibc loader and runtime.
  It has an x86_64 build alone, so a test that names it carries the `x86_64` tag; the Dispatch browser targets that run Playwright on the host through `bazel/bun/runner.sh` name it (`packages/dispatch/BUILD.bazel#_HOST_BROWSER_TOOLS`).

- `playwright_firefox` and `playwright_webkit` declare Playwright's Firefox and WebKit for the Playwright of `bun.lock`, as `playwright install firefox` and `playwright install webkit` lay them out, each with the ffmpeg that records a page's video, at the revisions that Playwright names.
  The `firefox` and `webkit` module extensions in `bazel/chromium.bzl` pin each archive by SHA-256, with the Debian libraries and fonts of `bazel/firefox-runtime.lock.json` and `bazel/webkit-runtime.lock.json`, as for `playwright_chromium`.
  Firefox's fonts lie inside its own directory, because its content sandbox refuses a page the repository's `runtime/usr/share/fonts`.
  Each lock holds the packages whose files the browser loaded or read in a traced launch that rendered text and a canvas, typed keys and recorded video.
  For a headless page Playwright's `pw_run.sh` runs WebKit's WPE MiniBrowser, whose own launcher script sets its library path; the repository makes that script keep the declared directories after its own.
  Each has an x86_64 build alone, so a test that names one carries the `x86_64` tag.

- `loopback_libpq` sets `LOOPBACK_LIBPQ` to the absolute runfile path of the locked PostgreSQL client library from `@postgresql`.
  It declares the library and its system-library digests, but not the command-line clients.
  A test that runs the PostgreSQL loopback guard names this tool, including when it does not run `psql`.
  This tool does not change `PATH`, `PGBIN` or `LD_LIBRARY_PATH`.

- `postgresql` declares the locked PostgreSQL 18 clients and matching libpq, including all unpacked package files and executable wrappers.
  `PGBIN` and `PATH` select those clients ahead of a runner's older installation.
  Their system-library prerequisite is Ubuntu 24.04 on Linux x86_64 or arm64; the repository resolves those clients' actual library closure, watches the resolved files, and declares their byte digests in `host-runtime.json`.

- `postgresql_server` declares the checksum-pinned PostgreSQL 18 server tree of `//bazel/postgres` (`bazel/postgres/extensions.bzl`: PostgreSQL 18.7 with pgvector and pg_textsearch merged in), for a test that starts its own server, as the launcher's `TestPGDisk` tests do.
  The wrapper puts the tree's `bin/` first on `PATH` and sets `PGBIN` to it, and the tree is in the test's data, so its files are inputs of the test's key.
  It, `postgresql` and `dispatch_script_postgres` each set `PGBIN`, so a target names one of them: `tool_attributes` refuses a target that names two.

- `dispatch_script_postgres` declares two server trees of `//bazel/postgres` for `aws_natslive_test`, which runs the bootstrap, the backup and the restore of `aws:Dispatch` as rendered.
  `PGBIN` names PostgreSQL 17 with pgvector and `pg_textsearch`, whose control files are trusted, because the test's master login, like Aurora's, is no superuser.
  `PGBIN16` names PostgreSQL 16, the server that the bootstrap must stop at.

- `python` sets `LEGION_TEST_PYTHON` to the absolute runfile path of `bin/python3` in the CPython 3.11 toolchain that rules_python registers by default, a python-build-standalone build whose digest rules_python pins (`python/versions.bzl` of rules_python 1.7.0), and declares that toolchain's standard library and shared library beside it.
  `bazel/tools/tools.MODULE.bazel` imports the toolchain's hub repository, `python_3_11`, which selects the build for the target platform; this repository adds no download of its own.
  It does not change `PATH`: a test passes the path to the program that needs a Python, as `TestUvCacheSharesNoInodeWithAVenv` in `//packages/daemon/internal/runtime/sandbox:sandbox_test` runs `uv venv --no-python-downloads --python "$LEGION_TEST_PYTHON"`, so uv finds no interpreter of the machine that runs the test.

- `source_tree` declares no file: the wrapper copies the target's declared files out of the runfiles' main tree, links dereferenced, into `$TEST_TMPDIR/checkout` and names it `LEGION_TEST_CHECKOUT`, which `testcheckout.Find` and `bazel/sh/checkout.sh` read in place of the live checkout, so a go command builds, lists or vets there what the target declares and nothing else.

- `source_tree_git` is `source_tree` with the tree made a git repository of one commit, with a fixed author, committer and date, for a test that stamps a build with the checkout's `HEAD` or reads its git status.

- `tmux` declares Ubuntu 24.04's tmux with the libevent, libutempter and libtinfo it links.
  `bazel/deb/tmux.lock.json` pins these packages, and `host-runtime.json` identifies the host libraries tmux loads.
  The wrapper puts its `bin/tmux`, which names those libraries, first on `PATH` and in `LEGION_TEST_TMUX`, the variable pi-envoy's tmux place test reads its tmux from; tmux publishes no binary of its own.

- `model_tools` sets `QUINT_HOME` to the runfiles directory containing the pinned Quint evaluator and Apalache.
  The `model_quint_home` target exposes `apalache/lib/apalache.jar` under Apalache's versioned directory as a Bazel symlink to the declared archive member, so the model checker reads it without a second copy.

The wrapper resolves `LEGION_TOOL_PATH`, `LEGION_TOOL_FILES` and `LEGION_TOOL_DIRS` from runfiles and puts the declared tools' directories first on `PATH`.
`with_tools_test` drops each tool-provided variable from the target's `env_inherit` so the caller's value cannot replace the declared runfile.
Tool declaration alone does not install or start a service.
With `--config=ci`, tests start with a fixed system `PATH` by default.
`bazel/sh/test-path.sh` shadows the names it lists when they resolve on the system path.
`bazel/sh/test-path.sh`, which runs every test, also exports `LEGION_ACTION_DEADLINE_MS`, about 1 s before Bazel's TERM: a Go test binary that rules_go builds cuts `-test.timeout` to the time left until it each time the flag is set, and the end of a test's budget (`LEGION_DEADLINE_END`) lies 4 s before it, rounded down to the second, where that comes before the end of a deadline's budget; an end that has passed stays passed ([What a test's deadline does when it passes](bazel-test-deadlines.md)).
Declare what a cacheable test reads as a Bazel input, and use test-owned services for servers it needs.
Connection addresses configure connections; they do not establish that a server belongs to the test.

The Go macros, `harness_test` and `with_tools_test` accept the per-target `cacheable` opt-out of the `external` that `no-sandbox` or `local` adds.
That opt-out never lifts `external` from a target tagged `requires-network`.
An opt-out requires declared inputs and target-owned services where the test uses services.
The job's server URLs and the directory of its Postgres's test connection budget (`bazel/go/services.bzl#JOB_URLS`) reach an `external` target without its own services: `go_test`, `go_test_part`, `harness_test`, `bun_test` and `bun_script_test` add them to its `env_inherit`.
A Go target tagged `no-test-services` takes none.
Neither `.bazelrc` nor a configuration's flags pass them to a test.
Bazel's action keys, not a test's duration or comparison of results, decide reuse.
An explicit `external` tag supplied on that target still wins; a part's opt-out is its own and is not inherited from the base target.

## Gazelle import order

The patch in `bazel/patches/gazelle-order-importpaths.patch` sorts Gazelle's resolved import map by repository name.
Gazelle already writes the generated files in that order, but `bazel-diff` also compares the repository attributes.
Without the patch, a change in insertion order alone would select unrelated Go targets.

## Go module proxy selection

The four non-pinned `go_module_proxy_repository` declarations (`@go_module_proxy`, `@go_module_proxy_served`, `@go_module_proxy_go_licenses` and `@go_module_proxy_graph`) take a finite source-set `kind` instead of main-repository target labels.
Repository setup writes only their generated `BUILD.bazel` files, while each generated `go_module_proxy` action still declares the exact manifests, checksum files and graph inputs it reads.
`pinned_go_module_proxy` keeps its source-label attributes because repository setup reads those files directly.

The selection step of both `.github/workflows/ci.yaml` and `.github/workflows/main-cache.yaml` (`.github/scripts/ci-steps/select-affected-targets.sh`) passes `--fineGrainedHashExternalRepos=@go_module_proxy,@go_module_proxy_served,@go_module_proxy_go_licenses,@go_module_proxy_graph` to both the base and head `bazel-diff generate-hashes` captures.
That option queries each named proxy repository's targets directly and matches repositories by complete apparent or mapped canonical name, so manifest edits inside or outside `//:go_work` (including the NATS fixture module) reach their actual proxy consumers without fanning out across sibling root repositories.
Other external repositories keep their existing hashing.
