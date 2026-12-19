"""How the targets job (targets.py) packs a class's tests onto its legs: each leg's expected seconds
from what its tests reserve of the runner (share, leg_seconds), and the fewest legs a longest-first
packing finds that keep each leg within LEG_SECONDS (partition, pack). Each test is its estimated
seconds and what it reserves while it runs, (CPUs, MB), as targets.py's needs reads its tags."""
import math

# The most a leg's tests should take, its own longest test aside: ten minutes, developing-ci's bar
# for a pull-request job. A class takes the fewest legs that keep each leg's expected seconds within
# it, since each leg pays its setup (about four minutes before its first test: runs 49969365392 to
# 49969380027) whatever its tests take. A 20-minute bound would start about a third as many legs on
# the last 50 pull requests and lengthen a medium one's run by up to 10 minutes.
LEG_SECONDS = 600
# What Bazel hands a leg's local actions, which it runs at once up to these: every test job's
# runner (ubuntu-24.04 and ubuntu-24.04-arm) has 4 CPUs, and .bazelrc's build:ci
# --local_resources=memory=8000 caps memory.
RUNNER_CPUS = 4
RUNNER_MEMORY_MB = 8000
# What a test the cache answers costs its leg, one after another: checking the cache for it and
# fetching its result. Over the 48 test-arm64 legs of merge groups 50349068914, 50382298543,
# 50391121299 and 50400905241, none of them fresh, a leg's Bazel run less its time before the first
# test and its executed tests' share sum is predicted best by 1 s per cached test: 17.4% off on
# average, against 24.2% at 0 s and 36.2% at 4 s. One group alone fits anywhere from 0.83 s to
# 4.39 s, so the cost is no constant; 1 s errs least across them.
CACHED_SECONDS = 1


def share(held):
    """The part of the runner a test reserves, by the resource it reserves most of: its CPUs of
    RUNNER_CPUS or its memory of RUNNER_MEMORY_MB, at most the whole runner."""
    cpus, memory = held
    return min(1.0, max(cpus / RUNNER_CPUS, memory / RUNNER_MEMORY_MB))


def leg_seconds(times, held, exclusive):
    """A leg's expected test seconds: the runner time its tests that are not exclusive reserve, each
    one's seconds times its share, or their longest test where that is longer, since Bazel starts a
    test once what it reserves fits beside the tests running; then its exclusive tests one at a time
    after every other test has ended. Over the 24 test-arm64 legs of runs 50392653739 and
    50392661461 this predicted a leg's Bazel run within 5.3% on average (worst -15% and +16%), where
    Bazel's admission played over the tests in the order the packing starts them, the longest first,
    was off by 13.4% (10.8% with each test's CPUs raised to its measured cores): Bazel starts any
    smaller waiting test that fits ahead of a larger one (ResourceManager.processWaitingRequests), so
    a test that reserves most of the runner starts late, which no fixed start order matches.
    why: .github/ci-notes/ci-job-targets.md#graph-selection-and-partitioning"""
    order = sorted(times, key=lambda label: (-times[label], label))
    return expected([times[label] * share(held[label]) for label in order if label not in exclusive],
                    max((times[label] for label in order if label not in exclusive), default=0.0),
                    [times[label] for label in order if label in exclusive])


def expected(work, longest, alone):
    """A leg's expected seconds from its tests in the packing's order (the longest first): the
    runner time its tests that are not exclusive reserve (work), at least their longest test, then
    its exclusive tests' seconds (alone). Summed with sum() over lists in that order, so pack and
    leg_seconds give a leg the same seconds to the bit."""
    return max(sum(work), longest) + sum(alone)


def partition(times, held, exclusive, most, target=LEG_SECONDS):
    """The tests on the fewest legs, as far as the longest-first packing finds them, in which no
    leg's expected seconds (leg_seconds) run past the target, or past the leg's own longest test
    where that is longer, since no leg ends before its longest test. A leg's setup (checkout,
    restores, Bazel's start) is paid once a leg, so a small selection takes a leg or two, not one for
    each LEG_SECONDS of its tests' summed seconds while Bazel runs them several at a time. The count
    rises from one no packing can beat: a leg's expected seconds are at least the runner time its
    tests reserve (each test's seconds times its share, an exclusive test's whole), so that time
    over the longest allowance a leg has is a floor. Never more than most legs, or than the tests:
    at the ceiling, a leg may run past the target. Returns the parts and their expected seconds, no
    part for no test."""
    if not times:
        return [], []
    allowance = max(target, max(times.values()))
    reserved = sum(seconds * (1.0 if label in exclusive else share(held[label])) for label, seconds in times.items())
    ceiling = min(most, len(times))
    packed = {}

    def within(legs):
        parts, predicted = pack(times, held, exclusive, legs)
        packed[legs] = (parts, predicted)
        return all(seconds <= max(target, *(times[label] for label in part))
                   for part, seconds in zip(parts, predicted) if part)

    low = min(ceiling, max(1, math.ceil(reserved / allowance)))
    # Each count from the lower bound up, since a count that fits does not make the next one fit:
    # a leg may run as long as its own longest test, so repacking can move short tests off a long
    # test's leg onto a leg that then overruns the target. A 900 s one-CPU test and two cpu:4 tests
    # of 350 and 300 s fit on 1 and 3 legs and not on 2. At most 16 counts, each packed once.
    chosen = next((legs for legs in range(low, ceiling + 1) if within(legs)), ceiling)
    parts, predicted = packed[chosen]
    kept = [(part, seconds) for part, seconds in zip(parts, predicted) if part]
    return [part for part, _ in kept], [seconds for _, seconds in kept]


def pack(times, held, exclusive, legs):
    """Longest processing time first: each test, the longest first, onto the leg whose expected
    seconds (leg_seconds) would be least with it, on a tie the leg whose reserved runner time (each
    test's seconds times its share, an exclusive test's whole) would be least, then the lower leg.
    So tests that reserve most of the runner spread across the legs, and short tests fill in beside
    them. A test of 0 s, one Bazel's cache is expected to answer, changes no leg's seconds, so it
    goes to the leg with the fewest tests, which spreads them evenly. With every estimate and
    reservation equal, as before a table exists, that deals the sorted labels to the legs in turn.
    Returns the parts and their expected seconds."""
    parts = [[] for _ in range(legs)]
    # Lists in the packing's order, summed by expected as leg_seconds sums them.
    work = [[] for _ in range(legs)]
    alone = [[] for _ in range(legs)]
    longest = [0.0] * legs
    reserved = [[] for _ in range(legs)]
    for label in sorted(times, key=lambda label: (-times[label], label)):
        seconds = times[label]
        is_alone = label in exclusive
        added = seconds * (1.0 if is_alone else share(held[label]))
        if not seconds:
            leg = min(range(legs), key=lambda leg: (len(parts[leg]), leg))
        else:
            best = None
            for leg in range(legs):
                if is_alone:
                    with_test = expected(work[leg], longest[leg], alone[leg] + [seconds])
                else:
                    with_test = expected(work[leg] + [added], max(longest[leg], seconds), alone[leg])
                key = (with_test, sum(reserved[leg] + [added]), leg)
                if best is None or key < best:
                    best = key
            leg = best[2]
        parts[leg].append(label)
        reserved[leg].append(added)
        if is_alone:
            alone[leg].append(seconds)
        else:
            work[leg].append(added)
            longest[leg] = max(longest[leg], seconds)
    return [sorted(part) for part in parts], [expected(work[leg], longest[leg], alone[leg]) for leg in range(legs)]
