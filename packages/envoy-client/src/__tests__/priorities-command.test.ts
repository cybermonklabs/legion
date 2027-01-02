import { afterAll, beforeEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { IssueAdvance } from "@legion/contracts";
import type { PrioritiesV2 } from "@legion/contracts/dispatch-api-v2";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { runDispatchCli } from "../dispatch-cli";
import { commandFlags } from "../dispatch-command";
import { resetAdviceMemory } from "../dispatch-execute";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

interface Recorded {
  readonly method: string;
  readonly path: string;
  readonly search: string;
  readonly body: unknown;
}

const requests: Recorded[] = [];
const makeDirectory = temporaryDirectories("dispatch-priorities");
const TOKEN = fixtureSecret("dsp");

const ana = { kind: "user", id: "ana@example.com" };

const noneStanding = {
  triage: 0,
  icebox: 0,
  backlog: 0,
  todo: 0,
  in_progress: 0,
  testing: 0,
  needs_review: 0,
  retro: 0,
  done: 0,
};

type Served = Omit<PrioritiesV2, "limit" | "offset" | "total">;

const recorded: Served = {
  items: [
    {
      id: "ship-the-daemon",
      title: "Ship the daemon",
      description: "Every tree runs under the daemon.",
      owner: "ana@example.com",
      rank: "m",
      state: "live",
      made_at: "2026-11-01T00:00:00Z",
      made_by: ana,
      work: {
        by_status: { ...noneStanding, backlog: 1, todo: 2, in_progress: 3 },
        claimed: 2,
        open_asks: 1,
        closed_last_7_days: 4,
        newest_event_at: "2026-11-11T09:00:00Z",
      },
    },
    {
      id: "cut-the-latency",
      title: "Cut the latency",
      description: "",
      owner: "",
      rank: "s",
      state: "live",
      made_at: "2026-11-02T00:00:00Z",
      made_by: ana,
      work: {
        by_status: { ...noneStanding },
        claimed: 0,
        open_asks: 0,
        closed_last_7_days: 0,
        newest_event_at: null,
      },
    },
  ],
  work_under_no_priority: {
    count: 2,
    by_project: { CORE: 1, DSP: 1 },
    issues: [
      {
        key: "CORE-7",
        title: "Rotate the broker keys",
        project: "CORE",
        status: "in_progress",
        assignee: "ana@example.com",
        claim: null,
        changed_at: "2026-11-10T08:00:00Z",
        advances: [],
        moved_at: null,
        moved_by: null,
      },
    ],
  },
  priority_work_parked: {
    count: 2,
    by_priority: { "ship-the-daemon": 2, "legion-first": 1 },
    issues: [
      {
        key: "DSP-9",
        title: "Backfill the index",
        project: "DSP",
        status: "backlog",
        assignee: null,
        claim: null,
        changed_at: "2026-10-02T00:00:00Z",
        advances: [
          { id: "legion-first", inherited: true },
          { id: "ship-the-daemon", inherited: false },
        ],
        moved_at: "2026-10-01T00:00:00Z",
        moved_by: ana,
      },
      {
        key: "DSP-10",
        title: "Retire the old ledger",
        project: "DSP",
        status: "icebox",
        assignee: null,
        claim: null,
        changed_at: "2026-10-04T00:00:00Z",
        advances: [{ id: "ship-the-daemon", inherited: false }],
        moved_at: "2026-10-03T00:00:00Z",
        moved_by: ana,
      },
    ],
  },
};

const NONE_WRITTEN =
  "No priority is live now, so the list is empty. Write one, then say which work advances it.";

let priorities: Served = recorded;

let ownAdvances = ["ship-the-daemon"];
const inherited: IssueAdvance = { id: "legion-first", inherited: true };
const advancesOf = (): IssueAdvance[] => [
  ...ownAdvances.map((id) => ({ id, inherited: false })),
  inherited,
];

let patchRefusal: { readonly code: string; readonly error: string } | undefined;

let readFields: Record<string, unknown> = {};

let absenceUnknown = false;

const SET_WITH_NO_REVISION_REFUSED =
  "this write changes 2 of the issue's advances relations and carries no revision: a write with no revision asserts or retracts one relation at a time, and a whole-set write carries the revision the read it is answering returned, which is 8 here";

const READ_THEN_SEND_8 =
  "read the issue with dispatch read --issue DSP-1, then send the whole set you mean with --advances-revision 8";

function issueBody() {
  return {
    key: "DSP-1",
    project: "DSP",
    title: "Native workspace",
    status: "in_progress",
    priority: null,
    assignee: null,
    claim: null,
    labels: [],
    components: { mode: "inherit", ids: [], inherited_from: null, unknown: [] },
    route: null,
    parent: null,
    blocked_by: [],
    external_links: [],
    artifacts: [],
    open_asks: [],
    repo: null,
    resolved_repo: null,
    due_date: null,
    last_seq: 0,
    advances: advancesOf(),
    advances_revision: 7,
  };
}

const server = Bun.serve({
  port: 0,
  fetch: keyedLayer(async (request: Request) => {
    const { pathname, search, searchParams } = new URL(request.url);
    if (asksWhoami(pathname)) return Response.json(WHOAMI_NO_CUT);
    const text = await request.text();
    const body = text === "" ? undefined : JSON.parse(text);
    requests.push({ method: request.method, path: pathname, search, body });
    if (pathname === "/api/v2/priorities" && request.method === "GET") {
      const limit = Number(searchParams.get("limit") ?? 50);
      const offset = Number(searchParams.get("offset") ?? 0);
      const items = priorities.items ?? [];
      return Response.json({
        ...priorities,
        items: items.slice(offset, offset + limit),
        limit,
        offset,
        total: items.length,
      } satisfies PrioritiesV2);
    }
    if (pathname === "/api/v2/issues" && request.method === "POST") {
      const advances = (body.advances ?? []) as string[];
      return Response.json(
        {
          ...issueBody(),
          key: "DSP-12",
          title: body.title,
          advances: advances.map((id) => ({ id, inherited: false })),
        },
        { status: 201 }
      );
    }
    if (pathname === "/api/v2/issues/DSP-1/messages" && request.method === "POST") {
      return Response.json({ id: "message-1", issue_key: "DSP-1" });
    }
    if (pathname === "/api/v2/issues/DSP-1" && request.method === "PATCH") {
      if (body.dry_run === true) {
        if (body.status !== "done") {
          throw new Error(`expected a dry-run close, got ${JSON.stringify(body)}`);
        }
        return Response.json({ issue: { ...issueBody(), status: "done" }, changed: [] });
      }
      if (patchRefusal !== undefined) return Response.json(patchRefusal, { status: 409 });
      if (body.advances !== undefined) ownAdvances = body.advances as string[];
      return Response.json(issueBody());
    }
    if (pathname === "/api/v2/issues/DSP-1" && request.method === "GET") {
      return Response.json({ ...issueBody(), ...readFields });
    }
    if (pathname === "/api/v2/agents/states") {
      const silent = { state: "unresponsive", last_seen: Date.parse("2026-10-05T00:10:00Z") };
      const items = searchParams.getAll("id").map((id) => ({
        session_id: id,
        title: `Running ${id}`,
        ...(absenceUnknown ? silent : { state: "live", last_seen: null }),
      }));
      return Response.json({
        items,
        total: items.length,
        limit: 100,
        offset: 0,
        ...(absenceUnknown ? { absence_unknown: true } : {}),
      });
    }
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
  priorities = recorded;
  ownAdvances = ["ship-the-daemon"];
  patchRefusal = undefined;
  readFields = {};
  absenceUnknown = false;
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

function sent(method: string, path: string): Recorded {
  const matching = requests.filter((request) => request.method === method && request.path === path);
  expect(
    matching.map((request) => request.search),
    `${method} ${path}`
  ).toHaveLength(1);
  return matching[0] as Recorded;
}

describe("the priorities an issue advances", () => {
  test("dispatch issue sends every priority its repeated flag named", async () => {
    const { code, stdout } = await run([
      "issue",
      "--project",
      "DSP",
      "--title",
      "Native workspace",
      "--advance",
      "ship-the-daemon",
      "--advance",
      "cut-the-latency",
    ]);

    expect(code).toBe(0);
    expect(stdout).toContain("Created DSP-12");
    expect(sent("POST", "/api/v2/issues").body).toMatchObject({
      advances: ["ship-the-daemon", "cut-the-latency"],
    });
  });

  test("dispatch issue-update sends the set with no revision when the caller names none", async () => {
    const { code, stdout } = await run([
      "issue-update",
      "--issue",
      "DSP-1",
      "--advance",
      "ship-the-daemon",
      "--advance",
      "cut-the-latency",
    ]);

    expect(code).toBe(0);
    const patch = sent("PATCH", "/api/v2/issues/DSP-1").body as Record<string, unknown>;
    expect(Object.keys(patch).sort()).toEqual(["actor", "advances"]);
    expect(patch).toMatchObject({ advances: ["ship-the-daemon", "cut-the-latency"] });
    expect(stdout).toContain("DSP-1: advances ship-the-daemon, cut-the-latency");
  });

  // If this test fails because it is brittle, delete it.
  test("a refused set says to read the issue and send the set with the revision named", async () => {
    patchRefusal = { code: "ADVANCES_REVISION", error: SET_WITH_NO_REVISION_REFUSED };

    const { code, stdout } = await run([
      "issue-update",
      "--issue",
      "DSP-1",
      "--advance",
      "ship-the-daemon",
      "--advance",
      "cut-the-latency",
    ]);

    expect(code, stdout).toBe(1);
    expect(stdout).toContain(
      `ADVANCES_REVISION: ${SET_WITH_NO_REVISION_REFUSED}; ${READ_THEN_SEND_8}`
    );
  });

  // If this test fails because it is brittle, delete it.
  test("a refused set after the closing reason names the reason's message too", async () => {
    patchRefusal = { code: "ADVANCES_REVISION", error: SET_WITH_NO_REVISION_REFUSED };

    const { code, stdout } = await run([
      "issue-update",
      "--issue",
      "DSP-1",
      "--status",
      "done",
      "--reason",
      "Shipped.",
      "--advance",
      "ship-the-daemon",
      "--advance",
      "cut-the-latency",
    ]);

    expect(code, stdout).toBe(1);
    expect(stdout).toContain(
      `ADVANCES_REVISION: ${SET_WITH_NO_REVISION_REFUSED}; ${READ_THEN_SEND_8}; the reason already landed as message message-1 `
    );
    expect(requests.map(({ method, path }) => `${method} ${path}`)).toEqual([
      "GET /api/v2/issues/DSP-1",
      "PATCH /api/v2/issues/DSP-1",
      "POST /api/v2/issues/DSP-1/messages",
      "PATCH /api/v2/issues/DSP-1",
    ]);
    expect(requests[1]?.body).toMatchObject({ status: "done", dry_run: true });
    expect(requests[3]?.body).not.toHaveProperty("dry_run");
  });

  test("another refusal of the update reads as Dispatch wrote it", async () => {
    patchRefusal = { code: "ISSUE_CLOSED", error: "issue is closed" };

    const { code, stdout } = await run([
      "issue-update",
      "--issue",
      "DSP-1",
      "--advance",
      "ship-the-daemon",
      "--advance",
      "cut-the-latency",
    ]);

    expect(code, stdout).toBe(1);
    expect(stdout).toBe("ISSUE_CLOSED: issue is closed\n");
  });

  test("dispatch issue-update sends the revision the caller named", async () => {
    expect(commandFlags("dispatch_issue_update")).toContain("--advances-revision");
    expect(commandFlags("dispatch_issue")).not.toContain("--advances-revision");

    const { code, stdout } = await run([
      "issue-update",
      "--issue",
      "DSP-1",
      "--advance",
      "ship-the-daemon",
      "--advance",
      "cut-the-latency",
      "--advances-revision",
      "9",
    ]);

    expect(code).toBe(0);
    const patch = sent("PATCH", "/api/v2/issues/DSP-1").body as Record<string, unknown>;
    expect(Object.keys(patch).sort()).toEqual(["actor", "advances", "advances_revision"]);
    expect(patch).toMatchObject({
      advances: ["ship-the-daemon", "cut-the-latency"],
      advances_revision: 9,
    });
    expect(stdout).toContain("DSP-1: advances ship-the-daemon, cut-the-latency");
  });

  test("dispatch issue-update --clear-advances sends the empty list and says so", async () => {
    const { code, stdout } = await run(["issue-update", "--issue", "DSP-1", "--clear-advances"]);

    expect(code).toBe(0);
    const patch = sent("PATCH", "/api/v2/issues/DSP-1").body as Record<string, unknown>;
    expect(Object.keys(patch).sort()).toEqual(["actor", "advances"]);
    expect(patch).toMatchObject({ advances: [] });
    expect(stdout).toContain("DSP-1: advances cleared");
  });

  test.each([
    [
      "the revision beside the priorities",
      {},
      "Advances: ship-the-daemon (own), legion-first (inherited); revision 7",
    ],
    [
      "the revision beside no priority",
      { advances: [], advances_revision: 0 },
      "Advances: no priority; revision 0",
    ],
    [
      "the priorities alone when the read carries no revision",
      { advances_revision: undefined },
      "Advances: ship-the-daemon (own), legion-first (inherited)",
    ],
  ] as const)("an issue read prints %s", async (_, fields, line) => {
    readFields = fields;

    const { code, stdout } = await run(["read", "--issue", "DSP-1"]);

    expect(code).toBe(0);
    expect(stdout).toContain(`\n${line}\n`);
  });
});

describe("dispatch priorities", () => {
  // If this test fails because it is brittle, delete it.
  test("prints every priority, the work under it, and the two faults", async () => {
    const { code, stdout } = await run(["priorities"]);

    expect(code).toBe(0);
    expect(sent("GET", "/api/v2/priorities").search).toBe(
      "?include=fault_issues&limit=200&offset=0"
    );
    expect(stdout).toContain(
      [
        "2 priorities.",
        "ship-the-daemon · Ship the daemon · owner ana@example.com",
        "  6 open (backlog 1, todo 2, in_progress 3) · 2 claimed · 1 open ask · 4 closed in the last 7 days · newest event 2026-11-11T09:00:00Z",
        "cut-the-latency · Cut the latency · owner nobody",
        "  no open issues · 0 claimed · 0 open asks · 0 closed in the last 7 days · no events",
        "",
        "Work under no priority (2: CORE 1, DSP 1; showing the newest 1):",
        "- CORE-7 [in_progress] Rotate the broker keys · CORE · ana@example.com · changed 2026-11-10T08:00:00Z",
        "",
        "Priority work in backlog or icebox (2: ship-the-daemon 2, legion-first 1):",
        "- DSP-9 [backlog] Backfill the index · DSP · advances legion-first (inherited), ship-the-daemon (own) · moved to backlog 2026-10-01T00:00:00Z by ana@example.com · changed 2026-10-02T00:00:00Z",
        "- DSP-10 [icebox] Retire the old ledger · DSP · advances ship-the-daemon (own) · moved to icebox 2026-10-03T00:00:00Z by ana@example.com · changed 2026-10-04T00:00:00Z",
      ].join("\n")
    );
    expect(stdout.split("\n").filter((line) => /(?<![sS])p[a]rk/i.test(line))).toEqual([]);
  });

  test("a fault names the running sessions that hold an issue and moved one, from one read of both", async () => {
    const at = "2026-10-05T00:00:00Z";
    const [fault, ...rest] = recorded.priority_work_parked.issues ?? [];
    if (fault === undefined) throw new Error("the recorded answer has no issue under a priority");
    priorities = {
      ...recorded,
      priority_work_parked: {
        ...recorded.priority_work_parked,
        issues: [
          {
            ...fault,
            claim: { actor: { kind: "session", id: "ses-holder" }, at },
            moved_by: { kind: "session", id: "ses-mover" },
          },
          ...rest,
        ],
      },
    };

    const { stdout } = await run(["priorities"]);

    expect(sent("GET", "/api/v2/agents/states").search).toBe("?id=ses-holder&id=ses-mover");
    const line = stdout.split("\n").find((each) => each.startsWith("- DSP-9 "));
    expect(line).toContain(` · claimed by Running ses-holder since ${at} · `);
    expect(line).toContain(" · moved to backlog 2026-10-01T00:00:00Z by Running ses-mover · ");
  });

  test("a fault's claim is not called takeable while nobody can tell whether its holder runs", async () => {
    const at = "2026-10-05T00:00:00Z";
    const [fault, ...rest] = recorded.priority_work_parked.issues ?? [];
    if (fault === undefined) throw new Error("the recorded answer has no issue under a priority");
    priorities = {
      ...recorded,
      priority_work_parked: {
        ...recorded.priority_work_parked,
        issues: [
          { ...fault, claim: { actor: { kind: "session", id: "ses-holder" }, at } },
          ...rest,
        ],
      },
    };
    absenceUnknown = true;

    const { stdout } = await run(["priorities"]);

    const line = stdout.split("\n").find((each) => each.startsWith("- DSP-9 "));
    expect(line).toContain(
      ` · claimed by Running ses-holder since ${at} · liveness unknown (Envoy can't tell right now whether it is running, so no other agent can take the claim; try again in a few minutes) · `
    );
    expect(line).not.toContain("takeable at");
  });

  test("a fault that no session holds names the session that moved it by the start of its id, and asks for no session", async () => {
    const issues = (recorded.priority_work_parked.issues ?? []).map((issue) => ({
      ...issue,
      moved_by: { kind: "session", id: "ses-mover" },
    }));
    priorities = {
      ...recorded,
      priority_work_parked: { ...recorded.priority_work_parked, issues },
    };

    const { stdout } = await run(["priorities"]);

    expect(requests.map(({ path }) => path)).toEqual(["/api/v2/priorities"]);
    expect(stdout).toContain(" · moved to backlog 2026-10-01T00:00:00Z by session:ses-move… · ");
  });

  test("--project is repeated on the query, once per key", async () => {
    const { code } = await run(["priorities", "--project", "DSP", "--project", "CORE"]);

    expect(code).toBe(0);
    expect(sent("GET", "/api/v2/priorities").search).toBe(
      "?project=DSP&project=CORE&include=fault_issues&limit=200&offset=0"
    );
  });

  test("a deployment with more priorities than one page holds prints all of them, and each fault once", async () => {
    const [first] = recorded.items ?? [];
    if (first === undefined) throw new Error("the recorded answer holds no priority");
    const items = Array.from({ length: 401 }, (_, index) => ({ ...first, id: `p${index}` }));
    priorities = { ...recorded, items };

    const { code, stdout } = await run(["priorities"]);

    expect(code).toBe(0);
    expect(stdout).toStartWith("401 priorities.\n");
    expect([...stdout.matchAll(/^(p\d+) · /gm)].map(([, id]) => id)).toEqual(
      items.map(({ id }) => id)
    );
    expect(stdout.split("\n").filter((line) => line.startsWith("- CORE-7 "))).toHaveLength(1);
  });

  test("a deployment that has written no priority prints the server's sentence, exit 0", async () => {
    priorities = {
      items: [],
      work_under_no_priority: { count: 0, by_project: {}, issues: [] },
      priority_work_parked: { count: 0, by_priority: {}, issues: [] },
      empty: NONE_WRITTEN,
    };

    const { code, stdout } = await run(["priorities"]);

    expect(code).toBe(0);
    expect(stdout.trim()).toBe(NONE_WRITTEN);
  });
});
