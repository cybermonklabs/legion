"""The vet findings of a package whose tests are dear to compile, read without compiling them.

A test's vet twin (vet.bzl) lints its internal and its external test files. The lint of the external files
reads the package compiled with its internal test files, and rules_go asks for that compile even where the
test has no external file. vet_findings asks the twin for the findings of the internal files alone, which need
no compile of the tests, and fails on an external test file, which it would leave unread. It takes an external
file that holds only its package clause, blank imports and plain comments: nothing in it is there to vet, and what
it imports is vetted as every library is. So the tests inside a package can use a library that imports the package.

The vet then no longer reports what only the compiler finds in a test file, such as a wrong //go:embed. A
test target that builds the file does. Use it where some test target builds each test file, and name a library
of the test files that none builds, such as those of another platform, in `compiled`: the vet builds it.
"""

# A file without the package's own clause on a line by itself is refused too: Go allows comments around a clause.
# The lines of a file of blank imports are matched whole, as gofmt writes them, so nothing else hides in one. A
# directive (//go:) is no plain comment.
_CHECK = """set -eu
out=$1 label=$2 package=$3
shift 3
refused=
external=$(grep -lE '^(.*[*]/)?[[:space:]]*package[[:space:]]+[A-Za-z0-9_]+_test([^A-Za-z0-9_]|$)' -- "$@") || [ $? -eq 1 ]
other=$(grep -LxF "package $package" -- "$@") || [ $? -eq 1 ]
blank='^(//.*|package [a-z0-9_]+_test|import _ "[^"]+"|import [(]|[[:blank:]]+(_ "[^"]+"|//.*)|[)])?$'
for file in $(printf '%s\\n' $external $other | sort -u); do
  if grep -qxE "package ${package}_test" -- "$file" && ! grep -qvE "$blank" -- "$file" && ! grep -qE '//go:|// *[+]build' -- "$file"; then
    continue
  fi
  echo "$file: $label vets only files with the line 'package $package', and takes a file of package ${package}_test that holds blank imports alone. A test that uses the package from outside goes into ${label%%:*}/integration." >&2
  refused=1
done
[ -z "$refused" ]
: > "$out"
"""

def _vet_findings_impl(ctx):
    findings = ctx.attr.twin[OutputGroupInfo].nogo_fix.to_list()
    internal = [directory for directory in findings if directory.basename.endswith(".internal_nogo")]
    if len(internal) != 1:
        fail("%s: wanted one directory of internal findings from %s, found %s" % (ctx.label, ctx.attr.twin.label, findings))

    checked = ctx.actions.declare_file(ctx.label.name + ".checked")
    ctx.actions.run_shell(
        inputs = ctx.files.srcs,
        outputs = [checked],
        arguments = [
            checked.path,
            "//%s:%s" % (ctx.label.package, ctx.label.name),
            ctx.label.package.rpartition("/")[2],
            ctx.actions.args().add_all(ctx.files.srcs),
        ],
        command = _CHECK,
        mnemonic = "VetExternalTests",
        use_default_shell_env = True,
    )
    return [OutputGroupInfo(nogo_fix = depset(
        internal + [checked] + ctx.files.compiled,
        transitive = [target[OutputGroupInfo].nogo_fix for target in ctx.attr.others],
    ))]

_vet_findings = rule(
    implementation = _vet_findings_impl,
    attrs = {
        "compiled": attr.label_list(providers = [OutputGroupInfo]),
        "others": attr.label_list(providers = [OutputGroupInfo]),
        "srcs": attr.label_list(allow_files = [".go"], mandatory = True),
        "twin": attr.label(mandatory = True, providers = [OutputGroupInfo]),
    },
)

def _vet_findings_targets_impl(name, visibility, compiled, srcs, twin):
    _vet_findings(
        name = name,
        testonly = True,
        compiled = compiled,
        srcs = srcs,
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
        "compiled": attr.label_list(configurable = False),
        "srcs": attr.label_list(allow_files = [".go"], mandatory = True, configurable = False),
        "twin": attr.label(mandatory = True, configurable = False),
    },
    finalizer = True,
)

def vet_findings(name, test, compiled = [], visibility = None):
    """The findings of every Go library and test of this package, for go_vet's data in place of :vet_inputs.

    Args:
      name: the target's name.
      test: the go_test whose tests no vet compiles. It is declared above, and its external test files hold
        blank imports alone.
      compiled: go_library targets of the test files that no test target builds. The vet builds them on its platform.
      visibility: who may read the findings.
    """
    twin = native.existing_rule(test + "_vet")
    if not twin:
        fail("//%s:%s: %s has no vet twin above" % (native.package_name(), name, test))
    _vet_findings_targets(
        name = name,
        compiled = compiled,
        srcs = list(twin["srcs"]),
        twin = ":" + test + "_vet",
        visibility = visibility,
    )
