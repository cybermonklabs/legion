import { expect, test } from "bun:test";
import { pageSize } from "../../../../shared/contract";
import { createHandler } from "../../../http";
import { openModel } from "../../../model";
import { createSources } from "../../../sources";
import type { StoreReader } from "../../../sources/store";
import { checkinMigrations } from "../checkin";
import { routes } from "../index";
import { shouldMovePageSchema, workSchema } from "./contract";
import { workMigrations, workRefresh } from "./index";
import { workCommentsSql, workLivesKeyedSql, workLivesSql, workSnapshotsSql } from "./source";

const from = Date.parse("2026-12-23T15:00:00Z");
const to = Date.parse("2026-12-23T21:00:00Z");
const observedAt = to + 1000;
const iso = (at: number) => new Date(at).toISOString();
const at = (clock: string) => Date.parse(`2026-12-23T${clock}:00Z`);
/** The checkpoint every test passes, unless it names another. */
const checkpoint = at("18:00");

type Options = {
  status?: string;
  type?: string;
  priority?: number | null;
  resolvedPriority?: number | null;
  claimed?: boolean;
  owner?: string | null;
  blockers?: string[];
};
let event = 0;
const snapshot = (key: string, changed: number, options: Options = {}) => ({
  key,
  project: "TEST",
  event: String(++event),
  at: changed,
  observedAt: changed,
  type: options.type ?? "issue.created",
  title: `Title for ${key}`,
  status: options.status ?? "todo",
  owner: options.owner ?? null,
  priority: options.priority ?? null,
  resolvedPriority: options.resolvedPriority ?? null,
  claimed: options.claimed ?? false,
  ancestors: key === "TEST-1" ? [] : ["TEST-1"],
  blockers: options.blockers ?? [],
  labels: [],
});
type Snapshot = ReturnType<typeof snapshot>;

/**
 * The fixture: under the root TEST-1, six issues that belong on the card, each kind of issue the
 * rule leaves off, and one whose priority is not known.
 */
const fixture = (): Snapshot[] => {
  event = 0;
  return [
    snapshot("TEST-1", at("15:00"), { priority: 3, resolvedPriority: 3 }),
    // On the card. Most of the selection's priority is inherited (own null, resolved set), as in
    // production; TEST-15 keeps an assignee, which the rule never reads.
    snapshot("TEST-15", at("15:10"), { resolvedPriority: 0, owner: "owner@example.com" }),
    snapshot("TEST-2", at("16:00"), { resolvedPriority: 0 }),
    snapshot("TEST-10", at("16:20"), { resolvedPriority: 0, blockers: ["TEST-11"] }),
    snapshot("TEST-12", at("16:40"), { priority: 2, resolvedPriority: 0 }),
    // TEST-4 carries its own high priority, so the card reads it as the issue's own.
    snapshot("TEST-4", at("16:10"), { priority: 1, resolvedPriority: 1 }),
    snapshot("TEST-3", at("16:30"), { resolvedPriority: 1 }),
    // Off the card, one part of the rule each.
    snapshot("TEST-5", at("16:00"), { resolvedPriority: 0, blockers: ["TEST-9"] }),
    snapshot("TEST-6", at("16:00"), { resolvedPriority: 0, claimed: true }),
    snapshot("TEST-7", at("19:00"), { resolvedPriority: 0 }),
    snapshot("TEST-8", at("16:00"), { resolvedPriority: 2 }),
    snapshot("TEST-13", at("16:00")),
    // TEST-17 has no record at the cut: its only snapshot arrives after it, so it is unknown to
    // every open-work figure, and the should-move claim does not count it as a missing priority.
    snapshot("TEST-17", to + 60_000),
    snapshot("TEST-14", at("16:00"), { resolvedPriority: 0, status: "done" }),
    snapshot("TEST-16", at("16:00"), {
      resolvedPriority: 0,
      type: "issue.closed",
      status: "needs_review",
    }),
    // TEST-21 waits on a prerequisite the records hold no state for, which counts as not
    // finished, so it is off the card though nothing else excludes it.
    snapshot("TEST-21", at("16:00"), { resolvedPriority: 0, blockers: ["TEST-22"] }),
    // The prerequisites: TEST-9 waits on nothing and is not done, TEST-11 is done; TEST-22 has no
    // record at the cut, so its state is not known.
    snapshot("TEST-9", at("15:30"), { resolvedPriority: 2, status: "in_progress" }),
    snapshot("TEST-11", at("15:30"), { resolvedPriority: 2, status: "done" }),
  ];
};
/** The keys of the card, in the order it shows them: critical first, oldest change first. */
const onTheCard = ["TEST-15", "TEST-2", "TEST-10", "TEST-12", "TEST-4", "TEST-3"];

async function overview(snapshots: Snapshot[]) {
  const model = openModel(":memory:", [...checkinMigrations, ...workMigrations]);
  const store: StoreReader = async function* (sql, params, decode) {
    if (sql === workLivesSql || sql === workLivesKeyedSql || sql === workCommentsSql) return;
    if (sql !== workSnapshotsSql) throw new Error("Unrecognized work source query.");
    for (const row of snapshots)
      if (row.at <= Number(params.to) && row.observedAt <= Number(params.observedAt))
        yield decode(row);
  };
  for (const step of workRefresh(store)) {
    const result = await step.prepare(
      { from, to, observedAt, previous: null },
      AbortSignal.timeout(1_000),
      {
        db: model.db,
        generation: { experimentHosts: () => [], hasExperimentMembers: () => false },
        last: null,
        budgetEndsAt: Date.now() + 1_000,
      }
    );
    const write = typeof result === "function" ? result : result.write;
    model.db.transaction(() => write(model.db, "sample"))();
  }
  for (const { key, ancestors } of snapshots) {
    model.db.run("INSERT OR IGNORE INTO issues VALUES (?, 'TEST', ?, 'todo')", [
      key,
      `Title for ${key}`,
    ]);
    for (const ancestor of ancestors)
      model.db.run("INSERT OR IGNORE INTO issue_ancestors VALUES (?, ?)", [ancestor, key]);
    model.db.run("INSERT OR IGNORE INTO issue_tree_nodes VALUES (?, 'TEST', ?, 'todo', ?, 1)", [
      key,
      `Title for ${key}`,
      ancestors[0] ?? null,
    ]);
  }
  model.db.run(
    "UPDATE generation SET id = 'sample', start_at = ?, end_at = ?, observed_at = ?, published_at = ?",
    [from, to, observedAt, observedAt]
  );
  // The receipt the read model's refresh writes when it holds every issue's snapshot.
  model.db.run(
    `INSERT INTO coverage (source, host, through, state, detail, complete_through)
      VALUES ('issue snapshots', NULL, ?1, 'complete', NULL, ?1)`,
    [to]
  );
  // A complete tree read of this generation, whose nodes are the ones above.
  model.db.run(`INSERT INTO issue_tree_read
    SELECT NULL, 'complete', NULL, observed_at, end_at, id FROM generation`);
  model.db.run(
    "INSERT OR REPLACE INTO surface_preparations VALUES ('overview', 'sample', ?, NULL, NULL, NULL)",
    [observedAt]
  );
  const noStore: StoreReader = () => {
    throw new Error("An Overview route must not read the source store.");
  };
  const handle = createHandler(
    routes({ model, store: noStore, sources: createSources({}, noStore) })
  );
  const query = { root: "TEST-1", from: iso(from), to: iso(to) };
  const get = async (path: string, more: Record<string, string> = {}) =>
    (
      await handle(
        new Request(`http://localhost${path}?${new URLSearchParams({ ...query, ...more })}`, {
          headers: { "Tailscale-User-Login": "reader@example.com" },
        })
      )
    ).json();
  const card = async (more: Record<string, string> = {}) =>
    workSchema.parse(await get("/api/overview/work", { since: iso(checkpoint), ...more }))
      .shouldMove;
  return Object.assign(model, { get, card, [Symbol.dispose]: () => model.close() });
}

test("the card holds the unclaimed critical and high work that waits on nothing and has not moved since the checkpoint, critical first and the oldest change first", async () => {
  using model = await overview(fixture());
  const card = await model.card();
  expect(card.rows.map(({ key }) => key)).toEqual(onTheCard);
  expect(card.count).toBe(onTheCard.length);
  expect(card.checkpoint).toBe(iso(checkpoint));
  expect(card.next).toBeNull();
  expect(card.rows[0]).toEqual({
    key: "TEST-15",
    title: "Title for TEST-15",
    status: null,
    href: "dispatch://TEST-15",
    priority: 0,
    priorityFrom: "resolved",
    lastChangeAt: iso(at("15:10")),
  });
  expect(card.rows.map(({ priority }) => priority)).toEqual([0, 0, 0, 0, 1, 1]);
  // The inherited issues read "resolved"; TEST-4, which carries its own high priority, reads "own".
  expect(card.rows.find(({ key }) => key === "TEST-4")?.priorityFrom).toBe("own");
  expect(card.rows.find(({ key }) => key === "TEST-3")?.priorityFrom).toBe("resolved");
});

test("the card refuses, naming the oldest issue event it holds, when the checkpoint reaches back before that event", async () => {
  using model = await overview(fixture());
  // The oldest event in the fixture is TEST-1 at 15:00. A checkpoint before it cannot tell an
  // issue untouched since then from one the records hold no event that far back for.
  const work = workSchema.parse(await model.get("/api/overview/work", { since: iso(at("14:00")) }));
  expect(work.claims.shouldMove.state).toBe("unknown");
  expect(work.claims.shouldMove.detail).toContain("23 Dec 15:00 UTC");
  expect(work.shouldMove).toMatchObject({
    count: null,
    unclaimed: null,
    priorityUnknown: null,
    note: null,
    basis: null,
    rows: [],
    next: null,
  });
});

test("a checkpoint exactly at the oldest issue event is answered, not refused", async () => {
  using model = await overview(fixture());
  const work = workSchema.parse(await model.get("/api/overview/work", { since: iso(at("15:00")) }));
  expect(work.claims.shouldMove.state).not.toBe("unknown");
  expect(work.shouldMove.count).not.toBeNull();
});

test("the card says in its own words that its count is of issues with no change since the checkpoint", async () => {
  using model = await overview(fixture());
  const card = await model.card();
  // The line carries the checkpoint, so a daily and a weekly reader see different periods.
  expect(card.basis).toContain(card.checkpoint);
  expect(card.checkpoint).toBe(iso(checkpoint));
});

test("an issue life older than every Dispatch event does not move the boundary, since a life carries no priority and is never on the card", async () => {
  using model = await overview(fixture());
  // A life snapshot from long before the Dispatch events, in scope under TEST-1.
  model.db.run("INSERT INTO issues VALUES ('TEST-90', 'TEST', 'Title for TEST-90', 'todo')");
  model.db.run("INSERT INTO issue_ancestors VALUES ('TEST-1', 'TEST-90')");
  model.db.run(
    "INSERT INTO issue_tree_nodes VALUES ('TEST-90', 'TEST', 'Title for TEST-90', 'todo', 'TEST-1', 1)"
  );
  model.db.run("INSERT INTO overview_work_key VALUES ('TEST-90', 'TEST')");
  model.db.run(
    `INSERT INTO overview_work_snapshot VALUES
      ('TEST-90', ?, 0, ?, 'Title for TEST-90', 'todo', NULL, 'open', 1, '[]', NULL, 'life', NULL, NULL, NULL)`,
    [at("09:00"), at("09:00")]
  );
  const work = workSchema.parse(await model.get("/api/overview/work", { since: iso(at("14:00")) }));
  expect(work.claims.shouldMove.state).toBe("unknown");
  expect(work.claims.shouldMove.detail).toContain("23 Dec 15:00 UTC");
});

test("an issue with an assignee is on the card, and one that nobody has claimed but an unfinished prerequisite waits on is not", async () => {
  using model = await overview(fixture());
  const card = await model.card();
  const keys = card.rows.map(({ key }) => key);
  expect(keys).toContain("TEST-15");
  expect(keys).not.toContain("TEST-5");
  // A finished prerequisite does not keep its issue off the card.
  expect(keys).toContain("TEST-10");
});

test("a claim, a record after the checkpoint, a priority below high, a done issue and a closed one each keep an issue off the card", async () => {
  using model = await overview(fixture());
  const keys = (await model.card()).rows.map(({ key }) => key);
  for (const key of ["TEST-6", "TEST-7", "TEST-8", "TEST-14", "TEST-16"])
    expect(keys).not.toContain(key);
});

test("an issue takes the priority Dispatch resolved where it differs from its own, and the card says so in its own words", async () => {
  using model = await overview(fixture());
  const card = await model.card();
  const resolved = card.rows.find(({ key }) => key === "TEST-12");
  expect(resolved).toMatchObject({ priority: 0, priorityFrom: "resolved" });
  // Exactly one shown issue (TEST-12) carries an own priority that differs from the resolved one,
  // so the note fires and says the card used the resolved priority.
  expect(card.note).not.toBeNull();
  expect(card.note).toContain("Dispatch resolved");
});

test("an issue with its own priority and no resolved one takes its own, and the card says nothing about a difference", async () => {
  const snapshots = fixture().map((row) =>
    row.key === "TEST-12" ? { ...row, priority: 0, resolvedPriority: null } : row
  );
  using model = await overview(snapshots);
  const card = await model.card();
  expect(card.rows.find(({ key }) => key === "TEST-12")).toMatchObject({
    priority: 0,
    priorityFrom: "own",
  });
  expect(card.note).toBeNull();
});

test("an issue with neither priority is on no list, and the card's claim counts it and states the gap", async () => {
  using model = await overview(fixture());
  const card = await model.card();
  expect(card.rows.map(({ key }) => key)).not.toContain("TEST-13");
  expect(card.priorityUnknown).toBe(1);
  const work = workSchema.parse(await model.get("/api/overview/work", { since: iso(checkpoint) }));
  expect(work.claims.shouldMove.state).toBe("partial");
  // The sentence carries the card's own count and the cut it is read at, not a copied literal.
  expect(work.claims.shouldMove.detail).toContain(`${card.priorityUnknown} issue of the selection`);
  expect(work.claims.shouldMove.detail).toContain("no known priority");
  expect(work.claims.shouldMove.detail).toContain(new Date(to).toISOString().slice(11, 16));
});

test("the card's claim is complete when every issue of the selection has a known priority", async () => {
  const snapshots = fixture().map((row) =>
    row.key === "TEST-13" ? { ...row, priority: 3, resolvedPriority: 3 } : row
  );
  using model = await overview(snapshots);
  const work = workSchema.parse(await model.get("/api/overview/work", { since: iso(checkpoint) }));
  expect(work.claims.shouldMove).toMatchObject({ state: "complete", detail: null });
  expect(work.shouldMove.priorityUnknown).toBe(0);
});

test("an issue with no record at the cut is not counted as a missing priority", async () => {
  using model = await overview(fixture());
  const card = await model.card();
  // TEST-13 has a record with no priority; TEST-17 has no record at the cut.
  expect(card.priorityUnknown).toBe(1);
  const unknown = model.db
    .query<{ n: number }, [number]>(
      "SELECT count(*) AS n FROM overview_work_snapshot WHERE issue_key = 'TEST-17' AND at <= ?"
    )
    .get(to);
  expect(unknown?.n).toBe(0);
});

test("a prerequisite the records hold no state for counts as not finished, so its issue is off the card", async () => {
  using model = await overview(fixture());
  const card = await model.card();
  // TEST-21 is unclaimed critical work with no record after the checkpoint; only the unknown-state
  // prerequisite TEST-22 keeps it off the card.
  expect(card.rows.map(({ key }) => key)).not.toContain("TEST-21");
});

test("the wider unclaimed count holds the work that only the prerequisites and the checkpoint keep off the card", async () => {
  using model = await overview(fixture());
  const card = await model.card();
  // Beyond the card: TEST-5 (a known-unfinished prerequisite), TEST-21 (an unknown-state
  // prerequisite) and TEST-7 (a record after the checkpoint).
  expect(card.unclaimed).toBe(onTheCard.length + 3);
});

test("the checkpoint is the window start without one, which puts every issue of the window on the wrong side of it", async () => {
  using model = await overview(fixture());
  const card = workSchema.parse(await model.get("/api/overview/work")).shouldMove;
  expect(card.checkpoint).toBe(iso(from));
  expect(card.count).toBe(0);
  expect(card.unclaimed).toBe(onTheCard.length + 3);
});

test("a checkpoint at or after the end of the window is refused", async () => {
  using model = await overview(fixture());
  expect(await model.get("/api/overview/work", { since: iso(to) })).toMatchObject({
    error: { code: "invalid_checkpoint" },
  });
});

test("the card pages from its cursor, and refuses a cursor whose place the list no longer holds", async () => {
  const many = fixture();
  for (let n = 0; n < pageSize; n++)
    many.push(snapshot(`TEST-${100 + n}`, at("17:00") + n, { priority: 1, resolvedPriority: 1 }));
  using model = await overview(many);
  const card = await model.card();
  expect(card.count).toBe(onTheCard.length + pageSize);
  expect(card.rows).toHaveLength(pageSize);
  const cursor = card.next ?? expect.unreachable();
  const next = shouldMovePageSchema.parse(
    await model.get("/api/overview/work/should-move/page", {
      since: iso(checkpoint),
      cursor,
    })
  );
  expect(next.issues.rows).toHaveLength(onTheCard.length);
  expect(next.issues.next).toBeNull();
  expect([...card.rows, ...next.issues.rows].map(({ key }) => key)).toEqual(
    Array.from(new Set([...card.rows, ...next.issues.rows].map(({ key }) => key)))
  );
  model.db.run("UPDATE overview_work_snapshot SET resolved_priority = 3 WHERE issue_key = ?", [
    card.rows[pageSize - 1]?.key ?? expect.unreachable(),
  ]);
  expect(
    await model.get("/api/overview/work/should-move/page", { since: iso(checkpoint), cursor })
  ).toMatchObject({ error: { code: "invalid_cursor" } });
});

test("a page cursor from another checkpoint is refused", async () => {
  const many = fixture();
  for (let n = 0; n < pageSize; n++)
    many.push(snapshot(`TEST-${100 + n}`, at("17:00") + n, { priority: 1, resolvedPriority: 1 }));
  using model = await overview(many);
  const cursor = (await model.card()).next ?? expect.unreachable();
  expect(
    await model.get("/api/overview/work/should-move/page", { since: iso(at("17:30")), cursor })
  ).toMatchObject({ error: { code: "invalid_cursor" } });
});

test("a later should-move page carries the first page's claim, not a bare one", async () => {
  const many = fixture();
  for (let n = 0; n < pageSize; n++)
    many.push(snapshot(`TEST-${100 + n}`, at("17:00") + n, { priority: 1, resolvedPriority: 1 }));
  using model = await overview(many);
  // The tree withholds the status of TEST-2, critical and unclaimed.
  model.db.run("UPDATE issue_tree_nodes SET status = NULL WHERE issue_key = 'TEST-2'");
  const work = workSchema.parse(await model.get("/api/overview/work", { since: iso(checkpoint) }));
  // The fixture's TEST-13 has a record but no priority, and TEST-2's status is withheld, so the
  // first page's claim is partial and names both; a later page must carry that same claim, not a
  // bare complete one.
  expect(work.claims.shouldMove.state).toBe("partial");
  expect(work.shouldMove).toMatchObject({ priorityUnknown: 1, statusWithheld: 1 });
  const cursor = work.shouldMove.next ?? expect.unreachable();
  const next = shouldMovePageSchema.parse(
    await model.get("/api/overview/work/should-move/page", { since: iso(checkpoint), cursor })
  );
  expect(next.claims.shouldMove).toEqual(work.claims.shouldMove);
});

test("the withheld-status count holds only critical or high issues that nobody claims", async () => {
  const statusWithheld = async (keys: string[]) => {
    using model = await overview(fixture());
    for (const key of keys)
      model.db.run("UPDATE issue_tree_nodes SET status = NULL WHERE issue_key = ?", [key]);
    const work = workSchema.parse(
      await model.get("/api/overview/work", { since: iso(checkpoint) })
    );
    return work.shouldMove.statusWithheld;
  };
  // TEST-6 is critical but claimed, and TEST-8 is medium: the card can miss neither.
  expect(await statusWithheld(["TEST-6", "TEST-8"])).toBe(0);
  // TEST-2 is critical and nobody claims it.
  expect(await statusWithheld(["TEST-6", "TEST-8", "TEST-2"])).toBe(1);
});

test("the card shows no number while the work data is missing", async () => {
  using model = await overview(fixture());
  model.db.run("DELETE FROM surface_preparations WHERE surface = 'overview'");
  const work = workSchema.parse(await model.get("/api/overview/work", { since: iso(checkpoint) }));
  expect(work.claims.shouldMove.state).toBe("unknown");
  expect(work.shouldMove).toMatchObject({
    count: null,
    unclaimed: null,
    priorityUnknown: null,
    note: null,
    rows: [],
    next: null,
  });
});
