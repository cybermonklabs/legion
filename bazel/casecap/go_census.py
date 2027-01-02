import json
import re

from bazel_patterns import bazel_args, built_gotags, flag_value, named_test_args, path_of, values
from casecap.graph import env_of


def reference(owner, word):
    match = re.fullmatch(r"\$\((?:rootpath|rlocationpath) (:[^\s]+|//[^\s]+)\)", word)
    if match is None:
        return None
    return owner.partition(":")[0] + match[1] if match[1].startswith(":") else match[1]


def go_inputs(graph, label):
    """The source files of the Go test binary label. A go_test_slice (bazel/go/slices.bzl) counts as
    the files it cuts, so the shards of a go_sliced_test name its tests together, not one by one."""
    if label not in graph.rules:
        return [label] if label.endswith(".go") else []
    attrs = graph.rules[label].attrs
    kind = graph.rules[label].kind
    if kind not in {"go_test", "go_test_binary", "go_library", "go_test_slice", "filegroup"}:
        return []
    inputs = graph.values(label, "srcs")
    if kind not in {"filegroup", "go_test_slice"}:
        inputs = (*reversed(values(attrs.get("embed"))), *inputs)
    return [source for child in inputs for source in go_inputs(graph, child)]


GO_BINARIES = {"go_test", "go_test_binary"}


def go_binaries(graph, chain):
    """The Go test binaries the chain names in its srcs or data. A chain that names none runs no
    Go test binary of this repository, whatever its case-cap tags declare."""
    return {
        child
        for rule in chain
        for attr in ("srcs", "data")
        for child in graph.values(rule, attr)
        if child in graph.rules and graph.rules[child].kind in GO_BINARIES
    }


def go_request(graph, label, chain, architecture):
    """The variant a public target runs. The model manifest selects the tests of a model target,
    which repeats that selection as the `run` of its MODELS_GO_TEST_BINARY."""
    rule_args = {}
    try:
        for rule in chain:
            rule_args[rule] = tuple(bazel_args(graph.values(rule, "args")))
    except ValueError as error:
        raise ValueError(f"{label}: Bazel cannot tokenize its args: {error}") from None
    args = tuple(arg for rule in chain for arg in rule_args[rule])
    model = next((json.loads(env["MODELS_GO_TEST_BINARY"]) for rule in chain
                  if "MODELS_GO_TEST_BINARY" in (env := env_of(graph, rule))), {})
    if graph.rules[label].kind == "go_test":
        executable = label
    else:
        kinds = go_binaries(graph, chain)
        launch = set()
        for rule in chain:
            launch.update(graph.values(rule, "srcs"))
            env = env_of(graph, rule)
            for var in ("SERVICE_TEST_INNER", "LEGION_WRAPPED_TEST"):
                if var in env:
                    launch.add(reference(rule, env[var]))
            launch.update(reference(rule, arg) for arg in rule_args[rule])
        kinds = kinds & launch or kinds
        if not kinds:
            return None
        if len(kinds) != 1:
            raise ValueError(f"{label}: cannot identify the canonical test binary from {sorted(kinds)}")
        executable = next(iter(kinds))
    named = []
    for rule in chain:
        for at, word in enumerate(rule_args[rule]):
            if reference(rule, word) == executable:
                named.extend(named_test_args(rule_args[rule][:at]))
    shard, shards, tag = 0, 1, ""
    if "--shard" in args:
        offset = args.index("--shard")
        shard, shards = map(int, args[offset + 1 : offset + 3])
    if "--tagged" in args:
        tag = args[args.index("--tagged") + 2]
    return {
        "Label": label,
        "Files": list(dict.fromkeys(map(path_of, go_inputs(graph, executable)))),
        "Tags": list(built_gotags(graph.values(executable, "gotags"))),
        "Arch": architecture,
        "Run": flag_value((*named, *args), "-test.run") or model.get("run", "").replace("$$", "$"),
        "Skip": flag_value(args, "-test.skip") or "",
        "ExactTag": tag,
        "Shard": shard,
        "Shards": shards,
        "Race": graph.values(executable, "race") == ("on",),
    }
