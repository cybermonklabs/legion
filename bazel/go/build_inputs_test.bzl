"""Analysis tests of which module files a Go build action reads.

An action that reads a raw `go.mod` is invalidated by an edit that only moves an `// indirect`
marker, and then compiles again everything it holds. These tests name, for one action of a target,
the module files it reads as the checkout holds them and the ones it reads from the projected
manifests (bazel/go/build_inputs.bzl), so a seed or a source tree that keeps a raw manifest fails
here and not in a build's wall time.
"""

load("@bazel_skylib//lib:unittest.bzl", "analysistest", "asserts")
load("//bazel/sh:command_result.bzl", "command_rule_test")

_MODULE_FILES = ["go.mod", "go.sum", "go.work", "go.work.sum"]

def _paths(files):
    """The module files of this repository among files; the Go SDK carries module files of its own, which no edit of ours moves."""
    return sorted([file.short_path for file in files if file.basename in _MODULE_FILES and not file.short_path.startswith("../")])

def _manifests_of(env, manifests, wanted):
    """The projected files of wanted, each named by its path in the workspace."""
    found = []
    for path in wanted:
        matched = [file for file in manifests if file.short_path.endswith("/" + path)]
        asserts.equals(env, 1, len(matched), "the projected manifests of %s" % path)
        found.extend(matched)
    return found

def _go_build_inputs_test_impl(ctx):
    env = analysistest.begin(ctx)
    actions = [action for action in analysistest.target_actions(env) if action.mnemonic == ctx.attr.mnemonic]
    asserts.equals(env, 1, len(actions), "the %s actions of the target" % ctx.attr.mnemonic)
    if ctx.attr.whole_workspace:
        raw = [file for file in ctx.files.workspace if file.basename != "go.mod"]
        projected = ctx.files.manifests
    else:
        raw = [file for file in ctx.files.workspace if file.short_path in ctx.attr.raw]
        asserts.equals(env, len(ctx.attr.raw), len(raw), "the //:go_work files named in raw")
        projected = _manifests_of(env, ctx.files.manifests, ctx.attr.projected)
    for action in actions:
        inputs = action.inputs.to_list()
        asserts.equals(
            env,
            sorted(_paths(raw) + ctx.attr.outside),
            _paths([file for file in inputs if file.is_source]),
            "the module files %s reads as the checkout holds them" % ctx.attr.mnemonic,
        )
        asserts.equals(
            env,
            _paths(projected),
            _paths([file for file in inputs if not file.is_source]),
            "the module files %s reads from the projected manifests" % ctx.attr.mnemonic,
        )
    return analysistest.end(env)

_go_build_inputs_test = analysistest.make(
    _go_build_inputs_test_impl,
    doc = "Refuses an action that reads a workspace `go.mod` the projected manifests cover, and names every module file it reads either way.",
    attrs = {
        "manifests": attr.label(default = "//bazel/go/internal/buildmod:workspace", doc = "The projected `go.mod` files of the workspace."),
        "mnemonic": attr.string(mandatory = True, doc = "The mnemonic of the one action under test."),
        "outside": attr.string_list(doc = "The workspace paths of module files of a module outside //:go_work, which stay as the checkout holds them."),
        "projected": attr.string_list(doc = "The workspace paths of the `go.mod` files the action reads projected; every one where whole_workspace."),
        "raw": attr.string_list(doc = "The workspace paths of the //:go_work files the action reads as they are; every file but a `go.mod` where whole_workspace."),
        "whole_workspace": attr.bool(default = False, doc = "The action declares all of //:go_work, so it reads every projected manifest and every other workspace file raw."),
        "workspace": attr.label(default = "//:go_work", doc = "The workspace and module files of the checkout."),
    },
)

def go_build_inputs_test(name, **kwargs):
    """The analysis test, run by command_rule_test so its attempt writes a command report, which an analysis test's own script does not."""
    command_rule_test(_go_build_inputs_test, name = name, **kwargs)
