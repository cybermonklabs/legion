"""Analysis tests of bun_output's stamp_version_key (bazel/bun/defs.bzl), over the fixtures beside.

Stamped with the key set, the target is two actions: BunOutputStampVersion reads the key's value
out of Bazel's stable status file into a file of its own, and BunOutput runs stamp-version.sh, which
reads that file alone and runs output.sh with the value. Unstamped, or with the key unset, the
target is one BunOutput action of output.sh, holding neither the status file nor stamp-version.sh.
"""

load("@bazel_skylib//lib:unittest.bzl", "analysistest", "asserts")

_KEY = "STABLE_BUN_OUTPUT_FIXTURE_VERSION"
_COMMAND = ["bash", "bazel/bun/testdata/record-args.sh"]

def _by_mnemonic(env):
    actions = {}
    for action in analysistest.target_actions(env):
        if action.mnemonic in actions:
            fail("two %s actions" % action.mnemonic)
        actions[action.mnemonic] = action
    return actions

def _basenames(action):
    return [file.basename for file in action.inputs.to_list()]

def _stamped_impl(ctx):
    env = analysistest.begin(ctx)
    actions = _by_mnemonic(env)
    asserts.equals(env, ["BunOutput", "BunOutputStampVersion", "FileWrite"], sorted(actions.keys()))
    read = actions["BunOutputStampVersion"]
    pack = actions["BunOutput"]
    status = [file for file in read.inputs.to_list() if file.basename == "stable-status.txt"]
    asserts.equals(env, 1, len(status), "the read action holds the stable status file")
    value = read.outputs.to_list()
    asserts.equals(env, 1, len(value))
    asserts.equals(env, ["read", status[0].path, _KEY, value[0].path], read.argv[-4:])
    asserts.equals(env, "stamp-version.sh", read.argv[0].split("/")[-1])

    asserts.equals(env, "stamp-version.sh", pack.argv[0].split("/")[-1])
    asserts.equals(env, ["run", value[0].path], pack.argv[1:3])
    asserts.equals(env, "output.sh", pack.argv[3].split("/")[-1])
    asserts.equals(env, _COMMAND, pack.argv[-len(_COMMAND):])
    asserts.true(env, value[0] in pack.inputs.to_list(), "the pack holds the value file")
    asserts.false(env, "stable-status.txt" in _basenames(pack), "the pack holds no stable status file")
    asserts.false(env, "volatile-status.txt" in _basenames(pack), "the pack holds no volatile status file")
    return analysistest.end(env)

def _unstamped_impl(ctx):
    env = analysistest.begin(ctx)
    actions = _by_mnemonic(env)
    asserts.equals(env, ["BunOutput", "FileWrite"], sorted(actions.keys()))
    pack = actions["BunOutput"]
    output = [file for file in pack.outputs.to_list()]
    asserts.equals(env, 1, len(output))
    asserts.equals(env, "output.sh", pack.argv[0].split("/")[-1])
    asserts.equals(env, [output[0].path] + _COMMAND, pack.argv[5:])
    asserts.false(env, "stamp-version.sh" in _basenames(pack), "the pack holds no stamp-version.sh")
    asserts.false(env, "stable-status.txt" in _basenames(pack), "the pack holds no stable status file")
    asserts.equals(env, ["BUN_OUTPUT_TOOLS", "PATH"], sorted(pack.env.keys()))
    return analysistest.end(env)

stamped_test = analysistest.make(
    _stamped_impl,
    config_settings = {"//command_line_option:stamp": True},
)

unstamped_test = analysistest.make(
    _unstamped_impl,
    config_settings = {"//command_line_option:stamp": False},
)

stamped_unset_test = analysistest.make(
    _unstamped_impl,
    config_settings = {"//command_line_option:stamp": True},
)
