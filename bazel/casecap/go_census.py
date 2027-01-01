import json
import re

from bazel_patterns import bazel_args, built_gotags, flag_value, named_test_args, path_of, values
from casecap.graph import env_of


def reference(owner, word):
    match = re.fullmatch(r"\$\((?:rootpath|rlocationpath) (:[^\s]+|//[^\s]+)\)", word)
    if match is None:
        return None
    return owner.partition(":")[0] + match[1] if match[1].startswith(":") else match[1]


GO_INPUT_KINDS = {"go_test", "go_test_binary", "go_library", "filegroup"}
SHELL_INTEGER_MAX = 2**63 - 1


def go_inputs(graph, label):
    if label not in graph.rules:
        return [label] if label.endswith(".go") else []
    attrs = graph.rules[label].attrs
    kind = graph.rules[label].kind
    if kind not in GO_INPUT_KINDS:
        return []
    inputs = graph.values(label, "srcs")
    if kind != "filegroup":
        inputs = (*reversed(values(attrs.get("embed"))), *inputs)
    return [source for child in inputs for source in go_inputs(graph, child)]


def unsupported_inputs(graph, label):
    """The inputs among label's Go sources that go_inputs reads no file of, or reads one that a rule generates: a
    rule of another kind, or a generated .go file. The census never sees what they hold, so a list of label's
    cases may be short."""
    if label not in graph.rules:
        return [label] if label.endswith(".go") and label in graph.dependencies else []
    kind = graph.rules[label].kind
    if kind not in GO_INPUT_KINDS:
        return [label]
    inputs = graph.values(label, "srcs")
    if kind != "filegroup":
        inputs = (*values(graph.rules[label].attrs.get("embed")), *inputs)
    return [found for child in inputs for found in unsupported_inputs(graph, child)]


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


def chain_args(graph, label, chain):
    """{rule: the words of its args} of each rule of the chain. ValueError where Bazel cannot tokenize one."""
    rule_args = {}
    try:
        for rule in chain:
            rule_args[rule] = tuple(bazel_args(graph.values(rule, "args")))
    except ValueError as error:
        raise ValueError(f"{label}: Bazel cannot tokenize its args: {error}") from None
    return rule_args


def test_binary(graph, label, chain, rule_args):
    """The Go test binary that the public target runs: the target for a go_test, else the one its chain launches;
    None where the chain names none. ValueError where it names more than one."""
    if graph.rules[label].kind == "go_test":
        return label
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
    return next(iter(kinds))


def go_request(graph, label, chain, architecture):
    """The variant a public target runs. The model manifest selects the tests of a model target,
    which repeats that selection as the `run` of its MODELS_GO_TEST_BINARY. Go reads a flag
    given as --test.run as it reads -test.run. ValueError for a --shard that bazel/go/wrapper.sh
    refuses (its valid_shard, and its shell's whole numbers, which end at SHELL_INTEGER_MAX), and for
    --shard given more than once, where the wrapper runs the last one."""
    rule_args = chain_args(graph, label, chain)
    args = tuple(re.sub(r"^--test\.", "-test.", arg) for rule in chain for arg in rule_args[rule])
    model = next((json.loads(env["MODELS_GO_TEST_BINARY"]) for rule in chain
                  if "MODELS_GO_TEST_BINARY" in (env := env_of(graph, rule))), {})
    if not isinstance(model, dict) or not isinstance(model.get("run", ""), str):
        raise ValueError(f"{label}: its MODELS_GO_TEST_BINARY is {json.dumps(model)[:80]}, which is no JSON object "
                         "whose run is a string")
    executable = test_binary(graph, label, chain, rule_args)
    if executable is None:
        return None
    named = []
    for rule in chain:
        for at, word in enumerate(rule_args[rule]):
            if reference(rule, word) == executable:
                named.extend(named_test_args(rule_args[rule][:at]))
    shard, shards, tag = 0, 1, ""
    if args.count("--shard") > 1:
        raise ValueError(f"{label}: its args give --shard {args.count('--shard')} times, and the census reads one")
    if "--shard" in args:
        offset = args.index("--shard")
        operands = args[offset + 1 : offset + 3]
        if (len(operands) != 2 or not re.fullmatch(r"0|[1-9][0-9]*", operands[0])
                or not re.fullmatch(r"[1-9][0-9]*", operands[1])
                or not 2 <= int(operands[1]) <= SHELL_INTEGER_MAX or int(operands[0]) >= int(operands[1])):
            raise ValueError(f"{label}: its args give --shard {list(operands)}, which bazel/go/wrapper.sh refuses: the "
                             f"count is a whole number from 2 to {SHELL_INTEGER_MAX}, and the index one from 0 to the "
                             "count less one")
        shard, shards = map(int, operands)
    if "--tagged" in args:
        offset = args.index("--tagged")
        if len(args) < offset + 4:
            raise ValueError(f"{label}: --tagged takes the tagged tests, a tag and a package directory, and its args end "
                             "before them")
        tag = args[offset + 2]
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
