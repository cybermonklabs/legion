"""Which leg of the nightly's shard job each full-lane browser group runs on."""

def browser_legs(seconds, names, legs):
    """Places the groups on the legs so that the legs end close together.

    Longest group first, each onto the leg with the least seconds so far, the lower
    leg on a tie. The nightly (.github/workflows/dispatch-browser.yaml) runs leg k's groups one after
    another as the suite e2e_full_leg_<k>. A run of ci.yaml places the same targets itself
    (.github/scripts/ci-targets/targets.py), so this places nothing there.

    Args:
      seconds: each group's seconds: browser-groups.bzl's packing estimates, its specs' measured
        full-lane seconds summed. A group with none counts as the mean of the others.
      names: the groups' names.
      legs: how many legs the shard job runs.

    Returns:
      A dict from each name to its leg, 1 to legs.
    """
    known = [seconds[name] for name in names if name in seconds]
    total = 0
    for value in known:
        total += value
    default = total // len(known) if known else 1
    seconds_on = [0] * legs
    placed = {}
    for _, name in sorted([(-seconds.get(name, default), name) for name in names]):
        best = 0
        for leg in range(1, legs):
            if seconds_on[leg] < seconds_on[best]:
                best = leg
        seconds_on[best] += seconds.get(name, default)
        placed[name] = best + 1
    return placed
