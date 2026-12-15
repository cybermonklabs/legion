"""Which shard leg each browser group runs on."""

# The pull-request lane's longest leg counts in steps of this many seconds, so a placement may
# give up less than a step there to shorten the full lane's longest leg.
_PULL_REQUEST_STEP = 5

def _filled(seconds, names):
    """Each name's seconds; a group with no measurement counts as the mean of the measured ones."""
    known = [seconds[name] for name in names if name in seconds]
    total = 0
    for value in known:
        total += value
    default = total // len(known) if known else 1
    return {name: seconds.get(name, default) for name in names}

def _score(leg_of, pull_request, full, names, legs):
    """What a placement costs, smaller first: the longest pull-request leg in steps, the longest
    full leg, the longest pull-request leg, and the spread of the full legs."""
    on_pull_request = [0] * legs
    on_full = [0] * legs
    for name in names:
        on_pull_request[leg_of[name]] += pull_request[name]
        on_full[leg_of[name]] += full[name]
    spread = 0
    for value in on_full:
        spread += value * value
    return (
        -(-max(on_pull_request) // _PULL_REQUEST_STEP),
        max(on_full),
        max(on_pull_request),
        spread,
    )

def browser_legs(pull_request_seconds, full_seconds, names, legs):
    """Places the groups on the legs so the longest pull-request leg is short, then the full one.

    The configured planner (tools/bazelci/cmd/bazel-shards/plan.go, share) sorts a unit's labels
    and gives the legs contiguous runs of equal count, the first legs one more when the count does
    not divide. Each leg here gets exactly that many groups, so a label that starts with its leg
    number sorts into that leg.

    A pull request waits on its legs, so their longest is placed first: longest group first onto
    the least loaded leg with room, ties to the legs that hold fewer groups. Then swapping two
    groups' legs is kept while it lowers _score, until no swap does.

    Args:
      pull_request_seconds: measured seconds of each group's test in the pull-request lane, cold.
      full_seconds: measured seconds of each group's test in the full lane, cold.
        In both, a sharded group's shards are summed, since they run one after another.
      names: the groups' names.
      legs: how many legs the unit's job runs.

    Returns:
      A dict from each name to its leg, 1 to legs.
    """
    names = sorted(names)
    pull_request = _filled(pull_request_seconds, names)
    full = _filled(full_seconds, names)
    base, extra = len(names) // legs, len(names) % legs
    room = [base + (1 if leg < extra else 0) for leg in range(legs)]
    order = list(range(extra, legs)) + list(range(extra))
    on = [0] * legs
    leg_of = {}
    for _, name in sorted([(-pull_request[name], name) for name in names]):
        best = -1
        for leg in order:
            if room[leg] > 0 and (best < 0 or on[leg] < on[best]):
                best = leg
        room[best] -= 1
        on[best] += pull_request[name]
        leg_of[name] = best
    current = _score(leg_of, pull_request, full, names, legs)
    for _ in range(len(names)):
        changed = False
        for a in names:
            for b in names:
                if a >= b or leg_of[a] == leg_of[b]:
                    continue
                leg_of[a], leg_of[b] = leg_of[b], leg_of[a]
                score = _score(leg_of, pull_request, full, names, legs)
                if score < current:
                    current = score
                    changed = True
                else:
                    leg_of[a], leg_of[b] = leg_of[b], leg_of[a]
        if not changed:
            break
    return {name: leg_of[name] + 1 for name in names}
