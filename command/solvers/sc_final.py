"""Solver for pick.py: puts the one commit of the final addresses on a tree that holds command-as-of and today's group.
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


def checks_case(ours, theirs):
    return one(ours, '    case "GET /api/v2/search-results":\n', theirs)


def event_log_first(ours, theirs):
    return theirs + ours


def checks_first(ours, theirs):
    return ours + theirs


def token_rows(ours, _theirs):
    return re.sub(r'  "/api/v2/issues/DSP-1/events": [^\n]*\n', '  "/api/v2/events": eventPage([]),\n', ours)


def census(ours, _theirs):
    ours = one(
        ours,
        'url.pathname === "/api/v2/issues/TEST-1/events"',
        'url.pathname === "/api/v2/events" && url.searchParams.get("issue") === "TEST-1"',
    )
    ours = one(ours, 'url.searchParams.get("after") === "0"', 'url.searchParams.get("after_seq") === "0"')
    return one(
        ours,
        "{ items, total: items.length, limit: 200, offset: 0 }",
        "{ items, total: null, limit: 200, offset: 0, next: null }",
    )


SOLVE = {
    T + "as-of-stand-in.ts": solve(checks_case),
    T + "dispatch-as-of-calls.test.ts": solve(checks_case),
    T + "dispatch-execute.test.ts": solve(checks_first),
    T + "dispatch-resolved-priority.test.ts": solve(event_log_first),
    T + "dispatch-served-origins.test.ts": solve(event_log_first),
    T + "dispatch-token-files.test.ts": solve(token_rows),
    "scripts/dispatch/__tests__/ask-census-json.test.ts": solve(census),
}


def four_kinds(text):
    text = one(text, 'import { SEARCH_RESULT_KINDS } from "./dispatch-api-constants";\n', "")
    return one(
        text,
        "export const SEARCH_KINDS = SEARCH_RESULT_KINDS satisfies readonly SearchKindParameter[];\n",
        """export const SEARCH_KINDS = [
  "issue",
  "document",
  "comment",
  "ask",
] as const satisfies readonly SearchKindParameter[];

/** What a caller may name as a kind: a message is a comment, and is asked for as one. */
export const SEARCH_KIND_ARGUMENTS = [...SEARCH_KINDS, "message"] as const;
""",
    )


def tool_kinds(text):
    text = one(text, "import { SEARCH_KINDS, SEARCH_QUERY_MAX }", "import { SEARCH_KIND_ARGUMENTS, SEARCH_KINDS, SEARCH_QUERY_MAX }")
    text = one(
        text,
        ".array(z.enum(SEARCH_KINDS), { min: 1, max: SEARCH_KINDS.length })",
        ".array(z.enum(SEARCH_KIND_ARGUMENTS), { min: 1, max: SEARCH_KIND_ARGUMENTS.length })",
    )
    return one(
        text,
        """        .describe(`Kinds to search, any of ${SEARCH_KINDS.join(", ")}; every kind when absent.`)
""",
        """        .describe(
          `Kinds to search, any of ${SEARCH_KINDS.join(", ")}; every kind when absent. A message is a comment, so message searches comments.`
        )
""",
    )


def asks_for_comments(text):
    text = one(
        text,
        '  const kind = optionalStringArray(args, "kind") as SearchResultKind[] | undefined;\n',
        "  const kind = kindsAsked(args);\n",
    )
    return one(
        text,
        "export async function searchCommand(\n",
        """function kindsAsked(args: Readonly<Record<string, unknown>>): SearchResultKind[] | undefined {
  const named = optionalStringArray(args, "kind") as SearchResultKind[] | undefined;
  return named && [...new Set(named.map((kind) => (kind === "message" ? "comment" : kind)))];
}

export async function searchCommand(
""",
    )


def message_test(text):
    return one(
        text,
        '  test("dispatch_search refuses a later page from a Dispatch that predates paging", async () => {\n',
        """  test.each([
    [["message"], "kind=comment"],
    [["comment", "message", "ask"], "kind=comment&kind=ask"],
  ])("dispatch_search of the kinds %p asks for a message as a comment", async (kind, asked) => {
    const requests: string[] = [];
    const fetchImpl = async (url: RequestInfo | URL): Promise<Response> => {
      requests.push(new URL(String(url)).search);
      return response(fakeSearchPage([]));
    };

    await executeDispatchTool({
      tool: "dispatch_search",
      args: { query: "astrolabe", kind },
      cwd: "/workspace",
      host: "omp",
      config,
      env: {},
      exec: repoExec("owner/repo"),
      fetchImpl: fetchImpl as typeof fetch,
    });

    expect(requests).toEqual([`?q=astrolabe&${asked}&limit=20`]);
  });

  test("dispatch_search refuses a later page from a Dispatch that predates paging", async () => {
""",
    )


AFTER = {
    "packages/contracts/src/dispatch-tools-constants.ts": four_kinds,
    "packages/contracts/src/dispatch-tools/dispatch_search.ts": tool_kinds,
    "packages/envoy-client/src/dispatch-commands/issues.ts": asks_for_comments,
    T + "dispatch-execute.test.ts": message_test,
}
