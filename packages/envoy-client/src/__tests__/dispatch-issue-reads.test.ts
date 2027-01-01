import { afterAll, describe, expect, test } from "bun:test";
import { DISPATCH_AS_OF_HEADER } from "@legion/contracts";
import { type FakeDispatchFetch, fakeDispatchFetch } from "../../test/fake-dispatch";
import { onlyAsked, pageOf } from "../../test/issue-answers";
import { bearerCredential } from "../bearer";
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

function rows(count: number) {
  return Array.from({ length: count }, (_, index) => ({
    key: `ACME-${index + 1}`,
    title: `Issue ${index + 1}`,
    status: "todo",
    priority: null,
    resolved_priority: null,
    priority_from: null,
    parent: null,
    labels: [],
    open_asks: 0,
    claim: null,
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    updated_at: "2026-11-01T00:00:00Z",
    progress: { tasks: null, children: null },
  }));
}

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

describe("a whole list of issues", () => {
  const all = { project: "ACME", all: true };

  test("dispatch issues --all reads the list again when an issue left it between two pages", async () => {
    const listed = rows(250);
    const dispatch = fakeDispatchFetch({
      handler: ({ url }) => {
        const page = Response.json(pageOf(listed, url.searchParams));
        if (dispatch.calls.length === 1) listed.shift();
        return page;
      },
    });

    const result = await run(dispatch, "dispatch_issues", all);

    expect(dispatch.calls.map(({ url }) => url.searchParams.get("offset"))).toEqual([
      "0",
      "199",
      "0",
      "199",
    ]);
    expect(result.details).toMatchObject({
      total: 249,
      issues: listed.map(({ key }) => ({ key })),
    });
  });

  test("dispatch issues --all fails, and prints no part of the list, when each reading found it changed", async () => {
    const listed = rows(250);
    const dispatch = fakeDispatchFetch({
      handler: ({ url }) => {
        const page = Response.json(pageOf(listed, url.searchParams));
        listed.shift();
        return page;
      },
    });

    await expect(run(dispatch, "dispatch_issues", all)).rejects.toThrow(
      "The list kept changing while it was read. Run the command again."
    );
  });

  test("each page of a list at a past time asks for the same time", async () => {
    const listed = rows(250);
    const dispatch = fakeDispatchFetch({
      handler: ({ url }) =>
        Response.json(pageOf(listed, url.searchParams), {
          headers: { [DISPATCH_AS_OF_HEADER]: CUT },
        }),
    });

    const read = await clientOf(dispatch).listAllIssues({ project: "ACME" }, { asOf: CUT });

    expect(read.map(({ key }) => key)).toEqual(listed.map(({ key }) => key));
    expect(dispatch.calls.map(({ url }) => url.searchParams.get("as_of"))).toEqual([CUT, CUT]);
  });
});

describe("a GitHub reference in place of an issue key", () => {
  const linkedTo = (keys: readonly string[]) =>
    fakeDispatchFetch({
      handler: ({ url }) =>
        url.pathname === LIST
          ? Response.json(pageOf(keys.map((key) => ({ key }))))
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
      url.pathname === "/api/v1/issues/ACME-9/comments"
        ? Response.json([])
        : refusal(404, "ISSUE_NOT_FOUND", "no issue ACME-9"),
  });

  await expect(
    run(dispatch, "dispatch_read", { ref: "dispatch://ACME-9/comments" })
  ).rejects.toThrow("no issue ACME-9");
  expect([...dispatch.paths].sort()).toEqual([
    "/api/v1/issues/ACME-9/comments",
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

  test("asks who holds the route and the claim at the present only, and names both as left out", async () => {
    const present = await standIn.run(READ_FORMS.issue);
    const past = await standIn.run([...READ_FORMS.issue, "--as-of", CUT]);

    expect(includesOf(present)).toEqual([["open_asks", "progress", "reach"]]);
    expect(includesOf(past)).toEqual([["open_asks", "progress"]]);
    expect(leftOutParts(past.stdout, CUT)).toEqual(
      expect.arrayContaining(["the route's state now", "whether the claim's holder runs now"])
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
