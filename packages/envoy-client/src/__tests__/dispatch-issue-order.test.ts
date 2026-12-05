import { afterAll, beforeEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { runDispatchCli } from "../dispatch-cli";
import { commandFlags, fieldFlag } from "../dispatch-command";
import { resetAdviceMemory } from "../dispatch-execute";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

// An issue's merge order on the `dispatch` command (dispatch://INFRA-6597): `--merge-after`,
// repeated, and `--clear-merge-after`, derived from the `merge_after` field of the tool specs, and
// `--expected-sequence`, the precondition a conversion of a start prerequisite into a merge order
// sends so Dispatch refuses the whole write when the issue changed after the caller's read. One
// fake Dispatch serves the file, as priorities-command.test.ts's does, and each case drives the
// real CLI through runDispatchCli and reads what it sent and what it printed.

interface Recorded {
  readonly method: string;
  readonly path: string;
  readonly body: unknown;
}

const requests: Recorded[] = [];
const makeDirectory = temporaryDirectories("dispatch-issue-order");
const TOKEN = fixtureSecret("dsp");

/** DSP-1's relation lists as the fake holds them, which a PATCH replaces field by field. */
let blockedBy: string[] = ["DSP-2"];
let mergeAfter: string[] = [];
/** DSP-1's sequence: every PATCH that lands moves it, as the server's last_seq moves. */
let sequence = 7;
/** Whether the build that answers the fake's reads, and the one that answers its writes, knows
 *  merge orders. One that predates them answers every issue without `merge_after` and ignores one
 *  in a body, as `decodeJSON` ignores a member its build does not declare; the two differ only
 *  while a release rolls. */
let knows = { reads: true, writes: true };

/** The refusal the server writes for a PATCH whose expected_sequence is not the issue's. */
const ISSUE_CHANGED = {
  code: "ISSUE_CHANGED",
  error: "the issue changed since the sequence you read",
};

function issueBody(knowsMergeOrder = knows.reads) {
  return {
    key: "DSP-1",
    project: "DSP",
    title: "Ordered work",
    status: "todo",
    priority: null,
    assignee: null,
    claim: null,
    labels: [],
    components: { mode: "inherit", ids: [], inherited_from: null, unknown: [] },
    route: null,
    parent: null,
    blocked_by: blockedBy,
    ...(knowsMergeOrder ? { merge_after: mergeAfter } : {}),
    external_links: [],
    artifacts: [],
    open_asks: [],
    repo: null,
    resolved_repo: "acme/widgets",
    last_seq: sequence,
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
    const body = text === "" ? undefined : JSON.parse(text);
    requests.push({ method: request.method, path: pathname, body });
    if (pathname === "/api/v1/issues" && request.method === "POST") {
      return Response.json(
        {
          ...issueBody(knows.writes),
          key: "DSP-12",
          title: body.title,
          ...(knows.writes ? { merge_after: body.merge_after ?? [] } : {}),
        },
        { status: 201 }
      );
    }
    if (pathname === "/api/v1/issues/DSP-1" && request.method === "PATCH") {
      // The server's precondition: a sequence other than the issue's refuses the whole write, so
      // neither list moves.
      if (body.expected_sequence !== undefined && body.expected_sequence !== sequence) {
        return Response.json(ISSUE_CHANGED, { status: 409 });
      }
      if (body.blocked_by !== undefined) blockedBy = body.blocked_by;
      if (body.merge_after !== undefined && knows.writes) mergeAfter = body.merge_after;
      sequence += 1;
      return Response.json(issueBody(knows.writes));
    }
    if (pathname === "/api/v1/issues/DSP-1" && request.method === "GET")
      return Response.json(issueBody());
    if (pathname === "/api/v1/issues/DSP-1/events") return Response.json([]);
    if (pathname === "/api/v1/issues/DSP-1/coverage") return Response.json({ gaps: [] });
    if (pathname === "/api/v1/issues/DSP-1/references" || pathname === "/api/v1/references") {
      return Response.json({ node: { kind: "issue", id: "DSP-1" }, edges: [], members: [] });
    }
    return Response.json({ error: `unexpected ${request.method} ${pathname}` }, { status: 500 });
  }),
});

afterAll(() => server.stop(true));

let stateDir = "";
beforeEach(() => {
  requests.length = 0;
  blockedBy = ["DSP-2"];
  mergeAfter = [];
  sequence = 7;
  knows = { reads: true, writes: true };
  stateDir = makeDirectory();
  resetAdviceMemory();
});

/** Runs the CLI as host's plugin runs it: `omp`, Oh My Pi's pi-envoy, or `claude`, the Claude
 *  Code plugin; both run this one command through the shared executor. */
async function run(
  argv: readonly string[],
  host = "omp"
): Promise<{ code: number; stdout: string }> {
  let stdout = "";
  const code = await runDispatchCli(
    argv,
    {
      HOME: stateDir,
      DISPATCH_HOST: host,
      DISPATCH_SESSION_ID: "ses-1",
      // The Claude Code plugin names its session through the host's own variable.
      ...(host === "claude" ? { CLAUDE_CODE_SESSION_ID: "ses-1" } : {}),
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

function sent(method: string, path: string): Recorded[] {
  return requests.filter((request) => request.method === method && request.path === path);
}

describe("an issue's merge order on the dispatch command", () => {
  test("the generator derives --merge-after, --clear-merge-after and --expected-sequence", () => {
    for (const tool of ["dispatch_issue", "dispatch_issue_update"] as const) {
      expect(fieldFlag(tool, "merge_after"), tool).toBe("--merge-after");
      expect(commandFlags(tool), tool).toContain("--clear-merge-after");
    }
    expect(fieldFlag("dispatch_issue_update", "expected_sequence")).toBe("--expected-sequence");
    expect(commandFlags("dispatch_issue")).not.toContain("--expected-sequence");
  });

  test("dispatch issue sends the merge order its repeated flag named", async () => {
    const { code, stdout } = await run([
      "issue",
      "--project",
      "DSP",
      "--title",
      "Ordered work",
      "--merge-after",
      "DSP-3",
      "--merge-after",
      "DSP-4",
    ]);
    expect(code, stdout).toBe(0);
    const creates = sent("POST", "/api/v1/issues");
    expect(creates).toHaveLength(1);
    const body = creates[0]?.body as Record<string, unknown> | undefined;
    expect(body).toMatchObject({ merge_after: ["DSP-3", "DSP-4"] });
    expect(body).not.toHaveProperty("blocked_by");
  });

  // A conversion of a start prerequisite into a merge order is one PATCH carrying both lists and
  // the sequence the caller read, so it lands whole or not at all, under either plugin host.
  for (const host of ["omp", "claude"]) {
    const conversion = (expected: string) => [
      "issue-update",
      "--issue",
      "DSP-1",
      "--clear-blocked-by",
      "--merge-after",
      "DSP-2",
      "--expected-sequence",
      expected,
    ];

    test(`a conversion sends both lists and the sequence in one PATCH (${host})`, async () => {
      const { code, stdout } = await run(conversion("7"), host);
      expect(code, stdout).toBe(0);
      const patches = sent("PATCH", "/api/v1/issues/DSP-1");
      expect(patches).toHaveLength(1);
      const body = patches[0]?.body as Record<string, unknown>;
      expect(Object.keys(body).sort()).toEqual([
        "actor",
        "blocked_by",
        "expected_sequence",
        "merge_after",
      ]);
      expect(body).toMatchObject({ blocked_by: [], merge_after: ["DSP-2"], expected_sequence: 7 });
      expect(stdout).toContain("blocked_by cleared");
      expect(stdout).toContain("merges after DSP-2");
    });

    // The control: a stale sequence is refused whole, and the command neither retries nor sends
    // the lists apart.
    test(`a stale sequence refuses the whole conversion (${host})`, async () => {
      const { code, stdout } = await run(conversion("6"), host);
      expect(code, stdout).toBe(1);
      expect(stdout).toContain(`ISSUE_CHANGED: ${ISSUE_CHANGED.error}`);
      expect(sent("PATCH", "/api/v1/issues/DSP-1")).toHaveLength(1);
      expect(blockedBy).toEqual(["DSP-2"]);
      expect(mergeAfter).toEqual([]);
    });
  }

  test("the sequence alone changes nothing and is refused before any write", async () => {
    const { code, stdout } = await run([
      "issue-update",
      "--issue",
      "DSP-1",
      "--expected-sequence",
      "7",
    ]);
    expect(code, stdout).not.toBe(0);
    expect(stdout).toContain("merge_after");
    expect(sent("PATCH", "/api/v1/issues/DSP-1")).toHaveLength(0);
  });

  test("a negative or fractional sequence is refused before any write", async () => {
    for (const value of ["-1", "1.5"]) {
      const { code, stdout } = await run([
        "issue-update",
        "--issue",
        "DSP-1",
        "--merge-after",
        "DSP-2",
        "--expected-sequence",
        value,
      ]);
      expect(code, `${value}: ${stdout}`).not.toBe(0);
    }
    expect(sent("PATCH", "/api/v1/issues/DSP-1")).toHaveLength(0);
  });

  // The status change's route writes status and parent moves alone, so a merge order beside one
  // of its options is refused rather than dropped.
  test("a merge order beside a status option is refused, not dropped", async () => {
    const { code, stdout } = await run([
      "issue-update",
      "--issue",
      "DSP-1",
      "--status",
      "todo",
      "--include-children",
      "--merge-after",
      "DSP-2",
    ]);
    expect(code, stdout).not.toBe(0);
    expect(stdout).toContain("merge_after");
    expect(requests.filter((request) => request.method !== "GET")).toHaveLength(0);
  });

  test("dispatch read prints the sequence a write fences on", async () => {
    const { code, stdout } = await run(["read", "--issue", "DSP-1"]);
    expect(code, stdout).toBe(0);
    expect(stdout).toContain("Sequence: 7");
  });

  // The reason is posted as a message before the close is sent, and that message moves the
  // issue's sequence, so a close fenced on the sequence read before it would always be refused
  // 409 ISSUE_CHANGED with its reason already posted and the issue open. The command refuses the
  // two together before any request.
  test("a closing reason beside the sequence is refused before any request", async () => {
    const { code, stdout } = await run([
      "issue-update",
      "--issue",
      "DSP-1",
      "--status",
      "done",
      "--reason",
      "Shipped.",
      "--expected-sequence",
      "7",
    ]);
    expect(code, stdout).toBe(2);
    expect(stdout).toContain(
      "expected_sequence goes without reason: the reason is posted on the issue as a message before the write is sent, and that message moves the issue's sequence, so Dispatch would refuse the write with 409 ISSUE_CHANGED and the issue would stay open."
    );
    expect(requests).toEqual([]);
  });
});

// A Dispatch that predates merge orders answers no `merge_after` and ignores one in a body, so a
// conversion would clear `blocked_by`, drop the order and pass as done. `dispatch issue-update`
// naming the merge order reads the issue first and sends nothing against such a read, as it does
// for the due date (`dispatch-due-date.test.ts`); an answer without the field says the order was
// not saved.
describe("against a Dispatch that predates merge orders", () => {
  test("an issue-update naming the merge order against a read with no merge_after sends nothing", async () => {
    knows = { reads: false, writes: false };
    for (const flags of [
      ["--clear-blocked-by", "--merge-after", "DSP-2", "--expected-sequence", "7"],
      ["--clear-merge-after"],
    ]) {
      requests.length = 0;
      const { code, stdout } = await run(["issue-update", "--issue", "DSP-1", ...flags]);
      expect(code, `${flags.join(" ")}: ${stdout}`).toBe(1);
      expect(stdout).toBe(
        "Dispatch read DSP-1 without its merge order: this Dispatch server predates merge orders, so nothing was sent; upgrade the server\n"
      );
      expect(requests.map(({ method, path }) => `${method} ${path}`)).toEqual([
        "GET /api/v1/issues/DSP-1",
      ]);
      expect(blockedBy).toEqual(["DSP-2"]);
    }
  });

  // While a release rolls, the read can reach the build that knows merge orders and the PATCH the
  // one that ignores them: the answer then carries no `merge_after`, and the order was not saved.
  test("an issue-update whose answer carries no merge_after says the order was not saved", async () => {
    knows = { reads: true, writes: false };
    const { code, stdout } = await run([
      "issue-update",
      "--issue",
      "DSP-1",
      "--clear-blocked-by",
      "--merge-after",
      "DSP-2",
    ]);
    expect(code, stdout).toBe(1);
    expect(stdout).toBe(
      "Dispatch updated DSP-1 without its merge order: this Dispatch server predates merge orders, so the merge order after DSP-2 was not saved; upgrade the server\n"
    );
  });

  test("a dispatch issue naming a merge order answered without merge_after says it was not saved", async () => {
    knows = { reads: false, writes: false };
    const { code, stdout } = await run([
      "issue",
      "--project",
      "DSP",
      "--title",
      "Ordered work",
      "--merge-after",
      "DSP-3",
      "--merge-after",
      "DSP-4",
    ]);
    expect(code, stdout).toBe(1);
    expect(stdout).toBe(
      "Dispatch created DSP-12 without its merge order: this Dispatch server predates merge orders, so the merge order after DSP-3, DSP-4 was not saved; upgrade the server\n"
    );
  });
});
