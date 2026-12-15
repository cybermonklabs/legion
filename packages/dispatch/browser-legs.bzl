"""Which shard leg each browser group runs on."""

def browser_legs(seconds, names, legs):
    """Places each group on a leg, longest first, onto the least loaded leg with room.

    The configured planner (tools/bazelci/cmd/bazel-shards/plan.go, share) sorts a unit's labels
    and gives the legs contiguous runs of equal count, the first legs one more when the count does
    not divide. Each leg here gets exactly that many groups, so a label that starts with its leg
    number sorts into that leg.

    Args:
      seconds: measured seconds of each group's test in the full lane, cold (a sharded group's
        shards summed, since they run one after another). A group with no measurement counts as
        the mean of the measured ones.
      names: the groups' names.
      legs: how many legs the unit's job runs.

    Returns:
      A dict from each name to its leg, 1 to legs.
    """
    known = [seconds[name] for name in names if name in seconds]
    total = 0
    for value in known:
        total += value
    default = total // len(known) if known else 1
    base, extra = len(names) // legs, len(names) % legs
    room = [base + (1 if leg < extra else 0) for leg in range(legs)]
    seconds_on = [0] * legs
    placed = {}
    for _, name in sorted([(-seconds.get(name, default), name) for name in names]):
        best = -1
        for leg in range(legs):
            if room[leg] > 0 and (best < 0 or seconds_on[leg] < seconds_on[best]):
                best = leg
        room[best] -= 1
        seconds_on[best] += seconds.get(name, default)
        placed[name] = best + 1
    return placed
