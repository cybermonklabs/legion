"""The Bazel tests that run cmd/dispatch's memory binary."""

load("@bazel_skylib//rules:write_file.bzl", "write_file")

def _last_value(args, flag):
    value = None
    for index, arg in enumerate(args):
        if arg == flag and index + 1 < len(args):
            value = args[index + 1]
        elif arg.startswith(flag + "="):
            value = arg[len(flag) + 1:]
    return value.replace("$$", "$") if value != None else None

def _shard_index(args):
    for index, arg in enumerate(args):
        if arg == "--shard" and index + 1 < len(args):
            return args[index + 1]
    return None

def memory_part_selectors(name, inner):
    """Write name.json: for each test of this package that runs `inner`, its -test.run and -test.skip.

    Call it on the last line of the BUILD file, after every test it reads. A test is a rule whose
    kind ends in _test and whose args hold `$(rootpath :<inner>)`; of a go_test's shards it keeps
    shard 0 alone, as every shard holds the same args. Each value is the flag's last value with
    `$$` read as `$`, or null where the test gives none. dispatch's memory tests read the file
    (DISPATCH_MEMORY_SELECTORS), so that a part that no target runs, or runs twice, fails.

    Args:
      name: the write_file target; its file is name + ".json".
      inner: the name of the memory binary's go_test_binary in this package.
    """
    marker = "$(rootpath :%s)" % inner
    selectors = {}
    for rule_name, rule in native.existing_rules().items():
        args = rule.get("args") or []
        if not rule["kind"].endswith("_test") or marker not in args:
            continue
        shard = _shard_index(args)
        if shard != None and shard != "0":
            continue
        selectors[rule_name] = {
            "run": _last_value(args, "-test.run"),
            "skip": _last_value(args, "-test.skip"),
        }
    if not selectors:
        fail("%s: no test of this package runs %s" % (name, marker))
    write_file(
        name = name,
        out = name + ".json",
        content = [json.encode_indent(selectors, indent = "  ")],
        testonly = True,
    )
