"""The lint program //bazel/go:nogo stands for, behind a repository of its own.

Every Go target of rules_go carries the implicit attribute `_nogo`
(rules_go 0.65.0, go/private/rules/library.bzl), which MODULE.bazel points at //bazel/go:nogo. A
pull request's target selection hashes an unconfigured `bazel query` (bazel-diff's
`deps(//...:all-targets)`), whose `rule_input` holds implicit dependencies, so with the analyzers
reachable from that attribute every Go target's hash holds every analyzer source and every test
above it is selected: an edit of one list of names in one analyzer selected 12,177 target patterns
where the same change without it selected 3,973 (dispatch://INFRA-9656/comment/8eabed2c-1615-4e2b-b22e-1b2a3b57b21b).
No test's result can change because an analyzer changed: in that run 96.9% of the Go compiles were
cache hits and 99.8% of the lint validations were, so what the selection bought was the lint alone,
6,754 s of it.

A select() cannot take the analyzers out of that hash, since an unconfigured query follows both
arms of a select. A repository can: its BUILD file is written before the query runs, and a
repository that `--fineGrainedHashExternalRepos` does not name is hashed by its definition.
So //bazel/go:nogo aliases this repository's target, and this file holds the two labels it can
stand for. The repository rule takes no label of the main repository as an attribute: bazel-diff
reads such an attribute as an input of every repository beside it (#14596).

LEGION_LINT names which of the two it is, for the rare caller that wants the lint out of a build:
`on`, the default, is this repository's own analyzers, and `off` is rules_go's nogo that checks
nothing. Any other value is an error, so a typo is not read as `off`. ci sets it nowhere; the lint
runs in every build as before.
"""

_ON = Label("//bazel/go:nogo_by_race")
_OFF = Label("@rules_go//:default_nogo")

_BUILD = """\
# Written by //bazel/go:lint_choice.bzl. LEGION_LINT was {value}.
alias(
    name = "nogo",
    actual = "{actual}",
    tags = ["manual"],
    visibility = ["//visibility:public"],
)
"""

def _lint_choice_impl(repository_ctx):
    value = repository_ctx.getenv("LEGION_LINT", "on")
    if value not in ["on", "off"]:
        fail((
            "LEGION_LINT is \"%s\": it takes \"on\", this repository's code-rule analyzers, or " +
            "\"off\", rules_go's nogo that checks nothing. A value it does not take is an error " +
            "rather than \"off\", so no build goes unlinted by a typo (//bazel/go:lint_choice.bzl)."
        ) % value)
    repository_ctx.file("BUILD.bazel", _BUILD.format(
        value = value,
        actual = str(_OFF if value == "off" else _ON),
    ), executable = False)

lint_choice_repository = repository_rule(
    implementation = _lint_choice_impl,
    environ = ["LEGION_LINT"],
    doc = "A repository whose :nogo is the lint program every Go target of this repository is checked by.",
)
