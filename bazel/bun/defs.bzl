"""The Bun test macros, and the rule of the manifest fields they hold.

bun_test: one `bun test` run of a workspace package (or of one test directory outside a
  workspace). The package's main run is named bun_test; a second run a job reports on its own is
  bun_test_<lane>. Its srcs are the test files it runs; the macro puts them in the sh_test's data,
  where bazel/test-inventory.sh finds them.
  The runner runs it under .github/scripts/bun_test_run.py, which appends Bun's JUnit reporter and
  fails a run whose record .github/scripts/bun_test_record.py's rule does not read as whole (no
  report, a report that is not whole, or a hook or worker entry that failed), and Bazel's test.xml
  is the report Bun wrote.
bun_script_test: one other step of a package that a job runs (typecheck, build, lint, pack, ...),
  as `bun run <script>` or as its own command, named after the step.
bun_manifest_fields: the read fields of one workspace manifest, as package_fields.json beside it
  (tools/bazelci/cmd/bun-manifest-fields): the fields a Bun target's commands read of a workspace
  other than their own (what `bun install`, Bun's module resolution and its bundler read, and what
  the dashboard's build writes its notices from), with those of each workspace it links with a
  `workspace:` version, transitively.

Both macros run bazel/bun/runner.sh, which copies the files the target declares into $TEST_TMPDIR
and runs there, so a file the target does not declare is missing when it runs. Every target holds
the pinned Bun, .bun-version and //:bazel_pins, and a bun_test also holds bun_test_run.py and the
module of the rule it imports (//bazel/bun:bun_test_run). A target with the install
(install = True, the default) also holds the complete node_modules repository archive,
its install_fields.json, //:bun_install_inputs (bun.lock, the root manifest's fields, patches/, the proof SDK's tarballs
and .bun-version) and the package_fields of each workspace it installs from (BUN_WORKSPACES), so
a change to a read field in a manifest it installs from reaches it. A change to another
field of another workspace's manifest it installs from leaves the target's action key the same, so
a run that reads the cache serves the target from it; CI's change selection (bazel-diff) still
reaches the target, since the field rule's input is that whole manifest. Its own workspace's
manifest is a source of the target whole, through the package's files; the runner puts each other
manifest's package_fields.json in place of that manifest. A target that bazel/fetch/targets.json
lists, one that fetches at its own run time, also holds its own marker of @cache_fetch_drill
(bazel/fetch/defs.bzl), which the copy leaves out. A target that runs a tool of
bazel/tools/defs.bzl names it in `tools`: it holds the tool, and runs with the tool's variables and
its directory first on PATH.
"""

load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/fetch:defs.bzl", "fetch_marker")
load("//bazel/tools:defs.bzl", "tool_attributes")

_PINS = [
    "@bun//:bun",
    "//:.bun-version",
    "//:bazel_pins",
]

_INSTALL = [
    "@bun_deps//:install_fields.json",
    "@bun_deps//:files",
    "//:bun_install_inputs",
]

# The wrapper a bun_test runs its command under (runner.sh's --junit), with the module of the rule
# it imports.
_WRAPPER = ["//bazel/bun:bun_test_run"]

# The workspaces the root manifest lists, each the directory of its manifest from the root, with
# the Bazel package whose BUILD file owns that manifest and its package_fields: the directory
# itself, but for packages/dispatch/e2e (@legion/dispatch-e2e), a directory of the package
# packages/dispatch. A target installs from the deepest workspace whose directory holds its
# package and from each workspace whose manifest its package owns, as well as from the root: its
# files resolve their imports through those workspaces' node_modules.
# .github/scripts/ci-bazel-jobs.test.sh's lock-inputs case holds each Bun target to the
# package_fields of those workspaces. The root BUILD.bazel builds //:bun_workspace_fields and
# //:bun_frozen_install_inputs from it.
BUN_WORKSPACES = {
    "docs/site": "docs/site",
    "packages/cipher-client": "packages/cipher-client",
    "packages/claude-envoy": "packages/claude-envoy",
    "packages/contracts": "packages/contracts",
    "packages/dispatch": "packages/dispatch",
    "packages/dispatch/e2e": "packages/dispatch",
    "packages/envoy-client": "packages/envoy-client",
    "packages/envoy/internal/dispatch/pmdoc/gen": "packages/envoy/internal/dispatch/pmdoc/gen",
    "packages/pi-envoy": "packages/pi-envoy",
    "packages/pi-legion": "packages/pi-legion",
    "packages/pi-shared": "packages/pi-shared",
    "packages/proof-editor": "packages/proof-editor",
    "packages/test-fixtures": "packages/test-fixtures",
    "scripts": "scripts",
}

def bun_workspace_file(workspace, name):
    """The label of name (package.json, or package_fields) in the directory of a workspace."""
    package = BUN_WORKSPACES[workspace]
    if workspace == package:
        return "//%s:%s" % (package, name)
    return "//%s:%s/%s" % (package, workspace[len(package) + 1:], name)

def _workspace_fields(package):
    """The package_fields of each workspace a target of package installs from (BUN_WORKSPACES), or
    none outside every workspace."""
    found = None
    for workspace in BUN_WORKSPACES:
        if package == workspace or package.startswith(workspace + "/"):
            if found == None or len(workspace) > len(found):
                found = workspace
    installed = [found] if found != None else []
    installed += [workspace for workspace, owner in BUN_WORKSPACES.items() if owner == package and workspace != found]
    return [bun_workspace_file(workspace, "package_fields") for workspace in installed]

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

def _runner_test(name, command, data, install, directory, junit, before, tmpdir_left_empty, env, tags, tools, checkout = False, git_index = False, store_in_copy = False, **kwargs):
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
    tools = tool_attributes(tools)
    env = dict(env or {}) | tools.env
    if before:
        # Bazel expands Make variables in env: each $ of the script is written $$ for it.
        env["BUN_RUNNER_BEFORE"] = before.replace("$", "$$")
    tags = list(tags or [])
    held = data + _PINS + tools.data
    if junit:
        held += _WRAPPER
    if install:
        held += _INSTALL + _workspace_fields(native.package_name())
    else:
        # .github/scripts/ci-bazel-jobs.test.sh's lock-inputs case holds the install's inputs to
        # every Bun target but these.
        tags.append("bun-no-install")
    sh_test(
        name = name,
        srcs = ["//bazel/bun:runner.sh"],
        # A file a target names twice (a package glob and a shared list both holding it, or the
        # workspace's package_fields the macro adds and a BUILD file names too) is named once:
        # Bazel refuses a label given twice in one attribute, however it is spelled.
        data = {native.package_relative_label(label): label for label in held + fetch_marker(name)}.values(),
        args = [
            "$(rlocationpath @bun//:bun)",
            "$(rlocationpath @bun_deps//:install_fields.json)" if install else "-",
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
        tools = [],
        **kwargs):
    """One `bun test` run: the test files srcs.

    Args:
      name: bun_test, or bun_test_<lane> for a second run the job reports on its own.
      srcs: the test files the run reaches.
      data: every other file the tests read: the package's sources, the srcs filegroups of the
        workspace packages it imports, and the files of other packages its tests open.
      script: the package.json script that runs the tests, as its job runs them (`bun run test`),
        which must be one `bun test` command; None runs `bun test` itself.
      bun_args: arguments after `bun run <script>`, or after `bun test` when script is None. The
        wrapper refuses a reporter, more than one -t, and a -t pattern that is not a literal name.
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
      tools: the tools of bazel/tools/defs.bzl the tests run, held in data and found through the
        variables that file names, their directories first on PATH.
      **kwargs: passed to sh_test.
    """
    command = ["bun", "run", script] if script else ["bun", "test"]
    _runner_test(name, command + bun_args, srcs + data, install, directory, True, before, tmpdir_left_empty, env, tags, tools, checkout = checkout, git_index = git_index, store_in_copy = store_in_copy, **kwargs)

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
        tools = [],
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
      tools: the tools of bazel/tools/defs.bzl the step runs.
      **kwargs: passed to sh_test.
    """
    if command == None:
        command = ["bun", "run", script or name] + bun_args
    elif script or bun_args:
        fail("bun_script_test %s: command replaces script and bun_args" % name)
    _runner_test(name, command, data, install, directory, False, before, False, env, tags, tools, **kwargs)

_ManifestFieldsInfo = provider(
    doc = "A workspace's package_fields.json, and those of the workspaces it links, transitively.",
    fields = {
        "fields": "File: this workspace's package_fields.json.",
        "closure": "depset of File: fields, and the package_fields.json of each workspace it links, transitively.",
    },
)

def _bun_manifest_fields_impl(ctx):
    out = ctx.actions.declare_file(ctx.label.name + ".json")
    linked = [dep[_ManifestFieldsInfo].fields for dep in ctx.attr.deps]
    args = ctx.actions.args()
    args.add(ctx.file.manifest)
    args.add(out)
    args.add_all(linked)
    ctx.actions.run(
        executable = ctx.executable._tool,
        arguments = [args],
        inputs = [ctx.file.manifest] + linked,
        outputs = [out],
        mnemonic = "BunManifestFields",
        progress_message = "Writing the read fields of %{label}",
    )
    closure = depset([out], transitive = [dep[_ManifestFieldsInfo].closure for dep in ctx.attr.deps])
    return [
        _ManifestFieldsInfo(fields = out, closure = closure),
        DefaultInfo(files = closure, runfiles = ctx.runfiles(transitive_files = closure)),
    ]

_bun_manifest_fields = rule(
    implementation = _bun_manifest_fields_impl,
    attrs = {
        "deps": attr.label_list(providers = [_ManifestFieldsInfo]),
        "manifest": attr.label(allow_single_file = True, mandatory = True),
        "_tool": attr.label(
            cfg = "exec",
            default = "//tools/bazelci/cmd/bun-manifest-fields",
            executable = True,
        ),
    },
)

def bun_manifest_fields(name, deps = [], visibility = ["//visibility:public"], **kwargs):
    """package_fields.json: the read fields of a workspace's package.json
    (tools/bazelci/cmd/bun-manifest-fields), beside that manifest.

    Its files are it and those of each workspace it links, transitively, so a target that holds it
    holds the fields of every manifest it installs from; bazel/bun/runner.sh puts each in place of
    its package.json in a target's copy that does not hold that manifest whole. One a workspace.

    Args:
      name: package_fields, for this package's package.json, the name bazel/bun/runner.sh and the
        macros above find it by; or <directory>/package_fields, for the package.json of a directory
        of this package that is a workspace of its own (bun_workspace_file).
      deps: the package_fields of each workspace the manifest links with a `workspace:` version;
        the action fails when they are not exactly those workspaces.
      visibility: Bazel's visibility; public, since a Bun target of any package may install from it.
      **kwargs: passed to the rule.
    """
    directory, _, base = name.rpartition("/")
    if base != "package_fields":
        fail("bun_manifest_fields %s: name it package_fields, or <directory>/package_fields, the names bazel/bun/runner.sh and _workspace_fields find it by" % name)
    _bun_manifest_fields(
        name = name,
        deps = deps,
        manifest = directory + "/package.json" if directory else "package.json",
        visibility = visibility,
        **kwargs
    )
