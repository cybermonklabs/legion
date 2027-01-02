import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { unverifiedIssueSnapshotsReason } from "../../../shared/issue-coverage";
import { type OverviewFixture as Fixture, fixtureCut, overviewFixture } from "./claims-fixture";
import { type StuckOverview, stuckOverviewPath, stuckOverviewSchema } from "./stuck-contract";

/**
 * The stuck list takes the selection's issues, and the pull requests credited to them, from the
 * issue snapshots, so its count is proved only when the issue-snapshot receipt proves which
 * issues belong to the selection. These read the registered route of a model published by the
 * real refresh, in the states of that proof: absent, partial, a missing snapshot, a missing
 * ancestry link, a loop of parents (a cycle or an issue that names itself), a proved empty
 * selection and a populated control. Under a gap the count is never a bare 0: it is unknown with
 * the reason when nothing is recorded, else the recorded count with the reason beside it.
 */

const partialReason = "Some issue snapshots could not be read from the store.";
const missingLinksReason =
  "3 issues in the read model have no retained snapshot. Their titles, states, and ancestors are unknown.";
const unplacedReason =
  "3 issues whose parent is in this selection are not placed under it in the read model. Activity cannot verify which issues belong to this selection.";
const loopReason = (count: number) =>
  count === 1
    ? "1 issue in the read model has parents that never reach a top-level issue, because the parents that the snapshots read say run into a loop. Its ancestors are unknown."
    : `${count} issues in the read model have parents that never reach a top-level issue, because the parents that the snapshots read say run into a loop. Their ancestors are unknown.`;
// The issues whose snapshots the missing-link read model lacks, and whose links the detached one
// loses; their records stay.
const unlinked = ["DEMO-2", "DEMO-3", "DEMO-6"];

async function stuck(f: Fixture, root: string) {
  const response = await f.get(stuckOverviewPath, { root });
  expect(response.status).toBe(200);
  return stuckOverviewSchema.parse(response.body);
}

const listed = (page: StuckOverview) =>
  page.rows.map(({ item }) => (item.kind === "issue" ? item.key : `#${item.number}`));

/** Nothing is recorded, so the count is unknown with `reason`, not a 0. */
function expectUnknown(page: StuckOverview, reason: string) {
  expect(page).toMatchObject({ total: null, recordedCount: null, rows: [], next: null });
  expect(page.countReason).toContain(reason);
}

/** The recorded items stay listed, and the count beside them gives `reason`. */
function expectRecorded(page: StuckOverview, reason: string, items: readonly string[]) {
  expect(listed(page)).toEqual([...items]);
  expect(page).toMatchObject({ total: null, recordedCount: items.length });
  expect(page.countReason).toContain(reason);
}

let base: Fixture;
let control: { populated: string[]; empty: StuckOverview };

beforeAll(async () => {
  base = await overviewFixture();
  control = { populated: listed(await stuck(base, "DEMO-1")), empty: await stuck(base, "DEMO-99") };
});

afterAll(() => base.close());

describe("stuck work under each state of the issue-snapshot receipt", () => {
  test("populated control: a complete receipt lists the recorded items and gives no snapshot reason", async () => {
    const page = await stuck(base, "DEMO-1");
    expect(page.receipt.coverage.filter(({ source }) => source === "issue snapshots")).toEqual([
      expect.objectContaining({ host: null, state: "complete", detail: null }),
    ]);
    expect(control.populated).toContain("DEMO-6");
    expect(page.recordedCount).toBe(control.populated.length);
    expect(page.countReason).not.toContain(unverifiedIssueSnapshotsReason);
  });

  test("proved empty: a complete receipt proves the 0 of a root with no issues", () => {
    expect(control.empty).toMatchObject({ recordedCount: 0, rows: [] });
    expect(control.empty.countReason).not.toContain(unverifiedIssueSnapshotsReason);
  });

  test("absent receipt: an empty root's count is unknown with the reason, and a populated one is recorded with it", async () => {
    base.db.run("DELETE FROM coverage WHERE source = 'issue snapshots'");
    try {
      expectUnknown(await stuck(base, "DEMO-99"), unverifiedIssueSnapshotsReason);
      expectRecorded(
        await stuck(base, "DEMO-1"),
        unverifiedIssueSnapshotsReason,
        control.populated
      );
    } finally {
      base.db.run(
        `INSERT INTO coverage (source, host, through, state, detail, complete_through)
          VALUES ('issue snapshots', NULL, ?1, 'complete', NULL, ?1)`,
        [fixtureCut.to]
      );
    }
  });

  test("partial receipt: an empty root's count is unknown with the reason, and a populated one is recorded with it", async () => {
    base.db.run(
      `UPDATE coverage SET state = 'partial', through = NULL, complete_through = NULL, detail = ?
        WHERE source = 'issue snapshots'`,
      [partialReason]
    );
    try {
      expectUnknown(await stuck(base, "DEMO-99"), partialReason);
      expectRecorded(await stuck(base, "DEMO-1"), partialReason, control.populated);
    } finally {
      base.db.run(
        `UPDATE coverage SET state = 'complete', through = ?1, complete_through = ?1, detail = NULL
          WHERE source = 'issue snapshots'`,
        [fixtureCut.to]
      );
    }
  });
});

describe.each([
  {
    state: "issues with no snapshot",
    build: () => overviewFixture(":memory:", { unlinked }),
    reason: missingLinksReason,
    treeOnly: false,
  },
  {
    state: "deleted ancestor links",
    build: async () => {
      const detached = await overviewFixture();
      const deleted = detached.db.run(
        `DELETE FROM issue_ancestors WHERE ancestor = 'DEMO-1'
          AND issue_key IN (${unlinked.map(() => "?").join(", ")})`,
        unlinked
      );
      expect(deleted.changes).toBe(unlinked.length);
      return detached;
    },
    reason: unplacedReason,
    // The read checks only the selected root's tree, so a root with no issues stays proved empty.
    treeOnly: true,
  },
  {
    state: "a parent cycle",
    build: () =>
      overviewFixture(":memory:", {
        // Dispatch follows the parents of a loop around it, so a chain through a loop repeats it.
        parents: {
          "DEMO-2": ["DEMO-6", "DEMO-2", "DEMO-6"],
          "DEMO-6": ["DEMO-2", "DEMO-6", "DEMO-2"],
        },
      }),
    reason: loopReason(2),
    treeOnly: false,
  },
  {
    state: "an issue that names itself as parent",
    build: () => overviewFixture(":memory:", { parents: { "DEMO-6": ["DEMO-6", "DEMO-6"] } }),
    reason: loopReason(1),
    treeOnly: false,
  },
] as const)("stuck work with $state", ({ build, reason, treeOnly }) => {
  let fixture: Fixture;
  let page: StuckOverview;

  beforeAll(async () => {
    fixture = await build();
    page = await stuck(fixture, "DEMO-1");
  });

  afterAll(() => fixture.close());

  test("the read marks the issue-snapshot receipt partial with the reason", () => {
    expect(page.receipt.coverage.filter(({ source }) => source === "issue snapshots")).toEqual([
      expect.objectContaining({ host: null, state: "partial", detail: reason }),
    ]);
  });

  test("the issue that leaves the tree is not listed, and the recorded count gives the reason", () => {
    expect(listed(page)).not.toContain("DEMO-6");
    expectRecorded(
      page,
      reason,
      control.populated.filter((item) => listed(page).includes(item))
    );
  });

  test("an empty root under the same receipt reads unknown with the reason, never 0", async () => {
    const empty = await stuck(fixture, "DEMO-99");
    if (treeOnly) expect(empty).toMatchObject({ recordedCount: 0, rows: [] });
    else expectUnknown(empty, reason);
  });
});
