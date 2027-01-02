"""Tests whose verdict the analysis or the build already gives, each with one case in its report.

Bazel writes the program of an analysis test, and skylib the one of its build_test and its unit
tests. Neither writes a report, so a run of one shows no case. The program of a rule here runs
through command_result (//bazel/sh:command_result.bzl), which reports it as one case.

An implementation takes skylib's begin and asserts, and returns case_end(env).
"""

load("@bazel_skylib//lib:shell.bzl", "shell")
load("//bazel/sh:command_result.bzl", "COMMAND_RESULT_ATTRS", "command_result")

_ActionsInfo = provider(
    doc = "The actions of the target under test.",
    fields = {"actions": "The list of Actions."},
)

_actions_aspect = aspect(
    implementation = lambda target, _ctx: [_ActionsInfo(actions = target.actions)],
    doc = "Gives a test the actions of its target under test.",
)

def _runner(ctx, lines):
    runner = ctx.actions.declare_file(ctx.label.name + ".sh")
    ctx.actions.write(runner, "\n".join(["#!/usr/bin/env bash"] + lines) + "\n", is_executable = True)
    return runner

def case_end(env):
    """The result of a test: its one case fails with each assertion of env that failed."""
    failures = ["printf '%s\\n' " + shell.quote(failure) + " >&2" for failure in env.failures]
    return [command_result(env.ctx, _runner(env.ctx, failures + ["exit %d" % (1 if failures else 0)]))]

def case_target_actions(env):
    """The actions of the target under test of an analysis_case_rule."""
    target = env.ctx.attr.target_under_test
    return (target[0] if type(target) == "list" else target)[_ActionsInfo].actions

def analysis_case_rule(implementation, attrs = {}, expect_failure = False, config_settings = {}, doc = ""):
    """A test rule over target_under_test, as skylib's analysistest.make gives one.

    skylib's asserts reads _impl_name to name the test in the message of a failed assertion.

    Args:
      implementation: the test's implementation, which returns case_end(env).
      attrs: the rule's other attributes.
      expect_failure: the analysis of target_under_test may fail, for asserts.expect_failure.
      config_settings: the settings that target_under_test is analyzed with.
      doc: the rule's documentation.
    """
    settings = dict(config_settings)
    if expect_failure:
        settings["//command_line_option:allow_analysis_failures"] = "True"
    if settings:
        under_test = {
            "target_under_test": attr.label(mandatory = True, aspects = [_actions_aspect], cfg = transition(
                implementation = lambda _settings, _attr: settings,
                inputs = [],
                outputs = settings.keys(),
            )),
            "_allowlist_function_transition": attr.label(default = "@bazel_tools//tools/allowlists/function_transition_allowlist"),
        }
    else:
        under_test = {"target_under_test": attr.label(mandatory = True, aspects = [_actions_aspect])}
    return rule(
        implementation = implementation,
        attrs = under_test | {"_impl_name": attr.string(default = str(implementation))} | attrs | COMMAND_RESULT_ATTRS,
        doc = doc,
        test = True,
    )

def _built_test_impl(ctx):
    built = ctx.actions.declare_file(ctx.label.name + ".built")
    ctx.actions.run_shell(
        inputs = ctx.files.targets,
        outputs = [built],
        arguments = [built.path],
        command = ': > "$1"',
        mnemonic = "BuiltTest",
        progress_message = "Building the targets of %{label}",
    )
    runner = _runner(ctx, ["printf 'built %s\\n' " + " ".join([shell.quote(str(target.label)) for target in ctx.attr.targets])])
    return [command_result(ctx, runner, ctx.runfiles(files = [built]))]

built_test = rule(
    implementation = _built_test_impl,
    attrs = {"targets": attr.label_list(mandatory = True, allow_files = True)} | COMMAND_RESULT_ATTRS,
    doc = "Passes once each of targets builds, as skylib's build_test does.",
    test = True,
)
