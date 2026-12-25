import type { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { errorSchema, pageSize, type Selection } from "../../../../shared/contract";
import { createHandler } from "../../../http";
import { openModel, type RefreshStep, type SurfacePreparation } from "../../../model";
import { withSelection } from "../../../selection";
import type { StoreReader } from "../../../sources/store";
import type { ReadCut } from "../../../sources/types";
import type { OpenPull } from "../../pulls/holds";
import { workMigrations } from "../work";
import { type Checkin, type CheckinInput, checkinPageSchema, checkinSchema } from "./contract";
import {
  checkinMigrations,
  checkinRefresh,
  checkinRoutes,
  type PullHoldsReader,
  readCheckin,
} from "./index";
import { dispatchLink } from "./links";
import { holdReasons } from "./pulls";
import { checkinHistorySql, checkinWindowSql, windowKinds, windowSliceMs } from "./storage";

async function prepared(
  step: RefreshStep,
  cut: ReadCut,
  db: Database,
  last: SurfacePreparation | null = null,
  timeoutMs = 5_000
) {
  const result = await step.prepare(cut, AbortSignal.timeout(timeoutMs), {
    db,
    last,
    budgetEndsAt: Date.now() + timeoutMs,
  });
  return typeof result === "function" ? result : result.write;
}

const kept = (observedAt: number): SurfacePreparation => ({
  generation: "first",
  observedAt,
  completeFrom: null,
  failedAt: null,
  reason: null,
});

const epoch = Date.parse("2026-12-23T00:00:00Z");
const iso = (offset: number) => new Date(epoch + offset).toISOString();
const bounds = { from: iso(0), to: iso(200) };
const selection: Selection = {
  scope: { kind: "roots", roots: ["VLX-5003", "VLX-5011"] },
  window: bounds,
};
const caller = "reader@example.org";
const origin = "https://dispatch.example.org";
const cut = { from: epoch, to: epoch + 200, observedAt: epoch + 300 };
const directory = temporaryDirectories("activity-checkin", {
  root: memoryRoot({ need: 16 * 1024 * 1024 }),
});
type Payload = {
  id?: string;
  slug?: string;
  body?: string;
  question?: string;
  title?: string;
  name?: string;
  state?: string;
  status?: string;
  repo?: string;
  number?: number;
  to?: string;
  askId?: string;
};

const dispatch = (
  id: string,
  type: string,
  n: number,
  payload: Payload,
  options: { issueKey?: string; observed?: number; actor?: string; actorKind?: string } = {}
) => ({
  id,
  kind: type,
  issueKey: options.issueKey ?? "VLX-5003",
  at: epoch + n,
  observedAt: epoch + (options.observed ?? n + 1),
  actor: options.actor ?? "session-1",
  actorKind: options.actorKind ?? "session",
  object: payload.id ?? payload.slug ?? "",
  text: payload.body ?? payload.question ?? payload.title ?? payload.name ?? "",
  version: 0,
  state: (type.startsWith("ask.") ? payload.state : payload.status) ?? "",
  repo: payload.repo ?? "",
  number: payload.number ?? 0,
  credit: payload.to ?? "",
  commit: "",
  nativeAt: "",
  askId: payload.askId ?? "",
});

type SourceRow = ReturnType<typeof dispatch>;

function sourceReader(dispatchRows: SourceRow[], reads: string[] = []) {
  const store: StoreReader = async function* (sql, params, decode) {
    if (sql !== checkinHistorySql && sql !== checkinWindowSql)
      throw new Error("Unrecognized check-in source query.");
    const windowed = sql === checkinWindowSql;
    reads.push(windowed ? `window ${params.sliceFrom}-${params.sliceTo}` : "history");
    for (const row of dispatchRows) {
      if ((windowKinds as readonly string[]).includes(row.kind) !== windowed) continue;
      if (row.observedAt < Number(params.lower) || row.observedAt >= Number(params.observedAt))
        continue;
      if (windowed && (row.at < Number(params.sliceFrom) || row.at >= Number(params.sliceTo)))
        continue;
      yield decode(row);
    }
  };
  return store;
}

const noPulls: PullHoldsReader = () => ({
  open: { rows: [], next: null, total: 0, held: 0, unknown: 0 },
  merged: { rows: [], next: null, total: 0 },
  coverage: [],
});

async function fixture(dispatchRows: SourceRow[], pulls: PullHoldsReader = noPulls) {
  const model = openModel(":memory:", [...checkinMigrations, ...workMigrations]);
  const { db } = model;
  db.query(
    `UPDATE generation SET id = 'first', start_at = ?, end_at = ?, observed_at = ?, published_at = ?,
      session_spans_generation_id = 'first'`
  ).run(cut.from, cut.to, cut.observedAt, cut.observedAt);
  db.run(`INSERT INTO issues (issue_key, project, title, status) VALUES
    ('VLX-5003', 'VLX', 'Root A', 'todo'), ('VLX-5011', 'VLX', 'Root B', 'todo'),
    ('VLX-5500', 'VLX', 'Outside', 'todo')`);
  const started = performance.now();
  for (const step of checkinRefresh(sourceReader(dispatchRows))) {
    const write = await prepared(step, { ...cut, previous: null }, db);
    write(db, "first");
  }
  for (const surface of ["overview", "pulls"])
    db.run("INSERT INTO surface_preparations VALUES (?, 'first', ?, NULL, NULL, NULL)", [
      surface,
      cut.observedAt,
    ]);
  const refreshMs = performance.now() - started;
  const handle = createHandler(checkinRoutes({ model, dispatchOrigin: origin, pulls }));
  return {
    db,
    refreshMs,
    close: () => model.close(),
    read: (options: Partial<CheckinInput> = {}, chosen: Selection = selection) =>
      withSelection(model, chosen, (read) =>
        readCheckin(
          db,
          read,
          { caller, window: chosen.window, dispatchOrigin: origin, ...options },
          pulls
        )
      ),
    get: (route: "" | "/page", params: URLSearchParams) =>
      handle(
        new Request(`http://localhost/api/overview/checkin${route}?${params}`, {
          headers: { "Tailscale-User-Login": caller },
        })
      ),
  };
}

async function failure(response: Response) {
  return { status: response.status, code: errorSchema.parse(await response.json()).error.code };
}

const changeIds = (checkin: Pick<Checkin, "changes">) =>
  checkin.changes.rows.map((row) => row.commentId ?? row.kind);

test("one Dispatch link builder links an issue, and one of its objects only by a usable id, on the web origin or as a dispatch link", () => {
  const comment = new URL(dispatchLink(origin, "VLX-5003", "comment", "a/b c"));
  expect(comment.origin).toBe(origin);
  expect(comment.pathname.split("/").map(decodeURIComponent)).toEqual([
    "",
    "issues",
    "VLX-5003",
    "comments",
    "a/b c",
  ]);
  expect(new URL(dispatchLink(origin, "VLX-5003")).pathname).toBe("/issues/VLX-5003");
  expect(dispatchLink(origin, "VLX-5003", "comment", "..")).toBe(dispatchLink(origin, "VLX-5003"));
  const fallback = new URL(dispatchLink("javascript:alert(1)", "VLX-5003", "ask", "ask-1"));
  expect(fallback.protocol).toBe("dispatch:");
  expect(fallback.href).toBe(dispatchLink(undefined, "VLX-5003", "ask", "ask-1"));
  expect(fallback.href).toContain("VLX-5003");
  expect(fallback.href).toContain("ask-1");
});

test("check-in uses the scoped author's last surviving comment, separates bounded events, old summaries and requests, and leaves out questions still waiting in an inbox", async () => {
  const full =
    "Report with  two spaces.\n\nDecisions requested:\n1. **A:** Keep the rule?\n2. **B:** Choose the issuer?\n\nEnd unchanged.\n";
  const f = await fixture([
    dispatch("1", "comment.created", 8, { id: "old", body: "Status update: Previous summary" }),
    dispatch(
      "2",
      "comment.created",
      10,
      { id: "checkpoint", body: "My checkpoint" },
      { actor: caller, actorKind: "user" }
    ),
    dispatch(
      "3",
      "comment.created",
      11,
      { id: "deleted", body: "Not surviving" },
      { actor: caller, actorKind: "user" }
    ),
    dispatch("4", "comment.deleted", 12, { id: "deleted" }),
    dispatch("5", "comment.created", 23, { id: "report", body: full }),
    dispatch("6", "comment.created", 24, { id: "plain", body: "A normal comment" }),
    dispatch("7", "comment.edited", 25, { id: "checkpoint", body: "Edited later" }),
    dispatch("8", "ask.opened", 5, { id: "old-ask", state: "open", question: "Still open" }),
    dispatch("9", "ask.opened", 6, {
      id: "settled",
      state: "open",
      question: "This formal ask is unrelated",
    }),
    dispatch("10", "ask.resolved", 20, { id: "settled", state: "resolved" }),
    dispatch(
      "11",
      "comment.created",
      26,
      { id: "lagged", body: "Not observed" },
      { observed: 250 }
    ),
    dispatch(
      "12",
      "comment.created",
      27,
      { id: "outside", body: "Outside the roots" },
      { actor: caller, actorKind: "user", issueKey: "VLX-5500" }
    ),
    dispatch("13", "comment.created", 201, { id: "future", body: "After the event cutoff" }),
    dispatch("14", "issue.created", 0, { title: "Root A", status: "todo" }),
    dispatch("15", "issue.updated", 30, { status: "todo" }),
    dispatch("16", "issue.updated", 31, { status: "done" }),
    dispatch("17", "ask.opened", 21, { id: "waiting", state: "open", question: "Pick a date?" }),
    dispatch("18", "ask.opened", 22, { id: "answered", state: "open", question: "Ship it?" }),
    dispatch("19", "ask.answered", 28, { id: "answered", state: "answered" }),
  ]);
  try {
    const section = f.read({ observedAt: epoch + 100 });
    expect(section.checkpoint).toEqual({
      kind: "comment",
      at: iso(10),
      comment: {
        id: "checkpoint",
        issueKey: "VLX-5003",
        href: dispatchLink(origin, "VLX-5003", "comment", "checkpoint"),
      },
    });
    expect(section.changes.rows.map((row) => row.id)).toEqual([
      "dispatch:3",
      "dispatch:4",
      "dispatch:10",
      "dispatch:18",
      "dispatch:5",
      "dispatch:6",
      "dispatch:7",
      "dispatch:19",
      "dispatch:15",
      "dispatch:16",
    ]);
    expect(section.changes.rows.find((row) => row.commentId === "report")?.text).toBe(full);
    expect(section.changes.rows.at(-1)).toMatchObject({ previousStatus: "todo", status: "done" });
    expect(section.doneByIssue?.rows.map(({ key, done }) => [key, done])).toEqual([
      ["VLX-5003", true],
    ]);
    expect(section.counts).toMatchObject({
      changes: 10,
      comments: 3,
      stateChanges: 1,
      finished: 1,
      summaries: 1,
      decisions: 1,
    });
    expect(section.summaries.rows.map((row) => row.id)).toEqual(["old"]);
    expect(section.decisions.rows[0]).toMatchObject({
      id: "report",
      text: full,
      requests: ["1. **A:** Keep the rule?", "2. **B:** Choose the issuer?"],
    });
    expect(
      f
        .read({ since: iso(23), observedAt: epoch + 250 })
        .changes.rows.some((row) => row.commentId === "lagged")
    ).toBe(false);
    expect(
      f
        .read({ since: iso(23), observedAt: epoch + 251 })
        .changes.rows.some((row) => row.commentId === "lagged")
    ).toBe(true);
    expect(f.read({ caller: "someone-else@example.org" }).checkpoint).toEqual({
      kind: "window_start",
      at: iso(0),
      comment: null,
    });
    expect(
      f.read({ since: iso(23) }, { ...selection, scope: { kind: "roots", roots: ["DEMO-999"] } })
        .counts?.changes
    ).toBe(0);
  } finally {
    f.close();
  }
});

test("a comment in the thread of an ask that is open at the cut stays out of Changes, Decisions in comments and Earlier summaries", async () => {
  const request = "Decisions requested:\n1. Keep the pool at four?";
  const f = await fixture([
    dispatch("1", "comment.created", 1, { id: "plain-summary", body: "Status update: plain" }),
    dispatch("2", "ask.opened", 2, { id: "early", state: "open", question: "Which pool?" }),
    dispatch("3", "comment.created", 3, {
      id: "thread-summary",
      body: "Status update: in the thread",
      askId: "early",
    }),
    dispatch("4", "ask.opened", 12, { id: "late", state: "open", question: "How many?" }),
    dispatch("5", "comment.created", 15, { id: "reply", body: "Four will do.", askId: "late" }),
    dispatch("6", "comment.created", 16, { id: "thread-decision", body: request, askId: "late" }),
    dispatch("7", "comment.edited", 17, { id: "reply", body: "Four.", askId: "late" }),
    dispatch("8", "comment.created", 18, { id: "unthreaded", body: "Not in a thread" }),
    dispatch("9", "ask.answered", 40, { id: "late", state: "answered" }),
  ]);
  try {
    const lists = (checkin: Checkin) => ({
      changes: changeIds(checkin),
      decisions: checkin.decisions.rows.map((row) => row.id),
      summaries: checkin.summaries.rows.map((row) => row.id),
      counts: checkin.counts && {
        changes: checkin.counts.changes,
        decisions: checkin.counts.decisions,
        summaries: checkin.counts.summaries,
      },
    });
    const beforeAnswer = { ...selection, window: { from: iso(0), to: iso(30) } };
    expect(lists(f.read({ since: iso(10) }, beforeAnswer))).toEqual({
      changes: ["unthreaded"],
      decisions: [],
      summaries: ["plain-summary"],
      counts: { changes: 1, decisions: 0, summaries: 1 },
    });
    expect(lists(f.read({ since: iso(10), observedAt: epoch + 40 }))).toEqual({
      changes: ["unthreaded"],
      decisions: [],
      summaries: ["plain-summary"],
      counts: { changes: 1, decisions: 0, summaries: 1 },
    });
    expect(lists(f.read({ since: iso(10) }))).toEqual({
      changes: ["ask.opened", "reply", "thread-decision", "reply", "unthreaded", "ask.answered"],
      decisions: ["thread-decision"],
      summaries: ["plain-summary"],
      counts: { changes: 6, decisions: 1, summaries: 1 },
    });
  } finally {
    f.close();
  }
});

test("an explicit checkpoint replaces the reader's last comment, and every list starts strictly after it", async () => {
  const calls: Parameters<PullHoldsReader>[2][] = [];
  const pulls: PullHoldsReader = (db, read, options) => {
    calls.push(options);
    return noPulls(db, read, options);
  };
  const f = await fixture(
    [
      dispatch(
        "1",
        "comment.created",
        10,
        { id: "mine", body: "My checkpoint" },
        { actor: caller, actorKind: "user" }
      ),
      dispatch("2", "comment.created", 15, { id: "between", body: "After my comment" }),
      dispatch("3", "comment.created", 20, { id: "at", body: "At the checkpoint" }),
      dispatch("4", "comment.created", 25, { id: "after", body: "After the checkpoint" }),
    ],
    pulls
  );
  try {
    const fallback = f.read();
    expect(fallback.checkpoint).toMatchObject({ kind: "comment", at: iso(10) });
    expect(changeIds(fallback)).toEqual(["between", "at", "after"]);
    const explicit = f.read({ since: iso(20) });
    expect(explicit.checkpoint).toEqual({ kind: "explicit", at: iso(20), comment: null });
    expect(changeIds(explicit)).toEqual(["after"]);
    expect(explicit.counts?.changes).toBe(1);
    expect(calls.at(-1)?.since).toBe(epoch + 21);
  } finally {
    f.close();
  }
});

test("a change page continues once, and a continuation repeats the first page's checks and refuses another generation, selection, section or observation time", async () => {
  const total = pageSize + 7;
  const f = await fixture(
    Array.from({ length: total }, (_, i) =>
      dispatch(String(i + 1), "comment.created", 20, { id: `comment-${i}`, body: `Comment ${i}` })
    )
  );
  try {
    const base = {
      root: "VLX-5003",
      related: "VLX-5011",
      ...bounds,
      since: iso(10),
      observedAt: iso(250),
    };
    const firstPage = (changes: Record<string, string> = {}) =>
      f.get("", new URLSearchParams({ ...base, ...changes }));
    const response = await firstPage();
    expect(response.status).toBe(200);
    const first = checkinSchema.parse(await response.json());
    expect(first.counts?.changes).toBe(total);
    expect(first.changes.rows).toHaveLength(pageSize);
    const cursor = first.changes.next ?? expect.unreachable();
    const next = (changes: Record<string, string | null> = {}) => {
      const params = new URLSearchParams({ ...base, section: "changes", cursor });
      for (const [name, value] of Object.entries(changes))
        if (value === null) params.delete(name);
        else params.set(name, value);
      return f.get("/page", params);
    };
    const continued = await next();
    expect(continued.status).toBe(200);
    const second = checkinPageSchema.parse(await continued.json());
    if (second.section !== "changes") expect.unreachable();
    expect(second.claims).toEqual({ records: first.claims.records });
    expect(first.claims.records.state).toBe("complete");
    expect(second.page.next).toBeNull();
    expect(
      new Set([...first.changes.rows, ...second.page.rows].map((row) => row.commentId)).size
    ).toBe(total);
    const invalidCursor = { status: 400, code: "invalid_cursor" };
    expect(await failure(await next({ cursor: "not-a-cursor" }))).toEqual(invalidCursor);
    expect(await failure(await next({ since: iso(11) }))).toEqual(invalidCursor);
    expect(await failure(await next({ section: "decisions" }))).toEqual(invalidCursor);
    expect(await failure(await next({ observedAt: iso(240) }))).toEqual(invalidCursor);
    expect(await failure(await next({ observedAt: null }))).toEqual(invalidCursor);
    expect(await failure(await next({ related: null }))).toEqual(invalidCursor);
    expect(await failure(await next({ from: null, to: null, hours: "24" }))).toEqual(invalidCursor);
    const notReady = { status: 409, code: "observation_not_ready" };
    expect(await failure(await firstPage({ observedAt: iso(301) }))).toEqual(notReady);
    expect(await failure(await next({ observedAt: iso(301) }))).toEqual(notReady);
    const atEnd = { status: 400, code: "invalid_checkpoint" };
    expect(await failure(await firstPage({ since: iso(200) }))).toEqual(atEnd);
    expect(await failure(await next({ since: iso(200) }))).toEqual(atEnd);
    f.db.run("DELETE FROM surface_preparations WHERE surface = 'overview'");
    const unprepared = checkinPageSchema.parse(await (await next()).json());
    if (unprepared.section !== "changes") expect.unreachable();
    expect(unprepared.claims.records.state).toBe("unknown");
    expect(unprepared.page.rows).toEqual([]);
    f.db.run("UPDATE generation SET id = 'second'");
    expect(await failure(await next())).toEqual({ status: 409, code: "stale_generation" });
  } finally {
    f.close();
  }
});

test("an experiment selection has no issue-record figures, says why for each, and keeps each agent host's read time", async () => {
  const f = await fixture([
    dispatch("1", "comment.created", 20, { id: "issue-comment", body: "On an issue" }),
  ]);
  try {
    f.db
      .query(
        "INSERT INTO coverage (source, host, through, state, detail, complete_through) VALUES ('transcripts', 'farm-1', ?, 'complete', NULL, ?)"
      )
      .run(epoch + 150, epoch + 150);
    const params = new URLSearchParams({ experiment: "case-one", ...bounds });
    const response = await f.get("", params);
    expect(response.status).toBe(200);
    const checkin = checkinSchema.parse(await response.json());
    expect(checkin.checkpoint.kind).toBe("window_start");
    expect(checkin.counts).toBeNull();
    expect(checkin.pullCounts).toBeNull();
    for (const figure of ["merged", "finished", "openPulls", "records", "checkpoint"] as const)
      expect([figure, checkin.claims[figure].state]).toEqual([figure, "unknown"]);
    expect(changeIds(checkin)).toEqual([]);
    expect(checkin.coverage).toContainEqual(
      expect.objectContaining({ source: "transcripts", host: "farm-1", through: iso(150) })
    );
    params.set("section", "changes");
    params.set("cursor", "not-a-cursor");
    expect(await failure(await f.get("/page", params))).toEqual({
      status: 400,
      code: "invalid_cursor",
    });
  } finally {
    f.close();
  }
});

test("each open pull request keeps its own hold record, else the link to its issue's first open prerequisite, else no recorded reason; a merge keeps the credit it had when it merged", async () => {
  const calls: Parameters<PullHoldsReader>[2][] = [];
  const pull = (number: number, issueKey: string) => ({
    repo: "example/one",
    number,
    title: `Change ${number}`,
    decision: null,
    draft: false,
    issueKeys: [issueKey],
    updatedAt: iso(40),
    url: `https://github.com/example/one/pull/${number}`,
    hold: null,
  });
  const review = {
    kind: "review" as const,
    label: "Changes requested by reviewer-a",
    outcome: "changes_requested",
    at: iso(40),
    receivedAt: iso(41),
    url: "https://github.com/example/one/pull/1#pullrequestreview-9",
  };
  const pulls: PullHoldsReader = (_db, _read, options) => {
    calls.push(options);
    const open = [
      { ...pull(1, "VLX-5011"), hold: review },
      pull(2, "VLX-5011"),
      pull(3, "VLX-5003"),
      pull(5, "VLX-5012"),
      pull(6, "VLX-5013"),
      pull(7, "VLX-5014"),
    ];
    return {
      open: { rows: open, next: null, total: open.length, held: 1, unknown: 3 },
      merged: {
        rows: [
          {
            repo: "example/one",
            number: 4,
            title: "Change 4",
            issueKeys: ["VLX-5011"],
            mergedAt: iso(50),
            url: "https://github.com/example/one/pull/4",
          },
        ],
        next: null,
        total: 1,
      },
      coverage: [],
    };
  };
  const credit = (id: string, n: number, to: string, observed = n + 1) =>
    dispatch(
      id,
      "issue.pull_request_attribution_changed",
      n,
      { repo: "example/one", number: 4, to },
      { observed }
    );
  const f = await fixture(
    [credit("1", 45, "VLX-5003"), credit("2", 48, "VLX-5500", 260), credit("3", 55, "VLX-5011")],
    pulls
  );
  try {
    const snapshot = f.db.query(`INSERT INTO overview_work_snapshot
      (issue_key, at, event_id, observed_at, title, status, owner, state, created, ancestors, kind)
      VALUES (?, ?, ?, ?, ?, ?, NULL, ?, 1, '[]', NULL)`);
    const edge = f.db.query(
      "INSERT INTO overview_work_edge (issue_key, at, event_id, observed_at, blocker) VALUES (?, ?, ?, ?, ?)"
    );
    let event = 0;
    const waiting = (
      key: string,
      at: number,
      observed: number,
      title: string,
      blockers: string[]
    ) => {
      event += 1;
      snapshot.run(key, epoch + at, event, epoch + observed, title, "todo", "open");
      for (const blocker of blockers) edge.run(key, epoch + at, event, epoch + observed, blocker);
    };
    const blocker = (key: string, status: string, state: string) => {
      event += 1;
      snapshot.run(key, epoch + 1, event, epoch + 2, key, status, state);
    };
    blocker("VLX-5600", "todo", "open");
    blocker("VLX-5601", "in_progress", "open");
    blocker("VLX-5602", "done", "done");
    blocker("VLX-5603", "todo", "open");
    const fourBlockers = ["VLX-5600", "VLX-5601", "VLX-5602", "VLX-5603"];
    waiting("VLX-5011", 5, 6, "Root B", fourBlockers);
    waiting("VLX-5011", 7, 8, "Root B renamed", fourBlockers);
    waiting("VLX-5003", 9, 10, "Root A", ["VLX-5600", "VLX-5601"]);
    waiting("VLX-5013", 250, 251, "Linked after the cutoff", ["VLX-5600"]);
    waiting("VLX-5014", 50, 260, "Received late", ["VLX-5600"]);

    const holds = (checkin: Checkin) =>
      new Map(
        (checkin.notMerged?.groups ?? []).flatMap(({ rows }) =>
          rows.map(({ number, hold }) => [number, hold] as const)
        )
      );
    const atCut = checkinSchema.parse(f.read({ since: iso(30) }));
    const all = Number.MAX_SAFE_INTEGER;
    expect(calls).toEqual([{ observedAt: cut.observedAt, since: epoch + 31, limit: all }]);
    expect(atCut.pullCounts).toEqual({ open: 6, merged: 1, unknown: 3 });
    for (const figure of ["merged", "openPulls", "doneThrough", "notMergedThrough"] as const) {
      expect([figure, atCut.claims[figure].state]).toEqual([figure, "partial"]);
      expect([figure, atCut.claims[figure].detail?.includes("3")]).toEqual([figure, true]);
    }
    expect(atCut.notMerged?.total).toBe(
      (atCut.notMerged?.groups ?? []).reduce((sum, { count }) => sum + count, 0)
    );
    const held = holds(atCut);
    const { url, ...recorded } = review;
    expect(held.get(1)).toEqual({ ...recorded, href: url });
    const three = held.get(2);
    expect(three).toMatchObject({
      kind: "dependency",
      outcome: null,
      at: iso(5),
      receivedAt: iso(6),
      href: dispatchLink(origin, "VLX-5011"),
    });
    const two = held.get(3);
    expect(two).toMatchObject({
      kind: "dependency",
      outcome: null,
      at: iso(9),
      receivedAt: iso(10),
      href: dispatchLink(origin, "VLX-5003"),
    });
    const threeLabel = three?.label ?? expect.unreachable();
    const twoLabel = two?.label ?? expect.unreachable();
    expect(threeLabel.indexOf("VLX-5011")).toBeGreaterThanOrEqual(0);
    expect(threeLabel.indexOf("VLX-5011")).toBeLessThan(threeLabel.indexOf("VLX-5600"));
    expect(threeLabel).toMatch(/\b2 more\b/);
    expect(twoLabel).toMatch(/\b1 more\b/);
    expect(threeLabel.split(" ").at(-1)).toBe(`${twoLabel.split(" ").at(-1)}s`);
    expect(held.get(5)).toBeNull();
    expect(held.get(6)).toBeNull();
    expect(held.get(7)).toMatchObject({ at: iso(50), receivedAt: iso(260) });
    const merge = {
      repository: "example/one",
      number: 4,
      title: "Change 4",
      issueKeys: ["VLX-5011"],
      creditAtMerge: "VLX-5500",
      mergedAt: iso(50),
      href: "https://github.com/example/one/pull/4",
    };
    const doneIssues = (checkin: Checkin) =>
      checkin.doneByIssue?.rows.map(({ key, pulls }) => [key, pulls]);
    expect(doneIssues(atCut)).toEqual([["VLX-5011", [merge]]]);

    const earlier = checkinSchema.parse(f.read({ since: iso(30), observedAt: epoch + 250 }));
    expect(calls.at(-1)).toEqual({ observedAt: epoch + 250, since: epoch + 31, limit: all });
    expect(holds(earlier).get(7)).toBeNull();
    expect(holds(earlier).get(2)).toMatchObject({ at: iso(5), receivedAt: iso(6) });
    expect(doneIssues(earlier)).toEqual([["VLX-5003", [{ ...merge, creditAtMerge: "VLX-5003" }]]]);
  } finally {
    f.close();
  }
});

const openRow = (
  number: number,
  {
    issueKey = "VLX-5003",
    draft = false,
    hold = null,
    decision = null,
  }: Partial<OpenPull> & { issueKey?: string }
): OpenPull => ({
  repo: "example/one",
  number,
  title: `Change ${number}`,
  decision,
  draft,
  issueKeys: [issueKey],
  updatedAt: iso(40),
  url: `https://github.com/example/one/pull/${number}`,
  hold,
});
const pullsHold = (kind: "check" | "review" | "queue", number: number) => ({
  kind,
  label: `${kind} label`,
  outcome: kind === "check" ? "failure" : kind === "review" ? "changes_requested" : "dequeued",
  at: iso(40 - number),
  receivedAt: iso(41),
  url: `https://github.com/example/one/pull/${number}#${kind}`,
});
const range = (from: number, to: number) =>
  Array.from({ length: to - from + 1 }, (_, i) => from + i);
/**
 * Twenty-six open pull requests: thirteen drafts (one approved), four failing checks (one a
 * draft), two that wait for another issue, two with no approval, one approved, two whose newest
 * decision is a dismissal or a requested change with no hold, one review and one queue removal.
 */
const reasonRows: OpenPull[] = [
  ...range(1, 3).map((n) => openRow(n, { hold: pullsHold("check", n) })),
  openRow(4, { hold: pullsHold("review", 4) }),
  openRow(5, { hold: pullsHold("queue", 5) }),
  openRow(7, { issueKey: "VLX-5011" }),
  openRow(8, { issueKey: "VLX-5011" }),
  ...range(9, 20).map((n) => openRow(n, { draft: true })),
  openRow(21, { draft: true, hold: pullsHold("check", 21) }),
  openRow(22, {}),
  openRow(23, {}),
  openRow(24, { decision: "approved" }),
  openRow(25, { decision: "unknown" }),
  openRow(26, { decision: "changes_requested" }),
  openRow(27, { draft: true, decision: "approved" }),
];

async function reasonFixture() {
  const calls: Parameters<PullHoldsReader>[2][] = [];
  const f = await fixture([], (_db, _read, options) => {
    calls.push(options);
    return {
      open: { rows: reasonRows, next: null, total: reasonRows.length, held: 6, unknown: 0 },
      merged: { rows: [], next: null, total: 0 },
      coverage: [],
    };
  });
  f.db.run(`INSERT INTO overview_work_snapshot
    (issue_key, at, event_id, observed_at, title, status, owner, state, created, ancestors, kind) VALUES
    ('VLX-5600', ${epoch + 1}, 1, ${epoch + 2}, 'Blocker', 'todo', NULL, 'open', 1, '[]', NULL),
    ('VLX-5011', ${epoch + 5}, 2, ${epoch + 6}, 'Root B', 'todo', NULL, 'open', 1, '[]', NULL)`);
  f.db.run(`INSERT INTO overview_work_edge (issue_key, at, event_id, observed_at, blocker)
    VALUES ('VLX-5011', ${epoch + 5}, 2, ${epoch + 6}, 'VLX-5600')`);
  return { ...f, calls };
}

const grouped = (checkin: Checkin) =>
  (checkin.notMerged?.groups ?? []).map(({ reason, count, rows, next }) => ({
    reason,
    count,
    rows: rows.map(({ number }) => number),
    more: next !== null,
  }));

test("Not merged groups every open pull request by its one reason, in one read of all of them, the largest group first, and the groups sum to the open pull requests", async () => {
  const f = await reasonFixture();
  try {
    const checkin = checkinSchema.parse(f.read({ since: iso(30) }));
    expect(f.calls.map(({ limit }) => limit)).toEqual([Number.MAX_SAFE_INTEGER]);
    expect(checkin.claims.openPulls.state).toBe("complete");
    expect(grouped(checkin)).toEqual([
      { reason: "draft", count: 13, rows: [9, 10, 11, 12, 13], more: true },
      { reason: "failing_check", count: 4, rows: [1, 2, 3, 21], more: false },
      { reason: "waits_for_issue", count: 2, rows: [7, 8], more: false },
      { reason: "no_approval", count: 2, rows: [22, 23], more: false },
      { reason: "no_recorded_reason", count: 2, rows: [25, 26], more: false },
      { reason: "changes_requested", count: 1, rows: [4], more: false },
      { reason: "out_of_queue", count: 1, rows: [5], more: false },
      { reason: "approved", count: 1, rows: [24], more: false },
    ]);
    const { notMerged, pullCounts } = checkin;
    const sum = notMerged?.groups.reduce((total, { count }) => total + count, 0);
    expect([sum, notMerged?.total]).toEqual([reasonRows.length, pullCounts?.open]);
    for (const { reason, rows } of notMerged?.groups ?? [])
      for (const { hold } of rows)
        if (hold !== null) expect([reason, hold.kind]).toEqual([holdReasons[hold.kind], hold.kind]);
    const forged = {
      ...checkin,
      notMerged: { total: reasonRows.length + 1, groups: notMerged?.groups ?? [] },
    };
    expect(checkinSchema.safeParse(forged).success).toBe(false);

    f.db.run("UPDATE surface_preparations SET complete_from = ? WHERE surface = 'pulls'", [
      epoch + 100,
    ]);
    const partial = checkinSchema.parse(f.read({ since: iso(30) }));
    expect(partial.claims.openPulls.state).toBe("partial");
    expect(grouped(partial).map(({ reason, count }) => [reason, count])).toEqual([
      ["draft", 13],
      ["reason_not_known", 5],
      ["failing_check", 4],
      ["waits_for_issue", 2],
      ["changes_requested", 1],
      ["out_of_queue", 1],
    ]);
  } finally {
    f.close();
  }
});

test("Show all reads the rest of one Not merged group, and its cursor binds the group, the generation, the selection, the cutoff and the checkpoint", async () => {
  const f = await reasonFixture();
  try {
    const base = {
      root: "VLX-5003",
      related: "VLX-5011",
      ...bounds,
      since: iso(30),
      observedAt: iso(250),
    };
    const first = checkinSchema.parse(await (await f.get("", new URLSearchParams(base))).json());
    const drafts = first.notMerged?.groups.find(({ reason }) => reason === "draft");
    const cursor = drafts?.next ?? expect.unreachable();
    const rest = (changes: Record<string, string | null> = {}) => {
      const params = new URLSearchParams({
        ...base,
        section: "notMerged",
        reason: "draft",
        cursor,
      });
      for (const [name, value] of Object.entries(changes))
        if (value === null) params.delete(name);
        else params.set(name, value);
      return f.get("/page", params);
    };
    const response = await rest();
    expect(response.status).toBe(200);
    const page = checkinPageSchema.parse(await response.json());
    if (page.section !== "notMerged") expect.unreachable();
    expect(page.reason).toBe("draft");
    expect(page.page.next).toBeNull();
    expect([...(drafts?.rows ?? []), ...page.page.rows].map(({ number }) => number)).toEqual([
      ...range(9, 20),
      27,
    ]);
    expect(page.claims).toEqual({ openPulls: first.claims.openPulls });
    const invalidCursor = { status: 400, code: "invalid_cursor" };
    expect(await failure(await rest({ reason: "failing_check" }))).toEqual(invalidCursor);
    expect(await failure(await rest({ section: "changes", reason: null }))).toEqual(invalidCursor);
    expect(await failure(await rest({ since: iso(31) }))).toEqual(invalidCursor);
    expect(await failure(await rest({ observedAt: iso(240) }))).toEqual(invalidCursor);
    expect(await failure(await rest({ related: null }))).toEqual(invalidCursor);
    expect((await rest({ reason: null })).status).toBe(400);
    f.db.run("UPDATE generation SET id = 'second'");
    expect(await failure(await rest())).toEqual({ status: 409, code: "stale_generation" });
  } finally {
    f.close();
  }
});

test("Done by issue gives each issue its merges, issues that reached done first, then by merges, newest merge and key, and Show all reads the rest", async () => {
  const keys = ["VLX-5012", "VLX-5013", "VLX-5014", "VLX-5015", "VLX-5016", "VLX-5017"];
  const merge = (number: number, at: number, issueKey: string) => ({
    repo: "example/one",
    number,
    title: `Change ${number}`,
    issueKeys: [issueKey],
    mergedAt: iso(at),
    url: `https://github.com/example/one/pull/${number}`,
  });
  const merged = [
    merge(10, 60, "VLX-5003"),
    merge(11, 65, "VLX-5011"),
    merge(13, 70, "VLX-5013"),
    merge(12, 75, "VLX-5011"),
    merge(14, 80, "VLX-5013"),
    merge(16, 90, "VLX-5014"),
    merge(17, 90, "VLX-5015"),
  ];
  const done = (id: string, n: number, issueKey: string, status = "done") =>
    dispatch(id, "issue.updated", n, { status }, { issueKey });
  const f = await fixture(
    [
      done("1", 40, "VLX-5003"),
      done("2", 41, "VLX-5012"),
      done("3", 42, "VLX-5012", "todo"),
      done("4", 44, "VLX-5012"),
      ...["VLX-5016", "VLX-5017", "VLX-5018", "VLX-5019"].map((key, i) =>
        done(String(5 + i), 45 + i, key)
      ),
    ],
    () => ({
      open: { rows: [], next: null, total: 0, held: 0, unknown: 0 },
      merged: { rows: merged, next: null, total: merged.length },
      coverage: [],
    })
  );
  try {
    for (const key of [...keys, "VLX-5018", "VLX-5019"])
      f.db.run(
        "INSERT INTO issues (issue_key, project, title, status) VALUES (?, 'VLX', ?, 'todo')",
        [key, `Issue ${key}`]
      );
    const roots = ["VLX-5003", "VLX-5011", ...keys, "VLX-5018", "VLX-5019"];
    const chosen: Selection = { ...selection, scope: { kind: "roots", roots } };
    const checkin = checkinSchema.parse(f.read({ since: iso(30) }, chosen));
    const order = [
      ["VLX-5003", true, 1, iso(60), [10]],
      ["VLX-5012", true, 0, null, []],
      ["VLX-5016", true, 0, null, []],
      ["VLX-5017", true, 0, null, []],
      ["VLX-5018", true, 0, null, []],
      ["VLX-5019", true, 0, null, []],
      ["VLX-5013", false, 2, iso(80), [14, 13]],
      ["VLX-5011", false, 2, iso(75), [12, 11]],
      ["VLX-5014", false, 1, iso(90), [16]],
      ["VLX-5015", false, 1, iso(90), [17]],
    ];
    const rows = (list: NonNullable<Checkin["doneByIssue"]>["rows"]) =>
      list.map(({ key, done, merges, newestMerge, pulls }) => [
        key,
        done,
        merges,
        newestMerge,
        pulls.map(({ number }) => number),
      ]);
    const first = checkin.doneByIssue ?? expect.unreachable();
    expect(first.total).toBe(order.length);
    expect(rows(first.rows)).toEqual(order.slice(0, 8));
    expect(first.rows[0]).toMatchObject({
      title: "Root A",
      href: dispatchLink(origin, "VLX-5003"),
    });
    expect(checkin.counts?.finished).toBe(6);

    const base = {
      root: "VLX-5003",
      ...bounds,
      since: iso(30),
      observedAt: iso(250),
    };
    const params = (more: Record<string, string>) => {
      const query = new URLSearchParams({ ...base, ...more });
      for (const key of roots.slice(1)) query.append("related", key);
      return query;
    };
    const response = checkinSchema.parse(await (await f.get("", params({}))).json());
    const cursor = response.doneByIssue?.next ?? expect.unreachable();
    const page = checkinPageSchema.parse(
      await (await f.get("/page", params({ section: "doneByIssue", cursor }))).json()
    );
    if (page.section !== "doneByIssue") expect.unreachable();
    expect(rows(page.page.rows)).toEqual(order.slice(8));
    expect(page.page.next).toBeNull();
    expect(page.claims).toEqual({ doneThrough: response.claims.doneThrough });
    const invalidCursor = { status: 400, code: "invalid_cursor" };
    const other = params({ section: "notMerged", reason: "draft", cursor });
    expect(await failure(await f.get("/page", other))).toEqual(invalidCursor);
    const later = params({ section: "doneByIssue", cursor, since: iso(31) });
    expect(await failure(await f.get("/page", later))).toEqual(invalidCursor);
  } finally {
    f.close();
  }
});

test("the summary heading pattern reads a long run of Markdown marks in linear time and still finds status headings", async () => {
  const f = await fixture([
    dispatch("1", "comment.created", 1, { id: "update", body: "## Status update\nAll pass." }),
    dispatch("2", "comment.created", 2, { id: "marks", body: `${"*".repeat(5_000)} no heading` }),
    dispatch(
      "3",
      "comment.created",
      3,
      { id: "bold", body: "**Status:** ok" },
      {
        issueKey: "VLX-5011",
      }
    ),
  ]);
  try {
    expect(f.read({ since: iso(10) }).summaries.rows.map((row) => row.id)).toEqual([
      "bold",
      "update",
    ]);
    expect(f.refreshMs).toBeLessThan(250);
  } finally {
    f.close();
  }
});

test("a full refresh reads comments a day at a time from the retained window's start, a refresh after it reads new receipts in one read, issue history is read for all time, and comments that leave the window are pruned", async () => {
  const day = 86_400_000;
  const rows = [
    dispatch("1", "issue.created", -5 * day, { title: "Root A", status: "todo" }),
    dispatch("2", "ask.opened", -4 * day, { id: "old-ask", state: "open", question: "Still open" }),
    dispatch("3", "comment.created", -1, { id: "before", body: "Before the retained window" }),
    dispatch("4", "comment.created", 50, { id: "early", body: "Inside the first window" }),
    dispatch("5", "comment.created", 150, { id: "late", body: "Inside both windows" }),
    dispatch("6", "artifact.approved", 160, { name: "spec" }),
    dispatch("7", "comment.created", 350, { id: "next", body: "After the first cut" }),
  ];
  const reads: string[] = [];
  const model = openModel(":memory:", checkinMigrations);
  const { db } = model;
  try {
    const [step] = checkinRefresh(sourceReader(rows, reads));
    if (!step) throw new Error("The check-in refresh has no step.");
    const stored = () =>
      db
        .query<{ id: string }, []>(
          "SELECT coalesce(object_id, kind) AS id FROM checkin_dispatch ORDER BY at"
        )
        .all()
        .map(({ id }) => id);
    const slices = () =>
      reads
        .filter((read) => read.startsWith("window "))
        .map((read) => read.slice("window ".length).split("-").map(Number) as [number, number]);
    (
      await prepared(
        step,
        { from: epoch, to: epoch + 200, observedAt: epoch + 300, previous: null },
        db
      )
    )(db, "first");
    expect(reads.filter((read) => read === "history")).toHaveLength(1);
    const full = slices();
    expect(full.length).toBeGreaterThan(1);
    expect(full[0]?.[0]).toBe(epoch);
    for (const [i, [start, end]] of full.entries()) {
      expect(end - start).toBeLessThanOrEqual(windowSliceMs);
      if (i > 0) expect(start).toBe(full[i - 1]?.[1] ?? Number.NaN);
    }
    expect(full.at(-1)?.[1] ?? 0).toBeGreaterThan(epoch + 300);
    expect(stored()).toEqual(["issue.created", "old-ask", "early", "late", "artifact.approved"]);
    expect(
      db
        .query<{ text: string }, []>(
          "SELECT text FROM checkin_dispatch WHERE kind = 'artifact.approved'"
        )
        .get()
    ).toEqual({ text: "spec" });
    reads.length = 0;
    (
      await prepared(
        step,
        { from: epoch + 100, to: epoch + 400, observedAt: epoch + 500, previous: epoch + 300 },
        db,
        kept(epoch + 300)
      )
    )(db, "second");
    expect(reads.filter((read) => read === "history")).toHaveLength(1);
    const [incremental, ...more] = slices();
    expect(more).toEqual([]);
    expect(incremental?.[0]).toBe(epoch + 100);
    expect(incremental?.[1] ?? 0).toBeGreaterThan(epoch + 500);
    expect(stored()).toEqual(["issue.created", "old-ask", "late", "artifact.approved", "next"]);
    expect(
      db.query<{ retained_from: number }, []>("SELECT retained_from FROM checkin_publication").get()
    ).toEqual({ retained_from: epoch + 100 });
  } finally {
    model.close();
  }
});

test("an incremental refresh reads receipts since its own last kept write, not since the core's previous generation, so a failed refresh between them loses nothing", async () => {
  const minute = 60_000;
  const rows = [
    dispatch("1", "comment.created", 50, { id: "first", body: "Read by the first refresh" }),
    dispatch(
      "2",
      "comment.created",
      150,
      { id: "during-failure", body: "Received while a refresh failed" },
      { observed: 20 * minute }
    ),
  ];
  const reads: string[] = [];
  const model = openModel(":memory:", checkinMigrations);
  const { db } = model;
  try {
    const [step] = checkinRefresh(sourceReader(rows, reads));
    if (!step) throw new Error("The check-in refresh has no step.");
    const stored = () =>
      db
        .query<{ id: string }, []>("SELECT object_id AS id FROM checkin_dispatch ORDER BY at")
        .all()
        .map(({ id }) => id);
    const firstCut = { from: epoch, to: epoch + 200, observedAt: epoch + 10 * minute };
    (await prepared(step, { ...firstCut, previous: null }, db))(db, "first");
    expect(stored()).toEqual(["first"]);
    const third = {
      from: epoch,
      to: epoch + 40 * minute,
      observedAt: epoch + 40 * minute,
      previous: epoch + 30 * minute,
    };
    reads.length = 0;
    (await prepared(step, third, db, kept(firstCut.observedAt)))(db, "third");
    expect(reads.filter((read) => read.startsWith("window "))).toHaveLength(1);
    expect(stored()).toEqual(["first", "during-failure"]);
    reads.length = 0;
    await prepared(step, third, db);
    expect(reads.filter((read) => read.startsWith("window ")).length).toBeGreaterThan(1);
  } finally {
    model.close();
  }
});

test("a read model from before ask ids gains the ask id column and keeps its rows", () => {
  const path = join(directory(), "activity.sqlite");
  const before = openModel(path, checkinMigrations.slice(0, 1));
  before.db.run(`INSERT INTO checkin_dispatch (seq, issue_key, kind, at, observed, actor_kind, text, summary)
    VALUES (1, 'VLX-5003', 'comment.created', 1, 2, 'user', 'Kept', 0)`);
  before.close();
  const upgraded = openModel(path, checkinMigrations);
  try {
    expect(upgraded.db.query("SELECT text, ask_id AS askId FROM checkin_dispatch").all()).toEqual([
      { text: "Kept", askId: null },
    ]);
  } finally {
    upgraded.close();
  }
});
