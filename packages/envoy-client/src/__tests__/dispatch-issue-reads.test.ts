import { afterAll, describe, expect, test } from "bun:test";
import { type FakeDispatchFetch, fakeDispatchFetch } from "../../test/fake-dispatch";
import { onlyAsked } from "../../test/issue-answers";
import { pageOf } from "../../test/page-answer";
import { bearerCredential } from "../bearer";
import { LEFT_OUT } from "../dispatch-commands/as-of";
import { DispatchClient } from "../dispatch-http";
import {
  callsAtCutProblems,
  leftOutParts,
  READ_FORMS,
  type Run,
  refusal,
  startAsOfStandIn,
} from "./as-of-stand-in";
import { executeDispatchTool } from "./whoami-stand-in";

const LIST = "/api/v2/issues";
const CUT = "2026-11-10T12:00:00Z";
const REFERENCE = "acme/widgets#7";

function run(dispatch: FakeDispatchFetch, tool: string, args: Record<string, unknown>) {
  return executeDispatchTool({
    tool,
    args,
    cwd: "/workspace",
    host: "omp",
    sessionId: "ses-1",
    config: {
      url: "http://dispatch.test",
      credential: bearerCredential("secret"),
    },
    env: {},
    exec: async (file, given) => {
      throw new Error(`unexpected command: ${file} ${given.join(" ")}`);
    },
    fetchImpl: dispatch.fetchImpl,
    sleep: async () => {},
  });
}

const clientOf = (dispatch: FakeDispatchFetch) =>
  new DispatchClient("http://dispatch.test", bearerCredential("secret"), dispatch.fetchImpl);

describe("a GitHub reference in place of an issue key", () => {
  const linkedTo = (keys: readonly string[]) =>
    fakeDispatchFetch({
      handler: ({ url }) =>
        url.pathname === LIST
          ? Response.json(
              pageOf(
                keys.map((key) => ({ key })),
                url
              )
            )
          : refusal(404, "ISSUE_NOT_FOUND", `no issue ${url.pathname}`),
    });

  test("reads the one issue that is linked to it", async () => {
    const dispatch = linkedTo(["ACME-4"]);
    expect(await clientOf(dispatch).resolveIssue(REFERENCE)).toBe("ACME-4");
    expect(dispatch.paths).toEqual([`${LIST}?ref=${encodeURIComponent(REFERENCE)}`]);
  });

  test("is refused as ISSUE_NOT_FOUND when no issue is linked to it", async () => {
    await expect(clientOf(linkedTo([])).resolveIssue(REFERENCE)).rejects.toMatchObject({
      code: "ISSUE_NOT_FOUND",
      status: 404,
      message: expect.stringContaining(`no Dispatch issue is linked to ${REFERENCE}`),
    });
  });

  test("is refused, and names each issue, when several are linked to it", async () => {
    await expect(
      clientOf(linkedTo(["ACME-9", "ACME-4"])).resolveIssue(REFERENCE)
    ).rejects.toMatchObject({
      code: "AMBIGUOUS_ISSUE_REF",
      status: 400,
      message: expect.stringContaining("ACME-4, ACME-9"),
    });
  });
});

test("dispatch read of an issue's children asks for them and prints them", async () => {
  const issue = {
    key: "ACME-1",
    title: "The parent",
    status: "in_progress",
    artifacts: [],
    children: [{ key: "ACME-2", title: "The child", status: "todo" }],
  };
  const dispatch = fakeDispatchFetch({
    handler: ({ url }) =>
      Response.json(onlyAsked(issue, ["artifacts", "children"], url.searchParams)),
  });

  const { text } = await run(dispatch, "dispatch_read", { ref: "dispatch://ACME-1/children" });

  expect(text).toContain("The child");
  expect(dispatch.paths).toEqual([`${LIST}/ACME-1?exclude=artifacts&include=children`]);
});

test("dispatch read of the comments of an issue that does not exist is refused", async () => {
  const dispatch = fakeDispatchFetch({
    handler: ({ url }) =>
      url.pathname === "/api/v2/issues/ACME-9/comments"
        ? Response.json({ items: [], total: 0, limit: 200, offset: 0 })
        : refusal(404, "ISSUE_NOT_FOUND", "no issue ACME-9"),
  });

  await expect(
    run(dispatch, "dispatch_read", { ref: "dispatch://ACME-9/comments" })
  ).rejects.toThrow("no issue ACME-9");
  expect([...dispatch.paths].sort()).toEqual([
    "/api/v2/issues/ACME-9/comments?limit=200&offset=0",
    `${LIST}/ACME-9?exclude=artifacts`,
  ]);
});

describe("dispatch read of an issue at a past time", () => {
  const standIn = startAsOfStandIn("dispatch-issue-reads");
  afterAll(() => standIn.stop());

  const includesOf = ({ calls }: Run) =>
    calls
      .filter(({ route }) => route === "GET /api/v2/issues/{key}")
      .map(({ text }) => new URL(text.slice("GET ".length), "http://dispatch.test"))
      .map(({ searchParams }) => searchParams.getAll("include"));

  test("asks for the open asks of a document's issue only where it prints them", async () => {
    for (const cut of [[], ["--as-of", CUT]]) {
      const text = await standIn.run([...READ_FORMS.document, ...cut]);
      const blocks = await standIn.run([...READ_FORMS.blocks, ...cut]);

      expect([text.code, blocks.code]).toEqual([0, 0]);
      expect(includesOf(text)).toEqual([["open_asks"]]);
      expect(includesOf(blocks)).toEqual([[]]);
    }
  });

  test("asks who holds the route and the claim, what Legion does and when the agent checks in at the present only, and names all four as left out", async () => {
    const present = await standIn.run(READ_FORMS.issue);
    const past = await standIn.run([...READ_FORMS.issue, "--as-of", CUT]);

    const asked = includesOf(present);
    // The command sends these two at the same time, so either can arrive first.
    expect(asked.slice(0, 2).sort()).toEqual([["check_in"], ["open_asks", "progress", "reach"]]);
    expect(asked.slice(2)).toEqual([["legion"]]);
    expect(includesOf(past)).toEqual([["open_asks", "progress"]]);
    expect(leftOutParts(past.stdout, CUT)).toEqual(
      expect.arrayContaining([
        "the route's state now",
        "whether the claim's holder runs now",
        "what Legion does with the issue now",
        LEFT_OUT.checkIn,
      ])
    );
  });

  test("says what a Dispatch that takes no as_of on this route answered", async () => {
    const past = await standIn.run([...READ_FORMS.issue, "--as-of", CUT], {
      refuseAtCut: () => refusal(400, "QUERY_KEY_UNKNOWN", `unknown query parameter "as_of"`),
    });
    expect(past.code).toBe(1);
    expect(callsAtCutProblems(past, CUT)).toEqual([]);
    expect(`${past.stdout}${past.stderr}`).toStartWith(
      `QUERY_KEY_UNKNOWN: unknown query parameter "as_of"`
    );
  });
});
