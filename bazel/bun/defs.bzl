"""The Bun test macros.

bun_test: one `bun test` run of a workspace package (or of one test directory outside a
  workspace). The package's main run is named bun_test; a second run a job reports on its own is
  bun_test_<lane>. Its srcs are the test files it runs; the macro puts them in the sh_test's data,
  where bazel/test-inventory.sh finds them.
  The runner passes Bun's JUnit reporter, so Bazel's test.xml holds each test file's results.
bun_script_test: one other step of a package that a job runs (typecheck, build, lint, pack, ...),
  as `bun run <script>` or as its own command, named after the step.

Both run bazel/bun/runner.sh, which copies the files the target declares into $TEST_TMPDIR and
runs there, so a file the target does not declare is missing when it runs. Every target holds the
pinned Bun, .bun-version and //:bazel_pins; a target with the install (install = True, the
default) also holds the node_modules repository and //:bun_install_inputs (bun.lock, the
manifests, patches/ and .bun-version), so a change to any of them reaches it.
A copied target that declares //:contracts_generation_inputs or //:contracts_fixture_inputs also
receives //packages/contracts:generated, the one generation action's tree and stamp. The runner
places those outputs before its script runs; checkout targets never receive this preparation.
"""

load("@bazel_skylib//lib:shell.bzl", "shell")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/sh:defs.bzl", "test_tags")

_PINS = [
    "@bun//:bun",
    "//:.bun-version",
    "//:bazel_pins",
]

_INSTALL = [
    "@bun_deps//:package.json",
    "//:bun_install_inputs",
]

# The registered command still runs before every consumer. Copied targets receive the shared
# generated tree first, so this command checks its stamp without running a generator.
# A fixture test additionally holds //:contracts_fixture_inputs.
GENERATE_CONTRACTS = "bun run contracts"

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

def _runner_test(name, command, data, install, directory, junit, before, tmpdir_left_empty, env, tags, checkout = False, git_index = False, store_in_copy = False, output_files = [], **kwargs):
    options = []
    if not checkout and any([label in data for label in [
        "//:contracts_generation_inputs",
        "//:contracts_fixture_inputs",
    ]]):
        data = data + ["//packages/contracts:generated"]
        options += ["--contracts-tree", "$(rlocationpath //packages/contracts:generated)"]
    if junit:
        options.append("--junit")
    if tmpdir_left_empty:
        options.append("--tmpdir-left-empty")
    if checkout:
        if install or "no-sandbox" not in (tags or []):
            fail("%s: a run in the checkout takes install = False and the tag no-sandbox" % name)
        options.append("--checkout")
    if git_index:
        options.append("--git-index")
    if store_in_copy:
        if not install:
            fail("%s: store_in_copy places the install's store, so it takes install = True" % name)
        options.append("--store-in-copy")
    for path in output_files:
        # As in bazel/sh/defs.bzl, quote one word for Bazel's tokenizing of args.
        # These paths are literal: escape $ against Make-variable expansion too.
        options += ["--output-file", shell.quote(path.replace("$", "$$"))]
    env = dict(env or {})
    if before:
        # Bazel expands Make variables in env: each $ of the script is written $$ for it.
        env["BUN_RUNNER_BEFORE"] = before.replace("$", "$$")
    tags = test_tags(list(tags or []))
    if not install:
        # .github/scripts/ci-bazel-jobs.test.sh's lock-inputs case holds the install's inputs to
        # every Bun target but these.
        tags.append("bun-no-install")
    sh_test(
        name = name,
        srcs = ["//bazel/bun:runner.sh"],
        # A file a target names twice (a package glob and a shared list both holding it) is
        # named once: Bazel refuses a label given twice in one attribute.
        data = {label: None for label in data + _PINS + (_INSTALL if install else [])}.keys(),
        args = [
            "$(rlocationpath @bun//:bun)",
            "$(rlocationpath @bun_deps//:package.json)" if install else "-",
            # The root is `.`: Bazel's tokenizing of args drops an empty word.
            (directory if directory != None else native.package_name()) or ".",
        ] + options + ["--"] + command,
        env = env,
        tags = tags,
        **kwargs
    )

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
        git_index = False,
        store_in_copy = False,
        env = None,
        tags = None,
        output_files = [],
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
      git_index: make the copy a git repository whose index holds the copied files the
        checkout's index holds, for tests that ask git which files the checkout tracks.
      store_in_copy: put the install's store inside the copy (hard links where the filesystem
        allows them) for tests that hold what a build reads to paths inside the repository.
      env: the environment the tests read beyond the runner's.
      tags: Bazel's tags.
      output_files: files relative to the command's directory to keep in Bazel's undeclared
        outputs, under the same paths, after the command, pass or fail. Paths must be relative
        with no .. component. A missing, unreadable or uncopied file fails an otherwise
        successful command; a command's own nonzero status is preserved. Empty keeps no files.
      **kwargs: passed to sh_test.
    """
    command = ["bun", "run", script] if script else ["bun", "test"]
    _runner_test(name, command + bun_args, srcs + data, install, directory, True, before, tmpdir_left_empty, env, tags, checkout = checkout, git_index = git_index, store_in_copy = store_in_copy, output_files = output_files, **kwargs)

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
      **kwargs: passed to sh_test.
    """
    if command == None:
        command = ["bun", "run", script or name] + bun_args
    elif script or bun_args:
        fail("bun_script_test %s: command replaces script and bun_args" % name)
    _runner_test(name, command, data, install, directory, False, before, False, env, tags, **kwargs)

def _contracts_generation_impl(ctx):
    tree = ctx.actions.declare_directory(ctx.label.name + ".tree")
    sources = ctx.actions.declare_file(ctx.label.name + ".sources")
    ctx.actions.write(
        sources,
        "".join(["%s\t%s\n" % (file.path, file.short_path) for file in ctx.files.srcs]),
    )
    ctx.actions.run_shell(
        inputs = depset(ctx.files.srcs + [sources, ctx.file._install, ctx.file._runner]),
        tools = [ctx.file._bun, ctx.file._dispatch],
        outputs = [tree],
        arguments = [
            ctx.file._runner.path,
            ctx.file._bun.path,
            ctx.file._install.path,
            sources.path,
            tree.path,
            ctx.file._dispatch.path,
        ],
        command = """
export TEST_SRCDIR="$PWD"
TEST_TMPDIR=$(mktemp -d "${TMPDIR:-/tmp}/bun-contracts.XXXXXX")
export TEST_TMPDIR
trap 'rm -rf -- "$TEST_TMPDIR"' EXIT
bash "$1" "$2" "$3" . --sources "$4" --contracts-output "$5" --dispatch-bin "$6" -- bun run contracts
""",
        use_default_shell_env = True,
        execution_requirements = {
            "no-sandbox": "1",
            "requires-network": "1",
        },
        mnemonic = "ContractsGeneration",
        progress_message = "Generating registered contracts once",
    )
    return [DefaultInfo(files = depset([tree]), runfiles = ctx.runfiles(files = [tree]))]

contracts_generation = rule(
    implementation = _contracts_generation_impl,
    attrs = {
        "srcs": attr.label_list(allow_files = True, mandatory = True),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
        # Target configuration shares Dispatch's compile cache with the services build.
        "_dispatch": attr.label(default = "//packages/envoy/cmd/dispatch:dispatch", allow_single_file = True),
        "_install": attr.label(default = "@bun_deps//:package.json", allow_single_file = True),
        "_runner": attr.label(default = "//bazel/bun:runner.sh", allow_single_file = True),
    },
    doc = "The registered generated outputs and stamp, from one copy of the declared generation inputs.",
)
