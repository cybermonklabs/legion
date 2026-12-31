import type { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { createHandler } from "../../http";
import type { RefreshStep } from "../../model";
import { iso } from "../../selection";
import type { StoreReader } from "../../sources/store";
import type { ClaimRecord, Sources } from "../../sources/types";
import { registerSurfaces } from "../../surface-registry";
import { migrations } from "../pulls/index";
import { preparePulls } from "../pulls/schema";
import { pullLinesRoutes } from "./pull-lines";
import { type PullLine, type PullLines, pullLinesSchema } from "./pull-lines-contract";

const repo = "example/widgets";
const at = (clock: string) => Date.parse(`2026-12-23T${clock}Z`);
const cut = {
  from: Date.parse("2026-12-22T21:00:00.000Z"),
  to: at("21:00:00"),
  observedAt: at("21:00:00"),
};
const sha = (digit: string) => digit.repeat(40);
const head = { one: sha("1"), two: sha("2"), three: sha("3"), four: sha("4"), five: sha("5") };
const older = sha("9");

type Credit = {
  number: number;
  issue?: string;
  project?: string;
  terminal?: string;
  terminalAt?: number;
};
type Snapshot = {
  number: number;
  id?: string;
  state: string;
  updated: number;
  head: string | null;
  title?: string;
};
type Event = {
  number: number;
  id: string;
  kind: string;
  label?: string;
  outcome: string | null;
  native: number | null;
  received: number;
  visible?: number;
  unknownFrom?: number;
  revision?: string | null;
  runId?: string;
  attempt?: number;
};
type Queue = { number: number; id: string; action: string; reason?: string; received: number };
type Rows = {
  credits: Credit[];
  snapshots?: Snapshot[];
  events?: Event[];
  queue?: Queue[];
  claims?: ClaimRecord[];
};

function writeRows(db: Database, rows: Rows, windowFrom: number) {
  for (const table of [
    "pulls_credit",
    "pulls_snapshot",
    "pulls_event",
    "pulls_queue",
    "pulls_load",
  ])
    db.run(`DELETE FROM ${table}`);
  for (const credit of rows.credits) {
    db.run(
      `INSERT INTO pulls_credit (repo, number, issue_key, project, terminal, terminal_at)
        VALUES (?, ?, ?, ?, ?, ?)`,
      [
        repo,
        credit.number,
        credit.issue ?? "DEMO-2",
        credit.project ?? "DEMO",
        credit.terminal ?? null,
        credit.terminalAt ?? null,
      ]
    );
    db.run("INSERT OR IGNORE INTO pulls_load VALUES (?, ?, ?, NULL)", [
      repo,
      credit.number,
      windowFrom,
    ]);
  }
  for (const row of rows.snapshots ?? [])
    db.run(
      `INSERT INTO pulls_snapshot (repo, number, id, title, search, state, updated, merged_at, received, head_sha)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
      [
        repo,
        row.number,
        row.id ?? `fact-${row.number}-${row.updated}`,
        row.title ?? `Change ${row.number}`,
        `${repo}#${row.number}`,
        row.state,
        row.updated,
        row.state === "merged" ? row.updated : null,
        row.updated + 5_000,
        row.head,
      ]
    );
  for (const row of rows.events ?? [])
    db.run(
      `INSERT INTO pulls_event (repo, number, undated, timeline, id, visible, received, until,
          unknown_from, kind, label, outcome, revision, run_id, attempt)
        VALUES (?, ?, ?, ?, ?, ?, ?, NULL, ?, ?, ?, ?, ?, ?, ?)`,
      [
        repo,
        row.number,
        row.native === null ? 1 : 0,
        row.native ?? row.received,
        row.id,
        row.visible ?? row.received,
        row.received,
        row.unknownFrom ?? null,
        row.kind,
        row.label ?? "",
        row.outcome,
        row.revision ?? null,
        row.runId ?? null,
        row.attempt ?? null,
      ]
    );
  for (const row of rows.queue ?? [])
    db.run(
      `INSERT INTO pulls_queue (repo, number, id, action, reason, native, received)
        VALUES (?, ?, ?, ?, ?, ?, ?)`,
      [repo, row.number, row.id, row.action, row.reason ?? "", row.received, row.received]
    );
}

const issues = [
  { key: "DEMO-1", project: "DEMO", ancestors: [] },
  { key: "DEMO-2", project: "DEMO", ancestors: ["DEMO-1"] },
  { key: "OTHER-7", project: "OTHER", ancestors: [] },
];

const store: StoreReader = async function* () {
  yield* [];
  throw new Error("The pull lines fixture reads only the read model.");
};

/** Publish `rows` through the real core and `preparePulls`, and read pull lines from it. */
async function published(rows: Rows, use: (read: Reader) => Promise<void>) {
  const step: RefreshStep = {
    surface: "pulls",
    async prepare(range) {
      return (db, generation) => {
        writeRows(db, rows, range.from);
        const observedAt = range.observedAt ?? range.to;
        preparePulls(db, { generation, captured: observedAt, observedAt }, "all");
        return undefined;
      };
    },
  };
  const sources: Sources = {
    async *issues() {
      for (const issue of issues)
        yield { ...issue, title: `Example ${issue.key}`, status: "in_progress" };
    },
    async *claims() {
      yield* rows.claims ?? [];
    },
    async *memberships() {},
    async *activity() {},
    async *intervals() {},
    async *markers() {},
    async coverage() {
      return [];
    },
    async transcript() {
      return [];
    },
  };
  const registry = registerSurfaces(
    [{ routes: pullLinesRoutes, migrations, refresh: () => [step] }],
    store
  );
  const writer = registry.openWriter(":memory:");
  try {
    await writer.refresh(sources, cut, new AbortController().signal);
    const handle = createHandler(registry.routes({ model: writer, sources }));
    const get = (params: Record<string, string>) =>
      handle(
        new Request(
          `http://localhost/api/timeline/pull-lines?${new URLSearchParams({ root: "DEMO-1", hours: "24", ...params })}`,
          { headers: { "Tailscale-User-Login": "tester@example.com" } }
        )
      );
    const lines = async (params: Record<string, string>) => {
      const response = await get(params);
      const body: unknown = await response.json();
      expect(response.status, JSON.stringify(body)).toBe(200);
      return pullLinesSchema.parse(body);
    };
    await use({ db: writer.db, get, lines });
  } finally {
    writer.close();
  }
}

type Reader = {
  db: Database;
  get(params: Record<string, string>): Promise<Response>;
  lines(params: Record<string, string>): Promise<PullLines>;
};

function line(result: PullLines, number: number): PullLine {
  const found = result.rows.find((row) => row.number === number);
  if (!found)
    throw new Error(
      `No line for #${number}: ${JSON.stringify(result.rows.map((row) => row.number))}`
    );
  return found;
}

const openAt = (number: number, clock: string, sha: string | null): Snapshot => ({
  number,
  state: "open",
  updated: at(clock),
  head: sha,
});

const job = (
  number: number,
  id: string,
  label: string,
  outcome: string | null,
  revision: string,
  received: string,
  extra: Partial<Event> = {}
): Event => ({
  number,
  id: `job:${id}`,
  kind: "job",
  label,
  outcome,
  native: at(received) - 60_000,
  received: at(received),
  revision,
  runId: "500",
  attempt: 1,
  ...extra,
});

const decision = (
  number: number,
  review: string,
  label: string,
  outcome: string,
  revision: string | null,
  clock: string
): Event => ({
  number,
  id: `decision:${review}`,
  kind: "decision",
  label,
  outcome,
  native: at(clock),
  received: at(clock) + 5_000,
  revision,
});

test("a line's state is the GitHub state at the observation, and a missing state has a reason", async () => {
  await published(
    {
      credits: [
        { number: 4 },
        { number: 6 },
        { number: 8, terminal: "closed", terminalAt: at("14:00:00") },
      ],
      snapshots: [
        openAt(4, "08:00:00", head.four),
        { number: 4, state: "merged", updated: at("13:00:00"), head: head.four },
        openAt(8, "08:00:00", head.five),
      ],
    },
    async ({ lines }) => {
      const now = await lines({ issue: "DEMO-2" });
      expect(line(now, 4)).toMatchObject({ state: "merged", stateReason: null });
      // The Dispatch record of a close counts once the census reads it.
      expect(line(now, 8)).toMatchObject({ state: "closed", stateReason: null });
      expect(line(now, 6)).toMatchObject({
        state: null,
        stateReason: "No pull state record is saved at or before this time.",
        title: null,
        titleReason: "The saved pull request records hold no title.",
      });
      const before = await lines({ issue: "DEMO-2", observedAt: iso(at("12:00:00")) });
      expect(before.observedAt).toBe(iso(at("12:00:00")));
      expect(line(before, 4)).toMatchObject({ state: "open" });
      // None is open, so the lines come by repository and newest number.
      expect(now.rows.map(({ number }) => number)).toEqual([8, 6, 4]);
    }
  );
});

test("a line's head is the current head commit at the observation, shortened", async () => {
  await published(
    {
      credits: [{ number: 1 }, { number: 6 }],
      snapshots: [
        openAt(1, "08:00:00", older),
        openAt(1, "09:00:00", head.one),
        openAt(6, "08:00:00", null),
      ],
    },
    async ({ lines }) => {
      const now = await lines({ issue: "DEMO-2" });
      expect(line(now, 1).head).toEqual({
        sha: head.one,
        short: head.one.slice(0, 7),
        href: `https://github.com/${repo}/commit/${head.one}`,
      });
      expect(line(now, 1).headReason).toBeNull();
      const before = await lines({ issue: "DEMO-2", observedAt: iso(at("08:30:00")) });
      expect(line(before, 1).head?.sha).toBe(older);
      expect(line(now, 6)).toMatchObject({
        head: null,
        headReason: "The saved pull state records do not name the current head.",
      });
    }
  );
});

test("a line says when its records may be behind GitHub or were not read", async () => {
  await published(
    {
      credits: [{ number: 1 }, { number: 3 }, { number: 4 }, { number: 6 }],
      snapshots: [openAt(1, "08:00:00", head.one), openAt(4, "08:00:00", head.four)],
    },
    async ({ db, lines }) => {
      // The Pulls read keeps prepared rows per generation, so these land before the first read.
      db.run(`UPDATE pulls_pull SET loaded = 0 WHERE repo = '${repo}' AND number = 6`);
      db.run(
        `INSERT INTO pulls_behind (repo, number, changed_at) VALUES ('${repo}', 4, ${at("20:00:00")})`
      );
      const now = await lines({ issue: "DEMO-2", observedAt: iso(at("10:00:00")) });
      expect(line(now, 1).reason).toBeNull();
      // A pull request with no state record was still read: its state reason says what is missing.
      expect(line(now, 3)).toMatchObject({ state: null, reason: null });
      expect(line(now, 6).reason).toBe(
        "Activity has not read this pull request's GitHub records yet."
      );
      expect(line(now, 4).reason).toBe(
        "Its GitHub records changed after Activity last read them, so this line shows them as last read."
      );
    }
  );
});

test("checks pass on the head from the last successful result, and older commits do not count", async () => {
  await published(
    {
      credits: [{ number: 1 }],
      snapshots: [openAt(1, "09:00:00", head.one)],
      events: [
        job(1, "11", "build", "success", head.one, "10:00:00"),
        job(1, "12", "test", "success", head.one, "10:30:00"),
        job(1, "13", "lint", "failure", older, "10:40:00"),
      ],
    },
    async ({ lines }) => {
      expect(line(await lines({ issue: "DEMO-2" }), 1).checks).toEqual({
        verdict: "passing",
        failing: [],
        running: [],
        since: iso(at("10:30:00")),
        reason: null,
      });
      const early = line(await lines({ issue: "DEMO-2", observedAt: iso(at("10:15:00")) }), 1);
      expect(early.checks).toMatchObject({ verdict: "passing", since: iso(at("10:00:00")) });
    }
  );
});

test("checks fail on the head with the failing names, from the first failing result", async () => {
  await published(
    {
      credits: [{ number: 2 }],
      snapshots: [openAt(2, "09:00:00", head.two)],
      events: [
        job(2, "21", "lint", "success", head.two, "10:00:00"),
        job(2, "22", "test", "failure", head.two, "11:00:00"),
        job(2, "23", "types", "timed_out", head.two, "11:30:00", { runId: "501" }),
        job(2, "24", "build", "failure", older, "08:00:00"),
      ],
    },
    async ({ lines }) => {
      const checks = line(await lines({ issue: "DEMO-2" }), 2).checks;
      expect(checks.verdict).toBe("failing");
      expect(checks.since).toBe(iso(at("11:00:00")));
      expect(checks.failing).toEqual([
        {
          name: "test",
          outcome: "failure",
          href: `https://github.com/${repo}/actions/runs/500/job/22`,
        },
        {
          name: "types",
          outcome: "timed_out",
          href: `https://github.com/${repo}/actions/runs/501/job/23`,
        },
      ]);
    }
  );
});

test("a failure of an earlier attempt does not count once a later attempt of its run is visible", async () => {
  await published(
    {
      credits: [{ number: 5 }],
      snapshots: [openAt(5, "09:00:00", head.five)],
      events: [
        job(5, "51", "flaky", "failure", head.five, "10:00:00", { runId: "50", attempt: 1 }),
        {
          number: 5,
          id: "attempt:50:2",
          kind: "attempt",
          label: "CI",
          outcome: "success",
          native: at("10:10:00"),
          received: at("10:20:00"),
          revision: head.five,
          runId: "50",
          attempt: 2,
        },
        job(5, "52", "flaky", "success", head.five, "10:20:00", { runId: "50", attempt: 2 }),
      ],
    },
    async ({ lines }) => {
      expect(line(await lines({ issue: "DEMO-2" }), 5).checks).toMatchObject({
        verdict: "passing",
        since: iso(at("10:20:00")),
      });
      const between = line(await lines({ issue: "DEMO-2", observedAt: iso(at("10:05:00")) }), 5);
      expect(between.checks).toMatchObject({ verdict: "failing", since: iso(at("10:00:00")) });
    }
  );
});

test("checks run on the head from the first running check's start, with started checks of unrecorded state", async () => {
  await published(
    {
      credits: [{ number: 3 }],
      snapshots: [openAt(3, "09:00:00", head.three)],
      events: [
        job(3, "31", "build", "in_progress", head.three, "12:01:00", { native: at("12:00:00") }),
        {
          number: 3,
          id: "attempt:77:1",
          kind: "request",
          label: "deploy",
          outcome: "queued",
          native: at("12:10:00"),
          received: at("12:10:05"),
          revision: head.three,
          runId: "77",
          attempt: 1,
        },
        job(3, "32", "test", "success", head.three, "14:00:00", {
          runId: "78",
          native: at("11:30:00"),
          unknownFrom: at("11:30:00"),
        }),
      ],
    },
    async ({ lines }) => {
      const checks = line(
        await lines({ issue: "DEMO-2", observedAt: iso(at("13:00:00")) }),
        3
      ).checks;
      expect(checks.verdict).toBe("running");
      expect(checks.since).toBe(iso(at("11:30:00")));
      expect(checks.running.map(({ name }) => name).sort()).toEqual(["build", "deploy", "test"]);
      expect(checks.reason).toBe(
        "The store keeps only each check's newest status, so 1 started check has no state recorded at this time."
      );
    }
  );
});

test("with no check record on the head, the checks say none and why", async () => {
  await published(
    {
      credits: [{ number: 2 }, { number: 6 }],
      snapshots: [openAt(2, "09:00:00", head.two), openAt(6, "09:00:00", null)],
      events: [job(2, "24", "build", "success", older, "08:00:00")],
    },
    async ({ lines }) => {
      const now = await lines({ issue: "DEMO-2" });
      expect(line(now, 2).checks).toEqual({
        verdict: "none",
        failing: [],
        running: [],
        since: null,
        reason: "No check record names the current head.",
      });
      expect(line(now, 6).checks).toMatchObject({
        verdict: "none",
        reason:
          "The saved pull state records do not name the current head, so no check matches it.",
      });
    }
  );
});

test("an approval counts for the head only when it names the head, and a change request comes first", async () => {
  await published(
    {
      credits: [{ number: 1 }, { number: 2 }, { number: 3 }, { number: 5 }],
      snapshots: [
        openAt(1, "09:00:00", head.one),
        openAt(2, "09:00:00", head.two),
        openAt(3, "09:00:00", head.three),
        openAt(5, "09:00:00", head.five),
      ],
      events: [
        decision(1, "101", "alice", "approved", head.one, "11:00:00"),
        decision(2, "201", "bob", "approved", older, "09:30:00"),
        decision(3, "301", "carol", "changes_requested", head.three, "12:30:00"),
        decision(3, "302", "dave", "approved", head.three, "12:40:00"),
        decision(5, "501", "erin", "approved", head.five, "10:00:00"),
        {
          ...decision(5, "501", "erin", "dismissed", head.five, "10:30:00"),
          id: "dismissal:501",
          native: null,
        },
      ],
    },
    async ({ lines }) => {
      const now = await lines({ issue: "DEMO-2" });
      expect(line(now, 1).approval).toEqual({
        verdict: "approved",
        by: "alice",
        at: iso(at("11:00:00")),
        commit: head.one.slice(0, 7),
        href: `https://github.com/${repo}/pull/1#pullrequestreview-101`,
        reason: null,
      });
      expect(line(now, 2).approval).toMatchObject({
        verdict: "approved_older",
        by: "bob",
        at: iso(at("09:30:00")),
        commit: older.slice(0, 7),
      });
      expect(line(now, 3).approval).toMatchObject({
        verdict: "changes_requested",
        by: "carol",
        at: iso(at("12:30:00")),
      });
      expect(line(now, 5).approval).toEqual({
        verdict: "none",
        by: null,
        at: null,
        commit: null,
        href: null,
        reason:
          "The approval by erin was dismissed, and no other approval is in the saved review records.",
      });
      const beforeDismissal = await lines({ issue: "DEMO-2", observedAt: iso(at("10:15:00")) });
      expect(line(beforeDismissal, 5).approval).toMatchObject({ verdict: "approved", by: "erin" });
    }
  );
});

test("the merge queue waits after an enqueue with no enqueue time, and states every other case", async () => {
  await published(
    {
      credits: [{ number: 1 }, { number: 2 }, { number: 3 }, { number: 4 }, { number: 5 }],
      snapshots: [
        openAt(1, "09:00:00", head.one),
        {
          number: 1,
          id: "fact-q1",
          state: "open",
          updated: at("12:00:00") - 5_000,
          head: head.one,
        },
        openAt(2, "09:00:00", head.two),
        openAt(3, "09:00:00", head.three),
        { number: 4, state: "merged", updated: at("13:00:00"), head: head.four },
        openAt(5, "09:00:00", head.five),
      ],
      queue: [
        { number: 1, id: "fact-q1", action: "enqueued", received: at("12:00:00") },
        {
          number: 2,
          id: "fact-q2",
          action: "dequeued",
          reason: "CI_FAILURE",
          received: at("11:05:00"),
        },
        { number: 4, id: "fact-q4", action: "enqueued", received: at("12:30:00") },
        { number: 5, id: "fact-q5", action: "auto_merge_enabled", received: at("10:00:00") },
      ],
    },
    async ({ lines }) => {
      const now = await lines({ issue: "DEMO-2" });
      expect(line(now, 1).queue).toEqual({
        state: "waiting",
        action: "enqueued",
        detail: null,
        since: null,
        sinceReason:
          "GitHub's queue record does not give the time the pull request entered the queue.",
        recordedAt: iso(at("12:00:00")),
        reason: null,
      });
      expect(line(now, 2).queue).toMatchObject({
        state: "not_waiting",
        action: "dequeued",
        detail: "CI_FAILURE",
        recordedAt: iso(at("11:05:00")),
      });
      expect(line(now, 3).queue).toMatchObject({
        state: "no_record",
        action: null,
        recordedAt: null,
        reason: "The saved records hold no merge queue or auto-merge action for this pull request.",
      });
      expect(line(now, 4).queue).toMatchObject({
        state: "not_waiting",
        reason: "The pull request is merged.",
      });
      expect(line(now, 5).queue).toMatchObject({
        state: "auto_merge",
        action: "auto_merge_enabled",
      });
      const before = await lines({ issue: "DEMO-2", observedAt: iso(at("11:00:00")) });
      expect(line(before, 1).queue).toMatchObject({ state: "no_record" });
    }
  );
});

test("a session lists the pull requests credited to the issues it claimed, from the saved claims", async () => {
  await published(
    {
      credits: [
        { number: 1 },
        { number: 7, issue: "OTHER-7", project: "OTHER" },
        { number: 9, issue: "DEMO-1" },
      ],
      snapshots: [
        openAt(1, "09:00:00", head.one),
        openAt(7, "09:00:00", head.two),
        openAt(9, "09:00:00", head.three),
      ],
      claims: [
        { issueKey: "DEMO-2", sessionId: "session-a", at: at("07:00:00") },
        { issueKey: "OTHER-7", sessionId: "session-a", at: at("09:00:00") },
        { issueKey: "DEMO-1", sessionId: "session-b", at: at("08:00:00") },
      ],
    },
    async ({ db, lines }) => {
      const now = await lines({ session: "session-a" });
      expect(now.target).toEqual({
        kind: "session",
        session: "session-a",
        claims: [
          { issue: "DEMO-2", at: iso(at("07:00:00")) },
          { issue: "OTHER-7", at: iso(at("09:00:00")) },
        ],
      });
      expect(now.rule).toBe(
        "No saved record names the session that opened or pushed a pull request, so this list holds the pull requests Dispatch credits to the issues this session claimed, also issues outside the selected scope. The GitHub merge queue field reads GitHub's merge queue and auto-merge only, not a merge bot's queue."
      );
      expect(now.rows.map(({ number, issues }) => [number, issues])).toEqual([
        [7, ["OTHER-7"]],
        [1, ["DEMO-2"]],
      ]);
      const before = await lines({ session: "session-a", observedAt: iso(at("08:30:00")) });
      expect(before.rows.map(({ number }) => number)).toEqual([1]);
      const none = await lines({ session: "session-none" });
      expect(none.rows).toEqual([]);
      expect(none.notes).toEqual([
        "The saved Dispatch claims hold no claim by this session at or before this time.",
      ]);
      db.run(
        "INSERT INTO issue_timeline_project_holds (project, withdrawal, active) VALUES ('OTHER', 'w1', 1)"
      );
      const held = await lines({ session: "session-a" });
      expect(held.rows.map(({ number }) => number)).toEqual([1]);
      expect(held.target).toMatchObject({ claims: [{ issue: "DEMO-2" }] });
    }
  );
});

test("an issue lists only the pull requests credited to that issue, not to its children or others", async () => {
  await published(
    {
      credits: [
        { number: 1 },
        { number: 7, issue: "OTHER-7", project: "OTHER" },
        { number: 9, issue: "DEMO-1" },
      ],
      snapshots: [
        openAt(1, "09:00:00", head.one),
        openAt(7, "09:00:00", head.two),
        openAt(9, "09:00:00", head.three),
      ],
    },
    async ({ lines }) => {
      expect(
        (await lines({ issue: "DEMO-1" })).rows.map(({ number, issues }) => [number, issues])
      ).toEqual([[9, ["DEMO-1"]]]);
      expect((await lines({ issue: "DEMO-2" })).rows.map(({ number }) => number)).toEqual([1]);
    }
  );
});

test("an issue outside the selected scope is refused, and one target is required", async () => {
  await published(
    { credits: [{ number: 7, issue: "OTHER-7", project: "OTHER" }] },
    async ({ get }) => {
      const outside = await get({ issue: "OTHER-7" });
      expect(outside.status).toBe(404);
      expect(await outside.json()).toMatchObject({ error: { code: "issue_not_in_scope" } });
      expect((await get({ issue: "OTHER-7", root: "OTHER-7" })).status).toBe(200);
      expect((await get({})).status).toBe(400);
      expect((await get({ issue: "DEMO-2", session: "session-a" })).status).toBe(400);
    }
  );
});

test("only the newest run of each check name counts on the head, so a run that a newer one cancelled does not fail it", async () => {
  await published(
    {
      credits: [{ number: 11 }, { number: 12 }],
      snapshots: [openAt(11, "09:00:00", head.one), openAt(12, "09:00:00", head.two)],
      events: [
        job(11, "600", "build", "cancelled", head.one, "10:00:00", { runId: "600" }),
        job(11, "601", "build", "success", head.one, "10:30:00", { runId: "601" }),
        job(12, "700", "build", "success", head.two, "10:00:00", { runId: "700" }),
        job(12, "701", "build", "failure", head.two, "10:30:00", { runId: "701" }),
      ],
    },
    async ({ lines }) => {
      const now = await lines({ issue: "DEMO-2" });
      expect(line(now, 11).checks).toMatchObject({
        verdict: "passing",
        failing: [],
        since: iso(at("10:30:00")),
      });
      expect(line(now, 12).checks).toMatchObject({
        verdict: "failing",
        failing: [{ name: "build", outcome: "failure" }],
        since: iso(at("10:30:00")),
      });
      const between = await lines({ issue: "DEMO-2", observedAt: iso(at("10:15:00")) });
      expect(line(between, 11).checks).toMatchObject({
        verdict: "failing",
        failing: [{ name: "build", outcome: "cancelled" }],
      });
      expect(line(between, 12).checks).toMatchObject({ verdict: "passing" });
    }
  );
});

test("a check with no job record is named in the reason and does not count as running, failing or passing", async () => {
  const unresolved = (number: number, label: string, outcome: string | null): Event => ({
    number,
    id: `check:${number}${label.length}`,
    kind: "unresolved",
    label,
    outcome,
    native: null,
    received: at("10:01:00"),
    revision: number === 13 ? head.three : head.four,
  });
  await published(
    {
      credits: [{ number: 13 }, { number: 14 }],
      snapshots: [openAt(13, "09:00:00", head.three), openAt(14, "09:00:00", head.four)],
      events: [
        job(13, "800", "build", "success", head.three, "10:00:00", { runId: "800" }),
        unresolved(13, "CodeQL", null),
        unresolved(13, "Lint", "failure"),
        unresolved(14, "CodeQL", null),
      ],
    },
    async ({ lines }) => {
      const now = await lines({ issue: "DEMO-2" });
      const passing = line(now, 13).checks;
      expect(passing).toMatchObject({ verdict: "passing", failing: [], running: [] });
      expect(passing.since).toBe(iso(at("10:00:00")));
      expect(passing.reason).toContain(
        "CodeQL, Lint: Activity has only the first record of these checks and no job record, so their current result is not recorded and does not count here."
      );
      expect(line(now, 14).checks).toMatchObject({
        verdict: "none",
        running: [],
        since: null,
        reason:
          "No job or workflow record names the current head. CodeQL: Activity has only the first record of this check and no job record, so its current result is not recorded and does not count here.",
      });
    }
  );
});

test("a workflow attempt stands for its jobs only while none of them is recorded", async () => {
  await published(
    {
      credits: [{ number: 15 }],
      snapshots: [openAt(15, "09:00:00", head.five)],
      events: [
        {
          number: 15,
          id: "attempt:90:1",
          kind: "attempt",
          label: "CI",
          outcome: "failure",
          native: at("09:50:00"),
          received: at("10:00:00"),
          revision: head.five,
          runId: "90",
          attempt: 1,
        },
        job(15, "901", "unit", "success", head.five, "10:05:00", { runId: "90" }),
      ],
    },
    async ({ lines }) => {
      const before = await lines({ issue: "DEMO-2", observedAt: iso(at("10:02:00")) });
      expect(line(before, 15).checks).toMatchObject({
        verdict: "failing",
        failing: [{ name: "CI", outcome: "failure" }],
      });
      expect(line(await lines({ issue: "DEMO-2" }), 15).checks).toMatchObject({
        verdict: "passing",
        failing: [],
      });
    }
  );
});

test("a dismissed approval is named in the reason, and the newest queue record decides the queue", async () => {
  await published(
    {
      credits: [{ number: 16 }],
      snapshots: [openAt(16, "09:00:00", head.one)],
      events: [
        decision(16, "61", "sample-reviewer", "approved", head.one, "10:00:00"),
        {
          ...decision(16, "61", "sample-reviewer", "dismissed", head.one, "10:30:00"),
          id: "dismissal:61",
        },
      ],
      queue: [
        { number: 16, id: "q1", action: "enqueued", received: at("11:00:00") },
        { number: 16, id: "q2", action: "dequeued", received: at("12:00:00") },
      ],
    },
    async ({ lines }) => {
      const pull = line(await lines({ issue: "DEMO-2" }), 16);
      expect(pull.approval).toMatchObject({
        verdict: "none",
        reason:
          "The approval by sample-reviewer was dismissed, and no other approval is in the saved review records.",
      });
      expect(pull.queue).toMatchObject({ action: "dequeued", state: "not_waiting" });
      const queued = line(await lines({ issue: "DEMO-2", observedAt: iso(at("11:30:00")) }), 16);
      expect(queued.queue).toMatchObject({ action: "enqueued", state: "waiting" });
    }
  );
});

test("a credit to an issue of a held project is withheld even when the credit names another project", async () => {
  await published(
    {
      credits: [{ number: 17 }, { number: 17, issue: "OTHER-7", project: "DEMO" }],
      snapshots: [openAt(17, "09:00:00", head.two)],
    },
    async ({ db, lines }) => {
      expect(line(await lines({ issue: "DEMO-2" }), 17).issues).toEqual(["DEMO-2", "OTHER-7"]);
      db.run(
        "INSERT INTO issue_timeline_project_holds (project, withdrawal, active) VALUES ('OTHER', 'w1', 1)"
      );
      expect(line(await lines({ issue: "DEMO-2" }), 17).issues).toEqual(["DEMO-2"]);
    }
  );
});

test("a second page continues the lines after the cursor without losing or repeating one", async () => {
  const numbers = Array.from({ length: 53 }, (_, i) => 100 + i);
  await published(
    {
      credits: numbers.map((number) => ({ number })),
      snapshots: numbers.map((number) => openAt(number, "09:00:00", head.three)),
    },
    async ({ get, lines }) => {
      const first = await lines({ issue: "DEMO-2" });
      expect(first.rows).toHaveLength(50);
      const cursor = first.next ?? expect.unreachable();
      const second = await lines({ issue: "DEMO-2", cursor });
      expect(second.next).toBeNull();
      const seen = [...first.rows, ...second.rows].map(({ number }) => number);
      expect(new Set(seen).size).toBe(numbers.length);
      expect(seen.toSorted((a, b) => a - b)).toEqual(numbers);
      expect((await get({ issue: "DEMO-1", cursor })).status).toBe(400);
    }
  );
});
