"""The Bazel timeout of each test the repository's test macros declare.

A test that no tag manual takes out of CI runs under the timeout its BUILD call gives: the shortest
of Bazel's categories whose seconds, less the 30 s a Go test's testwait gives up before the test
binary's deadline, hold twice its longest attempt in the CI runs its line names (one the cache
served counts, with the time of the run that stored it), and, for a test those runs did not
measure, the timeout it had before. .github/scripts/ci-targets/timeout_regen.py writes those lines.
A test whose call gives neither a timeout nor a size runs under short (60 s), not Bazel's moderate,
so a new test that runs longer fails by name as Bazel's TIMEOUT. A deadline (deadline.sh,
bazel/sh/defs.bzl) never raises the timeout: deadline.sh runs the test under the lesser of its
deadline and its timeout's seconds, so the deadline's TERM, and a Go test's alarm that comes from
it, never come after Bazel's own. Its deadline:<seconds> tag names the declared deadline, which a
go_test_part inherits.

A change that raises a test's timeout, or gives a new test more than short, writes why on the line
that sets it; .github/scripts/ci-targets/timeout_raises.py fails a pull request that does not.

A manual test (a wrapper's inner, a rig's binary, a canary a step runs by its label) keeps the
timeout it gives, raised to cover its deadline: what runs it bounds it.
"""

# Bazel's four timeout categories, shortest first, with the seconds .bazelrc's --test_timeout gives
# each.
TIMEOUT_SECONDS = {
    "short": 60,
    "moderate": 300,
    "long": 900,
    "eternal": 4200,
}

# The timeout each size implies where a test gives none (Bazel's test encyclopedia).
_SIZE_TIMEOUTS = {"small": "short", "medium": "moderate", "large": "long", "enormous": "eternal"}

def test_timeout(tags, timeout = None, size = None):
    """The timeout attribute of a public test with these tags.

    The timeout it gives; none where it gives a size, which then implies its timeout; and short for
    a test CI's selector runs that gives neither. A manual test keeps what it gives.

    Args:
      tags: the test's tags.
      timeout: the timeout its declaration gives, if any.
      size: the size its declaration gives, if any.
    """
    if timeout != None or size != None or "manual" in (tags or []):
        return timeout
    return "short"

def deadline_timeout(deadline, timeout = None, size = None):
    """The Bazel timeout of a manual test with a hard deadline of `deadline` seconds.

    The category the test gives (its timeout, or else the one its size implies) when its seconds
    cover the deadline, and otherwise the shortest category whose seconds do; eternal for a deadline
    longer than every category.

    Args:
      deadline: the deadline, in whole seconds above 0.
      timeout: the timeout the test gives, if any.
      size: the size the test gives, if any.
    """
    _check_deadline(deadline)
    given = timeout or _SIZE_TIMEOUTS.get(size)
    if given and given not in TIMEOUT_SECONDS:
        fail("timeout %r is none of Bazel's categories %s" % (given, ", ".join(TIMEOUT_SECONDS.keys())))
    needed = "eternal"
    for category, limit in TIMEOUT_SECONDS.items():
        if limit >= deadline:
            needed = category
            break
    if given and TIMEOUT_SECONDS[given] >= TIMEOUT_SECONDS[needed]:
        return given
    return needed

def deadline_limits(tags, deadline, timeout = None, size = None):
    """The timeout and the deadline deadline.sh runs a public test with tags under.

    A test CI's selector runs takes test_timeout's timeout (short where it gives neither a timeout
    nor a size), and the lesser of its declared deadline and that timeout's seconds. A manual test
    keeps its deadline and takes deadline_timeout's timeout.

    Args:
      tags: the test's tags.
      deadline: its declared deadline, in whole seconds above 0.
      timeout: the timeout its declaration gives, if any.
      size: the size its declaration gives, if any.

    Returns:
      struct(timeout, deadline).
    """
    _check_deadline(deadline)
    if "manual" in (tags or []):
        return struct(timeout = deadline_timeout(deadline, timeout, size), deadline = deadline)
    given = test_timeout(tags, timeout, size)
    category = given or _SIZE_TIMEOUTS[size]
    if category not in TIMEOUT_SECONDS:
        fail("timeout %r is none of Bazel's categories %s" % (category, ", ".join(TIMEOUT_SECONDS.keys())))
    return struct(timeout = given, deadline = min(deadline, TIMEOUT_SECONDS[category]))

def _check_deadline(deadline):
    if type(deadline) != "int" or deadline <= 0:
        fail("deadline %r: a deadline is a whole number of seconds above 0" % (deadline,))
