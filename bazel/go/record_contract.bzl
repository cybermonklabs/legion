"""What the recorder gives a public Go test: a file under the record setting, and nothing without it."""

load("@bazel_skylib//lib:unittest.bzl", "analysistest", "asserts")
load("//bazel/go:record.bzl", "RECORD_FLAG")

def _run_impl(ctx):
    env = analysistest.begin(ctx)
    test = analysistest.target_under_test(env)
    given = [file.short_path for file in test[DefaultInfo].default_runfiles.files.to_list() if file.basename.endswith(".recorded")]
    if ctx.attr.recorded:
        asserts.true(env, "%s/%s.recorded" % (test.label.package, test.label.name) in given, "a run of %s is not recorded: it is given %r" % (test.label, given))
    else:
        asserts.equals(env, [], given)
    asserts.true(env, "LEGION_CASE_CAPS" in ctx.attr.variables, "the variables of %s are not those of its run: %r" % (test.label, ctx.attr.variables))
    asserts.equals(env, [], [name for name in ctx.attr.variables if name.startswith("LEGION_RECORD")])
    return analysistest.end(env)

_ATTRS = {
    "recorded": attr.bool(mandatory = True),
    "variables": attr.string_list(mandatory = True),
}

_run_test = analysistest.make(_run_impl, attrs = _ATTRS)

_run_under_the_setting_test = analysistest.make(
    _run_impl,
    attrs = _ATTRS,
    config_settings = {str(Label(RECORD_FLAG)): True},
)

def _variables(test):
    """The names of the variables a public Go test gives its run, from the rule that declares them."""
    rule = native.existing_rule(test)
    if rule["kind"] == "timed_service_test":
        rule = native.existing_rule(test + "_service")
    return rule["env"].keys()

def record_contract_test(name, tests, twins = [], unnamed = []):
    """Hold public Go tests written earlier in this package to when their runs are recorded.

    Args:
      name: the prefix of the tests' names.
      tests: those whose sources the recorder rewrites, recorded under the setting alone.
      twins: the <name>_record targets, recorded in every build.
      unnamed: those whose declarations nothing names, recorded in none."""
    for test in tests + twins + unnamed:
        _run_test(
            name = "%s_%s" % (name, test),
            size = "small",
            recorded = test in twins,
            variables = _variables(test),
            target_under_test = ":" + test,
        )
        _run_under_the_setting_test(
            name = "%s_%s_under_the_setting" % (name, test),
            size = "small",
            recorded = test not in unnamed,
            variables = _variables(test),
            target_under_test = ":" + test,
        )

def _recorded_as_impl(ctx):
    env = analysistest.begin(ctx)
    written = {
        file.short_path: action.content
        for action in analysistest.target_actions(env)
        for file in action.outputs.to_list()
    }
    asserts.equals(env, ctx.attr.want, written)
    return analysistest.end(env)

recorded_as_test = analysistest.make(
    _recorded_as_impl,
    attrs = {"want": attr.string_dict(mandatory = True)},
    config_settings = {str(Label(RECORD_FLAG)): True},
)

def _nogo_choice_impl(ctx):
    out = ctx.actions.declare_file(ctx.label.name + ".label")
    ctx.actions.write(out, str(ctx.attr.nogo.label) + "\n")
    return [DefaultInfo(files = depset([out]))]

# What //bazel/go:nogo resolves to in the configuration this target is built in.
nogo_choice = rule(
    implementation = _nogo_choice_impl,
    attrs = {"nogo": attr.label(default = "//bazel/go:nogo")},
    doc = "The label of the nogo the configuration takes, for the two rows of nogo_choice_test.",
)

def _nogo_impl(ctx):
    env = analysistest.begin(ctx)
    written = [action.content for action in analysistest.target_actions(env) if action.mnemonic == "FileWrite"]
    asserts.equals(env, 1, len(written), "nogo_choice writes one file")
    if written:
        asserts.equals(env, ctx.attr.want + "\n", written[0], "the nogo this configuration takes")
    return analysistest.end(env)

_NOGO_ATTRS = {"want": attr.string(mandatory = True)}

nogo_choice_test = analysistest.make(_nogo_impl, attrs = _NOGO_ATTRS)

# Recording is the one configuration this repository leaves nogo out of. The row above it is what
# keeps that from spreading: a change that switched nogo off in the ordinary build would fail here.
nogo_choice_under_the_setting_test = analysistest.make(
    _nogo_impl,
    attrs = _NOGO_ATTRS,
    config_settings = {str(Label(RECORD_FLAG)): True},
)
