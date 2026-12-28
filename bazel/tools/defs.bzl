"""Explicit tools for a test: with_tools_test(name, test, tools), tool_harness_test, tool_step_test.

with_tools_test makes the test `name`, an sh_test that runs with-tools.sh: the script resolves the
runfiles of the named tools (tool_attributes), then execs `test`, a wrapped executable, with this
target's args. The Go test macros use it around their inner Go binary or their checked/tagged
runner; deadline_test adds the outer deadline without another test target. With `services`,
deadline_test's service path starts the servers of bazel/go/services.bzl before the run, and
with-tools.sh runs as `<name>_run`, the test of the service_test. Tool packages and the
complete SDK are runfiles. Under --config=ci a test starts with a fixed PATH (.bazelrc);
with-tools.sh puts the tools it declares first. LEGION_PLATFORM keys system runtime bytes, and
the Debian-format tool repositories also record their resolved host library digests.
tool_harness_test is harness_test's default runner (bazel/sh/harness.sh: a copy of the runfiles,
the harness run there), or with checkout its checkout runner (bazel/sh/checkout.sh), under
with-tools.sh, for a harness that runs tools. tool_step_test is step_test (bazel/sh/checkout.sh
running a job's step from the checkout) under with-tools.sh, for a step that runs tools. A step
or a checkout harness that runs Bun or Playwright over the workspace names bun_checkout, which
publishes the declared install into that checkout first.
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
- env: fixed variables with-tools.sh acts on (source_tree's LEGION_SOURCE_TREE);
- requires: tools a target must name beside this one, which tool_attributes enforces.
bun_checkout also holds //:bun_install_inputs and its publisher, //bazel/tools:bun-checkout.sh,
which with-tools.sh runs before the test and `bazel run //bazel/tools:publish_bun_checkout` runs
from a workflow step. The go tool also holds //:go_work, the workspace and module files its go
reads, and @go_module_proxy//:proxy, the modules those files name (bazel/go/module_proxy.bzl),
which with-tools.sh makes go's only module source: GOPROXY=file://<that tree>, GOSUMDB=off (the
tree's bytes are those go.sum pins), GOTOOLCHAIN=local, GOFLAGS=-modcacherw, and GOMODCACHE,
GOCACHE and GOPATH under the test's own $TEST_TMPDIR, so no module, toolchain or build-cache byte
comes from the runner. go_stdlib and go_stdlib_cgo add a seed that a build action compiled
(bazel/go/stdlib_cache.bzl), which go reads in place through seedcache, a GOCACHEPROG
(bazel/go/internal/seedcache), so a test that compiles a temporary module reuses the standard
library entries whose cache keys match; go_stdlib_cgo also seeds zig-cc.sh's Zig cache.
"""

load("//bazel/sh:defs.bzl", "DOCKER_ENV", "IMAGE_TAG", "deadline_test", "docker_images_check", "job_url_inherit", "step_args", "test_tags")

TOOLS = {
    "actionlint": struct(path = ["//bazel/tools:actionlint"]),
    "bazel": struct(path = ["//bazel/tools:bazel"]),
    "bun": struct(path = ["@bun//:bun"], data = ["@bun//:bunx"]),
    "bun_checkout": struct(
        path = ["@tar//:tar"],
        files = {
            "LEGION_BUN_CHECKOUT_INSTALL": "@bun_checkout//:install",
            "LEGION_BUN_CHECKOUT_TOOL": "//bazel/tools:bun-checkout.sh",
        },
        data = ["//:bun_install_inputs"],
    ),
    "bun_checkout_lazy": struct(
        path = ["@tar//:tar"],
        files = {
            "LEGION_LAZY_BUN_CHECKOUT_INSTALL": "@bun_checkout//:install",
            "LEGION_LAZY_BUN_CHECKOUT_TOOL": "//bazel/tools:bun-checkout.sh",
        },
        data = ["//:bun_install_inputs"],
    ),
    "carry_typescript": struct(
        files = {"LEGION_MOVES_TYPESCRIPT_KEY": "@carry_typescript//:install/key"},
        data = ["@carry_typescript//:install"],
    ),
    "carry_typescript_downloads": struct(
        files = {"LEGION_MOVES_BUN_DOWNLOADS_ROOT": "@carry_typescript//:downloads/root"},
        data = ["@carry_typescript//:downloads"],
    ),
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
    "clustered_hub": struct(files = {
        "CLUSTERED_HUB_EXPORTER": "//bazel/tools:prometheus_nats_exporter",
        "CLUSTERED_HUB_HELM": "//bazel/tools:helm",
        "CLUSTERED_HUB_NATS_SERVER": "//bazel/tools:nats_server_2_15_4",
        "CLUSTERED_HUB_RELOADER": "//bazel/tools:nats_server_config_reloader",
    }),
    "codex": struct(path = ["//bazel/tools:codex"], files = {"LEGION_TEST_CODEX": "//bazel/tools:codex"}),
    "conftest": struct(path = ["//bazel/tools:conftest"]),
    "crane": struct(path = ["//bazel/tools:crane"]),
    "dispatch_script_shells": struct(files = {
        "DISPATCH_TEST_BASH": "@dispatch_script_shells//:bash",
        "DISPATCH_TEST_BUSYBOX": "@dispatch_script_shells//:root/usr/bin/busybox",
    }),
    "docker_compose_2_12_2": struct(files = {"DOCKER_COMPOSE_2_12_2": "//bazel/tools:docker_compose_2_12_2"}),
    "docker_compose_2_40_3": struct(files = {"DOCKER_COMPOSE_2_40_3": "//bazel/tools:docker_compose_2_40_3"}),
    "envoy_stack": struct(files = {"LEGION_ENVOY_STACK_BIN": "//packages/envoy:envoy_stack_binaries"}),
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
    "go_module_graph": struct(
        path = ["//bazel/tools:go"],
        files = {"LEGION_GO_PROXY": "@go_module_proxy_graph//:proxy"},
        data = ["//:go_work"],
    ),
    "go_stdlib": struct(
        path = ["//bazel/tools:go"],
        files = {
            "LEGION_GO_SEEDCACHE": "//bazel/go/internal/seedcache",
            "LEGION_GO_STDLIB": "//bazel/tools:go_stdlib_cache",
        },
    ),
    "go_stdlib_cgo": struct(
        path = ["//bazel/tools:go"],
        files = {
            "LEGION_GO_SEEDCACHE": "//bazel/go/internal/seedcache",
            "LEGION_GO_STDLIB": "//bazel/tools:go_cgo_stdlib_cache",
            "LEGION_ZIG_CACHE": "//bazel/tools:go_cgo_stdlib_zig_cache",
        },
        requires = ["cc", "go"],
    ),
    "go_sdk": struct(path = ["//bazel/tools:go"]),
    "gofmt": struct(path = ["//bazel/tools:gofmt"]),
    "go_licenses": struct(files = {"GO_LICENSES": "//bazel/tools:go-licenses"}),
    "helm": struct(path = ["//bazel/tools:helm"]),
    "jj": struct(path = ["//bazel/tools:jj"]),
    "jq": struct(path = ["//bazel/tools:jq"]),
    "lean": struct(
        path = ["//bazel/tools:lean", "//bazel/tools:lake"],
        files = {"MODELS_LAKE": "//bazel/tools:lake"},
        data = ["//bazel/tools:lean_toolchain"],
    ),
    "nats_servers": struct(files = {
        "TESTNATS_SERVER_2_10_29": "//bazel/tools:nats_server_2_10_29",
        "TESTNATS_SERVER_2_15_4": "//bazel/tools:nats_server_2_15_4",
    }),
    "node": struct(path = ["//bazel/tools:node"], data = ["//bazel/tools:node_row", "//bazel/tools:node_tree"]),
    "omp": struct(path = ["//bazel/tools:omp"], files = {
        "LEGION_TEST_OMP": "//bazel/tools:omp",
        "LEGION_TEST_OMP_ROW": "//bazel/tools:omp_row",
    }),
    "patch": struct(path = ["@patch//:patch"]),
    "playwright_chromium": struct(
        dirs = {"PLAYWRIGHT_BROWSERS_PATH": "@playwright_chromium_linux_amd64//:fonts.conf"},
        data = ["@playwright_chromium_linux_amd64//:browsers"],
        env = {"PLAYWRIGHT_SKIP_VALIDATE_HOST_REQUIREMENTS": "1"},
    ),
    "playwright_firefox": struct(
        dirs = {"PLAYWRIGHT_BROWSERS_PATH": "@playwright_firefox_linux_amd64//:fonts.conf"},
        data = ["@playwright_firefox_linux_amd64//:browsers"],
        env = {"PLAYWRIGHT_SKIP_VALIDATE_HOST_REQUIREMENTS": "1"},
    ),
    "playwright_webkit": struct(
        dirs = {"PLAYWRIGHT_BROWSERS_PATH": "@playwright_webkit_linux_amd64//:fonts.conf"},
        data = ["@playwright_webkit_linux_amd64//:browsers"],
        env = {"PLAYWRIGHT_SKIP_VALIDATE_HOST_REQUIREMENTS": "1"},
    ),
    "playwright_all": struct(
        dirs = {
            "PLAYWRIGHT_CHROMIUM_DIR": "@playwright_chromium_linux_amd64//:fonts.conf",
            "PLAYWRIGHT_FIREFOX_DIR": "@playwright_firefox_linux_amd64//:fonts.conf",
            "PLAYWRIGHT_WEBKIT_DIR": "@playwright_webkit_linux_amd64//:fonts.conf",
        },
        data = [
            "@playwright_chromium_linux_amd64//:browsers",
            "@playwright_firefox_linux_amd64//:browsers",
            "@playwright_webkit_linux_amd64//:browsers",
        ],
        env = {"PLAYWRIGHT_SKIP_VALIDATE_HOST_REQUIREMENTS": "1"},
    ),
    "postgresql": struct(path = ["@postgresql//:psql"], dirs = {"PGBIN": "@postgresql//:psql"}),
    "postgresql_server": struct(
        path = ["//bazel/postgres:bin_postgres"],
        dirs = {"PGBIN": "//bazel/postgres:bin_postgres"},
        data = ["//bazel/postgres:postgres"],
    ),
    "dispatch_script_postgres": struct(
        dirs = {
            "PGBIN": "//bazel/postgres:bin_postgres17_textsearch",
            "PGBIN16": "//bazel/postgres:bin_postgres16",
        },
        data = [
            "//bazel/postgres:postgres17_textsearch",
            "//bazel/postgres:postgres16",
        ],
    ),
    "prepush_strace": struct(files = {"LEGION_PREPUSH_STRACE": "//bazel/tools:prepush_strace"}),
    "pulumi": struct(path = ["//bazel/tools:pulumi"]),
    "pyyaml": struct(
        dirs = {"PYTHONPATH": "//bazel/tools:pyyaml_row"},
        data = ["@pyyaml//:yaml"],
    ),
    "model_tools": struct(
        path = ["//bazel/tools:quint"],
        files = {
            "APALACHE_ROW": "//bazel/tools:apalache_dist_row",
            "QUINT": "//bazel/tools:quint",
            "QUINT_EVALUATOR_ROW": "//bazel/tools:quint_evaluator_row",
            "QUINT_ROW": "//bazel/tools:quint_row",
        },
        dirs = {
            "JAVA_HOME": "//bazel/tools:temurin_jre",
            "QUINT_HOME": "//bazel/tools:model_quint_home_root",
        },
        data = [
            "//bazel/tools:model_quint_home",
            "//bazel/tools:temurin_jre_files",
        ],
    ),
    "quint": struct(
        path = ["//bazel/tools:quint"],
        files = {
            "QUINT": "//bazel/tools:quint",
            "QUINT_EVALUATOR_ROW": "//bazel/tools:quint_evaluator_row",
            "QUINT_ROW": "//bazel/tools:quint_row",
        },
        dirs = {"QUINT_HOME": "//bazel/tools:quint_home"},
        data = ["//bazel/tools:quint_evaluator"],
    ),
    "ryl": struct(path = ["//bazel/tools:ryl"]),
    "shellcheck": struct(path = ["//bazel/tools:shellcheck"]),
    "source_tree": struct(env = {"LEGION_SOURCE_TREE": "1"}),
    "source_tree_git": struct(env = {"LEGION_SOURCE_TREE": "git"}),
    "sqruff": struct(path = ["//bazel/tools:sqruff"]),
    "squawk": struct(path = ["//bazel/tools:squawk"]),
    "tar": struct(path = ["@tar//:tar"]),
    "tmux": struct(path = ["@tmux//:tmux"], files = {"LEGION_TEST_TMUX": "@tmux//:tmux"}),
    "uv": struct(path = ["//bazel/tools:uv"], files = {"LEGION_TEST_UV": "//bazel/tools:uv"}),
    "watchman": struct(path = ["//bazel/tools:watchman"]),
    "weed": struct(path = ["//bazel/seaweedfs:weed"]),
    "wget": struct(path = ["@wget//:wget"]),
    "yq": struct(path = ["//bazel/tools:yq"], data = ["//bazel/tools:yq_row"]),
    "zsh": struct(files = {"LEGION_TEST_ZSH": "@zsh//:zsh"}),
    "zstd": struct(path = ["@zstd//:zstd"]),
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

def tools_refusal(tools):
    """Why a target may not name these tools together, or "" where it may: a tool whose struct
    lists requires is named only beside each of those tools."""
    for name in tools:
        for needed in getattr(TOOLS.get(name, struct()), "requires", []):
            if needed not in tools:
                return "tool %s needs %s beside it: name %s too" % (name, needed, needed)
    return ""

def tool_attributes(tools):
    """Returns the data and env with which with-tools.sh runs the named tools. Two named tools
    that set one variable (PGBIN, which postgresql and postgresql_server both set) are refused:
    the later would silently win, and both bin/ directories would be on PATH. So is a tool named
    without the tools its struct requires (tools_refusal)."""
    refusal = tools_refusal(tools)
    if refusal:
        fail(refusal)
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

_TEST_DOCKER = "//bazel/tools:test-docker.sh"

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

_LINE535_RERUN = [
    "//packages/dispatch:e2e_embedder",
    "//packages/dispatch:e2e_full_shard_2186",
    "//packages/dispatch:e2e_full_shard_2187",
    "//packages/dispatch:e2e_full_shard_2188",
    "//packages/dispatch:e2e_full_shard_2190",
    "//packages/dispatch:e2e_full_shard_2191",
    "//packages/dispatch:e2e_full_shard_2192",
    "//packages/dispatch:e2e_full_shard_2193",
    "//packages/dispatch:e2e_going_agent",
    "//packages/dispatch:e2e_layout_shard_1",
    "//packages/dispatch:e2e_layout_shard_10",
    "//packages/dispatch:e2e_layout_shard_11",
    "//packages/dispatch:e2e_layout_shard_12",
    "//packages/dispatch:e2e_layout_shard_13",
    "//packages/dispatch:e2e_layout_shard_15",
    "//packages/dispatch:e2e_layout_shard_17",
    "//packages/dispatch:e2e_layout_shard_18",
    "//packages/dispatch:e2e_layout_shard_2",
    "//packages/dispatch:e2e_layout_shard_20",
    "//packages/dispatch:e2e_layout_shard_21",
    "//packages/dispatch:e2e_layout_shard_22",
    "//packages/dispatch:e2e_layout_shard_23",
    "//packages/dispatch:e2e_layout_shard_24",
    "//packages/dispatch:e2e_layout_shard_25",
    "//packages/dispatch:e2e_layout_shard_26",
    "//packages/dispatch:e2e_layout_shard_3",
    "//packages/dispatch:e2e_layout_shard_4",
    "//packages/dispatch:e2e_layout_shard_6",
    "//packages/dispatch:e2e_layout_shard_7",
    "//packages/dispatch:e2e_layout_shard_8",
    "//packages/dispatch:e2e_layout_shard_9",
    "//packages/dispatch:e2e_multiprocess_dashboard_21",
    "//packages/dispatch:e2e_multiprocess_dashboard_7",
    "//packages/dispatch:e2e_multiprocess_dashboard_8",
    "//packages/dispatch:e2e_multiprocess_define_repeated_recovery",
    "//packages/dispatch:e2e_multiprocess_two_builds_3_roll_to_a",
    "//packages/dispatch:e2e_multiprocess_two_builds_3_roll_to_b",
    "//scripts:dispatch_compose_credential_live_test",
    "//scripts:dispatch_delivery_intents_broadcast_test",
    "//scripts:dispatch_delivery_intents_killed_before_the_commit_test",
    "//scripts:dispatch_delivery_intents_mention_role_test",
    "//scripts:dispatch_delivery_intents_mention_session_killed_test",
    "//scripts:dispatch_delivery_intents_mention_session_test",
    "//scripts:dispatch_delivery_intents_message_direct_during_registration_test",
    "//scripts:dispatch_delivery_intents_message_direct_killed_test",
    "//scripts:dispatch_delivery_intents_message_direct_test",
]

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
    if "//%s:%s" % (native.package_name(), name) in _LINE535_RERUN:
        test_env["LINE535_RUN"] = "64 jobs, round 40"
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
    src is a file of this package; or a label of another package, which with-tools.sh runs itself
    from the runfiles tree, as harness_test runs one. data, every file it reads; args, its
    arguments. checkout, parts and deadline_variable are harness_test's: run the checkout's copy of
    src from the checkout's root (//bazel/sh:checkout.sh, with the tag no-sandbox), where
    bun_checkout publishes the declared Bun install for a harness that runs Bun or a program of the
    install; the flag that makes src list its parts, each one call of src; and the variable each
    part reads its deadline from. A tool's own repository is not copied: harness.sh copies the main
    tree alone. A requires-docker harness names its images (with_tools_test), with tools = [] where
    it runs no tool."""
    if src.startswith(":") or src.startswith("@"):
        fail("%s: src %s is a label; tool_harness_test takes an absolute // label or a file of this package" % (name, src))
    if checkout and parts:
        fail("%s: checkout and parts are two runners; a harness takes one" % name)
    if checkout and "no-sandbox" not in tags:
        fail("%s: a harness run in the checkout reads outside its runfiles, so it takes the tag no-sandbox" % name)
    if deadline_variable and not parts:
        fail("%s: deadline_variable is a part's, so it takes parts" % name)
    if src.startswith("//"):
        if parts or checkout:
            fail("%s: parts and checkout take src as a file of this package" % name)
        test, runner_args, runner_data = src, [], [src]
    else:
        if parts and args:
            fail("%s: a harness run in parts takes no argument but its part" % name)
        package = native.package_name()
        path = package + "/" + src if package else src
        runner_args = (["--parts", parts] if parts else []) + (["--deadline", deadline_variable] if deadline_variable else [])
        runner = "//bazel/sh:checkout.sh" if checkout else "//bazel/sh:harness.sh"
        test, runner_args, runner_data = runner, runner_args + [path], [src]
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
    if getattr(sdk, "test_srcs", None) == None:
        fail("go_sdk_tool: the Go SDK names no test_srcs, the files of its src/ that srcs leaves out (patches/rules_go-sdk-test-srcs.patch)")
    if sdk.license == None:
        fail("go_sdk_tool: the Go SDK names no LICENSE (patches/rules_go-sdk-license.patch)")
    files = depset([sdk.go, sdk.root_file, sdk.package_list, sdk.license], transitive = [sdk.tools, sdk.srcs, sdk.test_srcs, sdk.libs, sdk.headers])
    return [DefaultInfo(files = depset([sdk.go]), runfiles = ctx.runfiles(transitive_files = files))]

go_sdk_tool = rule(
    implementation = _go_sdk_tool_impl,
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The Go command and complete SDK selected by go.work, including GOROOT/LICENSE " +
          "and the SDK's src/ files outside testdata.",
)
