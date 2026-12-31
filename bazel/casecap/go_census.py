import json
import re

from bazel_patterns import bazel_args, built_gotags, flag_value, named_test_args, path_of, values
from casecap.graph import GO_WRAPPER, env_of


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


DEADLINE = "//bazel/sh:deadline.sh"
WITH_TOOLS = "//bazel/tools:with-tools.sh"
SERVICE_RUN = "//bazel/go:service-test-run.sh"
SERVICE_LAUNCHER = "the launcher of a service test"
WRAPPER_OPTIONS = {"--tagged": 3, "--shard": 2, "--check": 1, "--native": 1}


def wrapper_inner(words):
    """The word that bazel/go/wrapper.sh runs as its inner when it is started with words: the first after its options,
    as its option loop reads them (--tagged takes three operands, --shard two, --check and --native one). None where
    the words end first, which the wrapper refuses."""
    at = 0
    while at < len(words) and words[at] in WRAPPER_OPTIONS:
        at += 1 + WRAPPER_OPTIONS[words[at]]
    return words[at] if at < len(words) else None


def program_of(graph, rule):
    """The program that Bazel starts for rule: deadline.sh for a timed_service_test (bazel/sh/timed_service.bzl), the
    launcher of a service_test or service_test_binary, which starts its test, and the one src of an sh_test or an
    sh_binary; None for any other."""
    kind = graph.rules[rule].kind
    if kind == "timed_service_test":
        return DEADLINE
    if kind in ("service_test", "service_test_binary"):
        return SERVICE_LAUNCHER
    sources = graph.values(rule, "srcs")
    return sources[0] if kind in ("sh_test", "sh_binary") and len(sources) == 1 else None


def launched_binary(graph, label):
    """The Go test binary that bazel/go/wrapper.sh runs for the public test label, as the Go macros start it
    (bazel/go/test_pipeline.bzl): the go_test or go_test_binary that the inner word of its words names. The words are
    label's args, and they reach the wrapper through each program that passes them on: deadline.sh, which runs the
    program that its second word names with the words after it; with-tools.sh, which runs LEGION_WRAPPED_TEST; a
    service test's launcher, which runs its test; and service-test-run.sh, which runs SERVICE_TEST_INNER (through
    with-tools.sh where SERVICE_TEST_TOOLS is set, which runs the same). None where the graph shows no such start:
    another program, words that Bazel cannot tokenize or that end before the inner, or an inner that names no Go test
    binary of the graph."""
    if label not in graph.rules:
        return None
    try:
        words = bazel_args(graph.values(label, "args"))
        rule, program, started = label, program_of(graph, label), set()
        while program != GO_WRAPPER:
            if program is None or (rule, program) in started:
                return None
            started.add((rule, program))
            if program == DEADLINE:
                if len(words) < 2:
                    return None
                program, words = reference(label, words[1]), words[2:]
            elif program == WITH_TOOLS:
                program = reference(rule, env_of(graph, rule).get("LEGION_WRAPPED_TEST", ""))
            elif program == SERVICE_RUN:
                program = reference(rule, env_of(graph, rule).get("SERVICE_TEST_INNER", ""))
            elif program == SERVICE_LAUNCHER:
                tests = graph.values(rule, "test")
                program = tests[0] if len(tests) == 1 else None
            else:
                return None
            if program in graph.rules:
                rule, program = program, program_of(graph, program)
    except ValueError:
        return None
    inner = reference(label, wrapper_inner(words) or "")
    return inner if inner in graph.rules and graph.rules[inner].kind in GO_BINARIES else None


def go_request(graph, label, chain, architecture):
    """The variant a public target runs. The model manifest selects the tests of a model target,
    which repeats that selection as the `run` of its MODELS_GO_TEST_BINARY. Go reads a flag
    given as --test.run as it reads -test.run. ValueError for a --shard that bazel/go/wrapper.sh
    refuses (its valid_shard, and its shell's whole numbers, which end at SHELL_INTEGER_MAX), and for
    --shard given more than once with different operands, where the wrapper runs the last one. The
    chain of a timed_service_test gives the wrapper's words twice, on it and on its
    service_test_binary, so the same --shard repeated reads as one."""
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
    given = {args[at + 1 : at + 3] for at, word in enumerate(args) if word == "--shard"}
    if len(given) > 1:
        raise ValueError(f"{label}: its args give --shard {len(given)} ways, and the census reads one")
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
