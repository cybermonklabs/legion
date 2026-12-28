"""The vet findings of a package whose tests are dear to compile, read without compiling them.

A test's vet twin (vet.bzl) lints its internal and its external test files. The lint of the external files
reads the package compiled with its internal test files, and where an external file imports the package
through another one, rules_go builds each package between the two again. vet_findings asks the twin for the
findings of the internal files alone, which need no compile of the tests, and lints the external files as a
library that imports the package, as any other package does. So an external file is held to what the package
itself exports: a helper that only an internal test file exports is undefined there.

The vet then no longer reports what only the compiler finds in a test file, such as a wrong //go:embed. A
test target that builds the file does. Use it where some test target builds each test file.
"""

load("@rules_go//go:def.bzl", "go_library")

_CHECK = """set -eu
out=$1 listed=$2 label=$3
shift 3
awk -v label="$label" '
  FILENAME == ARGV[1] { listed[$0] = 1; next }
  FNR == 1 { found = 0 }
  found || !/^package / { next }
  {
    found = 1
    external = $2 ~ /_test$/
    if (external && !(FILENAME in listed)) {
      print FILENAME ": an external test file that no vet reads. Name it in external of " label "."
      bad = 1
    }
    if (!external && FILENAME in listed) {
      print FILENAME ": no external test file. Take it out of external of " label "."
      bad = 1
    }
  }
  END { exit bad }
' "$listed" "$@" >&2
: > "$out"
"""

def _vet_findings_impl(ctx):
    findings = ctx.attr.twin[OutputGroupInfo].nogo_fix.to_list()
    internal = [directory for directory in findings if directory.basename.endswith(".internal_nogo")]
    if len(internal) != 1:
        fail("%s: wanted one directory of internal findings from %s, found %s" % (ctx.label, ctx.attr.twin.label, findings))

    listed = ctx.actions.declare_file(ctx.label.name + ".external")
    ctx.actions.write(listed, "".join([file.path + "\n" for file in ctx.files.external]))
    checked = ctx.actions.declare_file(ctx.label.name + ".checked")
    ctx.actions.run_shell(
        inputs = ctx.files.srcs + [listed],
        outputs = [checked],
        arguments = [checked.path, listed.path, "//%s:%s" % (ctx.label.package, ctx.label.name), ctx.actions.args().add_all(ctx.files.srcs)],
        command = _CHECK,
        mnemonic = "VetExternalTests",
        use_default_shell_env = True,
    )
    return [OutputGroupInfo(nogo_fix = depset(
        internal + [checked],
        transitive = [target[OutputGroupInfo].nogo_fix for target in ctx.attr.others],
    ))]

_vet_findings = rule(
    implementation = _vet_findings_impl,
    attrs = {
        "external": attr.label_list(allow_files = [".go"]),
        "others": attr.label_list(providers = [OutputGroupInfo]),
        "srcs": attr.label_list(allow_files = [".go"], mandatory = True),
        "twin": attr.label(mandatory = True, providers = [OutputGroupInfo]),
    },
)

def _vet_findings_targets_impl(name, visibility, external, srcs, twin):
    _vet_findings(
        name = name,
        testonly = True,
        srcs = srcs,
        external = external,
        # The kinds that vet_targets (vet.bzl) gathers. The library of the external files is one of them.
        others = sorted([
            ":" + target["name"]
            for target in native.existing_rules().values()
            if target["kind"] in ["go_library", "nogo_test_findings"] and target["name"] != twin.name
        ]),
        tags = ["manual"],
        twin = twin,
        visibility = visibility,
    )

_vet_findings_targets = macro(
    implementation = _vet_findings_targets_impl,
    attrs = {
        "external": attr.label_list(allow_files = [".go"], configurable = False),
        "srcs": attr.label_list(allow_files = [".go"], mandatory = True, configurable = False),
        "twin": attr.label(mandatory = True, configurable = False),
    },
    finalizer = True,
)

def vet_findings(name, test, external = [], visibility = None):
    """The findings of every Go library and test of this package, for go_vet's data in place of :vet_inputs.

    Args:
      name: the target's name.
      test: the go_test whose tests no vet compiles. It is declared above.
      external: its external test files. A wrong list fails the vet.
      visibility: who may read the findings.
    """
    twin = native.existing_rule(test + "_vet")
    if not twin:
        fail("//%s:%s: %s has no vet twin above" % (native.package_name(), name, test))
    if external:
        library = native.existing_rule(twin["embed"][0].removeprefix(":"))
        go_library(
            name = test + "_external_vet",
            testonly = True,
            srcs = external,
            importpath = library["importpath"] + "_test",
            tags = ["manual"],
            visibility = ["//visibility:private"],
            deps = list(twin["deps"]) + list(twin["embed"]),
        )
    _vet_findings_targets(
        name = name,
        external = external,
        srcs = list(twin["srcs"]),
        twin = ":" + test + "_vet",
        visibility = visibility,
    )
