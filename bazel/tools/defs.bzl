"""Explicit tools for a test: with_tools_test(name, test, tools), tool_harness_test, tool_step_test.

with_tools_test makes the test `name`, an sh_test that runs with-tools.sh: the script resolves the
runfiles of the named tools (tool_attributes), then execs `test`, a wrapped executable, with this
target's args. The Go test macros use it around their inner Go binary or their checked/tagged
runner; deadline_test adds the outer deadline without another test target. With `services`,
deadline_test's service path starts the servers of bazel/go/services.bzl before the run, and
with-tools.sh runs as `<name>_run`, the test of the service_test. Tool packages and the
complete SDK are runfiles. Host runtime bytes are keyed by LEGION_RUNNER_TOOLS and the PostgreSQL
repository's resolved-library manifest.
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
bazel/tools/BUILD.bazel (linux_tool). A tool's struct names what with-tools.sh does with it:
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
    "bun_checkout": struct(
        files = {
            "LEGION_BUN_CHECKOUT_INSTALL": "@bun_checkout//:install",
            "LEGION_BUN_CHECKOUT_TOOL": "//bazel/tools:bun-checkout.sh",
        },
        data = ["//:bun_install_inputs"],
    ),
    # Declares the same publisher and install, but leaves publication to the test that uses it.
    "bun_checkout_lazy": struct(
        files = {
            "LEGION_LAZY_BUN_CHECKOUT_INSTALL": "@bun_checkout//:install",
            "LEGION_LAZY_BUN_CHECKOUT_TOOL": "//bazel/tools:bun-checkout.sh",
        },
        data = ["//:bun_install_inputs"],
    ),
    # A test's Go subprocess runs cgo with this compiler and its own headers and runtime.
    "cc": struct(
        files = {
            "CC": "//bazel/tools:zig-cc.sh",
            "LEGION_ZIG": "//bazel/tools:zig",
        },
        data = ["//bazel/tools:zig_lib"],
        env = {"CGO_ENABLED": "1"},
    ),
    "changie": struct(path = ["//bazel/tools:changie"]),
    "claude": struct(path = ["//bazel/tools:claude"], files = {"LEGION_TEST_CLAUDE": "//bazel/tools:claude"}),
    # The programs the clustered NATS hub live tests start, each from its Bazel runfile.
    "clustered_hub": struct(files = {
        "CLUSTERED_HUB_EXPORTER": "//bazel/tools:prometheus_nats_exporter",
        "CLUSTERED_HUB_HELM": "//bazel/tools:helm",
        "CLUSTERED_HUB_NATS_SERVER": "//bazel/tools:nats_server_2_15_4",
        "CLUSTERED_HUB_RELOADER": "//bazel/tools:nats_server_config_reloader",
    }),
    "codex": struct(path = ["//bazel/tools:codex"], files = {"LEGION_TEST_CODEX": "//bazel/tools:codex"}),
    "conftest": struct(path = ["//bazel/tools:conftest"]),
    "crane": struct(path = ["//bazel/tools:crane"]),
    # Docker Compose 2.12.2, the oldest release the deploy scripts support, as a plugin binary a
    # test hands docker itself.
    "docker_compose_2_12_2": struct(files = {"DOCKER_COMPOSE_2_12_2": "//bazel/tools:docker_compose_2_12_2"}),
    "docker_compose_2_40_3": struct(files = {"DOCKER_COMPOSE_2_40_3": "//bazel/tools:docker_compose_2_40_3"}),
    "envoy_stack": struct(files = {"LEGION_ENVOY_STACK_BIN": "//packages/envoy:envoy_stack_binaries"}),
    # The gh the worker image ships, pinned by its Dockerfile's ARG GH_TOOL and ARG GH_SHA256
    # (.github/ci-tools.yaml's gh row), which the stand-in GitHub's tests and the answer proof run:
    # on PATH and in LEGION_TEST_GH, the variable those tests read it from (testbin.GH).
    "gh": struct(path = ["//bazel/tools:gh"], files = {"LEGION_TEST_GH": "//bazel/tools:gh"}),
    "git": struct(
        path = ["//bazel/tools:git"],
        files = {"LEGION_TEST_GIT": "//bazel/tools:git"},
    ),
    "go": struct(
        path = ["//bazel/tools:go"],
        files = {"LEGION_GO_PROXY": "@go_module_proxy//:proxy"},
        data = ["//:go_work"],
    ),
    # The go tool with @go_module_proxy_graph//:proxy as its one module source in place of
    # @go_module_proxy's: every module of each build list, and the go.mod of each version their
    # graphs name (bazel/go/module_proxy.bzl's graph), for the check that downloads them all
    # (//bazel/go:check_go_work_sum). It and go both set LEGION_GO_PROXY: a target names one.
    "go_module_graph": struct(
        path = ["//bazel/tools:go"],
        files = {"LEGION_GO_PROXY": "@go_module_proxy_graph//:proxy"},
        data = ["//:go_work"],
    ),
    # The SDK's gofmt, built from the source of the SDK go.work selects (bazel/go/sdk_command.bzl).
    "gofmt": struct(path = ["//bazel/tools:gofmt"]),
    "helm": struct(path = ["//bazel/tools:helm"]),
    "jj": struct(path = ["//bazel/tools:jj"]),
    "jq": struct(path = ["//bazel/tools:jq"]),
    # lean and lake of the toolchain lean-toolchain names, with its library beside them.
    "lean": struct(path = ["//bazel/tools:lean", "//bazel/tools:lake"], data = ["//bazel/tools:lean_toolchain"]),
    # The nats-server versions a test starts, each in its own variable, since every release
    # answers to one program name: 2.15.4 is the server the Go modules link (the nats-server fork's
    # release, built from source), 2.10.29 the upstream release.
    "nats_servers": struct(files = {
        "TESTNATS_SERVER_2_10_29": "//bazel/tools:nats_server_2_10_29",
        "TESTNATS_SERVER_2_15_4": "//bazel/tools:nats_server_2_15_4",
    }),
    # LEGION_TEST_OMP_ROW: `<pin> <version> <digest>`, the release archive bin/omp was taken from,
    # which Bazel held to that digest (bazel/ci_tools.bzl pinned_release_archive); a test that needs
    # the binary's archive reads it here rather than from the repository's name (rig.sh
    # pinned_omp_sha256).
    "omp": struct(path = ["//bazel/tools:omp"], files = {
        "LEGION_TEST_OMP": "//bazel/tools:omp",
        "LEGION_TEST_OMP_ROW": "//bazel/tools:omp_row",
    }),
    # Playwright's pinned Chromium, headless shell and ffmpeg, with Debian libraries and fonts.
    # Each launcher supplies its own library path, so checking the host before launch would
    # reject working runfiles. The x86_64 build alone: a test that holds it is an x86_64 test.
    "playwright_chromium": struct(
        dirs = {"PLAYWRIGHT_BROWSERS_PATH": "@playwright_chromium_linux_amd64//:fonts.conf"},
        data = ["@playwright_chromium_linux_amd64//:browsers"],
        env = {"PLAYWRIGHT_SKIP_VALIDATE_HOST_REQUIREMENTS": "1"},
    ),
    # Playwright's pinned Firefox and ffmpeg, with Debian libraries and fonts, as playwright_chromium.
    "playwright_firefox": struct(
        dirs = {"PLAYWRIGHT_BROWSERS_PATH": "@playwright_firefox_linux_amd64//:fonts.conf"},
        data = ["@playwright_firefox_linux_amd64//:browsers"],
        env = {"PLAYWRIGHT_SKIP_VALIDATE_HOST_REQUIREMENTS": "1"},
    ),
    # Playwright's pinned WebKit and ffmpeg, with Debian libraries and fonts, as playwright_chromium.
    "playwright_webkit": struct(
        dirs = {"PLAYWRIGHT_BROWSERS_PATH": "@playwright_webkit_linux_amd64//:fonts.conf"},
        data = ["@playwright_webkit_linux_amd64//:browsers"],
        env = {"PLAYWRIGHT_SKIP_VALIDATE_HOST_REQUIREMENTS": "1"},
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
    "prepush_strace": struct(files = {"LEGION_PREPUSH_STRACE": "//bazel/tools:prepush_strace"}),
    "pulumi": struct(path = ["//bazel/tools:pulumi"]),
    # PyYAML for the runner's python3: PYTHONPATH names the repository's root, which holds the
    # yaml package, so `import yaml` reads the release its row pins and no host copy.
    "pyyaml": struct(
        dirs = {"PYTHONPATH": "//bazel/tools:pyyaml_row"},
        data = ["@pyyaml//:yaml"],
    ),
    # The formal model runner also needs Apalache and Java. It takes their versions from the rows.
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
    # Quint and its evaluator, with their version rows declared as runfiles.
    "quint": struct(
        path = ["//bazel/tools:quint"],
        files = {
            "QUINT_EVALUATOR_ROW": "//bazel/tools:quint_evaluator_row",
            "QUINT_ROW": "//bazel/tools:quint_row",
        },
        dirs = {"QUINT_HOME": "//bazel/tools:quint_home"},
        data = ["//bazel/tools:quint_evaluator"],
    ),
    "ryl": struct(path = ["//bazel/tools:ryl"]),
    "shellcheck": struct(path = ["//bazel/tools:shellcheck"]),
    # shfmt, the parser of scripts/e2e/lib/source-scan.ts, in LEGION_TEST_SHFMT, the variable the
    # scan reads it from in place of fetching the release with .github/scripts/fetch-ci-tool.sh.
    "shfmt": struct(files = {"LEGION_TEST_SHFMT": "//bazel/tools:shfmt"}),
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
    # Every file of the tree made a git repository whose index holds the paths the checkout's git
    # index tracks, with their modes (//:tracked_tree, bazel/tracked_tree.bzl), which with-tools.sh
    # names LEGION_TEST_CHECKOUT, so bazel/sh/checkout.sh runs the test there, in place: git
    # ls-files, git grep and an attribute pathspec read there what they read in the checkout, a
    # file git does not track is untracked, and the tree is read-only. One action makes the tree
    # for every test that holds it. For a check over every file git tracks; it fails before the test
    # where the tree holds a link or lacks a tracked file (bazel/tools/tracked-tree.sh check).
    "source_tree_tracked": struct(
        env = {"LEGION_SOURCE_TREE": "tracked"},
        files = {
            "LEGION_TRACKED_TREE": "//:tracked_tree",
            "LEGION_TRACKED_TREE_TOOL": "//bazel/tools:tracked-tree.sh",
        },
    ),
    "sqruff": struct(path = ["//bazel/tools:sqruff"]),
    "squawk": struct(path = ["//bazel/tools:squawk"]),
    # Ubuntu 24.04's tmux and the pinned libraries its wrapper loads (bazel/deb).
    # The wrapper comes first on PATH and LEGION_TEST_TMUX names that same runfile.
    "tmux": struct(path = ["@tmux//:tmux"], files = {"LEGION_TEST_TMUX": "@tmux//:tmux"}),
    # The uv the worker image ships, pinned by its Dockerfile's ARG UV_VERSION and ARG UV_SHA256
    # (.github/ci-tools.yaml's uv row), which the cache-inode proof of internal/runtime/sandbox
    # runs: on PATH and in LEGION_TEST_UV, the variable that test reads it from (testbin.UV).
    "uv": struct(path = ["//bazel/tools:uv"], files = {"LEGION_TEST_UV": "//bazel/tools:uv"}),
    # The watchman the worker image ships as jj's filesystem monitor, pinned by its Dockerfile's
    # ARG WATCHMAN_TOOL and ARG WATCHMAN_SHA256 (.github/ci-tools.yaml's watchman rows): on PATH,
    # so a test that starts a watchman, or runs a jj that asks for one, runs that binary.
    "watchman": struct(path = ["//bazel/tools:watchman"]),
    "zsh": struct(files = {"LEGION_TEST_ZSH": "@zsh//:zsh"}),
}

_LINUX_AMD64 = "@rules_go//go/platform:linux_amd64"
_LINUX_ARM64 = "@rules_go//go/platform:linux_arm64"

def linux_tool(name, repository, target, arm64 = True, row = True, macos = False):
    """Select the binary and, by default, its ci_tools_row.txt for the target OS and CPU.

    macos adds the _darwin_amd64 and _darwin_arm64 repositories. Other non-Linux hosts
    still resolve the Linux x86_64 repository for analysis only. Without an arm64 build,
    the target is compatible with x86_64 only and its tests carry the x86_64 CI tag.
    """
    if macos and not arm64:
        fail("macos requires both CPU builds for %s" % name)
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
        choices = {
            _LINUX_AMD64: amd64,
            _LINUX_ARM64: "@%s_linux_arm64//:%s" % (repository, wanted),
            "//conditions:default": amd64,
        }
        if macos:
            choices.update({
                "@rules_go//go/platform:darwin_amd64": "@%s_darwin_amd64//:%s" % (repository, wanted),
                "@rules_go//go/platform:darwin_arm64": "@%s_darwin_arm64//:%s" % (repository, wanted),
            })
        native.alias(
            name = name + suffix,
            actual = select(choices),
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

def image_attributes(images):
    """The env, inherited variables, data and tags with which with-tools.sh loads images, the
    oci_load targets (bazel/images) of a requires-docker test, before the test runs: with_tools_test's
    public test takes them, and so does the runner of a Go test's service owner (bazel/go/defs.bzl),
    which runs with-tools.sh after svcinit has started the servers. The test inherits DOCKER_ENV and
    runs with Testcontainers' reaper off (TESTCONTAINERS_RYUK_DISABLED, its documented setting), as
    nothing outlives a test target but what it started, and the reaper's own image would be one more
    pull. The data holds each loader and _TEST_DOCKER, so the rules that close the test's network
    and the daemon's settings are in its key, and the tags one IMAGE_TAG tag for each image, so a
    part of the test starts the same ones. images are relative to the calling package."""
    if not images:
        return struct(env = {}, env_inherit = [], data = [], tags = [])
    return struct(
        env = {
            "LEGION_TEST_IMAGES": " ".join(["$(rlocationpath %s)" % image for image in images]),
            "TESTCONTAINERS_RYUK_DISABLED": "true",
        },
        env_inherit = DOCKER_ENV,
        data = images + [_TEST_DOCKER],
        tags = [IMAGE_TAG + str(native.package_relative_label(image)) for image in images],
    )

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
    target inherits from its base (LEGION_TEST_OMP, for one) would name the client's host path
    where with-tools.sh reads a runfile.

    images, the oci_load targets (bazel/images) of a requires-docker test, which with-tools.sh runs
    before the test, each loading its image into the test's Docker, with image_attributes' env,
    inherited variables, data and tags. With services, the servers start first, as for tools, and
    the owner runs in the runner's network namespace (bazel/go/services.bzl's service_test_tags).

    race_memory_limit_kb, a memory cap in kB, runs test under race_memory.py
    (race_memory_attributes)."""
    docker_images_check("with_tools_test " + name, tags, images, env = env)
    if not tools and not images and race_memory_limit_kb == None:
        fail("with_tools_test %s: no tools, no images and no memory cap; make the test %s the target" % (name, test))
    declared = tool_attributes(tools)
    capped = race_memory_attributes(race_memory_limit_kb)
    loaded = image_attributes(images)
    test_env = dict(env)
    test_env.update(declared.env)
    test_env.update(capped.env)
    test_env.update(loaded.env)
    test_env["LEGION_WRAPPED_TEST"] = "$(rlocationpath %s)" % test
    if "env_inherit" in kwargs:
        kwargs["env_inherit"] = [variable for variable in kwargs["env_inherit"] or [] if variable not in declared.env]
    if images:
        inherited = list(kwargs.pop("env_inherit", None) or [])
        kwargs["env_inherit"] = inherited + [variable for variable in loaded.env_inherit if variable not in inherited]
        tags = list(tags or []) + loaded.tags
    deadline_test(
        name = name,
        src = "//bazel/tools:with-tools.sh",
        deadline = deadline,
        data = merge_data(merge_data(merge_data([test], data), declared.data + capped.data), loaded.data),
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
    src is a file of this package; data, every file it reads; args, its arguments. checkout,
    parts and deadline_variable are harness_test's: run the checkout's copy of src from the
    checkout's root (//bazel/sh:checkout.sh, with the tag no-sandbox), or, with a source_tree
    tool, from the tree of the declared files that with-tools.sh makes, in the sandbox; the flag
    that makes src list its parts, each one call of src; and the variable each part reads its
    deadline from. A tool's own repository is not copied: harness.sh copies the main tree alone. A
    requires-docker harness names its images (with_tools_test), with tools = [] where it runs no
    tool."""
    if checkout and parts:
        fail("%s: checkout and parts are two runners; a harness takes one" % name)
    if checkout and "no-sandbox" not in tags and not [tool for tool in tools if tool.startswith("source_tree")]:
        fail("%s: a harness run in the checkout reads outside its runfiles, so it takes the tag no-sandbox, or a source_tree tool to run in the tree of its declared files" % name)
    if deadline_variable and not parts:
        fail("%s: deadline_variable is a part's, so it takes parts" % name)
    if parts and args:
        fail("%s: a harness run in parts takes no argument but its part" % name)
    package = native.package_name()
    runner_args = (["--parts", parts] if parts else []) + (["--deadline", deadline_variable] if deadline_variable else [])
    with_tools_test(
        name = name,
        test = "//bazel/sh:checkout.sh" if checkout else "//bazel/sh:harness.sh",
        tools = tools,
        args = runner_args + [package + "/" + src if package else src] + args,
        data = [src] + data + ["//:bazel_pins"],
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
    if getattr(sdk, "test_srcs", None) == None:
        fail("go_sdk_tool: the Go SDK names no test_srcs, the files of its src/ that srcs leaves out (patches/rules_go-sdk-test-srcs.patch)")
    files = depset([sdk.go, sdk.root_file, sdk.package_list], transitive = [sdk.tools, sdk.srcs, sdk.test_srcs, sdk.libs, sdk.headers])
    return [DefaultInfo(files = depset([sdk.go]), runfiles = ctx.runfiles(transitive_files = files))]

go_sdk_tool = rule(
    implementation = _go_sdk_tool_impl,
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The go command and complete SDK selected by go.work, as test runfiles: every file of " +
          "the SDK's src/ outside testdata, the _test.go files that go opens in each package it " +
          "loads among them.",
)
