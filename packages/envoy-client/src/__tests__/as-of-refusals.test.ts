import { afterAll, describe, expect, test } from "bun:test";
import {
  DISPATCH_AS_OF_FILLED_THROUGH_HEADER,
  DISPATCH_AS_OF_NOT_SERVED,
  DISPATCH_AS_OF_SEARCH_NOT_FILLED,
  DISPATCH_AS_OF_TOKEN_NOT_SERVED,
  DISPATCH_INVALID_AS_OF,
} from "@legion/contracts";
import {
  leftOutParts,
  READ_COMMANDS,
  READ_FORMS,
  type Run,
  refusal,
  startAsOfStandIn,
} from "./as-of-stand-in";
import { ISSUE } from "./dispatch-command-surface-responses";

const CUT = "2026-11-10T12:00:00Z";
const TOKEN_CUT = "2026-11-05T08:00:00Z";
const FILLED_THROUGH = "2026-11-01T00:00:00.000000Z";

const standIn = startAsOfStandIn("as-of-refusals");

afterAll(() => standIn.stop());

function output(run: Run): string {
  return `${run.stdout}${run.stderr}`;
}

interface Refused {
  readonly code: string;
  readonly status: number;
  readonly asOf: string;
  readonly whoamiCut?: string;
  readonly words: string;
}

const REFUSALS: readonly Refused[] = [
  {
    code: DISPATCH_AS_OF_NOT_SERVED,
    status: 400,
    asOf: CUT,
    words: `gives no answer as of ${CUT}`,
  },
  {
    code: DISPATCH_INVALID_AS_OF,
    status: 400,
    asOf: "yesterday",
    words: "Dispatch cannot read yesterday as a past time",
  },
  {
    code: DISPATCH_AS_OF_TOKEN_NOT_SERVED,
    status: 403,
    asOf: CUT,
    whoamiCut: TOKEN_CUT,
    words: `This token reads Dispatch as of ${TOKEN_CUT}`,
  },
];

describe("a refusal of a read at a cut is printed in words", () => {
  for (const { code, status, asOf, whoamiCut, words } of REFUSALS) {
    for (const argv of READ_COMMANDS) {
      test(`dispatch ${argv.join(" ")} --as-of ${asOf}: ${code}`, async () => {
        const run = await standIn.run([...argv, "--as-of", asOf], {
          ...(whoamiCut === undefined ? {} : { whoamiCut }),
          refuseAtCut: () => refusal(status, code, "as_of: the server refuses this read"),
        });
        expect({
          code: run.code,
          start: output(run).startsWith(`${code}: `),
          words: output(run).includes(words),
          said: output(run).includes("as_of: the server refuses this read"),
        }).toEqual({ code: 1, start: true, words: true, said: true });
      });
    }
  }

  test("a search the keyword table does not reach yet names the time it reaches", async () => {
    const run = await standIn.run([...READ_FORMS.search, "--as-of", CUT], {
      refuseAtCut: () => {
        const refused = refusal(
          409,
          DISPATCH_AS_OF_SEARCH_NOT_FILLED,
          "as_of: the keyword table does not reach this time yet"
        );
        refused.headers.set(DISPATCH_AS_OF_FILLED_THROUGH_HEADER, FILLED_THROUGH);
        return refused;
      },
    });
    expect({
      code: run.code,
      start: output(run).startsWith(`${DISPATCH_AS_OF_SEARCH_NOT_FILLED}: `),
      words: output(run).includes(`cannot search as of ${CUT} yet`),
      filledThrough: output(run).includes(FILLED_THROUGH),
    }).toEqual({ code: 1, start: true, words: true, filledThrough: true });
  });

  test("a search the keyword table does not reach at all says it reaches no time yet", async () => {
    const run = await standIn.run([...READ_FORMS.search, "--as-of", CUT], {
      refuseAtCut: () =>
        refusal(
          409,
          DISPATCH_AS_OF_SEARCH_NOT_FILLED,
          "as_of: the keyword table has reached no time yet"
        ),
    });
    expect({
      code: run.code,
      start: output(run).startsWith(`${DISPATCH_AS_OF_SEARCH_NOT_FILLED}: `),
      words: output(run).includes(
        `cannot search as of ${CUT} yet: its table of past text reaches no time yet. Search again later.`
      ),
    }).toEqual({ code: 1, start: true, words: true });
  });

  test("a search of a server older than as_of on its route says that, and that nothing was read", async () => {
    const said =
      'this route does not declare the query key "as_of"; it declares author, from, keywords_only, kind, limit, number_project, offset, project, q, session, status, to';
    const run = await standIn.run([...READ_FORMS.search, "--as-of", CUT], {
      refuseAtCut: () =>
        Response.json({ code: "QUERY_KEY_UNKNOWN", error: said, key: "as_of" }, { status: 400 }),
    });
    expect(run.code, output(run)).toBe(1);
    expect(output(run)).toMatch(
      /^QUERY_KEY_UNKNOWN: GET \S*\/api\/v2\/search-results\S* cannot be read as of 2026-11-10T12:00:00Z yet: this Dispatch server is older than as_of on that route, and it read nothing\. Try again after Dispatch is updated\. Dispatch said: /u
    );
    expect(output(run)).toContain(said);
    expect(run.calls.filter((call) => call.route !== "GET /api/v1/whoami")).toHaveLength(1);
  });

  test("a query key other than as_of that the server does not know keeps the server's own words", async () => {
    const run = await standIn.run([...READ_FORMS.search, "--as-of", CUT], {
      refuseAtCut: () =>
        Response.json(
          { code: "QUERY_KEY_UNKNOWN", error: "no query key kind here", key: "kind" },
          { status: 400 }
        ),
    });
    expect(run.code, output(run)).toBe(1);
    expect(output(run)).toStartWith("QUERY_KEY_UNKNOWN: no query key kind here");
  });
});

test("issue results print JSON for a named commit", async () => {
  const run = await standIn.run(["results", "--issue", ISSUE, "--at", "abc1234", "--json"]);
  expect(run.code, output(run)).toBe(0);
  expect(run.calls.map((call) => call.text)).toContain(
    `GET /api/v2/issues/${ISSUE}/checks?at=abc1234&limit=200&offset=0`
  );
  expect(JSON.parse(run.stdout)).toMatchObject({
    issue: ISSUE,
    checks: [{ block_id: "k1", results: [{ verdict: "pass" }] }],
  });
});

test("issue results put the historical notice beside the JSON output", async () => {
  const run = await standIn.run(["results", "--issue", ISSUE, "--as-of", CUT, "--json"]);
  expect(run.code, output(run)).toBe(0);
  const answer = JSON.parse(run.stdout);
  expect(answer.checks[0].results).toMatchObject([{ verdict: "pass" }]);
  expect(answer.checks[0]).not.toHaveProperty("compared_with");
  expect(leftOutParts(run.stderr, CUT)).toContain("what each check is compared with on GitHub now");
});

test("token-cut JSON results exclude CLI notices when the issue comes from the session", async () => {
  const run = await standIn.run(["results", "--json"], {
    whoamiCut: TOKEN_CUT,
    legionIssue: ISSUE,
    legacyCheckoutConfig: true,
  });
  expect(run.code, output(run)).toBe(0);
  expect(JSON.parse(run.stdout)).toMatchObject({
    issue: ISSUE,
    checks: [{ block_id: "k1", results: [{ verdict: "pass" }] }],
  });
  expect(run.stderr).toContain(".opencode/envoy.json");
  expect(leftOutParts(run.stderr, TOKEN_CUT)).toContain(
    "what each check is compared with on GitHub now"
  );
});

describe("results --at with a cut (text)", () => {
  test("--at beside --as-of is refused before any call", async () => {
    const run = await standIn.run(["results", "--issue", ISSUE, "--at", "abc1234", "--as-of", CUT]);
    expect(run.code, output(run)).toBe(2);
    expect(run.calls.map((call) => call.text)).toEqual([]);
    expect(output(run)).toMatch(/--at[^\n]*--as-of[^\n]*GitHub/u);
  });

  for (const issue of [ISSUE, "owner/repo#12"]) {
    test(`--at under a token that carries a cut is refused after whoami alone: --issue ${issue}`, async () => {
      const run = await standIn.run(["results", "--issue", issue, "--at", "abc1234"], {
        whoamiCut: TOKEN_CUT,
      });
      expect(run.code, output(run)).toBe(2);
      expect(run.calls.map((call) => call.text)).toEqual(["GET /api/v1/whoami"]);
      expect(output(run)).toMatch(new RegExp(`${TOKEN_CUT}[^\\n]*--at`, "u"));
    });
  }
});
