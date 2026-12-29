"""TestRuntimeExclusion's parts: a target for each case of the driver's case table under each
nats-server release, one for each form of a case that runs its forms apart, the check that each
part's case or form ran and passed, the census target that holds the parts to the table, and the
check of the go_test they share."""

load("//bazel/go:defs.bzl", "anchored", "go_test_part")
load("//bazel/go:required_cases.bzl", "required_cases_check", "selected_cases_check")

_RELEASES = [
    "2.15.4",
    "2.15.3",
]

_EARLIER_RELEASES = ["2.15.3"]

_CASES = [
    "existing-client",
    "new-client",
    "reconnect",
    "new-ordinary-credential",
    "operator-auth-only",
    "queued-work",
    "server-originated-write",
    "unknown-row",
    "unenforcing-replica",
    "incomplete-restart",
    "unsupported-topology",
    "release",
    "abort",
]

_FORMS = {
    "server-originated-write": [
        "sources",
        "mirror",
        "republish",
        "subject-transform",
        "schedules",
        "push-consumer",
    ],
    "unsupported-topology": [
        "static-user",
        "websocket",
        "mqtt",
        "no-auth-user",
        "accounts",
        "imports",
        "leafnodes",
        "gateways",
        "cluster-no-route-auth",
        "undeclared-route",
    ],
}

_FIRST_PORT = 2048

_PORTS_PER_PART = 200

_PORTS_BY_CASE = {"unenforcing-replica": 500}

def _part_levels():
    return [
        [release, case] + ([form] if form else [])
        for release in _RELEASES
        for case in _CASES
        for form in _FORMS.get(case, [None])
    ]

def _pattern(levels):
    return "/".join(["^TestRuntimeExclusion$$"] + ["^%s$$" % level.replace(".", "[.]") for level in levels])

# The `-test.skip` argument of the go_test the parts share: the census test, and each part's case or
# form alone, so a case or form that no part runs is left to that go_test.
RUNTIME_SKIP = "|".join([anchored(["TestEachRuntimeCaseRunsInOnePart"])] + [_pattern(levels) for levels in _part_levels()])

def runtime_exclusion_parts(prefix, of, env, tags):
    """One part of `of` for each case of _CASES under each release of _RELEASES, or for each of the
    case's forms where _FORMS lists them, `<prefix>_parts_check`, `<prefix>_census_test` and
    `<prefix>_rest_check`.

    The parts under a release of _EARLIER_RELEASES, which no hub runs, are manual: CI runs none of
    them, and a run names each one.

    The part of a case under a release, `<prefix>_<release>_<case>_test`, runs `of`'s binary with a
    `-test.run` that selects TestRuntimeExclusion's subtest `<release>/<case>` alone; the part of a
    form, `<prefix>_<release>_<case>_<form>_test`, selects `<release>/<case>/<form>` alone, each form
    starting a stack of its own. In a name, each dot and dash is an underscore. Each part runs with
    `env` and HOLDDRIVER_PORTS, a window of loopback ports from 2048 up that no other part's window
    overlaps: the parts run beside each other outside the sandbox, and each allocates its NATS
    servers' fixed ports by probing, which reserves nothing against another run. A window holds 200
    ports, a stack's 12 to 15 with room for ports other programs hold, and unenforcing-replica's
    500, since it starts up to 20 stacks. The ports from 1024 to 2047 stay for the allocator's own
    tests, which `of` runs.

    Each part's check, `<prefix>_parts_check` (bazel/go/required_cases.bzl's selected_cases_check),
    fails it unless its test.xml holds the subtest its `-test.run` selects, passed:
    `TestRuntimeExclusion/<release>/<case>` for a case's part and
    `TestRuntimeExclusion/<release>/<case>/<form>` for a form's, so a part whose case or form did
    not run, or skipped, or skipped any subtest, fails. It holds the census target to its test too.
    `<prefix>_rest_check` is the check of `of`, which fails it when it skips any test or subtest.

    The census target runs TestEachRuntimeCaseRunsInOnePart with HOLDDRIVER_RUNTIME_PARTS listing
    every part's pattern, so a case or form of the driver's caseTable that no part runs, or a part
    whose case, form or release TestRuntimeExclusion does not run, fails it.

    Args:
      prefix: the prefix of the targets' names. It is no target's name, so Gazelle reads no second
        rule named as `of`'s library.
      of: the go_test whose binary the parts share: it has shared_inner, a deadline and RUNTIME_SKIP.
      env: `of`'s env, which each part takes with its HOLDDRIVER_PORTS.
      tags: `of`'s tags, which each part takes.
    """
    patterns = []
    required = {}
    first = _FIRST_PORT
    for levels in _part_levels():
        release, case = levels[:2]
        part = "%s_%s_test" % (prefix, "_".join(levels).replace(".", "_").replace("-", "_"))
        pattern = _pattern(levels)
        ports = _PORTS_BY_CASE.get(case, _PORTS_PER_PART)
        go_test_part(
            name = part,
            of = of,
            args = [
                "-test.run",
                pattern,
            ],
            check = ":%s_parts_check" % prefix,
            env = dict(env, HOLDDRIVER_PORTS = "%d-%d" % (first, first + ports - 1)),
            shared = True,
            tags = tags + (["manual"] if release in _EARLIER_RELEASES else []),
        )
        patterns.append(pattern)
        required[part] = ["/".join(["TestRuntimeExclusion"] + levels)]
        first += ports
    census = prefix + "_census_test"
    required[census] = ["TestEachRuntimeCaseRunsInOnePart"]
    selected_cases_check(
        name = prefix + "_parts_check",
        cases = required,
        refuse_skips = True,
    )
    required_cases_check(
        name = prefix + "_rest_check",
        refuse_skips = True,
        selected = True,
    )
    go_test_part(
        name = census,
        of = of,
        args = [
            "-test.run",
            anchored(required[census]),
        ],
        check = ":%s_parts_check" % prefix,
        env = dict(env, HOLDDRIVER_RUNTIME_PARTS = " ".join(patterns)),
        services = [],
        shared = True,
        tags = [],
    )
