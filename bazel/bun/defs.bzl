"""The Bun test macros, and the Bun build rules.

bun_test: one `bun test` run of a workspace package (or of one test directory outside a
  workspace). The package's main run is named bun_test; a second run a job reports on its own is
  bun_test_<lane>. Its srcs are the test files it runs; the macro puts them in the sh_test's data,
  where bazel/test-inventory.sh finds them.
  The runner passes Bun's JUnit reporter, so Bazel's test.xml holds each test file's results; a
  check (an executable given as `check`) runs over that report once the run has passed.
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
also hold the node_modules repository and //:bun_install_inputs. A deadline bounds the whole
run through //bazel/sh:deadline.sh. bun_build and bun_output use bazel/bun/build.sh and
bazel/bun/output.sh and the declared @bun_checkout//:install archive to publish the install into
their build copy.
"""

load("@bazel_skylib//lib:shell.bzl", "shell")
load("//bazel/sh:defs.bzl", "deadline_test", "job_url_inherit", "test_tags")

_PINS = [
    "@bun//:bun",
    "//:.bun-version",
    "//:bazel_pins",
]

_INSTALL = [
    "@bun_deps//:package.json",
    "//:bun_install_inputs",
]

# A `before` for a target whose tests read packages/contracts/dist (Playwright's Node, which reads
# the package's built modules): the contracts build in the target's own copy, which then holds
# //packages/contracts:srcs. Nothing commits dist/, and the build takes under a second.
BUILD_CONTRACTS = "(cd packages/contracts && bun run build)"

# A `before` for a target that compiles or reads @legion/contracts' Dispatch API modules, or reads
# the OpenAPI documents (packages/contracts/schemas/dispatch-openapi*.json) assembled from their
# committed entries, and runs no gen-api.ts of its own (the typechecks of the script directories,
# the test lanes of packages/dispatch and the suites that import envoy-client's route-answers.ts
# among them): the root manifest's postinstall, which the install of bazel/bun/repositories.bzl
# does not run (--ignore-scripts), in the target's own copy. The target holds
# //packages/contracts:api_documents.
GEN_API = "bun packages/contracts/scripts/gen-api.ts"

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

def _runner_test(name, command, data, install, directory, junit, before, tmpdir_left_empty, env, tags, checkout = False, git_index = False, store_in_copy = False, output_files = [], deadline = None, check = None, **kwargs):
    options = []
    if junit:
        options.append("--junit")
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
        # bazel/test-inventory.sh's lock-inputs check holds the install's inputs to every Bun target
        # but these.
        tags.append("bun-no-install")
    deadline_test(
        name = name,
        src = "//bazel/bun:runner.sh",
        deadline = deadline,
        # A file a target names twice (a package glob and a shared list both holding it) is
        # named once: Bazel refuses a label given twice in one attribute.
        data = {label: None for label in data + _PINS + (_INSTALL if install else []) + ([check] if check else [])}.keys(),
        args = [
            "$(rlocationpath @bun//:bun)",
            "$(rlocationpath @bun_deps//:package.json)" if install else "-",
            # The root is `.`: Bazel's tokenizing of args drops an empty word.
            (directory if directory != None else native.package_name()) or ".",
        ] + options + ["--"] + command,
        env = env,
        env_inherit = job_url_inherit(kwargs.pop("env_inherit", None), tags),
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
        deadline = None,
        output_files = [],
        check = None,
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
      deadline: the hard outer deadline of the run, in whole seconds.
      output_files: files relative to the command's directory to keep in Bazel's undeclared
        outputs, under the same paths, after the command, pass or fail. Paths must be relative
        with no .. component. A missing, unreadable or uncopied file fails an otherwise
        successful command; a command's own nonzero status is preserved. Empty keeps no files.
      check: the label of an executable the runner runs once the run has passed, over its JUnit
        report: `<check> $XML_OUTPUT_FILE`, from the run's directory with its environment. The test
        fails with the check's status when the check fails. The check joins data.
      **kwargs: passed to sh_test.
    """
    command = ["bun", "run", script] if script else ["bun", "test"]
    _runner_test(name, command + bun_args, srcs + data, install, directory, True, before, tmpdir_left_empty, env, tags, checkout = checkout, git_index = git_index, store_in_copy = store_in_copy, output_files = output_files, deadline = deadline, check = check, **kwargs)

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
      **kwargs: passed to sh_test.
    """
    if command == None:
        command = ["bun", "run", script or name] + bun_args
    elif script or bun_args:
        fail("bun_script_test %s: command replaces script and bun_args" % name)
    _runner_test(name, command, data, install, directory, False, before, False, env, tags, deadline = deadline, **kwargs)

def _bun_build_impl(ctx):
    directory = ctx.attr.directory or ctx.label.package
    sources = {}
    for file in ctx.files.srcs + ctx.files._install_inputs:
        if not file.is_source:
            fail("%s: %s is built by another target, and bun_build copies source files by their paths from the root" % (ctx.label, file.short_path))
        sources[file.path] = file
    listing = ctx.actions.declare_file(ctx.label.name + ".files")
    ctx.actions.write(listing, "".join([path + "\n" for path in sorted(sources.keys())]))
    output = ctx.actions.declare_directory(ctx.label.name)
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
        ],
        inputs = depset(
            [listing, ctx.file._bun, ctx.file._publisher] + sources.values(),
            transitive = [ctx.attr._install_archive[DefaultInfo].default_runfiles.files, ctx.attr._install_archive[DefaultInfo].files],
        ),
        outputs = [output],
        # No PATH of the host's beyond the system directories: build.sh puts the pinned Bun first,
        # as bun, bunx and node.
        env = dict(ctx.attr.env, PATH = "/usr/bin:/bin"),
        mnemonic = "BunBuild",
        progress_message = "Building %%{label} (bun run %s in %s)" % (ctx.attr.script, directory),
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
        "script": attr.string(mandatory = True, doc = "The package.json script, run as `bun --bun run <script>`."),
        "out_dir": attr.string(mandatory = True, doc = "The directory, from directory, the script writes: the target's output."),
        "directory": attr.string(doc = "The directory, from the root, the script runs in; this package's when empty."),
        "env": attr.string_dict(doc = "The environment the script reads beyond build.sh's."),
        "_build": attr.label(default = "//bazel/bun:build.sh", executable = True, cfg = "exec", allow_single_file = True),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
        "_install_archive": attr.label(default = "@bun_checkout//:install", allow_single_file = True),
        "_install_inputs": attr.label(default = "//:bun_install_inputs"),
        "_publisher": attr.label(default = "//bazel/tools:bun-checkout.sh", allow_single_file = True),
    },
    doc = "A package script's output directory, built with the pinned Bun and the workspace's install.",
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
        # No PATH of the host's beyond the system directories: output.sh puts the pinned Bun first,
        # as bun, bunx and node, and each of tools under its own name.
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
