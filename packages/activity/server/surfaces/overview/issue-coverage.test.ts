import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import type { Coverage } from "../../../shared/contract";
import { unverifiedIssueSnapshotsReason } from "../../../shared/issue-coverage";
import { checkinSchema } from "./checkin/contract";
import {
  type OverviewFixture as Fixture,
  fixtureCut,
  fixtureSince,
  overviewFixture,
} from "./claims-fixture";
import { overviewSchema } from "./contract";

/**
 * Each Overview figure that counts the selection's issues is complete only when the issue-snapshot
 * receipt proves which issues belong to the selection. These read the registered routes of a
 * model published by the real refresh, in five states of that proof: absent, partial, a missing
 * ancestry link, a proved empty selection and a populated control.
 */

const partialReason = "Some issue snapshots could not be read from the store.";
const missingLinksReason =
  "3 issues in the read model have no retained snapshot. Their titles, states, and ancestors are unknown.";
// DEMO-6 carries critical priority, so it is on the should-move card while DEMO-1 holds it.
const urgent = ["DEMO-6"];
// The three issues whose snapshots the missing-link read model lacks: DEMO-2 is the one blocked
// issue, DEMO-3 the one done, and DEMO-6 the one that should move. Their records stay.
const unlinked = ["DEMO-2", "DEMO-3", "DEMO-6"];

async function figures(f: Fixture, root: string) {
  const query = { root, since: fixtureSince };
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
    values: {
      issues: overview.activity.issues,
      open: work.counts?.open ?? null,
      blocked: work.counts === null ? null : work.counts.blocked,
      shouldMove: work.shouldMove.count,
      unclaimed: work.shouldMove.unclaimed,
      done: work.history === null ? null : (work.history.points.at(-1)?.done ?? 0),
      finished: checkin.counts?.finished ?? null,
    },
    claims: {
      issues: overview.claims.issues,
      counts: work.claims.counts,
      shouldMove: work.claims.shouldMove,
      series: work.claims.series,
      finished: checkin.claims.finished,
    } satisfies Record<string, Coverage>,
    history: work.history,
    shouldMoveRows: work.shouldMove.rows.map(({ key }) => key),
  };
}

type Figures = Awaited<ReturnType<typeof figures>>;

/** Every issue figure is unknown with `reason`, and none of them is a 0. */
function expectUnknown(page: Figures, reason: string) {
  expect(page.values).toEqual({
    issues: null,
    open: null,
    blocked: null,
    shouldMove: null,
    unclaimed: null,
    done: null,
    finished: null,
  });
  for (const claim of Object.values(page.claims))
    expect(claim).toMatchObject({ state: "unknown", through: null, detail: reason });
  expect(page.history).toBeNull();
  expect(page.shouldMoveRows).toEqual([]);
}

let base: Fixture;
let missingLinks: Fixture;

beforeAll(async () => {
  base = await overviewFixture(":memory:", { urgent });
  missingLinks = await overviewFixture(":memory:", { urgent, unlinked });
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
    });
    for (const claim of Object.values(page.claims)) expect(claim.state).toBe("complete");
    expect(page.shouldMoveRows).toEqual(["DEMO-6"]);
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
    });
    for (const claim of Object.values(page.claims))
      expect(claim).toMatchObject({ state: "complete", detail: null });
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
      });
      for (const claim of Object.values(populated.claims))
        expect(claim).toMatchObject({ state: "partial", detail: unverifiedIssueSnapshotsReason });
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
});
