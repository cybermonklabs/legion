import { expect, test } from "bun:test";
import { readPullHolds } from "../../pulls/holds";
import { preparePulls } from "../../pulls/schema";
import { type Checkin, checkinSchema } from "./contract";
import { bounds, cut, dispatch, epoch, fixture, iso } from "./fixture";

const repo = "example/pine";

const creditChange = (id: string, number: number, to: string, at: number, observed = at + 1) =>
  dispatch(
    id,
    "issue.pull_request_attribution_changed",
    at,
    { repo, number, to },
    { issueKey: to, observed }
  );

async function readAt(
  f: { get: (route: "", params: URLSearchParams) => Response | Promise<Response> },
  observedAt: string
) {
  const params = new URLSearchParams({ root: "MAPLE-3001", ...bounds, observedAt });
  const response = await f.get("", params);
  expect(response.status).toBe(200);
  return checkinSchema.parse(await response.json());
}

const mergesOf = (checkin: Checkin) => ({
  count: checkin.pullCounts?.merged,
  rows: checkin.doneByIssue?.rows.flatMap(({ key, pulls }) =>
    pulls.map(({ number, creditAtMerge }) => [key, number, creditAtMerge])
  ),
});

test("Check-in keeps prepared Pulls rows within each database at the same generation and cut", async () => {
  for (const number of [71, 72]) {
    const root = "MAPLE-3001";
    const f = await fixture([creditChange("1", number, root, 5)], readPullHolds);
    try {
      const merge = epoch + 50;
      const title = `Merge ${number}`;
      f.db.run("INSERT INTO pulls_credit VALUES (?, ?, ?, 'MAPLE', 'merged', ?)", [
        root,
        repo,
        number,
        merge,
      ]);
      f.db.run(
        `INSERT INTO pulls_snapshot
          (repo, number, received, id, updated, merged_at, state, title, search)
          VALUES (?, ?, ?, ?, ?, ?, 'merged', ?, ?)`,
        [repo, number, epoch + 55, String(number), merge, merge, title, title]
      );
      preparePulls(
        f.db,
        { generation: "first", captured: cut.observedAt, observedAt: cut.observedAt },
        "all"
      );
      const checkin = await readAt(f, iso(100));
      expect(mergesOf(checkin)).toEqual({ count: 1, rows: [[root, number, root]] });
    } finally {
      f.close();
    }
  }
});

test("the merge count and title mentions use Dispatch credit at merge across transfers", async () => {
  const f = await fixture(
    [
      creditChange("1", 31, "MAPLE-3013", 5),
      creditChange("2", 32, "MAPLE-3013", 5),
      creditChange("3", 33, "MAPLE-3001", 5),
      creditChange("4", 34, "MAPLE-3013", 5),
      creditChange("5", 35, "MAPLE-3013", 5),
      creditChange("6", 31, "MAPLE-3001", 120),
      creditChange("7", 33, "MAPLE-3013", 120),
      creditChange("8", 35, "MAPLE-3001", 45, 180),
      creditChange("9", 35, "MAPLE-3013", 125),
    ],
    readPullHolds
  );
  try {
    const credit = f.db.query(`INSERT INTO pulls_credit
      VALUES (?, ?, ?, 'MAPLE', 'merged', ?)`);
    const snapshot = f.db.query(`INSERT INTO pulls_snapshot
      (repo, number, received, id, updated, merged_at, state, title, search)
      VALUES (?, ?, ?, ?, ?, ?, 'merged', ?, ?)`);
    const mergedAt = epoch + 50;
    const titleWithMentions = "Prepare integration (maple-3001) and Maple-3001";
    for (const [number, issue, title] of [
      [31, "MAPLE-3001", titleWithMentions],
      [32, "MAPLE-3013", "Move MAPLE-30010 _MAPLE-3001 MAPLE-3001_ -MAPLE-3001 MAPLE-3001-"],
      [33, "MAPLE-3013", "Finish MAPLE-3001"],
      [34, "MAPLE-3013", "Replace the index"],
      [35, "MAPLE-3013", "MAPLE-3001 recording"],
    ] as const) {
      credit.run(issue, repo, number, mergedAt);
      snapshot.run(repo, number, epoch + 55, String(number), mergedAt, mergedAt, title, title);
    }
    const renamed = "Changed title mentions MAPLE-3001";
    snapshot.run(repo, 34, epoch + 130, "34-renamed", epoch + 120, mergedAt, renamed, renamed);
    preparePulls(
      f.db,
      { generation: "first", captured: cut.observedAt, observedAt: cut.observedAt },
      "all"
    );

    const early = await readAt(f, iso(100));
    const atReceipt = await readAt(f, iso(180));
    const late = await readAt(f, iso(300));
    expect(early.pullTitleMentions?.rows[0]).toEqual({
      repository: repo,
      number: 31,
      title: titleWithMentions,
      mentionedIssueKeys: ["MAPLE-3001"],
      creditedIssueKey: "MAPLE-3013",
      mergedAt: iso(50),
      href: `https://github.com/${repo}/pull/31`,
    });
    const mentions = (checkin: Checkin) =>
      checkin.pullTitleMentions?.rows.map(({ number, creditedIssueKey }) => [
        number,
        creditedIssueKey,
      ]);
    expect([mentions(early), mentions(atReceipt), mentions(late)]).toEqual([
      [
        [31, "MAPLE-3013"],
        [35, "MAPLE-3013"],
      ],
      [
        [31, "MAPLE-3013"],
        [34, "MAPLE-3013"],
        [35, "MAPLE-3013"],
      ],
      [
        [31, "MAPLE-3013"],
        [34, "MAPLE-3013"],
      ],
    ]);
    expect([mergesOf(early), mergesOf(atReceipt), mergesOf(late)]).toEqual([
      { count: 1, rows: [["MAPLE-3001", 33, "MAPLE-3001"]] },
      { count: 1, rows: [["MAPLE-3001", 33, "MAPLE-3001"]] },
      {
        count: 2,
        rows: [
          ["MAPLE-3001", 35, "MAPLE-3001"],
          ["MAPLE-3001", 33, "MAPLE-3001"],
        ],
      },
    ]);

    f.db.run("UPDATE surface_preparations SET observed_at = ? WHERE surface = 'overview'", [
      epoch + 180,
    ]);
    const limited = await readAt(f, iso(300));
    expect([limited.observedAt, limited.pullsObservedAt]).toEqual([iso(180), iso(300)]);
    expect(mergesOf(limited)).toEqual({
      count: 1,
      rows: [["MAPLE-3001", 33, "MAPLE-3001"]],
    });
    expect(mentions(limited)).toEqual([
      [31, "MAPLE-3013"],
      [34, "MAPLE-3013"],
      [35, "MAPLE-3013"],
    ]);
  } finally {
    f.close();
  }
});

test("a title mention with credit to an excluded issue is withheld", async () => {
  const f = await fixture([creditChange("1", 38, "MAPLE-3002", 5)], readPullHolds);
  try {
    const title = "Finish MAPLE-3001";
    const mergedAt = epoch + 50;
    f.db.run("INSERT INTO pulls_credit VALUES ('MAPLE-3002', ?, 38, 'MAPLE', 'merged', ?)", [
      repo,
      mergedAt,
    ]);
    f.db.run(
      `INSERT INTO pulls_snapshot
        (repo, number, received, id, updated, merged_at, state, title, search)
        VALUES (?, 38, ?, '38', ?, ?, 'merged', ?, ?)`,
      [repo, epoch + 55, mergedAt, mergedAt, title, title]
    );
    preparePulls(
      f.db,
      { generation: "first", captured: cut.observedAt, observedAt: cut.observedAt },
      "all"
    );

    const visible = (await readAt(f, iso(300))).pullTitleMentions;
    expect(visible?.rows).toMatchObject([
      { number: 38, creditedIssueKey: "MAPLE-3002", mentionedIssueKeys: ["MAPLE-3001"] },
    ]);

    f.db.run("DELETE FROM issue_tree_nodes WHERE issue_key = 'MAPLE-3002'");
    f.db.run("INSERT INTO issue_tree_exclusions VALUES ('MAPLE-3002')");
    const excluded = (await readAt(f, iso(300))).pullTitleMentions;
    expect(excluded?.rows).toEqual([]);
    expect(excluded?.reason).toMatch(/\S/);
    expect(excluded?.reason).not.toBe(visible?.reason);
  } finally {
    f.close();
  }
});

test("a current link without credit evidence at merge leaves the merge count partial", async () => {
  const f = await fixture(
    [creditChange("1", 36, "MAPLE-3001", 120), creditChange("2", 37, "MAPLE-3001", 5)],
    readPullHolds
  );
  try {
    for (const number of [36, 37]) {
      const title = `MAPLE-3001 update ${number}`;
      f.db.run("INSERT INTO pulls_credit VALUES ('MAPLE-3001', ?, ?, 'MAPLE', 'merged', ?)", [
        repo,
        number,
        epoch + 50,
      ]);
      f.db.run(
        `INSERT INTO pulls_snapshot
          (repo, number, received, id, updated, merged_at, state, title, search)
          VALUES (?, ?, ?, ?, ?, ?, 'merged', ?, ?)`,
        [repo, number, epoch + 55, String(number), epoch + 50, epoch + 50, title, title]
      );
    }
    f.db.run(
      "INSERT INTO pulls_newest_cut (singleton, observed_at, history_revision) VALUES (1, ?, 1)",
      [cut.observedAt]
    );
    preparePulls(
      f.db,
      { generation: "first", captured: cut.observedAt, observedAt: cut.observedAt },
      "all"
    );
    const checkin = await readAt(f, iso(300));
    expect(mergesOf(checkin)).toEqual({
      count: 1,
      rows: [["MAPLE-3001", 37, "MAPLE-3001"]],
    });
    expect(checkin.claims.merged.state).toBe("partial");
    expect(checkin.claims.merged.detail).toMatch(/Dispatch.*credit/i);
    expect(checkin.pullTitleMentions?.rows).toEqual([]);
    expect(checkin.pullTitleMentions?.reason).toMatch(/Dispatch.*credit/i);
  } finally {
    f.close();
  }
});

test("approval evidence must establish the head before Check-in labels a pull approved", async () => {
  const f = await fixture([], () => ({
    ...{
      merged: { rows: [], next: null, total: 0 },
      behind: null,
      coverage: [],
    },
    open: {
      rows: [false, true].map((verified, index) => ({
        repo,
        number: 41 + index,
        title: "Update the request",
        issueKeys: ["MAPLE-3001"],
        draft: false,
        updatedAt: iso(50),
        url: `https://github.com/${repo}/pull/${41 + index}`,
        hold: null,
        behind: false,
        decision: "approved",
        headApproval: verified
          ? { approved: true, reason: null }
          : { approved: null, reason: "GitHub's review did not identify this head." },
      })),
      next: null,
      total: 2,
      held: 0,
      unknown: 0,
    },
  }));
  try {
    const { notMerged } = f.read();
    const groups = new Map(notMerged?.groups.map((group) => [group.reason, group.rows]));
    expect(groups.get("approved")?.map(({ number }) => number)).toEqual([42]);
    expect(groups.get("reason_not_known")?.map(({ number }) => number)).toEqual([41]);
    expect(groups.get("reason_not_known")?.[0]?.headApproval?.reason).toContain("head");
  } finally {
    f.close();
  }
});
