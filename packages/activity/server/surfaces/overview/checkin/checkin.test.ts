import type { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { pageSize } from "../../../../shared/contract";
import { openModel, type SurfacePreparation } from "../../../model";
import { type Checkin, checkinPageSchema, checkinSchema } from "./contract";
import {
  bounds,
  caller,
  cut,
  dispatch,
  epoch,
  failure,
  fixture,
  iso,
  noPulls,
  origin,
  prepared,
  selection,
  sourceReader,
} from "./fixture";
import { checkinMigrations, checkinRefresh, type PullHoldsReader, productionOf } from "./index";
import { dispatchLink } from "./links";
import { windowSliceMs } from "./storage";

const kept = (observedAt: number): SurfacePreparation => ({
  generation: "first",
  observedAt,
  completeFrom: null,
  failedAt: null,
  reason: null,
});

const directory = temporaryDirectories("activity-checkin", {
  root: memoryRoot({ need: 16 * 1024 * 1024 }),
});

const changeIds = (checkin: Pick<Checkin, "changes">) =>
  checkin.changes.rows.map((row) => row.commentId ?? row.kind);

test("one Dispatch link builder links an issue, and one of its objects only by a usable id, on the web origin or as a dispatch link", () => {
  const comment = new URL(dispatchLink(origin, "MAPLE-3001", "comment", "a/b c"));
  expect(comment.origin).toBe(origin);
  expect(comment.pathname.split("/").map(decodeURIComponent)).toEqual([
    "",
    "issues",
    "MAPLE-3001",
    "comments",
    "a/b c",
  ]);
  expect(new URL(dispatchLink(origin, "MAPLE-3001")).pathname).toBe("/issues/MAPLE-3001");
  expect(dispatchLink(origin, "MAPLE-3001", "comment", "..")).toBe(
    dispatchLink(origin, "MAPLE-3001")
  );
  const fallback = new URL(dispatchLink("javascript:alert(1)", "MAPLE-3001", "ask", "ask-1"));
  expect(fallback.protocol).toBe("dispatch:");
  expect(fallback.href).toBe(dispatchLink(undefined, "MAPLE-3001", "ask", "ask-1"));
  expect(fallback.href).toContain("MAPLE-3001");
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
      { actor: caller, actorKind: "user", issueKey: "MAPLE-3013" }
    ),
    dispatch("13", "comment.created", 201, { id: "future", body: "After the event cutoff" }),
    dispatch("14", "issue.created", 0, { title: "Root A", status: "todo" }),
    { ...dispatch("15", "issue.updated", 30, { status: "todo" }), changed: '["title"]' },
    { ...dispatch("16", "issue.updated", 31, { status: "done" }), changed: '["status"]' },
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
        issueKey: "MAPLE-3001",
        href: "https://dispatch.example.org/issues/MAPLE-3001/comments/checkpoint",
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
      ["MAPLE-3001", true],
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
    const missingRoot = f.read(
      { since: iso(23) },
      { ...selection, scope: { kind: "roots", roots: ["DEMO-999"] } }
    );
    expect(missingRoot.counts).toBeNull();
    expect(missingRoot.changes.rows).toEqual([]);
    expect(missingRoot.claims.records).toMatchObject({
      state: "unknown",
      detail: expect.stringContaining("DEMO-999"),
    });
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
      root: "MAPLE-3001",
      related: "MAPLE-3002",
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
        issueKey: "MAPLE-3002",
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

test("a refresh's write keeps each Dispatch event's first row and moves its receipt time only to an earlier one", async () => {
  const minute = 60_000;
  const rows = [
    dispatch(
      "1",
      "comment.created",
      50,
      { id: "earlier", body: "First" },
      { observed: 59 * minute }
    ),
    dispatch("2", "comment.created", 60, { id: "later", body: "First" }, { observed: 55 * minute }),
    dispatch(
      "3",
      "issue.created",
      10,
      { title: "Root A", status: "todo" },
      { observed: 50 * minute }
    ),
  ];
  const model = openModel(":memory:", checkinMigrations);
  const { db } = model;
  try {
    const [step] = checkinRefresh(sourceReader(rows));
    if (!step) throw new Error("The check-in refresh has no step.");
    const firstCut = { from: epoch, to: epoch + 200, observedAt: epoch + 60 * minute };
    (await prepared(step, { ...firstCut, previous: null }, db))(db, "first");
    rows.push(
      dispatch(
        "1",
        "comment.created",
        50,
        { id: "earlier", body: "Second" },
        { observed: 50 * minute }
      ),
      dispatch(
        "2",
        "comment.created",
        60,
        { id: "later", body: "Second" },
        { observed: 70 * minute }
      ),
      dispatch(
        "4",
        "comment.created",
        70,
        { id: "twice", body: "First" },
        { observed: 72 * minute }
      ),
      dispatch(
        "4",
        "comment.created",
        70,
        { id: "twice", body: "Second" },
        { observed: 71 * minute }
      )
    );
    const second = { from: epoch, to: epoch + 200, observedAt: epoch + 80 * minute };
    (
      await prepared(
        step,
        { ...second, previous: firstCut.observedAt },
        db,
        kept(firstCut.observedAt)
      )
    )(db, "second");
    expect(
      db
        .query<{ seq: number; text: string; observed: number }, [number]>(
          "SELECT seq, text, observed - ? AS observed FROM checkin_dispatch ORDER BY seq"
        )
        .all(epoch)
    ).toEqual([
      { seq: 1, text: "First", observed: 50 * minute },
      { seq: 2, text: "First", observed: 55 * minute },
      { seq: 3, text: "Root A", observed: 50 * minute },
      { seq: 4, text: "First", observed: 71 * minute },
    ]);
  } finally {
    model.close();
  }
});

test("a full refresh writes its Dispatch rows in at most one statement per bounded chunk of rows, plus one delete", async () => {
  const count = 3_645;
  const rows = Array.from({ length: count }, (_, i) =>
    dispatch(String(i + 1), "comment.created", i % 100, { id: `comment-${i}`, body: "Note" })
  );
  const model = openModel(":memory:", checkinMigrations);
  const { db } = model;
  try {
    const [step] = checkinRefresh(sourceReader(rows));
    if (!step) throw new Error("The check-in refresh has no step.");
    const write = await prepared(step, { ...cut, previous: null }, db);
    const sql: string[] = [];
    write(recording(db, sql), "first");
    expect(db.query("SELECT count(*) AS n FROM checkin_dispatch").get()).toEqual({ n: count });
    const dispatchWrites = sql.filter((text) =>
      /^\s*(?:INSERT(?:\s+OR\s+\w+)?\s+INTO|DELETE\s+FROM)\s+checkin_dispatch\b/i.test(text)
    );
    expect(dispatchWrites.length).toBeLessThanOrEqual(4);
  } finally {
    model.close();
  }
});

test("a read model from before ask ids gains the ask id column and keeps its rows", () => {
  const path = join(directory(), "activity.sqlite");
  const before = openModel(path, checkinMigrations.slice(0, 1));
  before.db.run(`INSERT INTO checkin_dispatch (seq, issue_key, kind, at, observed, actor_kind, text, summary)
    VALUES (1, 'MAPLE-3001', 'comment.created', 1, 2, 'user', 'Kept', 0)`);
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

function recording(db: Database, sql: string[]): Database {
  const runs: Record<string, true> = {
    run: true,
    all: true,
    get: true,
    values: true,
    iterate: true,
  };
  const statement = (prepared: object, text: string) =>
    new Proxy(prepared, {
      get(target, key) {
        const value: unknown = Reflect.get(target, key, target);
        if (typeof value !== "function") return value;
        return (...args: unknown[]) => {
          if (runs[String(key)]) sql.push(text);
          return value.apply(target, args);
        };
      },
    });
  return new Proxy(db, {
    get(target, key) {
      const value: unknown = Reflect.get(target, key, target);
      if (typeof value !== "function") return value;
      return (text: string, ...rest: unknown[]) => {
        if (key === "run" || key === "exec") sql.push(text);
        const result = value.call(target, text, ...rest);
        return key === "query" || key === "prepare" ? statement(result, text) : result;
      };
    },
  });
}

test("under a partial production claim a count of 0 is null, as it proves nothing", () => {
  const claim = (state: "complete" | "partial") => ({
    source: "pull requests and deploy records",
    host: null,
    through: null,
    state,
    detail: state === "partial" ? "Some pull request credits are not held." : null,
  });
  const production = (unknownReason: string | null) => ({
    rows: new Map(),
    counts: { inProduction: 0, partly: 2, waiting: 0, notKnown: 0 },
    reasons: [],
    repositories: [],
    newestDeployAt: null,
    unknownReason,
    readThrough: epoch,
    coversFrom: epoch,
  });
  const counts = (card: Checkin["production"]) =>
    card && [card.inProduction, card.partly, card.waiting, card.notKnown];
  // A partial claim leaves a 0 null and keeps every other count, and the contract accepts it.
  const partial = productionOf(production(null), claim("partial"));
  expect(counts(partial)).toEqual([null, 2, null, 0]);
  expect(checkinSchema.shape.production.parse(partial)).toEqual(partial);
  // A complete claim proves its zeros.
  expect(counts(productionOf(production(null), claim("complete")))).toEqual([0, 2, 0, 0]);
  // While current production is unknown there is no card at all.
  expect(productionOf(production("the deploys are not read"), claim("partial"))).toBeNull();
  expect(productionOf(null, claim("complete"))).toBeNull();
});
