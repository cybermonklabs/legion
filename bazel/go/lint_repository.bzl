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
"""

_BUILD = """\
alias(
    name = "nogo",
    actual = "{program}",
    visibility = ["//visibility:public"],
)
"""

def _lint_repository_impl(rctx):
    rctx.file("BUILD.bazel", _BUILD.format(program = Label("//bazel/go:nogo")))

lint_repository = repository_rule(
    implementation = _lint_repository_impl,
    doc = "A repository whose :nogo is the program of //bazel/go:nogo.",
)
