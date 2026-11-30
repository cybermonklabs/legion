import { afterAll, beforeEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

// `dispatch fold` (dispatch://INFRA-6597): the carrier takes the folded issue's merge orders
// (its merge_after, never its own blocked_by), each open issue that waits on the folded issue
// waits on the carrier instead in the same list, a closed one keeps its link, unrelated links
// stay, a write the issue's change refused is read and sent again, and a refused write leaves the
// folded issue open. One fake Dispatch holds the issues, fences each PATCH on its sequence and
// refuses a link write to a closed issue as the server does, and answers each issue's inverse
// lists (blocks, merge_before) from the others, closed issues among them.

interface Held {
  blocked_by: string[];
  merge_after: string[];
  status: string;
  last_seq: number;
}

interface Recorded {
  readonly method: string;
  readonly path: string;
  readonly body: Record<string, unknown> | undefined;
}

const requests: Recorded[] = [];
const makeDirectory = temporaryDirectories("dispatch-fold");
const TOKEN = fixtureSecret("dsp");
let issues = new Map<string, Held>();
/** A change another writer makes to an issue just before the fold's next PATCH of it lands. */
let concurrent = new Map<string, (held: Held) => void>();
/** A refusal the next PATCH of an issue gets in place of its write. */
let refusals = new Map<string, { code: string; error: string; status: number }>();

function body(key: string) {
  const held = issues.get(key) as Held;
  const pointing = (kind: "blocked_by" | "merge_after") =>
    [...issues.entries()]
      .filter(([, other]) => other[kind].includes(key))
      .map(([other]) => other)
      .sort();
  return {
    key,
    project: "DSP",
    title: `Issue ${key}`,
    status: held.status,
    priority: null,
    assignee: null,
    claim: null,
    labels: [],
    components: { mode: "inherit", ids: [], inherited_from: null, unknown: [] },
    route: null,
    parent: null,
    blocked_by: held.blocked_by,
    merge_after: held.merge_after,
    blocks: pointing("blocked_by"),
    merge_before: pointing("merge_after"),
    external_links: [],
    artifacts: [],
    open_asks: [],
    repo: null,
    resolved_repo: "acme/widgets",
    last_seq: held.last_seq,
    closed_at: held.status === "done" ? "2026-11-30T03:00:00Z" : null,
    advances: [],
    advances_revision: 0,
  };
}

const server = Bun.serve({
  port: 0,
  fetch: keyedLayer(async (request: Request) => {
    const { pathname } = new URL(request.url);
    if (asksWhoami(pathname)) return Response.json(WHOAMI_NO_CUT);
    const text = await request.text();
    const sent = text === "" ? undefined : (JSON.parse(text) as Record<string, unknown>);
    requests.push({ method: request.method, path: pathname, body: sent });
    const issueMatch = /^\/api\/v1\/issues\/(DSP-\d+)(\/messages)?$/.exec(pathname);
    const key = issueMatch?.[1];
    if (key === undefined || !issues.has(key)) {
      return Response.json({ error: `unexpected ${request.method} ${pathname}` }, { status: 500 });
    }
    const held = issues.get(key) as Held;
    if (issueMatch?.[2] === "/messages" && request.method === "POST") {
      held.last_seq += 1;
      return Response.json({ id: `message-${key}`, issue_key: key });
    }
    if (request.method === "GET") return Response.json(body(key));
    if (request.method === "PATCH" && sent !== undefined) {
      concurrent.get(key)?.(held);
      concurrent.delete(key);
      const refusal = refusals.get(key);
      if (refusal !== undefined) {
        refusals.delete(key);
        return Response.json(
          { code: refusal.code, error: refusal.error },
          { status: refusal.status }
        );
      }
      if (
        held.status === "done" &&
        (Array.isArray(sent.blocked_by) || Array.isArray(sent.merge_after))
      ) {
        return Response.json({ code: "ISSUE_CLOSED", error: "issue is closed" }, { status: 409 });
      }
      if (sent.expected_sequence !== undefined && sent.expected_sequence !== held.last_seq) {
        return Response.json(
          { code: "ISSUE_CHANGED", error: "the issue changed since the sequence you read" },
          { status: 409 }
        );
      }
      if (Array.isArray(sent.blocked_by)) held.blocked_by = sent.blocked_by as string[];
      if (Array.isArray(sent.merge_after)) held.merge_after = sent.merge_after as string[];
      if (typeof sent.status === "string") held.status = sent.status;
      held.last_seq += 1;
      return Response.json(body(key));
    }
    return Response.json({ error: `unexpected ${request.method} ${pathname}` }, { status: 500 });
  }),
});

afterAll(() => server.stop(true));

let stateDir = "";
beforeEach(() => {
  requests.length = 0;
  concurrent = new Map();
  refusals = new Map();
  // DSP-2 folds into DSP-1. DSP-2 merges after DSP-1 itself and DSP-5, and waits on DSP-6 to
  // start; DSP-1 waits on DSP-2 and merges after DSP-7; DSP-3 waits on DSP-2 and DSP-8 to start;
  // DSP-4 merges after DSP-2 and DSP-9.
  issues = new Map<string, Held>([
    [
      "DSP-1",
      { blocked_by: ["DSP-2"], merge_after: ["DSP-7"], status: "in_progress", last_seq: 10 },
    ],
    [
      "DSP-2",
      {
        blocked_by: ["DSP-6"],
        merge_after: ["DSP-1", "DSP-5"],
        status: "in_progress",
        last_seq: 20,
      },
    ],
    ["DSP-3", { blocked_by: ["DSP-2", "DSP-8"], merge_after: [], status: "todo", last_seq: 30 }],
    ["DSP-4", { blocked_by: [], merge_after: ["DSP-2", "DSP-9"], status: "todo", last_seq: 40 }],
  ]);
  stateDir = makeDirectory();
  resetAdviceMemory();
});

async function run(argv: readonly string[]): Promise<{ code: number; stdout: string }> {
  let stdout = "";
  const code = await runDispatchCli(
    argv,
    {
      HOME: stateDir,
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: "ses-1",
      DISPATCH_URL: `http://127.0.0.1:${server.port}`,
      DISPATCH_TOKEN: TOKEN,
      DISPATCH_STATE_DIR: stateDir,
    },
    {
      stdout: (text) => {
        stdout += text;
      },
      stderr: () => {},
      readText: (path) => readFileSync(path, "utf-8"),
      cwd: stateDir,
    }
  );
  return { code, stdout };
}

const FOLD = ["fold", "--issue", "DSP-2", "--into", "DSP-1", "--reason", "Folded into DSP-1."];

describe("dispatch fold", () => {
  test("the carrier takes the merge orders and the waiting issues wait on it", async () => {
    const { code, stdout } = await run(FOLD);
    expect(code, stdout).toBe(0);
    // The carrier merges after what the folded issue merged after, never itself, and no longer
    // waits on the folded issue; its own order stays.
    expect(issues.get("DSP-1")).toMatchObject({ blocked_by: [], merge_after: ["DSP-5", "DSP-7"] });
    // Each waiting issue waits on the carrier in the same list, and its other links stay.
    expect(issues.get("DSP-3")).toMatchObject({ blocked_by: ["DSP-1", "DSP-8"], merge_after: [] });
    expect(issues.get("DSP-4")).toMatchObject({ blocked_by: [], merge_after: ["DSP-1", "DSP-9"] });
    // The folded issue's own start prerequisite is not the carrier's, and it closes last.
    expect(issues.get("DSP-2")).toMatchObject({ blocked_by: ["DSP-6"], status: "done" });
    const writes = requests
      .filter((request) => request.method !== "GET")
      .map((request) => request.path);
    expect(writes).toEqual([
      "/api/v1/issues/DSP-1",
      "/api/v1/issues/DSP-3",
      "/api/v1/issues/DSP-4",
      "/api/v1/issues/DSP-2/messages",
      "/api/v1/issues/DSP-2",
    ]);
    // Every link write carries the sequence of the read it answers.
    for (const request of requests.filter(
      (request) => request.method === "PATCH" && request.body?.status === undefined
    )) {
      expect(typeof request.body?.expected_sequence, request.path).toBe("number");
    }
    expect(stdout).toContain("DSP-2 folded into DSP-1");
  });

  test("a write the issue's change refused is read and sent again, keeping the change", async () => {
    concurrent.set("DSP-3", (held) => {
      held.blocked_by = [...held.blocked_by, "DSP-10"].sort();
      held.last_seq += 1;
    });
    const { code, stdout } = await run(FOLD);
    expect(code, stdout).toBe(0);
    expect(issues.get("DSP-3")?.blocked_by).toEqual(["DSP-1", "DSP-10", "DSP-8"].sort());
    expect(
      requests.filter(
        (request) => request.method === "PATCH" && request.path === "/api/v1/issues/DSP-3"
      )
    ).toHaveLength(2);
  });

  test("a closed issue that still waits on the folded issue keeps its link, and the fold closes", async () => {
    // DSP-11 was folded into DSP-2 earlier and closed, keeping `blocked_by: [DSP-2]`; DSP-12
    // closed as no longer needed while it merged after DSP-2. Closing deletes no link, so both
    // are in DSP-2's inverse lists, and Dispatch refuses a link write to either.
    issues.set("DSP-11", { blocked_by: ["DSP-2"], merge_after: [], status: "done", last_seq: 50 });
    issues.set("DSP-12", { blocked_by: [], merge_after: ["DSP-2"], status: "done", last_seq: 60 });
    const { code, stdout } = await run(FOLD);
    expect(code, stdout).toBe(0);
    expect(issues.get("DSP-2")?.status).toBe("done");
    expect(issues.get("DSP-11")).toMatchObject({ blocked_by: ["DSP-2"], last_seq: 50 });
    expect(issues.get("DSP-12")).toMatchObject({ merge_after: ["DSP-2"], last_seq: 60 });
    expect(
      requests.filter(
        (request) =>
          request.method === "PATCH" &&
          (request.path === "/api/v1/issues/DSP-11" || request.path === "/api/v1/issues/DSP-12")
      )
    ).toHaveLength(0);
    // The open ones still move to the carrier.
    expect(issues.get("DSP-3")).toMatchObject({ blocked_by: ["DSP-1", "DSP-8"] });
    expect(issues.get("DSP-4")).toMatchObject({ merge_after: ["DSP-1", "DSP-9"] });
    expect(stdout).toContain("DSP-11 is closed");
  });

  test("a refused merge order stops the fold and leaves the folded issue open", async () => {
    refusals.set("DSP-1", {
      code: "MERGE_ORDER_UNAVAILABLE",
      error:
        "DSP-1 cannot hold a merge order (merge_after): its repository's window does not enforce it",
      status: 409,
    });
    const { code, stdout } = await run(FOLD);
    expect(code, stdout).toBe(1);
    expect(stdout).toContain("MERGE_ORDER_UNAVAILABLE");
    expect(stdout).toContain("DSP-2 stays open");
    expect(issues.get("DSP-2")?.status).toBe("in_progress");
    expect(issues.get("DSP-3")?.blocked_by).toEqual(["DSP-2", "DSP-8"]);
    expect(
      requests.filter((request) => request.method === "POST" && request.path.endsWith("/messages"))
    ).toHaveLength(0);
  });

  test("an issue cannot fold into itself", async () => {
    const { code, stdout } = await run([
      "fold",
      "--issue",
      "DSP-2",
      "--into",
      "DSP-2",
      "--reason",
      "No.",
    ]);
    expect(code, stdout).not.toBe(0);
    expect(requests.filter((request) => request.method !== "GET")).toHaveLength(0);
  });
});
