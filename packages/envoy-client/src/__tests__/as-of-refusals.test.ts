import { afterAll, describe, expect, test } from "bun:test";
import { DISPATCH_AS_OF_TOKEN_NOT_SERVED } from "@legion/contracts/dispatch-api-constants";
import {
  DISPATCH_AS_OF_FILLED_THROUGH_HEADER,
  DISPATCH_AS_OF_NOT_SERVED,
  DISPATCH_AS_OF_SEARCH_NOT_FILLED,
  DISPATCH_INVALID_AS_OF,
} from "@legion/contracts/dispatch-api-limits";
import {
  leftOutParts,
  READ_COMMANDS,
  READ_FORMS,
  type Run,
  refusal,
  startAsOfStandIn,
} from "./as-of-stand-in";
import { ISSUE } from "./dispatch-command-surface-responses";

// Dispatch's refusals of a read at a cut (dispatch://INFRA-4620): each read command prints the
// code and says in words what it means for the read, and exits 1. A search the keyword table
// does not reach yet names the time the table reaches, which Dispatch sends in
// `Dispatch-As-Of-Filled-Through`, or says that the table reaches no time yet where Dispatch
// sends no such header. `results --at` with a cut is refused before any call but whoami.

const CUT = "2026-11-10T12:00:00Z";
const TOKEN_CUT = "2026-11-05T08:00:00Z";
/** The time the keyword table is filled through, which only the header names. */
const FILLED_THROUGH = "2026-11-01T00:00:00.000000Z";

const standIn = startAsOfStandIn("as-of-refusals");

afterAll(() => standIn.stop());

function output(run: Run): string {
  return `${run.stdout}${run.stderr}`;
}

/** The refusal, the words it is printed with, and how the run reaches it. */
interface Refused {
  readonly code: string;
  readonly status: number;
  readonly asOf: string;
  readonly whoamiCut?: string;
  /** Words the printed refusal holds beside the code, which Dispatch's own message does not. */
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
    // A Dispatch whose read rows refuse every token that carries a cut (INFRA-4619's head).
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
    // Dispatch sends no `Dispatch-As-Of-Filled-Through` where the fill has reached no time.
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
});

test("issue results print JSON for a named commit", async () => {
  const run = await standIn.run(["results", "--issue", ISSUE, "--at", "abc1234", "--json"]);
  expect(run.code, output(run)).toBe(0);
  expect(run.calls.map((call) => call.text)).toContain(
    `GET /api/v1/issues/${ISSUE}/results?at=abc1234`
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

describe.each(["text", "JSON"] as const)("results --at with a cut (%s)", (format) => {
  const flags = format === "JSON" ? ["--json"] : [];

  test("--at beside --as-of is refused before any call", async () => {
    const run = await standIn.run([
      "results",
      "--issue",
      ISSUE,
      "--at",
      "abc1234",
      "--as-of",
      CUT,
      ...flags,
    ]);
    expect(run.code, output(run)).toBe(2);
    expect(run.calls.map((call) => call.text)).toEqual([]);
    expect(output(run)).toMatch(/--at[^\n]*--as-of[^\n]*GitHub/u);
  });

  // An issue named by an external reference is resolved through Dispatch, so a refusal after the
  // owner's resolution makes that call before it.
  for (const issue of [ISSUE, "owner/repo#12"]) {
    test(`--at under a token that carries a cut is refused after whoami alone: --issue ${issue}`, async () => {
      const run = await standIn.run(["results", "--issue", issue, "--at", "abc1234", ...flags], {
        whoamiCut: TOKEN_CUT,
      });
      expect(run.code, output(run)).toBe(2);
      expect(run.calls.map((call) => call.text)).toEqual(["GET /api/v1/whoami"]);
      expect(output(run)).toMatch(new RegExp(`${TOKEN_CUT}[^\\n]*--at`, "u"));
    });
  }
});
