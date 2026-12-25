"""TestRuntimeExclusion's parts: a target for each case of the driver's case table under each
nats-server release, and the census target that holds the parts to the table."""

load("//bazel/go:defs.bzl", "anchored", "go_test_part")

_RELEASES = ["2.15.4", "2.15.3"]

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

_FIRST_PORT = 2048

_PORTS_PER_PART = 500

def runtime_exclusion_parts(name, of, env):
    """One part of `of` for each case of _CASES under each release of _RELEASES, and
    `<name>_census_test`.

    The part of a case under a release, `<name>_<release>_<case>_test` with each dot and dash an
    underscore, runs `of`'s binary with a `-test.run` that selects TestRuntimeExclusion's subtest
    `<release>/<case>` alone, and with `env` and HOLDDRIVER_PORTS, a window of 500 loopback ports
    from 2048 + 500 times the part's place that no other part's window overlaps: the parts run
    beside each other outside the sandbox, and each allocates its NATS servers' fixed ports by
    probing, which reserves nothing against another run. The ports from 1024 to 2047 stay for the
    allocator's own tests, which `of` runs.

    The census target runs TestEachRuntimeCaseRunsInOnePart with HOLDDRIVER_RUNTIME_PARTS listing
    every part's pattern, so a case of the driver's caseTable that no part runs, or a part whose
    case or release TestRuntimeExclusion does not run, fails it.

    Args:
      name: the prefix of the targets' names.
      of: the go_test whose binary the parts share: it has shared_inner and a deadline.
      env: `of`'s env, which each part takes with its HOLDDRIVER_PORTS.
    """
    patterns = []
    pairs = [(release, case) for release in _RELEASES for case in _CASES]
    for index in range(len(pairs)):
        release, case = pairs[index]
        pattern = "^TestRuntimeExclusion$$/^%s$$/^%s$$" % (release.replace(".", "[.]"), case)
        first = _FIRST_PORT + index * _PORTS_PER_PART
        go_test_part(
            name = "%s_%s_%s_test" % (name, release.replace(".", "_"), case.replace("-", "_")),
            of = of,
            args = [
                "-test.run",
                pattern,
            ],
            env = dict(env, HOLDDRIVER_PORTS = "%d-%d" % (first, first + _PORTS_PER_PART - 1)),
            shared = True,
        )
        patterns.append(pattern)
    go_test_part(
        name = name + "_census_test",
        of = of,
        args = [
            "-test.run",
            anchored(["TestEachRuntimeCaseRunsInOnePart"]),
        ],
        env = {"HOLDDRIVER_RUNTIME_PARTS": " ".join(patterns)},
        services = [],
        shared = True,
        tags = [],
    )
