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
// refuses a link write to a closed issue as the server does, answers each issue's inverse lists
// (blocks, merge_before) from the others, closed issues among them, and resolves the external
// references `REFERENCES` names to their keys.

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
/** How the next PATCH of an issue is answered in place of its own answer: `landed` makes the
 *  write and answers 200 with no issue in the body, naming the call's key back, which the client
 *  reads as a write that landed without its answer; `unsettled` makes the write and answers 200
 *  naming another request's key, which the client reads as a write that may or may not have
 *  landed. */
let answers = new Map<string, "landed" | "unsettled">();
/** The external references the fake resolves, each to its issue's key. */
const REFERENCES: Readonly<Record<string, string>> = {
  "acme/widgets#1": "DSP-1",
  "acme/widgets#2": "DSP-2",
};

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
    const url = new URL(request.url);
    const { pathname } = url;
    if (asksWhoami(pathname)) return Response.json(WHOAMI_NO_CUT);
    const text = await request.text();
    const sent = text === "" ? undefined : (JSON.parse(text) as Record<string, unknown>);
    requests.push({ method: request.method, path: pathname, body: sent });
    if (pathname === "/api/v1/issues/resolve") {
      const ref = url.searchParams.get("ref") ?? "";
      const resolved = Object.hasOwn(REFERENCES, ref) ? REFERENCES[ref] : undefined;
      return resolved === undefined
        ? Response.json({ code: "NOT_FOUND", error: "no issue holds that link" }, { status: 404 })
        : Response.json({ key: resolved });
    }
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
      const answer = answers.get(key);
      answers.delete(key);
      if (answer === "landed") return Response.json({});
      if (answer === "unsettled") {
        return Response.json(body(key), { headers: { "Idempotency-Key": "another-request" } });
      }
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
  answers = new Map();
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
    expect(stdout).toContain(
      "DSP-2 folded into DSP-1: DSP-1 takes the merge order; DSP-3 waits on DSP-1; DSP-4 waits on DSP-1"
    );
  });

  // With no merge order to take, the carrier's write only takes the folded issue out of its
  // lists, and the result says that rather than that it took an order.
  test("a carrier that takes no merge order is said to stop waiting on the folded issue", async () => {
    const folded = issues.get("DSP-2") as Held;
    folded.merge_after = ["DSP-1"];
    const { code, stdout } = await run(FOLD);
    expect(code, stdout).toBe(0);
    expect(issues.get("DSP-1")).toMatchObject({ blocked_by: [], merge_after: ["DSP-7"] });
    expect(stdout).toContain("DSP-2 folded into DSP-1: DSP-1 no longer waits on DSP-2;");
    expect(stdout).not.toContain("takes the merge order");
  });

  // `--into` takes an issue reference as `--issue` does: an external reference resolves to the
  // carrier's key before any list is read, so the self-fold check, the orders the carrier takes
  // and the issues that wait on it compare keys, and no list is written with the reference.
  test("a carrier named by its external reference is resolved to its key", async () => {
    const { code, stdout } = await run([
      "fold",
      "--issue",
      "DSP-2",
      "--into",
      "acme/widgets#1",
      "--reason",
      "Folded into DSP-1.",
    ]);
    expect(code, stdout).toBe(0);
    expect(issues.get("DSP-1")).toMatchObject({ blocked_by: [], merge_after: ["DSP-5", "DSP-7"] });
    expect(issues.get("DSP-3")).toMatchObject({ blocked_by: ["DSP-1", "DSP-8"], merge_after: [] });
    expect(issues.get("DSP-4")).toMatchObject({ blocked_by: [], merge_after: ["DSP-1", "DSP-9"] });
    expect(issues.get("DSP-2")?.status).toBe("done");
    expect(stdout).toContain("DSP-2 folded into DSP-1");

    // A carrier whose reference names the folded issue is the folded issue, refused before any
    // read of either issue.
    requests.length = 0;
    const self = await run([
      "fold",
      "--issue",
      "DSP-2",
      "--into",
      "acme/widgets#2",
      "--reason",
      "No.",
    ]);
    expect(self.code, self.stdout).toBe(1);
    expect(self.stdout).toContain("FOLD_INPUT: DSP-2 cannot be folded into itself");
    expect(requests.map((request) => request.path)).toEqual(["/api/v1/issues/resolve"]);
  });

  // A link write that may or may not have landed stops the fold as a refusal does, and the result
  // still names the writes that landed before it.
  test("a link write that may have landed stops the fold, naming the writes before it", async () => {
    answers.set("DSP-4", "unsettled");
    const { code, stdout } = await run(FOLD);
    expect(code, stdout).toBe(1);
    expect(stdout).toContain(
      "the write of DSP-4 (waits on DSP-1) may or may not have landed; DSP-2 stays open; the writes before it landed: DSP-1 takes the merge order; DSP-3 waits on DSP-1; running the fold again reads each issue afresh and sends only the writes still missing"
    );
    expect(issues.get("DSP-2")?.status).toBe("in_progress");
    expect(
      requests.filter((request) => request.method === "POST" && request.path.endsWith("/messages"))
    ).toHaveLength(0);
  });

  // A link write that landed without its answer is a step of the fold, not its landing: the fold
  // stops with the folded issue open and says so, and the command does not pass as done.
  test("a link write that landed without its answer stops the fold rather than passing as done", async () => {
    answers.set("DSP-4", "landed");
    const { code, stdout } = await run(FOLD);
    expect(code, stdout).toBe(1);
    expect(stdout).toContain(
      "That was the write of DSP-4 (waits on DSP-1), so the fold stopped there: DSP-2 stays open; the writes before it landed: DSP-1 takes the merge order; DSP-3 waits on DSP-1; running the fold again reads each issue afresh and sends only the writes still missing."
    );
    expect(issues.get("DSP-2")?.status).toBe("in_progress");
    expect(
      requests.filter((request) => request.method === "POST" && request.path.endsWith("/messages"))
    ).toHaveLength(0);
  });

  // The close is a write of the fold too: a refused close says what the close did, its reason's
  // message included, and the link writes that landed before it, with the refusal's code once.
  test("a refused close names the link writes that landed before it", async () => {
    refusals.set("DSP-2", {
      code: "LEGION_STATUS_SCOPE_REQUIRED",
      error: "this credential may not write the status of a Legion issue",
      status: 403,
    });
    const { code, stdout } = await run(FOLD);
    expect(code, stdout).toBe(1);
    expect(stdout).toContain("the reason already landed as message message-DSP-2");
    expect(stdout).toContain(
      "; the writes before the close landed: DSP-1 takes the merge order; DSP-3 waits on DSP-1; DSP-4 waits on DSP-1"
    );
    expect(stdout.split("LEGION_STATUS_SCOPE_REQUIRED: ")).toHaveLength(2);
    expect(issues.get("DSP-2")?.status).toBe("in_progress");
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
    expect(stdout).toContain(
      "MERGE_ORDER_UNAVAILABLE: DSP-1 cannot hold a merge order (merge_after): its repository's window does not enforce it; DSP-2 stays open; no write before it landed"
    );
    expect(issues.get("DSP-2")?.status).toBe("in_progress");
    expect(issues.get("DSP-3")?.blocked_by).toEqual(["DSP-2", "DSP-8"]);
    expect(
      requests.filter((request) => request.method === "POST" && request.path.endsWith("/messages"))
    ).toHaveLength(0);
  });

  // The guard refuses before anything is read or written. Without it the fold would read the
  // issue, write nothing it has to and stop at its closing check instead, so the row reads the
  // refusal's own words and every request.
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
    expect(code, stdout).toBe(1);
    expect(stdout).toContain("FOLD_INPUT: DSP-2 cannot be folded into itself");
    expect(requests).toEqual([]);
  });

  // A folded issue that is already closed released every open issue that waited on it when it
  // closed: its done started them. Moving their waits to the carrier now would hold, on an open
  // carrier, issues that were free to start, and the close the fold then sends is refused
  // (ISSUE_CLOSED), so the command fails having made those writes. The fold refuses such an
  // issue before any write, as issue-update refuses to close a closed issue before it posts.
  test("an issue that is already closed is refused before any write", async () => {
    (issues.get("DSP-2") as Held).status = "done";
    const { code, stdout } = await run(FOLD);
    expect(code, stdout).toBe(1);
    expect(stdout).toContain("DSP-2");
    expect(requests.filter((request) => request.method !== "GET")).toEqual([]);
    expect(issues.get("DSP-1")).toMatchObject({
      blocked_by: ["DSP-2"],
      merge_after: ["DSP-7"],
      last_seq: 10,
    });
    expect(issues.get("DSP-3")).toMatchObject({ blocked_by: ["DSP-2", "DSP-8"], last_seq: 30 });
    expect(issues.get("DSP-4")).toMatchObject({ merge_after: ["DSP-2", "DSP-9"], last_seq: 40 });
  });
});
