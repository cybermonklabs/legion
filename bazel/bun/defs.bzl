"""The Bun test macros, and the Bun build rules.

bun_test: one `bun test` run of a workspace package (or of one test directory outside a
  workspace). The package's main run is named bun_test; a second run a job reports on its own is
  bun_test_<lane>. Its srcs are the test files it runs. The macro puts them in the test or
  service runner's data, where bazel/test-inventory.sh finds them.
  The runner passes Bun's JUnit reporter, so Bazel's test.xml holds each test file's results; a
  check (an executable given as `check`) runs over that report once the run has passed.
  A run whose tests start containers is tagged requires-docker and names the images they start
  (bazel/sh/defs.bzl): it runs the runner under with-tools.sh (bazel/tools/defs.bzl), which
  loads them into the test's Docker first.
bun_script_test: one other step of a package that a job runs (typecheck, build, lint, pack, ...),
  as `bun run <script>` or as its own command, named after the step.
bun_build: a package script that writes a directory (a web app's bundle), as a build action whose
  output is that directory, so the targets that read it hold its bytes and the remote cache holds
  the build.
bun_output: the same build action for a command that writes a directory outside the checkout it
  runs in (a plugin's release pack, claude-envoy's built plugin), given that directory as its last
  argument; its `tools` are programs of this repository's pins (//bazel/tools:jq) the command finds
  first on its PATH, in place of the host's.

The two test macros run bazel/bun/runner.sh, which copies declared files into $TEST_TMPDIR.
Every target holds the pinned Bun, .bun-version and //:bazel_pins; targets with the install
also hold //:bun_install_key (bazel/bun/install-key.ts: every manifest field but those no
install reads), the install's declared store (or its archive for `store_in_copy`), and
their package's own package.json, not every workspace's manifest: an edit to a field no install
reads (a script, a version, a note) reruns only the targets that hold that manifest themselves,
those of its package and those that read it by path, which name it. A deadline bounds
the whole run through //bazel/sh:deadline.sh. bun_build and bun_output use bazel/bun/build.sh and
bazel/bun/output.sh and the declared @bun_checkout//:install archive to publish the install into
their build copy.

A test with `tools` (bazel/tools/defs.bzl's TOOLS) runs the runner under
//bazel/tools:with-tools.sh, which puts each declared tool first on PATH and sets its variables to
absolute paths before the runner copies anything. The macros declare tar when the runner stages
a copy with exclusions (including case-cap files) or extracts the install archive.
A test with `services` (bazel/go/services.bzl) is built by
bazel/sh/defs.bzl's service_runner_test, as harness_test's are: the public rules_itest
service_test (or a timed_service_test around `<name>_service`, with a deadline) of `<name>_inner`,
the runner's sh_test, which carries the runner's args and env, each server's URL among them, and
runs in the sandbox under block-network. PostgreSQL services use SCRAM password authentication
with PostgreSQL's supported password-hashing defaults.

A test with `git_index` makes its copy a git repository whose index holds the declared source
files the copy holds (runner.sh --git-index): `<name>_tracked`, a tracked_paths list of the main
repository's source files among the target's data, is a declared input of the test, so a change to
which files the target declares changes its key, and the run reads no checkout's own index. With
`git_index = "objects"` the index is git add's, which writes each file's object, so a `before` can
commit the copy; with `git_index = "ids"` it holds object ids alone and no object is written
(runner.sh --git-index-ids), for a target that only lists or greps a large tree.
"""

load("@bazel_skylib//lib:shell.bzl", "shell")
load("//bazel/go:services.bzl", "SERVICES", "service_data")
load("//bazel/sh:defs.bzl", "REQUIRES_DOCKER", "deadline_test", "job_url_inherit", "service_runner_test", "test_tags")
load("//bazel/tools:defs.bzl", "merge_data", "tool_attributes", "with_tools_test")

_PINS = [
    "@bun//:bun",
    "//:.bun-version",
    "//:bazel_pins",
]

_INSTALL_STORE = "@bun_checkout//:%sstore"
_INSTALL_MEMBERS = "@bun_checkout//:%smembers.txt"
_INSTALL_ARCHIVE = "@bun_checkout//:install.tar"

_MANIFESTS = {
    ".": "//:package.json",
    "docs/site": "//docs/site:package.json",
    "packages/cipher-client": "//packages/cipher-client:package.json",
    "packages/claude-envoy": "//packages/claude-envoy:package.json",
    "packages/contracts": "//packages/contracts:package.json",
    "packages/dispatch": "//packages/dispatch:package.json",
    "packages/dispatch/e2e": "//packages/dispatch:e2e/package.json",
    "packages/envoy-client": "//packages/envoy-client:package.json",
    "packages/envoy/internal/dispatch/pmdoc/gen": "//packages/envoy/internal/dispatch/pmdoc/gen:package.json",
    "packages/pi-envoy": "//packages/pi-envoy:package.json",
    "packages/pi-legion": "//packages/pi-legion:package.json",
    "packages/pi-shared": "//packages/pi-shared:package.json",
    "packages/proof-editor": "//packages/proof-editor:package.json",
    "packages/test-fixtures": "//packages/test-fixtures:package.json",
}

BUILD_CONTRACTS = "(cd packages/contracts && bun run build)"

API_GENERATED = "//packages/contracts:api_generated"

def same_test_script(package, want):
    """A `before` for each lane of a package whose `test` script is several `bun run`s, each a
    target of its BUILD file: it holds the script of package (its directory from the root) to want,
    the commands those targets run between them, so a command the script gains fails every lane
    rather than running in no target. The target holds the package's package.json."""
    return """
got=$(jq -r .scripts.test {package}/package.json)
if [ "$got" != '{want}' ]; then
  echo "{package}/package.json's test script is '$got', and {package}/BUILD.bazel's lanes run '{want}': write the lanes from the script again" >&2
  exit 1
fi
""".format(package = package, want = want)

def _tracked_paths_impl(ctx):
    """The list of the main repository's source files among srcs and their runfiles, one path from
    the repository's root a line, sorted."""
    paths = {}
    for target in ctx.attr.srcs:
        info = target[DefaultInfo]
        for file in info.files.to_list() + info.default_runfiles.files.to_list():
            if file.is_source and not file.short_path.startswith("../"):
                paths[file.short_path] = None
    listing = ctx.actions.declare_file(ctx.label.name + ".txt")
    ctx.actions.write(listing, "".join([path + "\n" for path in sorted(paths.keys())]))
    return [DefaultInfo(files = depset([listing]), runfiles = ctx.runfiles([listing]))]

_tracked_paths = rule(
    implementation = _tracked_paths_impl,
    attrs = {"srcs": attr.label_list(allow_files = True)},
)

def _canonical(label):
    """A label of the calling package written whole (//<package>:<name>), so two ways of writing
    one label compare equal; a label of another repository, or not a string, as it is."""
    if type(label) != "string" or label.startswith("@"):
        return label
    if label.startswith("//"):
        return label if ":" in label else "%s:%s" % (label, label.split("/")[-1])
    return "//%s:%s" % (native.package_name(), label.removeprefix(":"))

def _rlocationpath(ctx, file):
    """file's path in the runfiles tree, as $(rlocationpath) gives it."""
    if file.short_path.startswith("../"):
        return file.short_path[len("../"):]
    return ctx.workspace_name + "/" + file.short_path

def _runfile_kinds_impl(ctx):
    """The kind of each file of srcs, by its runfiles path, as Bazel knows it: `<rlocationpath>\t
    source` or `\tgenerated` a line, sorted, this list among them."""
    listing = ctx.actions.declare_file(ctx.label.name + ".txt")
    kinds = {_rlocationpath(ctx, listing): "generated"}
    for target in ctx.attr.srcs:
        for file in target[DefaultInfo].files.to_list():
            kinds[_rlocationpath(ctx, file)] = "source" if file.is_source else "generated"
    ctx.actions.write(listing, "".join(["%s\t%s\n" % (path, kinds[path]) for path in sorted(kinds.keys())]))
    return [DefaultInfo(files = depset([listing]), runfiles = ctx.runfiles([listing]))]

_runfile_kinds = rule(
    implementation = _runfile_kinds_impl,
    attrs = {"srcs": attr.label_list(allow_files = True)},
)

_RUNFILE_ONLY = "BUN_RUNNER_RUNFILE_ONLY_"
_RLOCATIONPATH = "$(rlocationpath "

_RUNNER = "//bazel/bun:runner.sh"
_CASE_CHECKER = "//bazel/casecap:check"
_CASE_PRELOAD = "//bazel/bun:case-caps.ts"
_CASE_TIMEOUT = "//bazel/bun:case-timeout.sh"
_WITH_TOOLS = "//bazel/tools:with-tools.sh"
_DEADLINE = "//bazel/sh:deadline.sh"

def _case_script_impl(ctx):
    output = ctx.actions.declare_file(ctx.label.name + ".txt")
    ctx.actions.run_shell(
        inputs = [ctx.file.manifest],
        tools = [ctx.file._jq],
        outputs = [output],
        command = """exec "$1" -er --arg name "$2" \
          '(.scripts[$name] | strings | select(test("[\\\\r\\\\n]") | not)) as $script | $name, $script' \
          "$3" > "$4" """,
        arguments = [ctx.file._jq.path, ctx.attr.script, ctx.file.manifest.path, output.path],
        mnemonic = "BunCaseCommand",
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles([output]))]

_case_script = rule(
    implementation = _case_script_impl,
    attrs = {
        "manifest": attr.label(allow_single_file = [".json"], mandatory = True),
        "script": attr.string(mandatory = True),
        "_jq": attr.label(default = "//bazel/tools:jq", allow_single_file = True, cfg = "exec"),
    },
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

def _runner_test(name, command, data, install, directory, junit, before, tmpdir_left_empty, env, tags, checkout = False, git_index = None, store_in_copy = False, output_files = [], deadline = None, check = None, services = [], tools = [], images = [], overlay = None, case_caps = None, own_packages = False, **kwargs):
    options = []
    run_directory = (directory if directory != None else native.package_name()) or "."
    case_script = None
    if junit and command[1] == "run":
        manifest_label = _MANIFESTS.get(run_directory)
        if not manifest_label and run_directory == (native.package_name() or ".") and native.glob(["package.json"], allow_empty = True):
            manifest_label = ":package.json"
        if not manifest_label:
            fail("%s: no package manifest for capped Bun script in %s" % (name, run_directory))
        script_rule = name + "_case_script"
        _case_script(
            name = script_rule,
            manifest = manifest_label,
            script = command[2],
            testonly = True,
            visibility = ["//visibility:private"],
        )
        case_script = ":" + script_rule
    if junit:
        options.append("--junit")
        options += [
            "--case-cap-checker",
            "$(rlocationpath %s)" % _CASE_CHECKER,
            "$(rlocationpath %s)" % case_script if case_script else "-",
            "$(rlocationpath %s)" % _CASE_PRELOAD,
        ]
    if check:
        if not junit:
            fail("%s: a check reads the run's JUnit report, which only bun_test writes" % name)
        options += ["--check", "$(rlocationpath %s)" % check]
    if tmpdir_left_empty:
        options.append("--tmpdir-left-empty")
    if checkout:
        if install or "no-sandbox" not in (tags or []):
            fail("%s: a run in the checkout takes install = False and the tag no-sandbox" % name)
        options.append("--checkout")
    if git_index not in [None, "objects", "ids"]:
        fail("%s: git_index is %r: take \"objects\" (git add, so a before can commit) or \"ids\" (object ids alone)" % (name, git_index))
    if git_index != None and checkout:
        fail("%s: a run in the checkout runs in a git repository already, so it takes no git_index" % name)
    if store_in_copy:
        if not install:
            fail("%s: store_in_copy places the install's store, so it takes install = True" % name)
        options.append("--store-in-copy")
    if overlay:
        if checkout:
            fail("%s: an overlay is copied onto the copy's root, and a run in the checkout has no copy" % name)
        options += ["--overlay", "$(rlocationpath %s)" % overlay]
    for path in output_files:
        options += ["--output-file", shell.quote(path.replace("$", "$$"))]
    env = dict(env or {})
    if "//%s:%s" % (native.package_name(), name) in _LINE535_RERUN:
        env["LINE535_RUN"] = "64 jobs, round 70"

    if not checkout and "tar" not in tools and (junit or store_in_copy or overlay or git_index or [key for key in env if key.startswith(_RUNFILE_ONLY)]):
        tools = tools + ["tar"]
    if junit:
        for key in ["LEGION_CASE_CAPS", "LEGION_CASE_CAP_TARGET"]:
            if key in env:
                fail("%s: %s is reserved by bun_test" % (name, key))
        env["LEGION_CASE_CAPS"] = "$(rlocationpath %s)" % case_caps if case_caps else "default"
        env["LEGION_CASE_CAP_TARGET"] = "//%s:%s" % (native.package_name(), name)
    if before:
        env["BUN_RUNNER_BEFORE"] = before if services else before.replace("$", "$$")
    tags = test_tags(list(tags or []))

    tags.append("bun-runner")
    if junit:
        tags.append("bun-case-cap")
    if not install:
        tags.append("bun-no-install")
    run_directory = (directory if directory != None else native.package_name()) or "."

    # The manifest of the directory the command runs in, where it is one of the install's.
    manifest = [_MANIFESTS[run_directory]] if install and run_directory in _MANIFESTS else []
    if own_packages and (store_in_copy or not manifest or run_directory == "."):
        fail("%s: own_packages needs the install's declared store and a run in a workspace's directory" % name)
    owner = run_directory + "/" if own_packages else ""
    install_file = _INSTALL_ARCHIVE if store_in_copy else _INSTALL_MEMBERS % owner
    install_data = []
    if install:
        install_data = [install_file, "//:bun_install_key"] + manifest
        if not store_in_copy:
            install_data.append(_INSTALL_STORE % owner)

    named = {}
    case_data = ([_CASE_CHECKER, _CASE_PRELOAD, _CASE_TIMEOUT] + ([case_script] if case_script else []) + ([case_caps] if case_caps else [])) if junit else []
    case_data.append("//bazel/bun:case-hook.ts")
    for label in data + _PINS + install_data + ([check] if check else []) + ([overlay] if overlay else []) + case_data:
        named.setdefault(_canonical(label), label)
    data = list(named.values())
    for service in services:
        if service not in SERVICES:
            fail("%s: no service %s: choose from %s" % (name, service, ", ".join(sorted(SERVICES.keys()))))
    if checkout and (tools or services):
        fail("%s: a run in the checkout runs outside the sandbox with the job's own programs, so it takes no tools and no services" % name)
    if git_index != None:
        tracked = name + "_tracked"
        _tracked_paths(
            name = tracked,
            srcs = merge_data(
                service_data(services, data),
                [_RUNNER] + ([_WITH_TOOLS] if tools or images or REQUIRES_DOCKER in tags else []) +
                ([_DEADLINE] if deadline != None and not services else []) +
                [SERVICES[service].label for service in services],
            ),
            testonly = True,
            visibility = ["//visibility:private"],
        )
        options += ["--git-index", "$(rlocationpath :%s)" % tracked]
        if git_index == "ids":
            options.append("--git-index-ids")
        data = data + [":" + tracked]
        env["BUN_RUNNER_RUNFILE_ONLY_GIT_INDEX"] = "$(rlocationpath :%s)" % tracked
    runfile_only = []
    for key in sorted(env.keys()):
        if key.startswith(_RUNFILE_ONLY):
            value = env[key]
            if not (value.startswith(_RLOCATIONPATH) and value.endswith(")")):
                fail("%s: %s is %r, and a runfile-only variable names one declared file as $(rlocationpath <label>)" % (name, key, value))
            runfile_only.append(value[len(_RLOCATIONPATH):-1].strip())
    if runfile_only:
        kinds = name + "_runfile_kinds"
        _runfile_kinds(
            name = kinds,
            srcs = list({label: None for label in runfile_only}.keys()),
            testonly = True,
            visibility = ["//visibility:private"],
        )
        options += ["--runfile-kinds", "$(rlocationpath :%s)" % kinds]
        data = data + [":" + kinds]
        env[_RUNFILE_ONLY + "RUNFILE_KINDS"] = "$(rlocationpath :%s)" % kinds
    args = [
        "$(rlocationpath @bun//:bun)",
        "$(rlocationpath %s)" % install_file if install else "-",
        (directory if directory != None else native.package_name()) or ".",
    ] + options + ["--"] + command
    if services:
        if images:
            fail("%s: a target with services runs its runner under service_runner_test (bazel/sh/defs.bzl), which loads no images, so it starts none" % name)
        if kwargs.get("env_inherit"):
            fail("%s: a target with services inherits no variable of the job; give it in env" % name)
        runner = _RUNNER
        if tools:
            declared = tool_attributes(tools)
            env.update(declared.env)
            env["LEGION_WRAPPED_TEST"] = "$(rlocationpath %s)" % _RUNNER
            data = merge_data(data, [_RUNNER] + declared.data)
            runner = _WITH_TOOLS
        service_runner_test(
            name = name,
            runner = runner,
            args = args,
            data = data,
            env = env,
            tags = [tag for tag in tags if tag not in ("bun-runner", "bun-case-cap")],
            deadline = deadline,
            services = services,
            caller = "bun_test //%s:%s" % (native.package_name(), name),
            inner_tags = [tag for tag in tags if tag in ("bun-runner", "bun-no-install", "bun-case-cap")],
            **kwargs
        )
        return
    runner = dict(
        name = name,
        deadline = deadline,
        data = data,
        args = args,
        env = env,
        env_inherit = job_url_inherit(kwargs.pop("env_inherit", None), tags),
        tags = tags,
        **kwargs
    )
    if tools or images or REQUIRES_DOCKER in tags:
        with_tools_test(test = _RUNNER, tools = tools, images = images, **runner)
    else:
        deadline_test(src = _RUNNER, **runner)

def bun_test(
        name,
        srcs,
        data = [],
        script = "test",
        bun_args = [],
        install = True,
        directory = None,
        before = None,
        tmpdir_left_empty = False,
        checkout = False,
        git_index = None,
        store_in_copy = False,
        env = None,
        tags = None,
        deadline = None,
        output_files = [],
        check = None,
        case_caps = None,
        services = [],
        tools = [],
        images = [],
        overlay = None,
        own_packages = False,
        **kwargs):
    """One `bun test` run: the test files srcs.

    Args:
      name: bun_test, or bun_test_<lane> for a second run the job reports on its own.
      srcs: the test files the run reaches.
      data: every other file the tests read: the package's sources, the srcs filegroups of the
        workspace packages it imports, and the files of other packages its tests open.
      script: the package.json script that runs the tests, as its job runs them (`bun run test`),
        which must be one `bun test` command; None runs `bun test` itself.
      bun_args: arguments after `bun run <script>`, or after `bun test` when script is None.
      install: False for tests that import node: and bun: alone, which run with no node_modules,
        as their job runs them with no install.
      directory: the directory, from the root, Bun runs in; this package's when None.
      before: a bash script that runs from the copy's root before the tests (a build they read).
      tmpdir_left_empty: fail when the run leaves anything in its own $TMPDIR.
      checkout: run in the checkout, not in a copy, for tests that read git's index of the whole
        tree: their data is //:tree, and they take install = False and the tag no-sandbox.
      git_index: make the copy a git repository whose index holds the declared source files it
        holds (`<name>_tracked`), for tests that ask git which files the checkout tracks: "objects"
        writes each file's object (git add), so a `before` can commit the copy; "ids" indexes
        object ids alone, writing no object, for a target that only lists or greps a large tree.
      store_in_copy: extract the install's archive inside the copy for tests that only
        permit builds to read paths under the repository root.
      env: the environment the tests read beyond the runner's.
      tags: Bazel's tags.
      deadline: the hard outer deadline of the run, in whole seconds.
      output_files: files relative to the command's directory to keep in Bazel's undeclared
        outputs, under the same paths, after the command, pass or fail. Paths must be relative
        with no .. component. A missing, unreadable or uncopied file fails an otherwise
        successful command; a command's own nonzero status is preserved. Empty keeps no files.
      case_caps: the label of this public target's case cap fragment; None sets only the default.
      check: the label of an executable the runner runs once the run has passed, over its JUnit
        report: `<check> $XML_OUTPUT_FILE`, from the run's directory with its environment. The test
        fails with the check's status when the check fails. The check joins data.
      services: the servers the target starts for its tests (bazel/go/services.bzl); none by
        default. Its tests read each server's URL from the variables the service gives, and no
        job's.
      tools: names of bazel/tools/defs.bzl's TOOLS the tests run (a binary they read from a
        variable or PATH): each is a declared input, which with-tools.sh resolves before the run.
      images: the oci_load targets (bazel/images) of the containers the tests start, with the tag
        requires-docker (bazel/sh/defs.bzl): with-tools.sh loads each into the test's Docker
        before the runner runs. Each loads under the tag bazel/images/tags.bzl gives it, which
        env passes the tests to start rather than its digest, since a digest makes Docker pull.
      overlay: the label of a directory whose files are each at their path from the root (a test
        group's import closure, packages/dispatch/e2e/import-closure.bzl), copied onto the copy's
        root in place of the directory itself; it joins data.
      own_packages: hold only the packages that the run directory's workspace, those below it and
        the root declare, not the whole install, for a target whose start is a large part of its
        time.
      **kwargs: passed to sh_test.
    """
    command = ["bun", "run", script] if script else ["bun", "test"]
    _runner_test(name, command + bun_args, srcs + data, install, directory, True, before, tmpdir_left_empty, env, tags, checkout = checkout, git_index = git_index, store_in_copy = store_in_copy, output_files = output_files, deadline = deadline, check = check, services = services, tools = tools, images = images, overlay = overlay, case_caps = case_caps, own_packages = own_packages, **kwargs)

def bun_script_test(
        name,
        data = [],
        script = None,
        bun_args = [],
        command = None,
        install = True,
        directory = None,
        before = None,
        env = None,
        tags = None,
        deadline = None,
        overlay = None,
        tools = [],
        images = [],
        git_index = None,
        own_packages = False,
        **kwargs):
    """One step of a package that is no test run: `bun run <script>`, or command.

    Args:
      name: the step's name, which is also the script's unless script or command says another.
      data: every file the step reads.
      script: the package.json script; the target's name when None.
      bun_args: arguments after the script's name.
      command: the step's own command, in place of `bun run <script>`: `bun x tsc ...` for a step
        that is no script of a manifest, `bash <script>` for one of several commands. A first
        word `bun` runs the pinned Bun.
      install: False for a step that runs with no node_modules.
      directory: the directory, from the root, the step runs in; this package's when None.
      before: a bash script that runs from the copy's root before the step.
      env: the environment the step reads beyond the runner's.
      tags: Bazel's tags.
      deadline: the hard outer deadline of the step, in whole seconds.
      overlay: the label of a directory whose files are each at their path from the root (a
        browser spec group's inputs, packages/dispatch/e2e/import-closure.bzl), copied onto the
        copy's root in place of the directory itself; it joins data.
      tools: names of bazel/tools/defs.bzl's TOOLS the step runs, as bun_test's.
      images: the registered Docker image loaders of the containers the step starts, with the
        tag requires-docker, as in bun_test.
      git_index: index the declared source files in the copy for a script that runs git ls-files.
      own_packages: hold only the packages that the run directory's workspace, those below it and
        the root declare, not the whole install, for a target whose start is a large part of its
        time.
      **kwargs: passed to sh_test.
    """
    if command == None:
        command = ["bun", "run", script or name] + bun_args
    elif script or bun_args:
        fail("bun_script_test %s: command replaces script and bun_args" % name)
    _runner_test(name, command, data, install, directory, False, before, False, env, tags, deadline = deadline, overlay = overlay, tools = tools, images = images, git_index = git_index, own_packages = own_packages, **kwargs)

def _bun_build_memory_2300(_os, _inputs_size):
    return {"cpu": 1, "memory": 2300}

def _bun_build_memory_2700(_os, _inputs_size):
    return {"cpu": 1, "memory": 2700}

def _bun_build_memory_5600(_os, _inputs_size):
    return {"cpu": 1, "memory": 5600}

_BUN_BUILD_MEMORY = {
    2300: _bun_build_memory_2300,
    2700: _bun_build_memory_2700,
    5600: _bun_build_memory_5600,
}

def _bun_build_impl(ctx):
    if bool(ctx.attr.script) == bool(ctx.attr.command):
        fail("%s: give script (a package.json script) or command (a command and its arguments), exactly one" % ctx.label)
    directory = ctx.attr.directory or ctx.label.package
    sources = {}
    for file in ctx.files.srcs + ctx.files._install_inputs:
        if not file.is_source:
            fail("%s: %s is built by another target, and bun_build copies source files by their paths from the root" % (ctx.label, file.short_path))
        sources[file.path] = file
    listing = ctx.actions.declare_file(ctx.label.name + ".files")
    ctx.actions.write(listing, "".join([path + "\n" for path in sorted(sources.keys())]))
    output = ctx.actions.declare_directory(ctx.label.name)
    overlay = ctx.file.overlay
    names = ctx.files.install_names
    ctx.actions.run(
        executable = ctx.executable._build,
        arguments = [
            ctx.file._bun.path,
            ctx.file._publisher.path,
            ctx.file._install_archive.path,
            directory,
            ctx.attr.script,
            ctx.attr.out_dir,
            output.path,
            listing.path,
            overlay.path if overlay else "",
            ":".join([file.path for file in names]),
        ] + ctx.attr.command,
        inputs = depset(
            [listing, ctx.file._bun, ctx.file._publisher] + sources.values() + ([overlay] if overlay else []) + names,
            transitive = [ctx.attr._install_archive[DefaultInfo].default_runfiles.files, ctx.attr._install_archive[DefaultInfo].files],
        ),
        outputs = [output],
        env = dict(ctx.attr.env, PATH = "/usr/bin:/bin"),
        mnemonic = "BunBuild",
        progress_message = "Building %%{label} (%s in %s)" % ("bun run " + ctx.attr.script if ctx.attr.script else " ".join(ctx.attr.command), directory),
        resource_set = _BUN_BUILD_MEMORY.get(ctx.attr.memory),
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

bun_build = rule(
    implementation = _bun_build_impl,
    attrs = {
        "srcs": attr.label_list(
            allow_files = True,
            mandatory = True,
            doc = "Every file the script reads, each a source file, copied under its path from the root.",
        ),
        "script": attr.string(doc = "The package.json script, run as `bun --bun run <script>`; or else command."),
        "command": attr.string_list(doc = "A command and its arguments, run as it is with the pinned Bun first on PATH; or else script."),
        "out_dir": attr.string(mandatory = True, doc = "The directory, from directory, the script writes: the target's output."),
        "directory": attr.string(doc = "The directory, from the root, the script runs in; this package's when empty."),
        "env": attr.string_dict(doc = "The environment the script reads beyond build.sh's."),
        "overlay": attr.label(
            allow_single_file = True,
            doc = "A directory whose files are copied onto the workspace at their paths from the root.",
        ),
        "install_names": attr.label_list(
            allow_files = [".txt"],
            doc = "The paths of the install that the build holds, the names.txt of each workspace whose packages it reads; the whole install when empty.",
        ),
        "memory": attr.int(
            default = 0,
            values = [0] + sorted(_BUN_BUILD_MEMORY.keys()),
            doc = "The MB of memory the build holds at its peak, reserved from Bazel's local resources; 0 for Bazel's 250 MB.",
        ),
        "_build": attr.label(default = "//bazel/bun:build.sh", executable = True, cfg = "exec", allow_single_file = True),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
        "_install_archive": attr.label(default = "@bun_checkout//:install", allow_single_file = True),
        "_install_inputs": attr.label(default = "//:bun_install_inputs"),
        "_publisher": attr.label(default = "//bazel/tools:bun-checkout.sh", allow_single_file = True),
    },
    doc = "A package script's or a command's output directory, built with the pinned Bun and the workspace's install.",
)

def _bun_output_impl(ctx):
    sources = {}
    for file in ctx.files.srcs + ctx.files._install_inputs:
        if not file.is_source:
            fail("%s: %s is built by another target, and bun_output copies source files by their paths from the root" % (ctx.label, file.short_path))
        sources[file.path] = file
    listing = ctx.actions.declare_file(ctx.label.name + ".files")
    ctx.actions.write(listing, "".join([path + "\n" for path in sorted(sources.keys())]))
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run(
        executable = ctx.executable._output,
        arguments = [
            ctx.file._bun.path,
            ctx.file._publisher.path,
            ctx.file._install_archive.path,
            listing.path,
            output.path,
        ] + ctx.attr.command,
        inputs = depset(
            [listing, ctx.file._bun, ctx.file._publisher] + sources.values() + ctx.files.tools,
            transitive = [ctx.attr._install_archive[DefaultInfo].default_runfiles.files, ctx.attr._install_archive[DefaultInfo].files],
        ),
        outputs = [output],
        env = {
            "BUN_OUTPUT_TOOLS": " ".join([file.path for file in ctx.files.tools]),
            "PATH": "/usr/bin:/bin",
        },
        mnemonic = "BunOutput",
        progress_message = "Building %%{label} (%s)" % " ".join(ctx.attr.command),
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

bun_output = rule(
    implementation = _bun_output_impl,
    attrs = {
        "srcs": attr.label_list(
            allow_files = True,
            mandatory = True,
            doc = "Every file the command reads, each a source file, copied under its path from the root.",
        ),
        "command": attr.string_list(
            mandatory = True,
            doc = "The command, run from the copy's root; the output directory is its last argument.",
        ),
        "tools": attr.label_list(
            allow_files = True,
            cfg = "exec",
            doc = "Programs the command runs, each one executable file, put first on its PATH under its own name: a tool of this repository's pins (//bazel/tools:jq) in place of the host's.",
        ),
        "_output": attr.label(default = "//bazel/bun:output.sh", executable = True, cfg = "exec", allow_single_file = True),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
        "_install_archive": attr.label(default = "@bun_checkout//:install", allow_single_file = True),
        "_install_inputs": attr.label(default = "//:bun_install_inputs"),
        "_publisher": attr.label(default = "//bazel/tools:bun-checkout.sh", allow_single_file = True),
    },
    doc = "A directory a command writes outside its copy of the declared files, run with the pinned Bun and the workspace's install.",
)
