"""How the targets job (targets.py) packs a class's tests onto its legs: Bazel 8.9.0's local resource
manager played over each leg's tests (simulate, leg_seconds), and the fewest legs a longest-first
packing finds that keep each leg within LEG_SECONDS (partition, pack). Each test is its estimated
seconds and what it holds while it runs, (CPUs, MB), as targets.py's needs reads them."""
import heapq
import math

# The most a leg's tests should take, its own longest test aside: ten minutes, developing-ci's bar
# for a pull-request job. A class takes the fewest legs that keep each leg's expected seconds within
# it, since each leg pays its setup (about four minutes before its first test: runs 49969365392 to
# 49969380027) whatever its tests take. A 20-minute bound would start about a third as many legs on
# the last 50 pull requests and lengthen a medium one's run by up to 10 minutes.
LEG_SECONDS = 600
# What Bazel hands a leg's local actions, which it runs at once up to these: every test job's
# runner (ubuntu-24.04 and ubuntu-24.04-arm) has 4 CPUs, and .bazelrc's build:ci
# --local_resources=memory=8000 caps memory. Bazel 8.9.0's ResourceManager grants each resource
# when the action requests none of it, none of it is in use, or the use plus the request fits, the
# CPU request counted at CPU_ADMISSION (fits); a test that names no memory reserves its size's
# TEST_MEMORY_MB (TestTargetProperties).
RUNNER_CPUS = 4
RUNNER_MEMORY_MB = 8000
CPU_ADMISSION = 0.6
TEST_MEMORY_MB = {"small": 20, "medium": 100, "large": 300, "enormous": 800}


def share(held):
    """The part of the runner a test holds, by the resource it holds most of: the packer's tie
    break spreads the tests that fill the runner first."""
    cpus, memory = held
    return min(1.0, max(cpus / RUNNER_CPUS, memory / RUNNER_MEMORY_MB))


def fits(used, requested, available, ratio):
    """Whether Bazel 8.9.0's ResourceManager.isAvailable grants one resource: nothing requested,
    nothing in use, or the use plus ratio of the request within what it hands out."""
    return requested == 0 or used < 1e-9 or used + ratio * requested <= available


def simulate(plain):
    """How a leg's tests that are not exclusive run, as Bazel's local resource manager would run
    them: plain holds their (seconds, CPUs, MB, label), the longest first, the order the model starts
    them in, each as soon as its CPUs and its memory each fit beside the tests running (fits: CPUs
    at CPU_ADMISSION of the request against RUNNER_CPUS, memory whole against RUNNER_MEMORY_MB). A
    scan for tests to start stops once the leg's smallest request cannot fit, which no later test
    can then either. Returns the state appended reads: when the last test ends; when the last
    starts, with the CPUs and memory in use and the (end, label, CPUs, MB) of each test still to end
    right after it starts; and the use (lowest) after each scan that left a test waiting."""
    if not plain:
        return 0.0, 0.0, 0.0, 0.0, [], []
    least_cpu = min(entry[1] for entry in plain)
    least_memory = min(entry[2] for entry in plain)
    taken = [False] * len(plain)
    first, left = 0, len(plain)
    running, blocked, clock, cpus, memory = [], [], 0.0, 0.0, 0.0
    while left or running:
        index = first
        while left and index < len(plain):
            if ((cpus >= 1e-9 and least_cpu > 0 and cpus + CPU_ADMISSION * least_cpu > RUNNER_CPUS)
                    or (memory >= 1e-9 and least_memory > 0 and memory + least_memory > RUNNER_MEMORY_MB)):
                break
            if not taken[index]:
                seconds, cpu, mem, label = plain[index]
                if fits(cpus, cpu, RUNNER_CPUS, CPU_ADMISSION) and fits(memory, mem, RUNNER_MEMORY_MB, 1.0):
                    taken[index] = True
                    left -= 1
                    heapq.heappush(running, (clock + seconds, label, cpu, mem))
                    cpus, memory = cpus + cpu, memory + mem
                    if not left:
                        last = (clock, cpus, memory, sorted(running))
            index += 1
        if left:
            blocked.append((cpus, memory))
        while first < len(plain) and taken[first]:
            first += 1
        clock, _, cpu, mem = heapq.heappop(running)
        cpus, memory = (cpus - cpu, memory - mem) if running else (0.0, 0.0)
    return (clock, *last, lowest(blocked))


def lowest(uses):
    """The (CPUs, MB) uses that no other is at or below in both: a request fits some use (fits) only
    if it fits one of these."""
    kept, least = [], math.inf
    for cpus, memory in sorted(set(uses)):
        if memory < least:
            kept.append((cpus, memory))
            least = memory
    return kept


def appended(state, seconds, cpu, memory, label):
    """simulate's state for a leg with one more test at the end of plain, from the leg's own state,
    or None where the test fits a use after a scan that left a test before it waiting: it could then
    start first and delay that test. Otherwise it starts only once every test before it has, so no
    start before its own changes: the leg runs as before up to the last start, and the test starts
    there or at the first end after it that leaves it room, ends popped in simulate's order."""
    end, last, cpus, used, remaining, blocked = state
    if any(fits(c, cpu, RUNNER_CPUS, CPU_ADMISSION) and fits(m, memory, RUNNER_MEMORY_MB, 1.0) for c, m in blocked):
        return None
    running, clock, waited = list(remaining), last, []
    while not (fits(cpus, cpu, RUNNER_CPUS, CPU_ADMISSION) and fits(used, memory, RUNNER_MEMORY_MB, 1.0)):
        waited.append((cpus, used))
        clock, _, ended_cpu, ended_memory = heapq.heappop(running)
        cpus, used = (cpus - ended_cpu, used - ended_memory) if running else (0.0, 0.0)
    heapq.heappush(running, (clock + seconds, label, cpu, memory))
    return (max(end, clock + seconds), clock, cpus + cpu, used + memory, sorted(running),
            lowest(blocked + waited))


def leg_seconds(times, held, exclusive):
    """A leg's expected test seconds: its tests that are not exclusive as simulate runs them, then
    its exclusive tests one at a time after every other test has ended."""
    plain = [(times[label], *held[label], label) for label in sorted(times, key=lambda label: (-times[label], label))
             if label not in exclusive]
    return simulate(plain)[0] + sum(times[label] for label in times if label in exclusive)


def partition(times, held, exclusive, most, target=LEG_SECONDS):
    """The tests on the fewest legs, as far as the longest-first packing finds them, in which no
    leg's expected seconds (leg_seconds) run past the target, or past the leg's own longest test
    where that is longer, since no leg ends before its longest test. A leg's setup (checkout,
    restores, Bazel's start) is paid once a leg, so a small selection takes a leg or two, not one for
    each LEG_SECONDS of its tests' summed seconds while Bazel runs them several at a time. The count
    rises from one no packing can beat: a leg runs its exclusive tests alone, after the rest, and
    the memory its other tests hold at once stays within RUNNER_MEMORY_MB, so the exclusive seconds
    plus the memory-seconds over RUNNER_MEMORY_MB fill at most the longest allowance a leg (CPUs
    give no such bound: CPU_ADMISSION lets their use pass RUNNER_CPUS). Never more than most legs,
    or than the tests: at the ceiling, a leg may run past the target. Returns the parts and their
    expected seconds, no part for no test."""
    if not times:
        return [], []
    allowance = max(target, max(times.values()))
    serial = sum(seconds for label, seconds in times.items() if label in exclusive)
    memory = sum(seconds * min(held[label][1], RUNNER_MEMORY_MB) for label, seconds in times.items()
                 if label not in exclusive) / RUNNER_MEMORY_MB
    ceiling = min(most, len(times))
    packed = {}

    def within(legs):
        parts, predicted = pack(times, held, exclusive, legs)
        packed[legs] = (parts, predicted)
        return all(seconds <= max(target, *(times[label] for label in part))
                   for part, seconds in zip(parts, predicted) if part)

    low = min(ceiling, max(1, math.ceil((serial + memory) / allowance)))
    # Each count from the lower bound up, since a count that fits does not make the next one fit:
    # a leg may run as long as its own longest test, so repacking can move short tests off a long
    # test's leg onto a leg that then overruns the target. Four tests of 900, 350, 150 and 120
    # seconds fit on 1, 3 and 4 legs and not on 2. At most 18 counts (test-browser's maximum in
    # targets.py's JOBS), each packed once.
    chosen = next((legs for legs in range(low, ceiling + 1) if within(legs)), ceiling)
    parts, predicted = packed[chosen]
    kept = [(part, seconds) for part, seconds in zip(parts, predicted) if part]
    return [part for part, _ in kept], [seconds for _, seconds in kept]


def pack(times, held, exclusive, legs):
    """Longest processing time first: each test, the longest first, onto the leg whose expected
    seconds (leg_seconds) would be least with it, on a tie the leg whose work (each test's seconds
    times its share of the runner, an exclusive test's whole) would be least, then the lower leg.
    So tests that cannot run beside each other spread across the legs, and the ones that fit fill
    in beside them. With every estimate and reservation equal, as before a table exists, that deals
    the sorted labels to the legs in turn. Returns the parts and their expected seconds.

    Each leg keeps its tests in the order simulate starts them, so a test, never longer than the
    ones before it, joins at the end, and appended gives the leg's run with it from the leg's own
    where that is exact. A leg is tried with the test only while a bound on its seconds with it
    could still beat the best leg so far: the test's own seconds, the leg's memory-seconds over
    RUNNER_MEMORY_MB, and its CPU-seconds over the most CPUs Bazel lets run at once (RUNNER_CPUS
    plus the share of a request CPU_ADMISSION leaves out, or the largest request alone), plus its
    exclusive seconds; an exclusive test's seconds with it are exact without a simulation."""
    parts = [[] for _ in range(legs)]
    plain = [[] for _ in range(legs)]
    runs = [simulate([])] * legs
    # Lists, summed with sum() as leg_seconds sums them, so a leg's seconds are leg_seconds' to the bit.
    alone_seconds = [[] for _ in range(legs)]
    work = [[] for _ in range(legs)]
    cpu_seconds = [0.0] * legs
    memory_seconds = [0.0] * legs
    largest_cpu = [0.0] * legs
    for label in sorted(times, key=lambda label: (-times[label], label)):
        seconds = times[label]
        cpu, memory = held[label]
        alone = label in exclusive
        added = seconds * (1.0 if alone else share(held[label]))

        def bound(leg):
            if alone:
                return runs[leg][0] + sum(alone_seconds[leg] + [seconds])
            most_cpu = max(largest_cpu[leg], cpu)
            room = max(RUNNER_CPUS + (1 - CPU_ADMISSION) * most_cpu, most_cpu)
            run = max(seconds, plain[leg][0][0] if plain[leg] else 0.0,
                      (memory_seconds[leg] + seconds * min(memory, RUNNER_MEMORY_MB)) / RUNNER_MEMORY_MB,
                      (cpu_seconds[leg] + seconds * cpu) / room)
            return run + sum(alone_seconds[leg])

        best, best_run = None, None
        for low, leg in sorted((bound(leg), leg) for leg in range(legs)):
            if best is not None and low > best[0] + 1e-9:
                break
            if alone:
                with_test, run = low, runs[leg]
            else:
                run = (appended(runs[leg], seconds, cpu, memory, label)
                       or simulate(plain[leg] + [(seconds, cpu, memory, label)]))
                with_test = run[0] + sum(alone_seconds[leg])
            key = (with_test, sum(work[leg] + [added]), leg)
            if best is None or key < best:
                best, best_run = key, run
        leg = best[2]
        parts[leg].append(label)
        work[leg].append(added)
        if alone:
            alone_seconds[leg].append(seconds)
        else:
            plain[leg].append((seconds, cpu, memory, label))
            runs[leg] = best_run
            cpu_seconds[leg] += seconds * cpu
            memory_seconds[leg] += seconds * min(memory, RUNNER_MEMORY_MB)
            largest_cpu[leg] = max(largest_cpu[leg], cpu)
    return [sorted(part) for part in parts], [runs[leg][0] + sum(alone_seconds[leg]) for leg in range(legs)]
