"""Analysis tests of go_cover_test_binary's action (cover_test_binary.bzl), on
//bazel/go/testdata/cover:counted: its environment and inputs follow the selected C toolchain and
the target configuration, as rules_go's own cgo actions do."""

load("@bazel_skylib//lib:unittest.bzl", "analysistest", "asserts")

# Bazel's pin, which every test target holds (graph_inputs.py's pin-inputs), so a change of Bazel's
# version reaches these tests as it reaches every other.
_PINS = {"data": attr.label_list(default = [Label("//:bazel_pins")], allow_files = True)}

def _action(env, mnemonic = "GoCoverTestBinary"):
    """The target's one action with mnemonic, or None after a failed assertion."""
    actions = [a for a in analysistest.target_actions(env) if a.mnemonic == mnemonic]
    asserts.equals(env, 1, len(actions), "the target's %s actions" % mnemonic)
    return actions[0] if actions else None

def _fields(value):
    return [field for field in value.split(" ") if field]

def _toolchain_test_impl(ctx):
    env = analysistest.begin(ctx)
    action = _action(env)
    if action:
        asserts.equals(env, "/cover-test-binary-fake/bin/gcc", action.env.get("CC"), "CC")
        asserts.equals(env, "/cover-test-binary-fake/bin/gcc", action.env.get("CXX"), "CXX")
        path = action.env.get("PATH", "").split(":")
        asserts.true(env, "/cover-test-binary-fake/bin" in path, "the toolchain's directory is an entry of PATH %r" % path)
        marker = ctx.file.marker
        asserts.true(env, marker in action.inputs.to_list(), "the toolchain's files are inputs: %s is not one" % marker.path)
    return analysistest.end(env)

cover_test_binary_toolchain_test = analysistest.make(
    _toolchain_test_impl,
    attrs = {"marker": attr.label(allow_single_file = True, mandatory = True)} | _PINS,
    config_settings = {
        "//command_line_option:extra_toolchains": [str(Label("//bazel/go/testdata/cover:fake_cc_toolchain"))],
    },
)

def _flags_test_impl(ctx):
    env = analysistest.begin(ctx)
    action = _action(env)
    if action:
        cflags = _fields(action.env.get("CGO_CFLAGS", ""))
        ldflags = _fields(action.env.get("CGO_LDFLAGS", ""))
        asserts.true(env, "-DCOVER_TEST_BINARY_COPT" in cflags, "--copt reaches CGO_CFLAGS %r" % cflags)
        asserts.true(env, "-Wl,--cover-test-binary-linkopt" in ldflags, "--linkopt reaches CGO_LDFLAGS %r" % ldflags)
        allow = action.env.get("CGO_LDFLAGS_ALLOW", "").split("|")
        quoted = ["".join(["\\" + c if c in "\\.+*?()|[]{}^$" else c for c in field.elems()]) for field in ldflags]
        asserts.equals(env, quoted, allow, "CGO_LDFLAGS_ALLOW holds each field of CGO_LDFLAGS, regexp-quoted")
    return analysistest.end(env)

cover_test_binary_flags_test = analysistest.make(
    _flags_test_impl,
    attrs = _PINS,
    config_settings = {
        "//command_line_option:copt": ["-DCOVER_TEST_BINARY_COPT"],
        "//command_line_option:linkopt": ["-Wl,--cover-test-binary-linkopt"],
    },
)

def _relative_toolchain_test_impl(ctx):
    env = analysistest.begin(ctx)
    action = _action(env)
    if action:
        directory = "__EXECROOT__/bazel/go/testdata/cover/external/cover-test-binary-fake/bin"
        asserts.equals(env, directory + "/gcc", action.env.get("CC"), "a relative compiler is written under the execution root's token")
        path = action.env.get("PATH", "").split(":")
        asserts.true(env, directory in path, "its directory, token included, is an entry of PATH %r" % path)
    return analysistest.end(env)

cover_test_binary_relative_toolchain_test = analysistest.make(
    _relative_toolchain_test_impl,
    attrs = _PINS,
    config_settings = {
        "//command_line_option:extra_toolchains": [str(Label("//bazel/go/testdata/cover:relative_cc_toolchain"))],
    },
)

def _relative_options_test_impl(ctx):
    env = analysistest.begin(ctx)
    action = _action(env)
    if action:
        cflags = " " + action.env.get("CGO_CFLAGS", "") + " "
        for want in [
            " -isystem __EXECROOT__/external/sysroot/include ",
            " -I__EXECROOT__/external/inc ",
            " --sysroot=__EXECROOT__/external/sysroot ",
            " -I/abs/inc ",
        ]:
            asserts.true(env, want in cflags, "CGO_CFLAGS holds %r: %r" % (want.strip(), cflags.strip()))
    return analysistest.end(env)

cover_test_binary_relative_options_test = analysistest.make(
    _relative_options_test_impl,
    attrs = _PINS,
    config_settings = {
        "//command_line_option:copt": ["-isystem", "external/sysroot/include", "-Iexternal/inc", "--sysroot=external/sysroot", "-I/abs/inc"],
    },
)

def _tags_test_impl(ctx):
    env = analysistest.begin(ctx)
    action = _action(env)
    if action:
        asserts.equals(env, "cover_test_binary_tag", action.env.get("GOTAGS"), "GOTAGS")
    return analysistest.end(env)

cover_test_binary_tags_test = analysistest.make(
    _tags_test_impl,
    attrs = _PINS,
    config_settings = {
        # The canonical label: skylib resolves a plain @rules_go string in its own repository.
        str(Label("@rules_go//go/config:tags")): ["cover_test_binary_tag"],
    },
)

def _race_test_impl(ctx):
    env = analysistest.begin(ctx)
    action = _action(env)
    if action:
        tags = action.env.get("GOTAGS", "").split(",")
        asserts.false(env, "race" in tags, "the race mode's tag stays out of the plain build: GOTAGS %r" % tags)
        asserts.equals(env, [], [a for a in action.argv if "-race" in a], "arguments holding -race")
    return analysistest.end(env)

cover_test_binary_race_test = analysistest.make(
    _race_test_impl,
    attrs = _PINS,
    config_settings = {
        str(Label("@rules_go//go/config:race")): True,
    },
)

def _covermode_test_impl(ctx):
    env = analysistest.begin(ctx)
    action = _action(env)
    if action:
        modes = [a for a in action.argv if a.startswith("-covermode=")]
        asserts.equals(env, ["-covermode=" + ctx.attr.covermode], modes, "the -covermode arguments")
        imports = "imports" if ctx.attr.cover_imports else "noimports"
        asserts.true(env, imports in action.argv, "%s is an argument of %r" % (imports, action.argv[1:]))
        target = analysistest.target_under_test(env)
        outputs = [f.basename for f in action.outputs.to_list()]
        runfiles = [f.basename for f in target[DefaultInfo].default_runfiles.files.to_list()]
        for listed in [target.label.name + ".packages", target.label.name + ".imports"]:
            asserts.true(env, listed in outputs, "%s is an output of %r" % (listed, outputs))
            asserts.true(env, listed in runfiles, "%s is in the runfiles %r" % (listed, runfiles))
    return analysistest.end(env)

cover_test_binary_covermode_test = analysistest.make(
    _covermode_test_impl,
    attrs = {
        "covermode": attr.string(mandatory = True),
        "cover_imports": attr.bool(mandatory = True),
    } | _PINS,
)
