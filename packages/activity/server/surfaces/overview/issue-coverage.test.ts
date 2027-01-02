import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import type { Coverage } from "../../../shared/contract";
import { unverifiedIssueSnapshotsReason } from "../../../shared/issue-coverage";
import { unplacedIssuesDetail as loopReason, noWalkDetail } from "../../model/issue-tree";
import { checkinSchema } from "./checkin/contract";
import {
  type OverviewFixture as Fixture,
  fixtureCut,
  fixtureSince,
  overviewFixture,
} from "./claims-fixture";
import { overviewSchema } from "./contract";

/**
 * Each Overview figure that counts the selection's issues, or the sessions and records linked to
 * them, is complete only when the issue-snapshot receipt proves which issues belong to the
 * selection. These read the registered routes of a model published by the real refresh, in the
 * states of that proof: absent, partial, a missing snapshot, a missing ancestry link, a loop of
 * parents (a cycle or an issue that names itself), a proved empty selection and a populated
 * control.
 */

const partialReason = "Some issue snapshots could not be read from the store.";
const missingLinksReason =
  "3 issues in the read model have no retained snapshot. Their titles, states, and ancestors are unknown.";
// DEMO-6 carries critical priority, so it is on the should-move card while DEMO-1 holds it.
const urgent = ["DEMO-6"];
// The three issues whose snapshots the missing-link read model lacks: DEMO-2 is the one blocked
// issue, DEMO-3 the one done, and DEMO-6 the one that should move. Their records stay.
const unlinked = ["DEMO-2", "DEMO-3", "DEMO-6"];

/** The figures of one root, or of a project or all projects, as the routes send them. */
async function figures(f: Fixture, scope: string | { project: string } | { scope: "all" }) {
  const query = {
    ...(typeof scope === "string" ? { root: scope } : { root: null, ...scope }),
    since: fixtureSince,
  };
  const overviewResponse = await f.get("/api/overview", query);
  expect(overviewResponse.status).toBe(200);
  const overview = overviewSchema.parse(overviewResponse.body);
  const checkinResponse = await f.get("/api/overview/checkin", query, {
    "Activity-Build-Observation": "1",
  });
  expect(checkinResponse.status).toBe(200);
  const checkin = checkinSchema.parse(checkinResponse.body);
  const { work } = overview;
  return {
    receipt: overview.receipt.coverage
      .filter(({ source }) => source === "issue snapshots")
      .map(({ state, detail }) => ({ state, detail })),
    sources: overview.receipt.coverage.map(({ source }) => source),
    // The access check's tree read, which only a generation that staged one lists.
    treeRead: overview.receipt.coverage
      .filter(({ source }) => source === "issue tree")
      .map(({ state, detail }) => ({ state, detail })),
    values: {
      issues: overview.activity.issues,
      open: work.counts?.open ?? null,
      blocked: work.counts === null ? null : work.counts.blocked,
      shouldMove: work.shouldMove.count,
      unclaimed: work.shouldMove.unclaimed,
      done: work.history === null ? null : (work.history.points.at(-1)?.done ?? 0),
      finished: checkin.counts?.finished ?? null,
      linkedSessions: overview.activity.linkedSessions,
      changes: checkin.counts?.changes ?? null,
      comments: checkin.counts?.comments ?? null,
      stateChanges: checkin.counts?.stateChanges ?? null,
      deployed: checkin.counts?.deployed ?? null,
      summaries: checkin.counts?.summaries ?? null,
      decisions: checkin.counts?.decisions ?? null,
    },
    claims: {
      issues: overview.claims.issues,
      counts: work.claims.counts,
      shouldMove: work.claims.shouldMove,
      series: work.claims.series,
      finished: checkin.claims.finished,
      sessions: overview.claims.sessions,
      records: checkin.claims.records,
    } satisfies Record<string, Coverage>,
    // The hours of each row's tree: no count, so the gap makes the claim partial.
    agentHours: checkin.claims.agentHours,
    history: work.history,
    shouldMoveRows: work.shouldMove.rows.map(({ key }) => key),
    changeRows: checkin.changes.rows.length,
  };
}

type Figures = Awaited<ReturnType<typeof figures>>;

/** The claim that states each figure. */
const claimOf = {
  issues: "issues",
  open: "counts",
  blocked: "counts",
  shouldMove: "shouldMove",
  unclaimed: "shouldMove",
  done: "series",
  finished: "finished",
  linkedSessions: "sessions",
  changes: "records",
  comments: "records",
  stateChanges: "records",
  deployed: "records",
  summaries: "records",
  decisions: "records",
} as const satisfies Record<keyof Figures["values"], keyof Figures["claims"]>;

/**
 * No figure is a 0, and each one is a recorded lower bound or unknown, with a claim that is not
 * complete and states `reason`.
 */
function expectNoBareZero(page: Figures, reason: string) {
  for (const [figure, value] of Object.entries(page.values)) {
    const claim = page.claims[claimOf[figure as keyof typeof claimOf]];
    expect({ figure, zero: value === 0, complete: claim.state === "complete" }).toEqual({
      figure,
      zero: false,
      complete: false,
    });
    expect([figure, claim.detail]).toEqual([figure, expect.stringContaining(reason)]);
  }
  expect(page.agentHours).toMatchObject({ state: "partial", detail: reason });
}

/**
 * Every figure is unknown with `reason`, and none of them is a 0. The rows' tree hours carry no
 * count, so a gap leaves them partial, except a root that the tree read cannot verify, which has
 * no rows whose hours could be recorded (`hours` "unknown").
 */
function expectUnknown(page: Figures, reason: string, hours: "partial" | "unknown" = "partial") {
  for (const [figure, value] of Object.entries(page.values))
    expect([figure, value]).toEqual([figure, null]);
  for (const claim of Object.values(page.claims))
    expect(claim).toMatchObject({ state: "unknown", through: null, detail: reason });
  expect(page.agentHours).toMatchObject({ state: hours, detail: reason });
  expect(page.history).toBeNull();
  expect(page.shouldMoveRows).toEqual([]);
  expect(page.changeRows).toBe(0);
}

let base: Fixture;
let missingLinks: Fixture;

// These read the issue-snapshot receipt alone, as a read model without an authorized tree read has.
beforeAll(async () => {
  base = await overviewFixture(":memory:", { urgent, authorizedTree: false });
  missingLinks = await overviewFixture(":memory:", { urgent, unlinked, authorizedTree: false });
});

afterAll(() => {
  base.close();
  missingLinks.close();
});

describe("Overview issue figures", () => {
  test("populated control: every figure is a recorded number with a complete claim", async () => {
    const page = await figures(base, "DEMO-1");
    expect(page.receipt).toEqual([{ state: "complete", detail: null }]);
    expect(page.values).toEqual({
      issues: 5,
      open: 3,
      blocked: 1,
      shouldMove: 1,
      unclaimed: 1,
      done: 1,
      finished: 1,
      linkedSessions: 2,
      changes: 4,
      comments: 2,
      stateChanges: 1,
      // The fixture records no deploy, and the complete receipt proves the 0.
      deployed: 0,
      summaries: 1,
      decisions: 1,
    });
    for (const claim of Object.values(page.claims)) expect(claim.state).toBe("complete");
    expect(page.agentHours.state).toBe("complete");
    expect(page.shouldMoveRows).toEqual(["DEMO-6"]);
    // A complete receipt proves each point, so the series keeps its 0 points before the finish.
    const points = page.history?.points ?? [];
    expect(points.at(-1)).toMatchObject({ done: 1, total: 5 });
    expect(points.some(({ done }) => done === 0)).toBe(true);
    expect(points.filter(({ done, total }) => done === null || total === null)).toEqual([]);
  });

  test("proved empty: a complete receipt proves each 0", async () => {
    const page = await figures(base, "DEMO-99");
    expect(page.receipt).toEqual([{ state: "complete", detail: null }]);
    expect(page.values).toEqual({
      issues: 0,
      open: 0,
      blocked: 0,
      shouldMove: 0,
      unclaimed: 0,
      done: 0,
      finished: 0,
      linkedSessions: 0,
      changes: 0,
      comments: 0,
      stateChanges: 0,
      deployed: 0,
      summaries: 0,
      decisions: 0,
    });
    for (const claim of Object.values(page.claims))
      expect(claim).toMatchObject({ state: "complete", detail: null });
    expect(page.agentHours).toMatchObject({ state: "complete", detail: null });
    expect(page.history).toEqual({ basis: "scope-at-end", points: [] });
  });

  test("absent receipt: no figure of an empty root is a 0", async () => {
    const saved = base.db
      .query("SELECT rowid, * FROM coverage WHERE source = 'issue snapshots'")
      .all();
    expect(saved).toHaveLength(1);
    base.db.run("DELETE FROM coverage WHERE source = 'issue snapshots'");
    try {
      const page = await figures(base, "DEMO-99");
      expect(page.receipt).toEqual([]);
      expectUnknown(page, unverifiedIssueSnapshotsReason);
      // The recorded figures of the populated root keep their numbers, each claim partial with
      // the same reason.
      const populated = await figures(base, "DEMO-1");
      expect(populated.values).toEqual({
        issues: 5,
        open: 3,
        blocked: 1,
        shouldMove: 1,
        unclaimed: 1,
        done: 1,
        finished: 1,
        linkedSessions: 2,
        changes: 4,
        comments: 2,
        stateChanges: 1,
        // No deploy is recorded, and no receipt proves that 0.
        deployed: null,
        summaries: 1,
        decisions: 1,
      });
      for (const claim of Object.values(populated.claims))
        expect(claim).toMatchObject({ state: "partial", detail: unverifiedIssueSnapshotsReason });
      expect(populated.agentHours).toMatchObject({
        state: "partial",
        detail: unverifiedIssueSnapshotsReason,
      });
    } finally {
      base.db.run(
        `INSERT INTO coverage (source, host, through, state, detail, complete_through)
          VALUES ('issue snapshots', NULL, ?1, 'complete', NULL, ?1)`,
        [fixtureCut.to]
      );
    }
  });

  test("partial receipt: no figure of an empty root is a 0, and a recorded open issue leaves blocked unknown", async () => {
    base.db.run(
      `UPDATE coverage SET state = 'partial', through = NULL, complete_through = NULL, detail = ?
        WHERE source = 'issue snapshots'`,
      [partialReason]
    );
    try {
      const page = await figures(base, "DEMO-99");
      expect(page.receipt).toEqual([{ state: "partial", detail: partialReason }]);
      expectUnknown(page, partialReason);
      // DEMO-6 is one recorded open issue that waits on nothing: the open count stays 1, with a
      // partial claim, and its blocked 0 is unknown.
      const open = await figures(base, "DEMO-6");
      expect(open.values).toMatchObject({ issues: 1, open: 1, blocked: null });
      expect(open.claims.counts).toMatchObject({ state: "partial", detail: partialReason });
    } finally {
      base.db.run(
        `UPDATE coverage SET state = 'complete', through = ?1, complete_through = ?1, detail = NULL
          WHERE source = 'issue snapshots'`,
        [fixtureCut.to]
      );
    }
    // Proved, the same issue's blocked count is a 0.
    const proved = await figures(base, "DEMO-6");
    expect(proved.values).toMatchObject({ issues: 1, open: 1, blocked: 0 });
    expect(proved.claims.counts.state).toBe("complete");
  });

  test("missing snapshot: an issue whose parent is unknown leaves no 0 behind", async () => {
    // The three issues stay in the read model with their records; only their parents are unknown.
    expect(
      missingLinks.db
        .query<{ issue_key: string; title: string | null }, []>(
          `SELECT issue_key, title FROM issues WHERE issue_key IN ('DEMO-2', 'DEMO-3', 'DEMO-6')
            ORDER BY issue_key`
        )
        .all()
    ).toEqual([
      { issue_key: "DEMO-2", title: null },
      { issue_key: "DEMO-3", title: null },
      { issue_key: "DEMO-6", title: null },
    ]);
    expect(
      missingLinks.db
        .query(
          "SELECT count(*) AS n FROM issue_ancestors WHERE issue_key IN ('DEMO-2', 'DEMO-3', 'DEMO-6')"
        )
        .get()
    ).toEqual({ n: 0 });
    const page = await figures(missingLinks, "DEMO-1");
    expect(page.receipt).toEqual([{ state: "partial", detail: missingLinksReason }]);
    // The recorded issue and open counts are lower bounds, so they stay with partial claims.
    expect(page.values.issues).toBe(2);
    expect(page.values.open).toBe(1);
    expect(page.claims.issues).toMatchObject({ state: "partial", detail: missingLinksReason });
    expect(page.claims.counts).toMatchObject({ state: "partial", detail: missingLinksReason });
    // Each figure that the populated control holds at 1 drops to unknown, never to 0.
    expect(page.values).toMatchObject({
      blocked: null,
      shouldMove: null,
      unclaimed: null,
      done: null,
      finished: null,
    });
    for (const figure of ["shouldMove", "series", "finished"] as const)
      expect(page.claims[figure]).toMatchObject({
        state: "unknown",
        through: null,
        detail: missingLinksReason,
      });
    expect(page.history).toBeNull();
    expect(page.shouldMoveRows).toEqual([]);
    expectNoBareZero(page, missingLinksReason);
  });
});

// Every snapshot and the complete issue-snapshot receipt stay; only the ancestor links that
// place DEMO-2 (blocked), DEMO-3 (done) and DEMO-6 (should move) under DEMO-1 are gone.
const unplacedReason =
  "3 issues whose parent is in this selection are not placed under it in the read model. Activity cannot verify which issues belong to this selection.";

describe("Overview issue figures without the ancestor links their parents imply", () => {
  let detached: Fixture;
  let page: Figures;

  beforeAll(async () => {
    detached = await overviewFixture(":memory:", { urgent });
    const deleted = detached.db.run(
      `DELETE FROM issue_ancestors WHERE ancestor = 'DEMO-1'
        AND issue_key IN ('DEMO-2', 'DEMO-3', 'DEMO-6')`
    );
    expect(deleted.changes).toBe(3);
    // The snapshots, their parents and the receipt are all intact.
    expect(
      detached.db
        .query(
          `SELECT n.issue_key, n.parent, i.title IS NOT NULL AS titled FROM issue_tree_nodes n
            JOIN issues i USING (issue_key) WHERE issue_key IN ('DEMO-2', 'DEMO-3', 'DEMO-6')
            ORDER BY issue_key`
        )
        .all()
    ).toEqual(
      ["DEMO-2", "DEMO-3", "DEMO-6"].map((key) => ({ issue_key: key, parent: "DEMO-1", titled: 1 }))
    );
    expect(
      detached.db.query("SELECT state FROM coverage WHERE source = 'issue snapshots'").all()
    ).toEqual([{ state: "complete" }]);
    page = await figures(detached, "DEMO-1");
  });

  afterAll(() => detached.close());

  test("the read marks the issue-snapshot receipt partial with the reason", () => {
    expect(page.receipt).toEqual([{ state: "partial", detail: unplacedReason }]);
  });

  test("headline: the recorded issue count is a lower bound with the reason", () => {
    expect(page.values.issues).toBe(2);
    expect(page.claims.issues).toMatchObject({ state: "partial", detail: unplacedReason });
  });

  test("Open work: the recorded open count is a lower bound with the reason", () => {
    expect(page.values.open).toBe(1);
    expect(page.claims.counts).toMatchObject({ state: "partial", detail: unplacedReason });
  });

  test("blocked: the detached blocked issue leaves the blocked count unknown, not 0", () => {
    expect(page.values.blocked).toBeNull();
    expect(page.claims.counts.detail).toBe(unplacedReason);
  });

  test("Should move: the detached urgent issue leaves the count unknown, not 0", () => {
    expect(page.values.shouldMove).toBeNull();
    expect(page.values.unclaimed).toBeNull();
    expect(page.shouldMoveRows).toEqual([]);
    expect(page.claims.shouldMove).toMatchObject({
      state: "unknown",
      through: null,
      detail: unplacedReason,
    });
  });

  test("completion history: the detached done issue leaves the history unknown, not 0", () => {
    expect(page.values.done).toBeNull();
    expect(page.history).toBeNull();
    expect(page.claims.series).toMatchObject({
      state: "unknown",
      through: null,
      detail: unplacedReason,
    });
  });

  test("Check-in issues done: the detached done issue leaves the count unknown, not 0", () => {
    expect(page.values.finished).toBeNull();
    expect(page.claims.finished).toMatchObject({
      state: "unknown",
      through: null,
      detail: unplacedReason,
    });
  });

  test("Check-in records and the linked sessions: the detached issues' records and sessions leave them unknown, not 0", () => {
    expect(page.values).toMatchObject({
      linkedSessions: null,
      changes: null,
      comments: null,
      stateChanges: null,
      summaries: null,
      decisions: null,
    });
    for (const figure of ["sessions", "records"] as const)
      expect(page.claims[figure]).toMatchObject({
        state: "unknown",
        through: null,
        detail: unplacedReason,
      });
    expect(page.agentHours).toMatchObject({ state: "partial", detail: unplacedReason });
    expectNoBareZero(page, unplacedReason);
  });
});

// Every snapshot is read, but the parents loop, so the walk places those issues under no root.
// Dispatch follows the parents of a loop around it, so a chain through a loop repeats its issues.
// Without a tree read the walk is over the snapshots' parents; with one it is over the parents
// that the access check confirmed, which the fixture's Dispatch states as the snapshots do.
const loops = [
  {
    loop: "a parent cycle",
    // DEMO-2 (blocked, with session-one) and DEMO-3 (done, with session-two) name each other.
    parents: { "DEMO-2": ["DEMO-3", "DEMO-2", "DEMO-3"], "DEMO-3": ["DEMO-2", "DEMO-3", "DEMO-2"] },
    unplaced: 2,
    unknown: ["blocked", "done", "finished", "linkedSessions"],
    series: "unknown",
  },
  {
    loop: "a parent cycle that leaves the done issue",
    // DEMO-2 (blocked) and DEMO-6 (should move) name each other; DEMO-3 stays done under DEMO-1.
    parents: { "DEMO-2": ["DEMO-6", "DEMO-2", "DEMO-6"], "DEMO-6": ["DEMO-2", "DEMO-6", "DEMO-2"] },
    unplaced: 2,
    unknown: ["blocked", "shouldMove", "unclaimed"],
    series: "lower bound",
  },
  {
    loop: "an issue that names itself as parent",
    // DEMO-6 is the one issue that should move.
    parents: { "DEMO-6": ["DEMO-6", "DEMO-6"] },
    unplaced: 1,
    unknown: ["shouldMove", "unclaimed"],
    series: "lower bound",
  },
] as const;
const treeReads = [
  { read: "without a tree read", authorizedTree: false },
  { read: "with the access check's tree read", authorizedTree: true },
] as const;

describe.each(loops.flatMap((loop) => treeReads.map((read) => ({ ...loop, ...read }))))(
  "Overview issue figures with $loop, $read",
  ({ parents, unplaced, unknown, series, authorizedTree }) => {
    let looped: Fixture;
    let page: Figures;

    beforeAll(async () => {
      looped = await overviewFixture(":memory:", { urgent, parents, authorizedTree });
      page = await figures(looped, "DEMO-1");
    });

    test("the refresh marks the issue-snapshot receipt partial with the reason", () => {
      expect(page.receipt).toEqual([{ state: "partial", detail: loopReason(unplaced) }]);
    });

    test("no receipt lists the walk's own issue tree row: a tree states it in its issue snapshots, a project or all projects in its hours", async () => {
      for (const scope of ["DEMO-1", { project: "DEMO" }, { scope: "all" }] as const) {
        const { sources, treeRead } = await figures(looped, scope);
        if (!authorizedTree)
          expect([
            scope,
            sources.includes("issue snapshots"),
            sources.includes("issue tree"),
          ]).toEqual([scope, true, false]);
        // The tree read lists its own row for a root, complete because the check confirmed each
        // parent; the loop stays in the walk's row, which the issue snapshots state.
        else
          expect([scope, sources.includes("issue snapshots"), treeRead]).toEqual([
            scope,
            true,
            typeof scope === "string" ? [{ state: "complete", detail: null }] : [],
          ]);
      }
    });

    test("each figure the loop takes issues from is unknown or a lower bound, never 0", () => {
      for (const figure of unknown) expect([figure, page.values[figure]]).toEqual([figure, null]);
      expectNoBareZero(page, loopReason(unplaced));
    });

    test("each completion point is unknown or a lower bound, never 0", () => {
      if (series === "unknown") expect(page.history).toBeNull();
      else {
        const points = page.history?.points ?? [];
        expect(points.at(-1)?.done).toBe(1);
        expect(points.filter(({ done, total }) => done === 0 || total === 0)).toEqual([]);
        expect(points.some(({ done }) => done === null)).toBe(true);
        expect(page.claims.series).toMatchObject({
          state: "partial",
          detail: loopReason(unplaced),
        });
      }
    });

    test("an empty root under the same receipt shows each figure as unknown", async () => {
      const empty = await figures(looped, "DEMO-99");
      // With a tree read, the root that the check does not hold gives the tree read's reason to
      // every figure, its tree hours too.
      if (authorizedTree)
        expectUnknown(
          empty,
          "The full tree count is unknown. Activity could not verify every requested root in the historical issue list. Requested roots Activity cannot verify: DEMO-99.",
          "unknown"
        );
      else expectUnknown(empty, loopReason(unplaced));
    });

    test("a project or all projects picks its issues by project, so the loop leaves its counts complete, but each row's tree hours read the walk and are partial", async () => {
      for (const scope of [{ project: "DEMO" }, { scope: "all" }] as const) {
        const scoped = await figures(looped, scope);
        expect([scope, scoped.receipt]).toEqual([scope, [{ state: "complete", detail: null }]]);
        for (const [name, claim] of Object.entries(scoped.claims))
          expect([scope, name, claim.state, claim.detail ?? ""]).toEqual([
            scope,
            name,
            "complete",
            expect.not.stringContaining("never reach a top-level issue"),
          ]);
        // A row's tree is its issue and every issue the walk places below it, so the loop can
        // leave issues out of it.
        expect([scope, scoped.agentHours]).toEqual([
          scope,
          expect.objectContaining({ state: "partial", detail: loopReason(unplaced) }),
        ]);
      }
    });
  }
);

test("a completion point before any issue of the selection is unknown under the gap, never 0 in scope", async () => {
  // DEMO-3 is created 6 hours before the cut, so the series has earlier points with nothing in
  // scope; DEMO-6 names itself, so no receipt proves those 0s.
  const late = await overviewFixture(":memory:", { urgent, late: ["DEMO-3"] });
  const looped = await overviewFixture(":memory:", {
    urgent,
    late: ["DEMO-3"],
    parents: { "DEMO-6": ["DEMO-6", "DEMO-6"] },
  });
  try {
    const proved = (await figures(late, "DEMO-3")).history?.points ?? [];
    expect(proved.some(({ total }) => total === 0)).toBe(true);
    const page = await figures(looped, "DEMO-3");
    const points = page.history?.points ?? [];
    expect(points.at(-1)).toMatchObject({ total: 1, done: 1 });
    expect(points.filter(({ total }) => total === 0)).toEqual([]);
    expect(points.filter(({ total }) => total === null).length).toBe(
      proved.filter(({ total }) => total === 0).length
    );
    expect(page.claims.series).toMatchObject({ state: "partial", detail: loopReason(1) });
  } finally {
    late.close();
    looped.close();
  }
});

test("a project or all projects whose read model holds no walk receipt reads its tree hours as partial with that reason", async () => {
  const fixture = await overviewFixture(":memory:", { urgent });
  const scopes = [{ project: "DEMO" }, { scope: "all" }] as const;
  try {
    for (const scope of scopes)
      expect([scope, (await figures(fixture, scope)).agentHours.state]).toEqual([
        scope,
        "complete",
      ]);
    // A read model from before the walk had its own receipt holds none until the next refresh.
    fixture.db.run("DELETE FROM coverage WHERE source = 'issue tree'");
    for (const scope of scopes) {
      const read = await figures(fixture, scope);
      expect([scope, read.agentHours]).toEqual([
        scope,
        expect.objectContaining({ state: "partial", detail: noWalkDetail }),
      ]);
      expect([scope, read.receipt]).toEqual([scope, [{ state: "complete", detail: null }]]);
    }
    // An issue tree checks its ancestor links against the parents itself.
    expect((await figures(fixture, "DEMO-1")).receipt).toEqual([
      { state: "complete", detail: null },
    ]);
  } finally {
    fixture.close();
  }
});
