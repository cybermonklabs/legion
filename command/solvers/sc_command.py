"""Solver for x/fastjoin3.py, for the join of INFRA-10462/command-v2-reads (#22712) with a main that holds the group g0102-5b and #22648.
In each conflict the answers of events and search stay ours and the other side's new routes stay theirs."""
import re

T = "packages/envoy-client/src/__tests__/"
CONFLICT = re.compile(r"<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n", re.S)


def one(text, old, new):
    assert text.count(old) == 1, (text.count(old), old)
    return text.replace(old, new)


def solve(*answers):
    """Each answer takes (ours, theirs) of its conflict and gives the lines that stay."""

    def run(text, _main):
        found = CONFLICT.findall(text)
        assert len(found) == len(answers), (len(found), len(answers))
        left = iter(answers)
        return CONFLICT.sub(lambda m: next(left)(m[1], m[2]), text)

    return run


CHECKS = '  "/api/v2/issues/{key}/checks",\n'
SEARCH = '    case "GET /api/v1/search":\n'


def without_v1_search(ours, theirs):
    assert ours == ""
    return one(theirs, SEARCH, "")


def at_the_cut(ours, theirs):
    assert "atTheCutOnly" in theirs
    return one(ours, "answers.sort()", "[...answers, ...(expected.atTheCutOnly ?? [])].sort()")


def surface_imports(ours, theirs):
    return ours + one(theirs, 'import { fakeSearchResponse } from "./fake-search-response";\n', "")


def surface_routes(ours, theirs):
    me = theirs.index('    case "GET /api/v2/me":\n')
    return ours[: ours.index('    case "GET /api/v1/whoami":\n')] + theirs[me:]


def execute_imports(ours, theirs):
    page = 'import { fakeSearchPage } from "./fake-search-response";\n'
    assert page in ours
    return one(theirs, 'import { fakeSearchResponse } from "./fake-search-response";\n', page)


def token_rows(ours, theirs):
    events = next(line for line in ours.splitlines(True) if "/api/v2/issues/DSP-1/events" in line)
    return one(theirs, '  "/api/v1/issues/DSP-1/events": [],\n', events)


def priorities_rows(ours, theirs):
    events = ours[: ours.index('    if (pathname === "/api/v1/issues/DSP-1/coverage")')]
    return one(theirs, '    if (pathname === "/api/v1/issues/DSP-1/events") return Response.json([]);\n', events)


def census(_ours, theirs):
    return one(
        theirs,
        """    if (url.pathname === "/api/v1/issues/TEST-1/events") {
      return Response.json(url.searchParams.get("after") === "0" ? issueOneEvents : []);
    }
""",
        """    if (url.pathname === "/api/v2/issues/TEST-1/events") {
      const items = url.searchParams.get("after") === "0" ? issueOneEvents : [];
      return Response.json({ items, total: items.length, limit: 200, offset: 0 });
    }
""",
    )


SOLVE = {
    T + "as-of-stand-in.ts": solve(
        lambda ours, theirs: one(ours, '  "/api/v2/search-results",\n', theirs + '  "/api/v2/search-results",\n'),
        without_v1_search,
    ),
    T + "dispatch-as-of-calls.test.ts": solve(without_v1_search),
    T + "dispatch-as-of.test.ts": solve(at_the_cut),
    T + "dispatch-command-surface.test.ts": solve(surface_imports, surface_routes),
    T + "dispatch-execute.test.ts": solve(execute_imports),
    T + "dispatch-token-files.test.ts": solve(token_rows),
    T + "priorities-command.test.ts": solve(priorities_rows),
    "scripts/dispatch/__tests__/ask-census-json.test.ts": solve(census),
}
