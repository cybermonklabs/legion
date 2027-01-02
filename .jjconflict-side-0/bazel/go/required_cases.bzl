"""required_cases_check: the `check` (bazel/go/defs.bzl) a Go test runs after its tests pass to hold
the cases a declaration requires of it.

Its executable runs //bazel/go:required-cases-check.sh over the test's own test.xml with the
declaration `cases`, a JSON object that maps each target's label to its required cases, and the
variables `refuse_test_env` names. The script hands the report and the declaration to
//bazel/go/internal/requiredcases, a Go program in the check's runfiles, so the check needs no
interpreter on the machine that runs the test. The check's name, the target's name with - for _,
begins each line it writes. One check can serve several targets: the declaration holds each
target's cases under its label, and a target it does not name fails as one the check cannot judge.
"""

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
    command = [
        _runfile(ctx, ctx.file._check),
        "--name",
        _quote(ctx.label.name.replace("_", "-")),
        "--cases",
        _runfile(ctx, ctx.file.cases),
        "--judge",
        _runfile(ctx, ctx.executable._judge),
    ]
    for variable in ctx.attr.refuse_test_env:
        command += ["--refuse-env", variable]
    launcher = ctx.actions.declare_file(ctx.label.name + ".sh")
    ctx.actions.write(
        output = launcher,
        content = "#!/usr/bin/env bash\nexec " + " ".join(command) + " -- \"$@\"\n",
        is_executable = True,
    )
    return [DefaultInfo(
        executable = launcher,
        files = depset([launcher]),
        runfiles = ctx.runfiles(files = [ctx.file._check, ctx.file.cases]).merge(ctx.attr._judge[DefaultInfo].default_runfiles),
    )]

required_cases_check = rule(
    implementation = _required_cases_check_impl,
    executable = True,
    attrs = {
        "cases": attr.label(
            allow_single_file = [".json"],
            mandatory = True,
            doc = "The declaration: a JSON object that maps each label of a Go test this check " +
                  "serves to the cases its test.xml must hold as passed, a subtest's spaces as _.",
        ),
        "refuse_test_env": attr.string_list(
            doc = "The variables whose being set fails the check, as a run that does not prove the cases.",
        ),
        "_check": attr.label(
            default = "//bazel/go:required-cases-check.sh",
            allow_single_file = True,
        ),
        "_judge": attr.label(
            default = "//bazel/go/internal/requiredcases",
            executable = True,
            cfg = "target",
        ),
    },
    doc = "A Go test's check that its declared cases passed, in a run narrowed by no " +
          "test-name filter. A sharded run may also pass one -test.skip that lists other whole " +
          "tests of the binary; an unsharded run may not, because the skip is judged against " +
          "the inventory of the binary's tests that only a shard's run lists.",
)
