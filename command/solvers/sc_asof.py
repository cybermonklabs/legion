"""Solver for pick.py: puts the one commit of INFRA-10462/command-as-of on a tree that holds the group g0102-5b, #22648, #22712 and #23250.
Ours is that tree, theirs is the commit."""
import re

T = "packages/envoy-client/src/__tests__/"
CONFLICT = re.compile(r"<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n", re.S)


def one(text, old, new):
    assert text.count(old) == 1, (text.count(old), old)
    return text.replace(old, new)


def solve(*answers):
    def run(text, _main):
        found = CONFLICT.findall(text)
        assert len(found) == len(answers), (len(found), len(answers))
        left = iter(answers)
        return CONFLICT.sub(lambda m: next(left)(m[1], m[2]), text)

    return run


def notices(ours, theirs):
    assert theirs == ""
    return ours[: ours.index("/** The members `GET /api/v1/search` carried before")]


def checks_row(ours, theirs):
    assert theirs == ""
    return '  "/api/v2/issues/{key}/checks",\n'


def checks_case(ours, theirs):
    assert theirs == "" and "/checks" in ours
    return ours[: ours.index('    case "GET /api/v1/search/results":\n')]


def at_the_cut(ours, theirs):
    return one(
        theirs,
        'routesCalled(present, "answers").sort()',
        '[...routesCalled(present, "answers"), ...(expected.atTheCutOnly ?? [])].sort()',
    )


SOLVE = {
    "packages/contracts/src/dispatch-api-constants.ts": solve(notices),
    T + "as-of-stand-in.ts": solve(checks_row, checks_case),
    T + "dispatch-as-of-calls.test.ts": solve(checks_case),
    T + "dispatch-as-of.test.ts": solve(at_the_cut),
}


def whoami_at_v2(text):
    return one(text, 'call.route !== "GET /api/v1/whoami"', 'call.route !== "GET /api/v2/me"')


AFTER = {T + "as-of-refusals.test.ts": whoami_at_v2}
