"""Explicit tools for a test: with_tools_test(name, test, tools), tool_harness_test, tool_step_test.

with_tools_test makes the test `name`, an sh_test that runs with-tools.sh: the script resolves the
runfiles of the named tools (tool_attributes), then execs `test`, a wrapped executable, with this
target's args. The Go test macros use it around their inner Go binary or their checked/tagged
runner; deadline_test adds the outer deadline without another test target. With `services`,
deadline_test's service path starts the servers of bazel/go/services.bzl before the run, and
with-tools.sh runs as `<name>_run`, the test of the service_test. Tool packages and the
complete SDK are runfiles. Under --config=ci a test's PATH is one constant (.bazelrc), so a tool a
job step installs, or a copy the runner image has of a declared tool's program, reaches a test
whose result may be reused only as one of these declared tools; the PostgreSQL repository's
resolved-library manifest keys the host libraries its clients load.
tool_harness_test is harness_test's default runner (bazel/sh/harness.sh: a copy of the runfiles,
the harness run there), or with checkout its checkout runner (bazel/sh/checkout.sh), under
with-tools.sh, for a harness that runs tools. tool_step_test is step_test (bazel/sh/checkout.sh
running a job's step from the checkout) under with-tools.sh, for a step that runs tools.
with_tools_test also takes the images of a requires-docker test (bazel/sh/defs.bzl), which
with-tools.sh loads into the test's Docker before it runs the test, and race_memory_limit_kb, a
memory cap in kB: with-tools.sh then runs the test under race_memory.py, which fails the test when
the largest process of its tree passes the cap (race_memory_attributes).

Each tool is a declared input: a repository MODULE.bazel fetches and holds to a digest a file of
this repository pins (bazel/ci_tools.bzl), picked for the target platform's CPU by an alias of
bazel/tools/BUILD.bazel (linux_tool), or a program a build action of that file builds from such a
pinned source (gofmt, the commands built from their modules, the push recorder prepush_strace). A
tool's struct names what with-tools.sh does with it:
- path: labels whose directory goes first on PATH, so the declared tool, and no host program of
  its name, answers its name;
- files: variables set to the absolute path of a label's file (the variable a test reads its tool
  from, LEGION_TEST_OMP for Oh My Pi, and LEGION_TEST_OMP_ROW for the row of the release it holds);
- dirs: variables set to the absolute path of the directory of a label's file (PGBIN, QUINT_HOME);
- data: more runfiles the tool reads;
- env: fixed variables with-tools.sh acts on (source_tree's LEGION_SOURCE_TREE).
bun_checkout also holds //:bun_install_inputs and its publisher, //bazel/tools:bun-checkout.sh,
which with-tools.sh runs before the test and `bazel run //bazel/tools:publish_bun_checkout` runs
from a workflow step. The go tool also holds //:go_work, the workspace and module files its go
reads, and @go_module_proxy//:proxy, the modules those files name (bazel/go/module_proxy.bzl),
which with-tools.sh makes go's only module source: GOPROXY=file://<that tree>, GOSUMDB=off (the
tree's bytes are those go.sum pins), GOTOOLCHAIN=local, GOFLAGS=-modcacherw, and GOMODCACHE,
GOCACHE and GOPATH under the test's own $TEST_TMPDIR, so no module, toolchain or build-cache byte
comes from the runner.
"""

load("//bazel/sh:defs.bzl", "DOCKER_ENV", "IMAGE_TAG", "deadline_test", "docker_images_check", "job_url_inherit", "step_args", "test_tags")

TOOLS = {
    "actionlint": struct(path = ["//bazel/tools:actionlint"]),
    "bazel": struct(path = ["//bazel/tools:bazel"]),
    "bun": struct(path = ["@bun//:bun"]),
    # The publisher extracts the install and archives an existing one with tar: the declared tar,
    # first on PATH before with-tools.sh runs it.
    "bun_checkout": struct(
        path = ["@tar//:tar"],
        files = {
            "LEGION_BUN_CHECKOUT_INSTALL": "@bun_checkout//:install",
            "LEGION_BUN_CHECKOUT_TOOL": "//bazel/tools:bun-checkout.sh",
        },
        data = ["//:bun_install_inputs"],
    ),
    "changie": struct(path = ["//bazel/tools:changie"]),
    "claude": struct(path = ["//bazel/tools:claude"], files = {"LEGION_TEST_CLAUDE": "//bazel/tools:claude"}),
    # The programs gcp:ClusteredNatsHub's live tests run (packages/envoy/infra/gcp), each in its
    # own variable: the helm its provider renders the NATS chart with, the config reloader and
    # exporter releases chart 2.15.1 runs by default, and nats-server 2.15.4, the release the hub's
    # natsImage pins in place of the chart's default. The reloader is built from its pinned module
    # (//bazel/tools:nats_server_config_reloader), since nack publishes no binary.
    "clustered_hub": struct(files = {
        "CLUSTERED_HUB_EXPORTER": "//bazel/tools:prometheus_nats_exporter",
        "CLUSTERED_HUB_HELM": "//bazel/tools:helm",
        "CLUSTERED_HUB_NATS_SERVER": "//bazel/tools:nats_server_2_15_4",
        "CLUSTERED_HUB_RELOADER": "//bazel/tools:nats_server_config_reloader",
    }),
    "codex": struct(path = ["//bazel/tools:codex"], files = {"LEGION_TEST_CODEX": "//bazel/tools:codex"}),
    "crane": struct(path = ["//bazel/tools:crane"]),
    # Docker Compose: the release production's hosts install (packages/envoy/deploy/scripts), and
    # 2.12.2, the oldest release the deploy scripts support, each a plugin binary a test runs
    # straight.
    "docker_compose": struct(files = {"DOCKER_COMPOSE": "//bazel/tools:docker_compose"}),
    "docker_compose_2_12_2": struct(files = {"DOCKER_COMPOSE_2_12_2": "//bazel/tools:docker_compose_2_12_2"}),
    # The GitHub CLI release the gh rows of .github/ci-tools.yaml pin.
    "gh": struct(path = ["//bazel/tools:gh"]),
    "go": struct(
        path = ["//bazel/tools:go"],
        files = {"LEGION_GO_PROXY": "@go_module_proxy//:proxy"},
        data = ["//:go_work"],
    ),
    # The SDK's gofmt, built from the source of the SDK go.work selects (bazel/go/sdk_command.bzl).
    "gofmt": struct(path = ["//bazel/tools:gofmt"]),
    # go-licenses at the release bazel/tools/go-licenses-module/go.mod pins, built from its module
    # (//bazel/tools:go-licenses), in GO_LICENSES, which scripts/go-third-party-notices.sh runs in
    # place of building its own.
    "go_licenses": struct(files = {"GO_LICENSES": "//bazel/tools:go-licenses"}),
    # golangci-lint at the release bazel/tools/golangci-lint-module/go.mod pins, built from its module
    # (//bazel/tools:golangci-lint), first on PATH.
    "golangci_lint": struct(path = ["//bazel/tools:golangci-lint"]),
    "helm": struct(path = ["//bazel/tools:helm"]),
    "jj": struct(path = ["//bazel/tools:jj"]),
    "jq": struct(path = ["//bazel/tools:jq"]),
    # lean and lake of the toolchain lean-toolchain names, with its library beside them.
    "lean": struct(path = ["//bazel/tools:lean", "//bazel/tools:lake"], data = ["//bazel/tools:lean_toolchain"]),
    # The formal models' tools, as the models command reads them in place of running
    # .github/actions/install-model-tools (tools/models/internal/modeltools, declaredTools): Quint
    # first on PATH and in QUINT; QUINT_HOME, the evaluator and Apalache where Quint and the command
    # look for them (//bazel/tools:model_quint_home); JAVA_HOME, Temurin's runtime; and the rows
    # each was fetched by, whose versions the command reports and lays its paths out by. It sets
    # QUINT_HOME as the quint tool does, so tool_attributes refuses a target that names both.
    "model_tools": struct(
        path = ["//bazel/tools:quint"],
        files = {
            "APALACHE_ROW": "//bazel/tools:apalache_dist_row",
            "QUINT": "//bazel/tools:quint",
            "QUINT_EVALUATOR_ROW": "//bazel/tools:quint_evaluator_row",
            "QUINT_HOME": "//bazel/tools:model_quint_home",
            "QUINT_ROW": "//bazel/tools:quint_row",
        },
        dirs = {"JAVA_HOME": "//bazel/tools:temurin_jre"},
        data = ["//bazel/tools:temurin_jre_files"],
    ),
    # The nats-server releases a test starts by version, each in its own variable, since
    # every release answers to one program name.
    "nats_servers": struct(files = {
        "TESTNATS_SERVER_2_10_29": "//bazel/tools:nats_server_2_10_29",
        "TESTNATS_SERVER_2_15_4": "//bazel/tools:nats_server_2_15_4",
    }),
    # Node.js: bin/, which holds node, npm and npx, first on PATH, and the whole tree as runfiles.
    "node": struct(path = ["//bazel/tools:node"], data = ["//bazel/tools:node_tree"]),
    # LEGION_TEST_OMP_ROW: `<pin> <version> <digest>`, the release archive bin/omp was taken from,
    # which Bazel held to that digest (bazel/ci_tools.bzl pinned_release_archive); a test that needs
    # the binary's archive reads it here rather than from the repository's name (rig.sh
    # pinned_omp_sha256).
    "omp": struct(path = ["//bazel/tools:omp"], files = {
        "LEGION_TEST_OMP": "//bazel/tools:omp",
        "LEGION_TEST_OMP_ROW": "//bazel/tools:omp_row",
    }),
    # Ubuntu 24.04's patch (bazel/deb/packages.lock.json), in place of the runner image's.
    "patch": struct(path = ["@patch//:patch"]),
    # Playwright's Chromium for the Playwright of bun.lock, as `playwright install chromium` lays it
    # out (bazel/chromium.bzl): Chrome for Testing, its headless shell and ffmpeg.
    # PLAYWRIGHT_BROWSERS_PATH names the repository's root, so Playwright downloads nothing and
    # launches no host browser, and host-runtime.json, the digests of the host libraries and fonts
    # Chromium reads. The x86_64 build alone: a test that holds it is an x86_64 test.
    "playwright_chromium": struct(
        dirs = {"PLAYWRIGHT_BROWSERS_PATH": "@playwright_chromium_linux_amd64//:host-runtime.json"},
        data = ["@playwright_chromium_linux_amd64//:browsers"],
    ),
    "postgresql": struct(path = ["@postgresql//:psql"], dirs = {"PGBIN": "@postgresql//:psql"}),
    # The PostgreSQL 18 tree of //bazel/postgres (checksum-pinned, with pgvector and pg_textsearch
    # merged in): its bin/ first on PATH (postgres, initdb, pg_ctl, psql, pg_isready, pg_config) and
    # in PGBIN, the server directory packages/daemon/docker/legion-testpg takes. Each of it and
    # "postgresql" sets PGBIN, so tool_attributes refuses a target that names both.
    "postgresql_server": struct(
        path = ["//bazel/postgres:bin_postgres"],
        dirs = {"PGBIN": "//bazel/postgres:bin_postgres"},
        data = ["//bazel/postgres:postgres"],
    ),
    # The leak guard's push recorder in LEGION_PREPUSH_STRACE: strace 6.8 with upstream's
    # next_event correction, which //bazel/tools:prepush_strace builds with
    # .github/actions/install-strace/install.sh from the archive that directory's source.json pins.
    # The push rig runs it by that variable and never by name, so it puts nothing on PATH.
    "prepush_strace": struct(files = {"LEGION_PREPUSH_STRACE": "//bazel/tools:prepush_strace"}),
    "pulumi": struct(path = ["//bazel/tools:pulumi"]),
    # Pyflakes for the runner's python3: bazel/tools/pyflakes/pyflakes first on PATH, which runs
    # `python3 -m pyflakes` with LEGION_PYFLAKES, the repository's root, ahead on PYTHONPATH, so
    # actionlint's `pyflakes` reads the release its row pins and no host copy.
    "pyflakes": struct(
        path = ["//bazel/tools:pyflakes/pyflakes"],
        dirs = {"LEGION_PYFLAKES": "//bazel/tools:pyflakes_row"},
        data = ["@pyflakes//:pyflakes"],
    ),
    # PyYAML for the runner's python3: PYTHONPATH names the repository's root, which holds the
    # yaml package, so `import yaml` reads the release its row pins and no host copy.
    "pyyaml": struct(
        dirs = {"PYTHONPATH": "//bazel/tools:pyyaml_row"},
        data = ["@pyyaml//:yaml"],
    ),
    # quint on PATH, and QUINT_HOME, where Quint and modelreplay find its pinned evaluator at
    # rust-evaluator-v<version>/quint_evaluator, so Quint downloads nothing.
    "quint": struct(
        path = ["//bazel/tools:quint"],
        dirs = {"QUINT_HOME": "//bazel/tools:quint_home"},
        data = ["//bazel/tools:quint_evaluator"],
    ),
    "shellcheck": struct(path = ["//bazel/tools:shellcheck"]),
    # shfmt at the release bazel/tools/shfmt-module/go.mod pins, built from its module
    # (//bazel/tools:shfmt), on PATH and in SOURCE_SCAN_SHFMT, the parser
    # scripts/e2e/lib/source-scan.ts runs from there, held to the release of .github/ci-tools.yaml's
    # shfmt row, in place of fetching that release with .github/scripts/fetch-ci-tool.sh.
    "shfmt": struct(path = ["//bazel/tools:shfmt"], files = {"SOURCE_SCAN_SHFMT": "//bazel/tools:shfmt"}),
    # The target's declared files as a tree of real files: with-tools.sh copies the runfiles' main
    # tree, links dereferenced, into $TEST_TMPDIR/checkout and names it LEGION_TEST_CHECKOUT, which
    # testcheckout.Find and bazel/sh/checkout.sh read in place of the live checkout. A go command
    # (the go tool) builds, lists or vets there what the target declares and nothing else, inside
    # the sandbox: go:embed takes the copies, which are files, not links, and a source file the
    # target does not declare is absent there, so the test fails rather than reading it.
    "source_tree": struct(env = {"LEGION_SOURCE_TREE": "1"}),
    # source_tree, the tree made a git repository of one commit (fixed author and date), for a test
    # that stamps a build with the checkout's HEAD or reads its git status.
    "source_tree_git": struct(env = {"LEGION_SOURCE_TREE": "git"}),
    "squawk": struct(path = ["//bazel/tools:squawk"]),
    # Ubuntu 24.04's tar (bazel/deb/packages.lock.json), in place of the runner image's.
    "tar": struct(path = ["@tar//:tar"]),
    # Ubuntu 24.04's tmux with the libevent and libutempter it links (bazel/deb, the tmux package):
    # its wrapper's directory first on PATH, so `tmux` answers with the pinned build, whose host
    # libraries the repository's host-runtime.json keys, and in LEGION_TEST_TMUX, the variable
    # pi-envoy's tmux place test reads the tmux it runs from.
    "tmux": struct(path = ["@tmux//:tmux"], files = {"LEGION_TEST_TMUX": "@tmux//:tmux"}),
    # The uv the worker image ships, pinned by its Dockerfile's ARG UV_VERSION and ARG UV_SHA256
    # (.github/ci-tools.yaml's uv row), which the cache-inode proof of internal/runtime/sandbox
    # runs: on PATH and in LEGION_TEST_UV, the variable that test reads it from (testbin.UV).
    "uv": struct(path = ["//bazel/tools:uv"], files = {"LEGION_TEST_UV": "//bazel/tools:uv"}),
    # The watchman the worker image ships as jj's filesystem monitor, pinned by its Dockerfile's
    # ARG WATCHMAN_TOOL and ARG WATCHMAN_SHA256 (.github/ci-tools.yaml's watchman rows): on PATH,
    # so a test that starts a watchman, or runs a jj that asks for one, runs that binary.
    "watchman": struct(path = ["//bazel/tools:watchman"]),
    # The yq release the yq rows of .github/ci-tools.yaml pin.
    "yq": struct(path = ["//bazel/tools:yq"]),
}

_LINUX_AMD64 = "@rules_go//go/platform:linux_amd64"
_LINUX_ARM64 = "@rules_go//go/platform:linux_arm64"

def linux_tool(name, repository, target, arm64 = True, row = True):
    """`name`, the target `target` of the repository `repository`_linux_amd64 or _linux_arm64, for
    the target platform's CPU. A host other than Linux resolves it only for analysis: a test that
    runs it is not built there. Without an arm64 build (arm64 = False) it is compatible with
    x86_64 alone, so a test that holds it is skipped on an arm64 platform rather than run on a
    binary the machine cannot execute; such a test also carries the x86_64 tag, which is what sends
    it to an x86_64 leg of CI (.github/scripts/ci-targets). With row, `name`_row is that
    repository's ci_tools_row.txt, the line naming the release it holds (bazel/ci_tools.bzl)."""
    for suffix, wanted in [("", target)] + ([("_row", "ci_tools_row.txt")] if row else []):
        amd64 = "@%s_linux_amd64//:%s" % (repository, wanted)
        if not arm64:
            native.filegroup(
                name = name + suffix,
                srcs = [amd64],
                target_compatible_with = ["@platforms//cpu:x86_64"],
                visibility = ["//visibility:public"],
            )
            continue
        native.alias(
            name = name + suffix,
            actual = select({
                _LINUX_AMD64: amd64,
                _LINUX_ARM64: "@%s_linux_arm64//:%s" % (repository, wanted),
                "//conditions:default": amd64,
            }),
            visibility = ["//visibility:public"],
        )

def tool_attributes(tools):
    """Returns the data and env with which with-tools.sh runs the named tools. Two named tools
    that set one variable (PGBIN, which postgresql and postgresql_server both set) are refused:
    the later would silently win, and both bin/ directories would be on PATH."""
    data = []
    path = []
    files = {}
    dirs = {}
    fixed = {}
    owners = {}
    for name in tools:
        tool = TOOLS.get(name)
        if tool == None:
            fail("no tool %s: choose from %s" % (name, ", ".join(sorted(TOOLS.keys()))))
        for variable in sorted(getattr(tool, "files", {}).keys()) + sorted(getattr(tool, "dirs", {}).keys()):
            if variable in owners and owners[variable] != name:
                fail("tools %s and %s both set %s: name one of them" % (owners[variable], name, variable))
            owners[variable] = name
        path.extend(getattr(tool, "path", []))
        files.update(getattr(tool, "files", {}))
        dirs.update(getattr(tool, "dirs", {}))
        data.extend(getattr(tool, "data", []))
        fixed.update(getattr(tool, "env", {}))
    env = dict(fixed)
    if path:
        env["LEGION_TOOL_PATH"] = " ".join(["$(rlocationpath %s)" % label for label in path])
    for variable, label in files.items():
        env[variable] = "$(rlocationpath %s)" % label
    if files:
        env["LEGION_TOOL_FILES"] = " ".join(sorted(files.keys()))
    for variable, label in dirs.items():
        env[variable] = "$(rlocationpath %s)" % label
    if dirs:
        env["LEGION_TOOL_DIRS"] = " ".join(sorted(dirs.keys()))
    data.extend(path + files.values() + dirs.values())
    return struct(data = {native.package_relative_label(label): label for label in data}.values(), env = env)

def merge_data(data, extra):
    """Returns data plus labels from extra not already present, keyed by canonical label."""
    seen = {native.package_relative_label(label): True for label in data}
    merged = list(data)
    for label in extra:
        key = native.package_relative_label(label)
        if key not in seen:
            seen[key] = True
            merged.append(label)
    return merged

# The sampler of a target's memory cap, which with-tools.sh runs the wrapped test under.
_RACE_MEMORY = "//bazel/tools:race_memory.py"

def race_memory_attributes(limit_kb):
    """The data and env with which with-tools.sh runs a test under race_memory.py with the cap
    limit_kb, in kB: the test fails when the largest process of its tree passes it, also when
    every test passed. None gives none. The cap is in the test's env, so its key."""
    if limit_kb == None:
        return struct(data = [], env = {})
    if type(limit_kb) != "int" or limit_kb <= 0:
        fail("race_memory_limit_kb %r: a memory cap is a whole number of kB above 0" % (limit_kb,))
    return struct(
        data = [_RACE_MEMORY],
        env = {
            "LEGION_RACE_MEMORY": "$(rlocationpath %s)" % _RACE_MEMORY,
            "RACE_MEM_LIMIT_KB": str(limit_kb),
        },
    )

# The script that starts the Docker a requires-docker test gets and closes the network around it
# (bazel/sh/defs.bzl), which setup-bazel runs before the tests; a test that names images holds it,
# so a change to the rules or to the daemon's settings reruns every such test, the canary of that
# contract among them.
_TEST_DOCKER = "//.github/actions/setup-bazel:test-docker.sh"

def with_tools_test(name, test, tools, env = {}, tags = [], cacheable = False, deadline = None, data = [], images = [], race_memory_limit_kb = None, **kwargs):
    """The public test name: with-tools.sh resolves the tools' runfiles and execs test, the label
    of the wrapped executable, with this target's args. test can be an inner test or the script
    that runs it and checks its output. The wrapped test's own env and args are not read; this
    public test carries them and its data. data also holds labels named by this target's args or
    env through $(rlocationpath), which Bazel expands only for labels in its own data. With a
    deadline, deadline_test puts the complete run, tool setup and checks included, under
    deadline.sh without creating another selectable test. services, among kwargs, go to
    deadline_test too: the servers start before with-tools.sh runs, and the deadline bounds their
    startup and cleanup. env_inherit names none of the variables the tools set: Bazel gives an
    inherited variable the client's value over env when the client sets it, so a tool variable a
    target inherits from its base (daemon_test's LEGION_TEST_OMP) would name the client's host path
    where with-tools.sh reads a runfile.

    images, the oci_load targets (bazel/images) of a requires-docker test, which with-tools.sh runs
    before the test, each loading its image into the test's Docker; the test inherits DOCKER_ENV
    and runs with Testcontainers' reaper off (TESTCONTAINERS_RYUK_DISABLED, its documented
    setting), as nothing outlives a test target but what it started, and the reaper's own image
    would be one more pull. Its data also holds _TEST_DOCKER, so the rules that close its network
    and the daemon's settings are in its key.

    race_memory_limit_kb, a memory cap in kB, runs test under race_memory.py
    (race_memory_attributes)."""
    docker_images_check("with_tools_test " + name, tags, images, env = env)
    if not tools and not images and race_memory_limit_kb == None:
        fail("with_tools_test %s: no tools, no images and no memory cap; make the test %s the target" % (name, test))
    declared = tool_attributes(tools)
    capped = race_memory_attributes(race_memory_limit_kb)
    test_env = dict(env)
    test_env.update(declared.env)
    test_env.update(capped.env)
    test_env["LEGION_WRAPPED_TEST"] = "$(rlocationpath %s)" % test
    if "env_inherit" in kwargs:
        kwargs["env_inherit"] = [variable for variable in kwargs["env_inherit"] or [] if variable not in declared.env]
    if images:
        test_env["LEGION_TEST_IMAGES"] = " ".join(["$(rlocationpath %s)" % image for image in images])
        test_env["TESTCONTAINERS_RYUK_DISABLED"] = "true"
        inherited = list(kwargs.pop("env_inherit", None) or [])
        kwargs["env_inherit"] = inherited + [variable for variable in DOCKER_ENV if variable not in inherited]
        # One IMAGE_TAG tag for each image, so a part of this test starts the same ones.
        tags = list(tags or []) + [IMAGE_TAG + str(native.package_relative_label(image)) for image in images]
    deadline_test(
        name = name,
        src = "//bazel/tools:with-tools.sh",
        deadline = deadline,
        data = merge_data(merge_data(merge_data([test], data), declared.data + capped.data), images + ([_TEST_DOCKER] if images else [])),
        env = test_env,
        tags = tags,
        cacheable = cacheable,
        **kwargs
    )

def tool_harness_test(name, src, tools = [], data = [], args = [], tags = [], cacheable = False, checkout = False, parts = None, deadline_variable = None, **kwargs):
    """A shell harness that runs tools: harness_test's default runner, //bazel/sh:harness.sh (the
    runfiles' main tree copied into real files, the harness run there by its own path), or with
    checkout its checkout runner, //bazel/sh:checkout.sh, under with-tools.sh, which puts the
    tools first on PATH and sets their variables before the run.
    src is a file of this package, or a label of another package, which with-tools.sh runs itself
    from the runfiles tree. checkout runs the checkout's copy of a file of this package from the
    checkout's root, with the tag no-sandbox. data names every file the harness reads; args are its
    arguments. parts and deadline_variable are harness_test's: the flag that makes src list its
    parts, each run as one call of src over the target's shard_count shards, and the variable each
    part reads its deadline from. A tool's own repository is not copied: harness.sh copies the main
    tree alone. A requires-docker harness names its images (with_tools_test), with tools = [] where
    it runs no tool."""
    if checkout and parts:
        fail("%s: checkout and parts are two runners; a harness takes one" % name)
    if checkout and "no-sandbox" not in tags:
        fail("%s: a harness run in the checkout reads outside its runfiles, so it takes the tag no-sandbox" % name)
    if deadline_variable and not parts:
        fail("%s: deadline_variable is a part's, so it takes parts" % name)
    if src.startswith("//"):
        if checkout or parts:
            fail("%s: checkout and parts take src as a file of this package" % name)
        test, runner_args, runner_data = src, [], [src]
    else:
        if parts and args:
            fail("%s: a harness run in parts takes no argument but its part" % name)
        package = native.package_name()
        path = package + "/" + src if package else src
        runner_args = (["--parts", parts] if parts else []) + (["--deadline", deadline_variable] if deadline_variable else [])
        test = "//bazel/sh:checkout.sh" if checkout else "//bazel/sh:harness.sh"
        runner_args, runner_data = runner_args + [path], [src]
    with_tools_test(
        name = name,
        test = test,
        tools = tools,
        args = runner_args + args,
        data = runner_data + data + ["//:bazel_pins"],
        env_inherit = job_url_inherit(kwargs.pop("env_inherit", None), test_tags(tags, cacheable = cacheable)),
        tags = tags,
        cacheable = cacheable,
        **kwargs
    )

def tool_step_test(name, command, tools, directory = ".", data = [], tags = [], cacheable = False, **kwargs):
    """A job's step that runs tools: step_test (bazel/sh/defs.bzl), the step's command run by
    //bazel/sh:checkout.sh from the checkout outside the sandbox, under with-tools.sh, which puts
    the tools first on PATH and sets their variables before the step. command, directory, data,
    tags and cacheable are step_test's, and tags must hold no-sandbox; deadline, among kwargs,
    bounds the whole run (with_tools_test)."""
    if "no-sandbox" not in tags:
        fail("%s: a step run in the checkout reads outside its runfiles, so it takes the tag no-sandbox" % name)
    with_tools_test(
        name = name,
        test = "//bazel/sh:checkout.sh",
        tools = tools,
        args = step_args(command, directory),
        data = data + ["//:bazel_pins"],
        env_inherit = job_url_inherit(kwargs.pop("env_inherit", None), test_tags(tags, cacheable = cacheable)),
        tags = tags,
        cacheable = cacheable,
        **kwargs
    )

def _go_sdk_tool_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    if sdk.license == None:
        fail("go_sdk_tool: the Go SDK names no LICENSE (patches/rules_go-sdk-license.patch)")
    files = depset([sdk.go, sdk.root_file, sdk.package_list, sdk.license], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers])
    return [DefaultInfo(files = depset([sdk.go]), runfiles = ctx.runfiles(transitive_files = files))]

go_sdk_tool = rule(
    implementation = _go_sdk_tool_impl,
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The go command and complete SDK selected by go.work, its LICENSE among them " +
          "(GOROOT/LICENSE, which a license notice copies), as test runfiles.",
)
