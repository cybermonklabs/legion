"""The vet findings of a package whose tests are dear to compile, read without compiling them.

A test's vet twin (vet.bzl) lints its internal and its external test files. The lint of the external files
reads the package compiled with its internal test files, and rules_go asks for that compile even where the
test has no external file. vet_findings asks the twin for the findings of the internal files alone, which need
no compile of the tests, and fails on an external test file, which it would leave unread. It takes the few
external files that its caller names: those that need this package's own test files in their program, so that no
other package can hold them. The validation of the test's own build vets them, for that build's platform and
tags alone.

The vet then no longer reports what only the compiler finds in a test file, such as a wrong //go:embed. A
test target that builds the file does. Use it where some test target builds each test file.
"""

# A file without the package's own clause on a line by itself is refused too: Go allows comments around a clause.
_CHECK = """set -eu
out=$1 label=$2 package=$3 named=$4
shift 4
external=$(grep -lE '^(.*[*]/)?[[:space:]]*package[[:space:]]+[A-Za-z0-9_]+_test([^A-Za-z0-9_]|$)' -- "$@") || [ $? -eq 1 ]
other=$(grep -LxF "package $package" -- "$@") || [ $? -eq 1 ]
hint=
[ -z "$named" ] || hint=" If it also needs what only this package's own test files declare, it goes into one of these: $named. Only the build of their test vets them."
for file in $(printf '%s\\n' $external $other | sort -u); do
  echo "$file: $label vets only files with the line 'package $package'. A test that uses the package from outside goes into ${label%%:*}/integration.$hint" >&2
done
[ -z "$external$other" ]
: > "$out"
"""

def _vet_findings_impl(ctx):
    findings = ctx.attr.twin[OutputGroupInfo].nogo_fix.to_list()
    internal = [directory for directory in findings if directory.basename.endswith(".internal_nogo")]
    if len(internal) != 1:
        fail("%s: wanted one directory of internal findings from %s, found %s" % (ctx.label, ctx.attr.twin.label, findings))

    srcs = [file for file in ctx.files.srcs if file not in ctx.files.external]
    checked = ctx.actions.declare_file(ctx.label.name + ".checked")
    ctx.actions.run_shell(
        inputs = srcs,
        outputs = [checked],
        arguments = [
            checked.path,
            "//%s:%s" % (ctx.label.package, ctx.label.name),
            ctx.label.package.rpartition("/")[2],
            " ".join([file.basename for file in ctx.files.external]),
            ctx.actions.args().add_all(srcs),
        ],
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

def _vet_findings_targets_impl(name, visibility, srcs, external, twin):
    _vet_findings(
        name = name,
        testonly = True,
        srcs = srcs,
        external = external,
        # The kinds that vet_targets (vet.bzl) gathers.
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
      test: the go_test whose tests no vet compiles. It is declared above and has no external test file but those
        of `external`.
      external: the external test files that only the build of `test` vets.
      visibility: who may read the findings.
    """
    twin = native.existing_rule(test + "_vet")
    if not twin:
        fail("//%s:%s: %s has no vet twin above" % (native.package_name(), name, test))
    for file in external:
        if ":" + file not in twin["srcs"]:
            fail("//%s:%s: %s is no source of %s" % (native.package_name(), name, file, test))
    _vet_findings_targets(
        name = name,
        srcs = list(twin["srcs"]),
        external = external,
        twin = ":" + test + "_vet",
        visibility = visibility,
    )
