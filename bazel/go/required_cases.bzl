"""required_cases_check: the `check` (bazel/go/defs.bzl) a Go test runs after its tests pass to hold
the cases a declaration requires of it.

Its executable runs //bazel/go:required-cases-check.sh over the test's own test.xml with the
declaration `cases`, a JSON object that maps each target's label to its required cases, and the
variables `refuse_test_env` names. The check's name, the target's name with - for _, begins each
line it writes. One check can serve several targets: the declaration holds each target's cases
under its label, and a target it does not name fails as one the check cannot judge.

A check refuses test-name filters unless it is `selected` or a sharded run passes one -test.skip
that lists only other whole tests of the binary. The sharded exception needs the binary's test
inventories, which only a shard's run lists. A selected check serves targets that each run their
cases by a -test.run or -test.skip of their own, such as the parts of a go_test (go_test_part),
whose declaration requires exactly the cases that selection takes. A selected run that a further
filter narrowed fails as missing the cases it left out. selected_cases_check declares a selected
check with its declaration written from the lists the targets are made from.

A check with `refuse_skips` also fails a run whose test.xml holds any skipped case, a subtest of a
required case among them. Only such a check may leave `cases` out, for a target whose tests no list
names, such as the go_test that runs what its parts leave: it then needs one passed case.
"""

load("@bazel_skylib//rules:write_file.bzl", "write_file")

def _quote(value):
    return "'" + value.replace("'", "'\\''") + "'"

def _runfile(ctx, file):
    return "\"${TEST_SRCDIR:?Bazel sets TEST_SRCDIR for a test}\"/" + _quote(ctx.workspace_name + "/" + file.short_path)

def _is_variable(name):
    return bool(name) and not name[0].isdigit() and name.replace("_", "a").isalnum()

def _required_cases_check_impl(ctx):
    for variable in ctx.attr.refuse_test_env:
        if not _is_variable(variable):
            fail("%s: refuse_test_env holds %r, which is no environment variable name" % (ctx.label, variable))
    if not ctx.file.cases and not ctx.attr.refuse_skips:
        fail("%s: a check with no cases and no refuse_skips holds a test to nothing" % ctx.label)
    command = [
        _runfile(ctx, ctx.file._check),
        "--name",
        _quote(ctx.label.name.replace("_", "-")),
    ]
    if ctx.file.cases:
        command += ["--cases", _runfile(ctx, ctx.file.cases)]
    for variable in ctx.attr.refuse_test_env:
        command += ["--refuse-env", variable]
    if ctx.attr.selected:
        command.append("--selected")
    if ctx.attr.refuse_skips:
        command.append("--refuse-skips")
    launcher = ctx.actions.declare_file(ctx.label.name + ".sh")
    ctx.actions.write(
        output = launcher,
        content = "#!/usr/bin/env bash\nexec " + " ".join(command) + " -- \"$@\"\n",
        is_executable = True,
    )
    return [DefaultInfo(
        executable = launcher,
        files = depset([launcher]),
        runfiles = ctx.runfiles(files = [ctx.file._check] + ctx.files.cases),
    )]

required_cases_check = rule(
    implementation = _required_cases_check_impl,
    executable = True,
    attrs = {
        "cases": attr.label(
            allow_single_file = [".json"],
            doc = "The declaration: a JSON object that maps each label of a Go test this check " +
                  "serves to the cases its test.xml must hold as passed, a subtest's spaces as _. " +
                  "Only a check with refuse_skips may have none.",
        ),
        "refuse_skips": attr.bool(
            doc = "Fail a run whose test.xml holds any skipped case, at any depth.",
        ),
        "refuse_test_env": attr.string_list(
            doc = "The variables whose being set fails the check, as a run that does not prove the cases.",
        ),
        "selected": attr.bool(
            doc = "Accept the -test.run and -test.skip a target passes its test: each target this " +
                  "check serves selects its cases by name, and its declaration, where it has one, " +
                  "names each case it selects.",
        ),
        "_check": attr.label(
            default = "//bazel/go:required-cases-check.sh",
            allow_single_file = True,
        ),
    },
    doc = "A Go test's check that its declared cases passed, in a run no test-name filter narrowed " +
          "beyond the target's own selection where the check is `selected`. An unselected sharded " +
          "run may pass one -test.skip that lists other whole tests of the binary; an unsharded " +
          "run may not, because the skip is judged against the inventory of the binary's tests " +
          "that only a shard's run lists.",
)

def selected_cases_check(name, cases, **kwargs):
    """A selected required_cases_check whose declaration, <name>.json, is written from cases.

    Args:
      name: the check's name.
      cases: each test of this package the check serves, by its name, to the cases it must pass.
      **kwargs: passed to required_cases_check.
    """
    package = native.package_name()
    write_file(
        name = name + "_cases",
        out = name + ".json",
        content = [json.encode({"//%s:%s" % (package, test): required for test, required in cases.items()})],
    )
    required_cases_check(
        name = name,
        cases = ":%s.json" % name,
        selected = True,
        **kwargs
    )
