<<<<<<< conflict 1 of 3
+++++++ pzyxmrsk 4f778736 "Merge main a1394b1a into legion/LINUX-3461 (LINUX-3461)"
"""The Bun test macros, and the one Bun build rule.
%%%%%%% diff from: puwmnqku a1394b1a "ci: keep per-run values and unread files out of test cache keys (#9456)"
\\\\\\\        to: xnqukkmk b595a87a "ci(dispatch-browser): build the web app and binaries in Bazel, so one tree keys one browser result (#9454)"
-"""The Bun test macros.
+"""The Bun test macros, and the Bun build rule.
>>>>>>> conflict 1 of 3 ends

bun_test: one `bun test` run of a workspace package (or of one test directory outside a
  workspace). The package's main run is named bun_test; a second run a job reports on its own is
  bun_test_<lane>. Its srcs are the test files it runs; the macro puts them in the sh_test's data,
  where bazel/test-inventory.sh finds them.
  The runner passes Bun's JUnit reporter, so Bazel's test.xml holds each test file's results.
bun_script_test: one other step of a package that a job runs (typecheck, build, lint, pack, ...),
  as `bun run <script>` or as its own command, named after the step.
bun_build: a package script that writes a directory (a web app's bundle), as a build action whose
  output is that directory, so the targets that read it hold its bytes and the remote cache holds
  the build.

<<<<<<< conflict 2 of 3
%%%%%%% diff from: puwmnqku a1394b1a "ci: keep per-run values and unread files out of test cache keys (#9456)"
\\\\\\\        to: pzyxmrsk 4f778736 "Merge main a1394b1a into legion/LINUX-3461 (LINUX-3461)"
 Both run bazel/bun/runner.sh, which copies the files the target declares into $TEST_TMPDIR and
 runs there, so a file the target does not declare is missing when it runs. Every target holds the
 pinned Bun, .bun-version and //:bazel_pins; a target with the install (install = True, the
 default) also holds the node_modules repository and //:bun_install_inputs (bun.lock, the
 manifests, patches/ and .bun-version), so a change to any of them reaches it.
+
+bun_build: one output a Bun command writes, as a build action (a genrule), for a file a
+  non-Bun target consumes, such as a bundle Go embeds.
+++++++ xnqukkmk b595a87a "ci(dispatch-browser): build the web app and binaries in Bazel, so one tree keys one browser result (#9454)"
The two test macros run bazel/bun/runner.sh, which copies the files the target declares into
$TEST_TMPDIR and runs there, so a file the target does not declare is missing when it runs. Every
target holds the pinned Bun, .bun-version and //:bazel_pins; a target with the install (install =
True, the default) also holds the node_modules repository and //:bun_install_inputs (bun.lock, the
manifests, patches/ and .bun-version), so a change to any of them reaches it. bun_build runs
bazel/bun/build.sh, which makes the same copy and publishes the install into it from its declared
archive, @bun_checkout//:install, with bazel/tools/bun-checkout.sh.
>>>>>>> conflict 2 of 3 ends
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

def _runner_test(name, command, data, install, directory, junit, before, tmpdir_left_empty, env, tags, checkout = False, git_index = False, store_in_copy = False, output_files = [], **kwargs):
    options = []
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
<<<<<<< conflict 3 of 3
%%%%%%% diff from: puwmnqku a1394b1a "ci: keep per-run values and unread files out of test cache keys (#9456)"
\\\\\\\        to: pzyxmrsk 4f778736 "Merge main a1394b1a into legion/LINUX-3461 (LINUX-3461)"
+
+def bun_build(
+        name,
+        out,
+        srcs,
+        command,
+        directory = ".",
+        **kwargs):
+    """One output a Bun command writes, as a build action.
+
+    bazel/bun/build.sh copies the files srcs declares into a directory of the action's own, links
+    the install's node_modules into it as the test runner does, and runs command there. The
+    action holds the pinned Bun, .bun-version and //:bun_install_inputs, so a change to Bun, the
+    lock, a manifest or a patch builds the output again; it reads the install's node_modules
+    beside @bun_deps//:package.json, as every Bun test target does.
+
+    Args:
+      name: the target's name.
+      out: the one file the command writes.
+      srcs: every file the command reads, the script among them.
+      command: the command's words; each @OUT@ becomes the output's absolute path, and a first
+        word `bun` runs the pinned Bun.
+      directory: the directory, from the root, the command runs in.
+      **kwargs: passed to genrule.
+    """
+    files = " ".join(["$(locations %s)" % src for src in srcs + ["//:.bun-version"]])
+    native.genrule(
+        name = name,
+        srcs = srcs + ["//:.bun-version"] + _INSTALL,
+        outs = [out],
+        tools = [
+            "//bazel/bun:build.sh",
+            "@bun//:bun",
+        ],
+        cmd = "$(location //bazel/bun:build.sh) $(location @bun//:bun) $(location @bun_deps//:package.json) {directory} $@ {files} -- {command}".format(
+            command = " ".join(["'%s'" % word for word in command]),
+            directory = directory,
+            files = files,
+        ),
+        **kwargs
+    )
+++++++ xnqukkmk b595a87a "ci(dispatch-browser): build the web app and binaries in Bazel, so one tree keys one browser result (#9454)"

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
>>>>>>> conflict 3 of 3 ends
