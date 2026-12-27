"""The repository between every Go target and the lint program, //bazel/go:nogo.

Each Go rule of rules_go has the implicit attribute _nogo, which go_sdk.nogo in MODULE.bazel points at
this repository. The lint runs beside a compile and is no input of it, so an edit of an analyzer changes
no test's result. A pull request's target selection hashes Bazel's unconfigured graph, implicit attributes
included: with the program in reach there, one line of one analyzer selects every Go package and every
test above it. bazel-diff hashes a repository by its definition, so the way from a Go rule to the
analyzers ends here.

Two things follow from that:
- The selection does not name the packages that a changed lint program checks. The ci job lints every
  package after the tests where the selection names //bazel/go:nogo (.github/workflows/ci.yaml).
- A rule that runs the program or reads its findings has //bazel/go:nogo itself as an attribute, so that
  its tests are selected (vet.bzl, nogo_receipt.bzl).

The repository rule has no label as an attribute: bazel-diff follows one of the main repository. No
target's hash holds this file, so an edit of it selects every target (ci-selection-inputs.py names it),
and it loads no other file, whose edit nothing would see.

The program does not depend on the fault that a control plants (//bazel/control), but its binary names
the output directory it is built in. lint_program builds it once for all controls, so the lint of a
package that a control does not change has one key in all of them (.bazelrc, experimental_output_paths).
"""

def _without_control_impl(_settings, _attr):
    return {
        "//bazel/control:library": "",
        "//bazel/control:patch": Label("//bazel/control:no_patch"),
    }

_without_control = transition(
    implementation = _without_control_impl,
    inputs = [],
    outputs = [
        "//bazel/control:library",
        "//bazel/control:patch",
    ],
)

def _lint_program_impl(ctx):
    program = ctx.attr.program[0][DefaultInfo]
    if not program.files_to_run.executable:
        # The program's own packages, which nothing lints: rules_go gives them no program.
        return [DefaultInfo()]
    executable = ctx.actions.declare_file("%s_/%s" % (ctx.label.name, program.files_to_run.executable.basename))
    ctx.actions.symlink(output = executable, target_file = program.files_to_run.executable, is_executable = True)
    return [DefaultInfo(
        files = depset([executable]),
        executable = executable,
        runfiles = program.default_runfiles.merge(ctx.runfiles(files = [executable])),
    )]

lint_program = rule(
    implementation = _lint_program_impl,
    attrs = {"program": attr.label(cfg = _without_control, mandatory = True)},
    doc = "The lint program, built outside every control.",
)

_BUILD = """\
load("{rules}", "lint_program")

lint_program(
    name = "nogo",
    program = "{program}",
    visibility = ["//visibility:public"],
)
"""

def _lint_repository_impl(rctx):
    rctx.file("BUILD.bazel", _BUILD.format(
        program = Label("//bazel/go:nogo"),
        rules = Label("//bazel/go:lint_repository.bzl"),
    ))

lint_repository = repository_rule(
    implementation = _lint_repository_impl,
    doc = "A repository whose :nogo is the program of //bazel/go:nogo.",
)
