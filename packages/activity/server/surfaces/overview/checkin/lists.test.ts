import { expect, test } from "bun:test";
import type { Selection } from "../../../../shared/contract";
import { type MergedPull, type OpenPull, readPullHolds } from "../../pulls/holds";
import { preparePulls } from "../../pulls/schema";
import { type Checkin, checkinPageSchema, checkinSchema, doneRows } from "./contract";
import { bounds, cut, dispatch, epoch, failure, fixture, iso, selection } from "./fixture";
import type { IssueHoursReader, PullHoldsReader } from "./index";

function mergeCredits(rows: readonly Pick<MergedPull, "repo" | "number" | "issueKeys">[]) {
  return rows.map(({ repo, number, issueKeys }) => {
    const to = issueKeys[0] ?? expect.unreachable();
    return dispatch(
      String(200 + number),
      "issue.pull_request_attribution_changed",
      5,
      { repo, number, to },
      { issueKey: to }
    );
  });
}

test.each([false, true])(
  "Done first and continuation pages include build time only on opt-in %s",
  async (withTime) => {
    const repository = "example/one";
    const ref = "a".repeat(40);
    const merges = Array.from({ length: 12 }, (_, index) => ({
      repo: repository,
      number: 100 + index,
      title: `Change ${100 + index}`,
      issueKeys: [`MAPLE-${3001 + index}`],
      mergedAt: iso(55),
      behind: false,
      url: `https://github.com/example/one/pull/${100 + index}`,
    }));
    const f = await fixture(mergeCredits(merges), () => ({
      open: { rows: [], next: null, total: 0, held: 0, unknown: 0 },
      merged: { rows: merges, next: null, total: merges.length },
      behind: null,
      coverage: [],
    }));
    try {
      for (const { number, issueKeys } of merges) {
        const key = issueKeys[0] ?? expect.unreachable();
        f.db.run("INSERT OR IGNORE INTO issues (issue_key, project) VALUES (?, 'MAPLE')", [key]);
        f.db.run(
          "INSERT OR IGNORE INTO issue_tree_nodes VALUES (?, 'MAPLE', NULL, NULL, NULL, 1)",
          [key]
        );
        f.db.run("INSERT INTO pulls_credit VALUES (?, ?, ?, 'MAPLE', 'merged', ?)", [
          key,
          repository,
          number,
          epoch + 55,
        ]);
        f.db.run("INSERT INTO overview_deploy_merged VALUES (?, ?, ?, ?)", [
          repository,
          number,
          ref,
          epoch + 56,
        ]);
        f.db.run("INSERT INTO overview_deploy_merge VALUES (?, ?, ?, ?, 2, 1, NULL)", [
          repository,
          number,
          ref,
          epoch + 55,
        ]);
      }
      f.db.run("INSERT INTO overview_deploy_publication VALUES ('first', ?, ?)", [
        epoch + 245,
        epoch,
      ]);
      const headers: Record<string, string> = withTime ? { "Activity-Build-Observation": "1" } : {};
      const query = new URLSearchParams({
        root: "MAPLE-3001",
        ...bounds,
        since: iso(30),
        observedAt: iso(250),
      });
      for (const merge of merges.slice(1))
        query.append("related", merge.issueKeys[0] ?? expect.unreachable());
      const first = await f.get("", query, headers);
      expect(first.status).toBe(200);
      const firstPage = checkinSchema.parse(await first.json()).doneByIssue ?? expect.unreachable();
      expect(firstPage.rows).toHaveLength(10);
      query.set("section", "doneByIssue");
      query.set("cursor", firstPage.next ?? expect.unreachable());
      const continuation = await f.get("/page", query, headers);
      expect(continuation.status).toBe(200);
      const tail = checkinPageSchema.parse(await continuation.json());
      if (tail.section !== "doneByIssue") throw new Error("Expected the continuation of Done");
      expect(tail.page.rows).toHaveLength(2);
      const rows = [...firstPage.rows, ...tail.page.rows].flatMap(({ pulls }) => pulls);
      expect(rows.map(({ number }) => number)).toEqual([
        100, 101, 102, 103, 104, 105, 106, 107, 108, 109, 110, 111,
      ]);
      for (const { production } of rows)
        expect(production).toEqual({
          deployed: 1,
          affected: 2,
          reason: null,
          ...(withTime ? { observedAt: iso(245) } : {}),
        });
    } finally {
      f.close();
    }
  }
);

/**
 * One page of a Pulls list as readPullHolds gives it: at most `limit` rows, with a default page
 * smaller than these tests' lists, so a check-in that leaned on the default would miss rows.
 */
function pullsPage<T>(rows: readonly T[], limit = 2) {
  return { rows: rows.slice(0, limit), next: rows.length > limit ? "more" : null };
}

test("each open pull request keeps its own hold record, else the link to its issue's first open prerequisite, else no recorded reason; a merge keeps the credit it had when it merged", async () => {
  const calls: Parameters<PullHoldsReader>[2][] = [];
  const pull = (number: number, issueKey: string) => ({
    repo: "example/one",
    number,
    title: `Change ${number}`,
    decision: null,
    draft: false,
    behind: false,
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
      { ...pull(1, "MAPLE-3002"), hold: review },
      pull(2, "MAPLE-3002"),
      pull(3, "MAPLE-3001"),
      pull(5, "MAPLE-3003"),
      pull(6, "MAPLE-3004"),
      pull(7, "MAPLE-3005"),
    ];
    const merged = [
      {
        repo: "example/one",
        number: 4,
        title: "Change 4",
        issueKeys: ["MAPLE-3002"],
        mergedAt: iso(50),
        behind: false,
        url: "https://github.com/example/one/pull/4",
      },
    ];
    return {
      open: { ...pullsPage(open, options.limit), total: open.length, held: 1, unknown: 3 },
      merged: { ...pullsPage(merged, options.limit), total: merged.length },
      behind: null,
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
    [
      credit("1", 45, "MAPLE-3001"),
      credit("2", 48, "MAPLE-3013", 260),
      credit("3", 55, "MAPLE-3002"),
    ],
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
    blocker("MAPLE-3014", "todo", "open");
    blocker("MAPLE-3015", "in_progress", "open");
    blocker("MAPLE-3016", "done", "done");
    blocker("MAPLE-3017", "todo", "open");
    const fourBlockers = ["MAPLE-3014", "MAPLE-3015", "MAPLE-3016", "MAPLE-3017"];
    waiting("MAPLE-3002", 5, 6, "Root B", fourBlockers);
    waiting("MAPLE-3002", 7, 8, "Root B renamed", fourBlockers);
    waiting("MAPLE-3001", 9, 10, "Root A", ["MAPLE-3014", "MAPLE-3015"]);
    waiting("MAPLE-3004", 250, 251, "Linked after the cutoff", ["MAPLE-3014"]);
    waiting("MAPLE-3005", 50, 260, "Received late", ["MAPLE-3014"]);

    const holds = (checkin: Checkin) =>
      new Map(
        (checkin.notMerged?.groups ?? []).flatMap(({ rows }) =>
          rows.map(({ number, hold }) => [number, hold] as const)
        )
      );
    const atCut = checkinSchema.parse(f.read({ since: iso(30) }));
    const cutoffs = () => calls.map(({ observedAt, since }) => ({ observedAt, since }));
    expect(cutoffs()).toEqual([{ observedAt: cut.observedAt, since: epoch + 31 }]);
    expect((atCut.notMerged?.groups ?? []).reduce((sum, { count }) => sum + count, 0)).toBe(6);
    expect(atCut.pullCounts).toEqual({ open: 6, merged: 0, unknown: 3 });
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
      href: "https://dispatch.example.org/issues/MAPLE-3002",
    });
    const two = held.get(3);
    expect(two).toMatchObject({
      kind: "dependency",
      outcome: null,
      at: iso(9),
      receivedAt: iso(10),
      href: "https://dispatch.example.org/issues/MAPLE-3001",
    });
    const threeLabel = three?.label ?? expect.unreachable();
    const twoLabel = two?.label ?? expect.unreachable();
    expect(threeLabel.indexOf("MAPLE-3002")).toBeGreaterThanOrEqual(0);
    expect(threeLabel.indexOf("MAPLE-3002")).toBeLessThan(threeLabel.indexOf("MAPLE-3014"));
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
      issueKeys: ["MAPLE-3002"],
      creditAtMerge: "MAPLE-3001",
      mergedAt: iso(50),
      href: "https://github.com/example/one/pull/4",
      production: null,
    };
    const doneIssues = (checkin: Checkin) =>
      checkin.doneByIssue?.rows.map(({ key, pulls }) => [key, pulls]);
    expect(doneIssues(atCut)).toEqual([]);

    const earlier = checkinSchema.parse(f.read({ since: iso(30), observedAt: epoch + 250 }));
    expect(cutoffs().at(-1)).toEqual({ observedAt: epoch + 250, since: epoch + 31 });
    expect(holds(earlier).get(7)).toBeNull();
    expect(holds(earlier).get(2)).toMatchObject({ at: iso(5), receivedAt: iso(6) });
    expect(earlier.pullCounts).toEqual({ open: 6, merged: 1, unknown: 3 });
    expect(doneIssues(earlier)).toEqual([["MAPLE-3001", [merge]]]);
  } finally {
    f.close();
  }
});

const openRow = (
  number: number,
  {
    issueKey = "MAPLE-3001",
    draft = false,
    hold = null,
    decision = null,
    headApproval,
  }: Partial<OpenPull> & { issueKey?: string }
): OpenPull => ({
  repo: "example/one",
  number,
  title: `Change ${number}`,
  decision,
  ...(headApproval && { headApproval }),
  draft,
  behind: false,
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
const reasonRows = [
  ...range(1, 3).map((n) => openRow(n, { hold: pullsHold("check", n) })),
  openRow(4, { hold: pullsHold("review", 4) }),
  openRow(5, { hold: pullsHold("queue", 5) }),
  openRow(7, { issueKey: "MAPLE-3002" }),
  openRow(8, { issueKey: "MAPLE-3002" }),
  ...range(9, 20).map((n) => openRow(n, { draft: true })),
  openRow(21, { draft: true, hold: pullsHold("check", 21) }),
  openRow(22, {}),
  openRow(23, {}),
  openRow(24, { decision: "approved", headApproval: { approved: true, reason: null } }),
  openRow(25, { decision: "unknown" }),
  openRow(26, { decision: "changes_requested" }),
  openRow(27, { draft: true, decision: "approved" }),
];

async function reasonFixture() {
  const calls: Parameters<PullHoldsReader>[2][] = [];
  const open = [...reasonRows];
  const f = await fixture([], (_db, _read, options) => {
    calls.push(options);
    return {
      open: { ...pullsPage(open, options.limit), total: open.length, held: 6, unknown: 0 },
      merged: { rows: [], next: null, total: 0 },
      behind: null,
      coverage: [],
    };
  });
  f.db.run(`INSERT INTO overview_work_snapshot
    (issue_key, at, event_id, observed_at, title, status, owner, state, created, ancestors, kind) VALUES
    ('MAPLE-3014', ${epoch + 1}, 1, ${epoch + 2}, 'Blocker', 'todo', NULL, 'open', 1, '[]', NULL),
    ('MAPLE-3002', ${epoch + 5}, 2, ${epoch + 6}, 'Root B', 'todo', NULL, 'open', 1, '[]', NULL)`);
  f.db.run(`INSERT INTO overview_work_edge (issue_key, at, event_id, observed_at, blocker)
    VALUES ('MAPLE-3002', ${epoch + 5}, 2, ${epoch + 6}, 'MAPLE-3014')`);
  /** `open` is the list the reader answers with, so a test can change it between two reads. */
  return { ...f, calls, open };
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
    expect(f.calls).toHaveLength(1);
    expect(checkin.claims.openPulls.state).toBe("complete");
    expect(grouped(checkin)).toEqual([
      { reason: "draft", count: 13, rows: [9, 10, 11, 12, 13], more: true },
      { reason: "failing_check", count: 4, rows: [1, 2, 3, 21], more: false },
      { reason: "waits_for_issue", count: 2, rows: [7, 8], more: false },
      { reason: "no_approval", count: 2, rows: [22, 23], more: false },
      { reason: "changes_requested", count: 1, rows: [4], more: false },
      { reason: "out_of_queue", count: 1, rows: [5], more: false },
      // The Pulls surface cannot name this one's decision, because its newest record is a dismissal.
      { reason: "reason_not_known", count: 1, rows: [25], more: false },
      { reason: "approved", count: 1, rows: [24], more: false },
      { reason: "no_recorded_reason", count: 1, rows: [26], more: false },
    ]);
    const { notMerged, pullCounts } = checkin;
    const sum = notMerged?.groups.reduce((total, { count }) => total + count, 0);
    expect([sum, notMerged?.total]).toEqual([reasonRows.length, pullCounts?.open]);
    const approvedIndex = f.open.findIndex(({ number }) => number === 24);
    const verified = f.open[approvedIndex] ?? expect.unreachable();
    f.open[approvedIndex] = {
      ...verified,
      headApproval: { approved: null, reason: "No revision." },
    };
    const unverified = grouped(checkinSchema.parse(f.read({ since: iso(30) })));
    expect(unverified.find(({ reason }) => reason === "approved")).toBeUndefined();
    expect(unverified.find(({ reason }) => reason === "reason_not_known")?.rows).toContain(24);
    f.open[approvedIndex] = verified;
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
      root: "MAPLE-3001",
      related: "MAPLE-3002",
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

test("the issue rows give each issue its merges, order by merges then newest merge and key, and Show all reads the rest", async () => {
  const keys = ["MAPLE-3003", "MAPLE-3004", "MAPLE-3005", "MAPLE-3006", "MAPLE-3007", "MAPLE-3008"];
  const merge = (number: number, at: number, issueKey: string) => ({
    repo: "example/one",
    number,
    title: `Change ${number}`,
    issueKeys: [issueKey],
    mergedAt: iso(at),
    behind: false,
    url: `https://github.com/example/one/pull/${number}`,
  });
  const merged = [
    merge(10, 60, "MAPLE-3001"),
    merge(11, 65, "MAPLE-3002"),
    merge(13, 70, "MAPLE-3004"),
    merge(12, 75, "MAPLE-3002"),
    merge(14, 80, "MAPLE-3004"),
    merge(16, 90, "MAPLE-3005"),
    merge(17, 90, "MAPLE-3006"),
  ];
  const done = (id: string, n: number, issueKey: string, status = "done") => ({
    ...dispatch(id, "issue.updated", n, { status }, { issueKey }),
    changed: '["status"]',
  });
  const f = await fixture(
    [
      ...[
        "MAPLE-3001",
        "MAPLE-3003",
        "MAPLE-3007",
        "MAPLE-3008",
        "MAPLE-3009",
        "MAPLE-3010",
        "MAPLE-3011",
        "MAPLE-3012",
      ].map((issueKey, i) =>
        dispatch(String(100 + i), "issue.created", -10, { status: "todo" }, { issueKey })
      ),
      done("1", 40, "MAPLE-3001"),
      done("2", 41, "MAPLE-3003"),
      done("3", 42, "MAPLE-3003", "todo"),
      done("4", 44, "MAPLE-3003"),
      ...["MAPLE-3007", "MAPLE-3008", "MAPLE-3009", "MAPLE-3010", "MAPLE-3011", "MAPLE-3012"].map(
        (key, i) => done(String(5 + i), 45 + i, key)
      ),
      ...mergeCredits(merged),
    ],
    (_db, _read, options) => ({
      open: { rows: [], next: null, total: 0, held: 0, unknown: 0 },
      merged: { ...pullsPage(merged, options.limit), total: merged.length },
      behind: null,
      coverage: [],
    })
  );
  try {
    for (const key of [...keys, "MAPLE-3009", "MAPLE-3010", "MAPLE-3011", "MAPLE-3012"]) {
      f.db.run(
        "INSERT INTO issues (issue_key, project, title, status) VALUES (?, 'MAPLE', ?, 'todo')",
        [key, `Issue ${key}`]
      );
      f.db.run("INSERT INTO issue_tree_nodes VALUES (?, 'MAPLE', ?, 'todo', NULL, 1)", [
        key,
        `Issue ${key}`,
      ]);
    }
    const roots = [
      "MAPLE-3001",
      "MAPLE-3002",
      ...keys,
      "MAPLE-3009",
      "MAPLE-3010",
      "MAPLE-3011",
      "MAPLE-3012",
    ];
    const chosen: Selection = { ...selection, scope: { kind: "roots", roots } };
    const checkin = checkinSchema.parse(f.read({ since: iso(30) }, chosen));
    const order = [
      ["MAPLE-3004", false, 2, iso(80), [14, 13]],
      ["MAPLE-3002", false, 2, iso(75), [12, 11]],
      ["MAPLE-3005", false, 1, iso(90), [16]],
      ["MAPLE-3006", false, 1, iso(90), [17]],
      ["MAPLE-3001", true, 1, iso(60), [10]],
      ["MAPLE-3003", true, 0, null, []],
      ["MAPLE-3007", true, 0, null, []],
      ["MAPLE-3008", true, 0, null, []],
      ["MAPLE-3009", true, 0, null, []],
      ["MAPLE-3010", true, 0, null, []],
      ["MAPLE-3011", true, 0, null, []],
      ["MAPLE-3012", true, 0, null, []],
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
    // The route itself draws the boundary: the first page holds exactly the page size, with more
    // to come, so the test never re-slices the oracle by that constant.
    expect(first.rows).toHaveLength(doneRows);
    expect(first.next).not.toBeNull();
    expect(first.rows[0]).toMatchObject({
      title: "Issue MAPLE-3004",
      href: "https://dispatch.example.org/issues/MAPLE-3004",
      agentMs: null,
      openByReason: [],
    });
    expect(checkin.counts?.finished).toBe(8);

    const base = {
      root: "MAPLE-3001",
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
    // The two pages together are the whole list, in order; the boundary above fixes the split.
    expect(rows([...first.rows, ...page.page.rows])).toEqual(order);
    expect(page.page.next).toBeNull();
    expect(page.claims).toEqual({
      doneThrough: response.claims.doneThrough,
      agentHours: response.claims.agentHours,
    });
    const invalidCursor = { status: 400, code: "invalid_cursor" };
    const other = params({ section: "notMerged", reason: "draft", cursor });
    expect(await failure(await f.get("/page", other))).toEqual(invalidCursor);
    const later = params({ section: "doneByIssue", cursor, since: iso(31) });
    expect(await failure(await f.get("/page", later))).toEqual(invalidCursor);
  } finally {
    f.close();
  }
});

test("a row counts only its own open pull requests, and says when the agent hours are not known", async () => {
  const open = (number: number, issueKeys: string[], draft: boolean) => ({
    repo: "example/one",
    number,
    title: `Change ${number}`,
    decision: null,
    draft,
    behind: false,
    issueKeys,
    updatedAt: iso(40),
    url: `https://github.com/example/one/pull/${number}`,
    hold: null,
  });
  const merge = (number: number, issueKey: string) => ({
    ...open(number, [issueKey], false),
    mergedAt: iso(60),
  });
  // Pull request 2 is credited to both rows, so only the first credited issue may count it.
  const rows = [
    open(1, ["MAPLE-3002"], true),
    open(2, ["MAPLE-3002", "MAPLE-3001"], true),
    open(3, ["MAPLE-3002"], false),
    open(4, ["MAPLE-3001"], true),
  ];
  const merged = [merge(10, "MAPLE-3001"), merge(11, "MAPLE-3002")];
  const pulls: PullHoldsReader = () => ({
    open: { rows, next: null, total: rows.length, held: 0, unknown: 0 },
    merged: { rows: merged, next: null, total: merged.length },
    behind: null,
    coverage: [],
  });
  const f = await fixture(mergeCredits(merged), pulls);
  try {
    const checkin = checkinSchema.parse(f.read({ since: iso(30) }));
    const shown = checkin.doneByIssue?.rows ?? expect.unreachable();
    const byKey = new Map(shown.map((row) => [row.key, row] as const));
    expect([...byKey.keys()].toSorted()).toEqual(["MAPLE-3001", "MAPLE-3002"]);
    const counts = (key: string) =>
      Object.fromEntries(
        (byKey.get(key)?.openByReason ?? []).map(({ reason, count }) => [reason, count])
      );
    expect(counts("MAPLE-3002")).toEqual({ draft: 2, no_approval: 1 });
    expect(counts("MAPLE-3001")).toEqual({ draft: 1 });
    // Rule 2: a pull request credited to two rows is counted in one of them, so the rows
    // together never claim more than the card's total.
    const inRows = shown.reduce(
      (sum, row) => sum + row.openByReason.reduce((rowSum, { count }) => rowSum + count, 0),
      0
    );
    const total = checkin.notMerged?.total ?? expect.unreachable();
    expect(total).toBe(rows.length);
    expect(inRows).toBeLessThanOrEqual(total);
    expect(inRows).toBe(rows.length);
    // The reason labels come from the response, never from a copy of them in this test.
    const labels = new Map(
      (checkin.notMerged?.groups ?? []).map(({ reason, label }) => [reason, label] as const)
    );
    for (const row of shown)
      for (const { reason, label } of row.openByReason)
        expect([reason, label]).toEqual([reason, labels.get(reason) ?? expect.unreachable()]);
    // This tree has no prepared row, so it gets no number: a zero would claim that nothing was
    // worked, which the prepared data does not say.
    expect(byKey.get("MAPLE-3002")?.agentMs).toBeNull();
    expect(checkin.claims.agentHours.state).toBe("complete");

    f.dropHours();
    const unknown = checkinSchema.parse(f.read({ since: iso(30) }));
    expect(unknown.doneByIssue?.rows.map(({ agentMs }) => agentMs)).toEqual([null, null]);
    expect(unknown.claims.agentHours.state).toBe("unknown");
    expect(unknown.claims.agentHours.detail).toContain("prepared no hours");
  } finally {
    f.close();
  }
});

test("the rows order by agent hours when merges tie, and read the hours from the checkpoint", async () => {
  const merge = (number: number, issueKey: string, at: number) => ({
    repo: "example/one",
    number,
    title: `Change ${number}`,
    decision: null,
    draft: false,
    behind: false,
    issueKeys: [issueKey],
    updatedAt: iso(at),
    url: `https://github.com/example/one/pull/${number}`,
    hold: null,
    mergedAt: iso(at),
  });
  // One merge each, merged at the same time, so only the agent hours can order the two rows.
  const merged = [merge(20, "MAPLE-3001", 60), merge(21, "MAPLE-3002", 60)];
  const pulls: PullHoldsReader = () => ({
    open: { rows: [], next: null, total: 0, held: 0, unknown: 0 },
    merged: { rows: merged, next: null, total: merged.length },
    behind: null,
    coverage: [],
  });
  const reads: { from: number; to: number; keys: readonly string[] }[] = [];
  const hours: IssueHoursReader = (_db, _read, keys, from, to) => {
    reads.push({ from, to, keys });
    return new Map([
      ["MAPLE-3001", 60_000],
      ["MAPLE-3002", 7_200_000],
    ]);
  };
  const f = await fixture(mergeCredits(merged), pulls, hours);
  try {
    const checkpoint = iso(30);
    const checkin = checkinSchema.parse(f.read({ since: checkpoint }));
    const shown = checkin.doneByIssue?.rows ?? expect.unreachable();
    expect(shown.map(({ key, merges, agentMs }) => [key, merges, agentMs])).toEqual([
      ["MAPLE-3002", 1, 7_200_000],
      ["MAPLE-3001", 1, 60_000],
    ]);
    // The hours cover the period the section states, which starts at the checkpoint, never at
    // the window start, and one read serves every tree of the list.
    expect(reads).toHaveLength(1);
    expect(reads[0]?.from).toBe(Date.parse(checkpoint));
    expect(reads[0]?.from).not.toBe(Date.parse(bounds.from));
    expect(reads[0]?.to).toBe(Date.parse(checkin.asOf));
    expect([...(reads[0]?.keys ?? [])].toSorted()).toEqual(["MAPLE-3001", "MAPLE-3002"]);
  } finally {
    f.close();
  }
});

/** The query of a Not merged read of the fixture's selection. */
const groupQuery = (more: Record<string, string> = {}) => {
  const params = new URLSearchParams({
    root: "MAPLE-3001",
    related: "MAPLE-3002",
    ...bounds,
    since: iso(30),
    ...more,
  });
  return params;
};

test("a cursor of one Not merged group is refused on another group, even where the rank holds a row of that other group", async () => {
  const f = await reasonFixture();
  try {
    // Both groups must hold a row at the cursor's rank, so that only the group binding can refuse it.
    for (const number of [28, 29, 30])
      f.open.push(openRow(number, { hold: pullsHold("check", number) }));
    const first = checkinSchema.parse(await (await f.get("", groupQuery())).json());
    const groups = first.notMerged?.groups ?? expect.unreachable();
    const drafts = groups.find(({ reason }) => reason === "draft") ?? expect.unreachable();
    const checks = groups.find(({ reason }) => reason === "failing_check") ?? expect.unreachable();
    const cursor = drafts.next ?? expect.unreachable();
    // The failing-check group holds a row at the draft cursor's rank, so the rank alone cannot refuse it.
    expect(checks.count).toBeGreaterThan(drafts.rows.length - 1);
    const other = groupQuery({ section: "notMerged", reason: "failing_check", cursor });
    f.calls.length = 0;
    expect(await failure(await f.get("/page", other))).toEqual({
      status: 400,
      code: "invalid_cursor",
    });
    // The group is in the cursor's own key, so the refusal comes before any pull request is read.
    expect(f.calls).toEqual([]);
    const own = groupQuery({ section: "notMerged", reason: "draft", cursor });
    expect((await f.get("/page", own)).status).toBe(200);
    expect(f.calls).toHaveLength(1);
  } finally {
    f.close();
  }
});

test("a cursor whose rank no longer holds its key is refused, so a changed list never drops or repeats rows", async () => {
  const f = await reasonFixture();
  try {
    const first = checkinSchema.parse(await (await f.get("", groupQuery())).json());
    const drafts =
      first.notMerged?.groups.find(({ reason }) => reason === "draft") ?? expect.unreachable();
    const cursor = drafts.next ?? expect.unreachable();
    const rest = () =>
      f.get("/page", groupQuery({ section: "notMerged", reason: "draft", cursor }));
    expect((await rest()).status).toBe(200);
    // One more draft before the cursor's rank: the group, selection, checkpoint and cutoffs are unchanged.
    f.open.unshift(openRow(6, { draft: true }));
    expect(await failure(await rest())).toEqual({ status: 400, code: "invalid_cursor" });
  } finally {
    f.close();
  }
});

test("a cursor binds the pull request read's own cutoff, which two reads can differ in while the Dispatch tables are read at one time", async () => {
  const f = await reasonFixture();
  try {
    // The Overview's tables were prepared earlier, so both reads below read them at that one time.
    f.db.run("UPDATE surface_preparations SET observed_at = ? WHERE surface = 'overview'", [
      epoch + 100,
    ]);
    const read = async (observedAt: string) =>
      checkinSchema.parse(await (await f.get("", groupQuery({ observedAt }))).json());
    const earlier = await read(iso(250));
    const later = await read(iso(300));
    expect([earlier.observedAt, later.observedAt]).toEqual([iso(100), iso(100)]);
    expect([earlier.pullsObservedAt, later.pullsObservedAt]).toEqual([iso(250), iso(300)]);
    const cursor =
      earlier.notMerged?.groups.find(({ reason }) => reason === "draft")?.next ??
      expect.unreachable();
    const page = (observedAt: string) =>
      f.get("/page", groupQuery({ section: "notMerged", reason: "draft", cursor, observedAt }));
    expect((await page(iso(250))).status).toBe(200);
    expect(await failure(await page(iso(300)))).toEqual({
      status: 400,
      code: "invalid_cursor",
    });
  } finally {
    f.close();
  }
});

test("a later page of one Not merged group shows no merge, so it reads nothing of what each merge was credited to", async () => {
  const merged = [
    {
      repo: "example/one",
      number: 40,
      title: "Change 40",
      issueKeys: ["MAPLE-3002"],
      mergedAt: iso(50),
      behind: false,
      url: "https://github.com/example/one/pull/40",
    },
  ];
  const open = [...reasonRows];
  const f = await fixture(
    [
      dispatch(
        "1",
        "issue.pull_request_attribution_changed",
        45,
        { repo: "example/one", number: 40, to: "MAPLE-3002" },
        {}
      ),
    ],
    (_db, _read, options) => ({
      open: { ...pullsPage(open, options.limit), total: open.length, held: 6, unknown: 0 },
      merged: { ...pullsPage(merged, options.limit), total: merged.length },
      behind: null,
      coverage: [],
    })
  );
  try {
    const first = checkinSchema.parse(await (await f.get("", groupQuery())).json());
    expect(first.doneByIssue?.rows[0]?.pulls[0]?.creditAtMerge).toBe("MAPLE-3002");
    const cursor =
      first.notMerged?.groups.find(({ reason }) => reason === "draft")?.next ??
      expect.unreachable();
    // The credit at merge is the only thing these reads take from the Dispatch records.
    f.db.run("DROP TABLE checkin_dispatch");
    const page = await f.get(
      "/page",
      groupQuery({ section: "notMerged", reason: "draft", cursor })
    );
    expect(page.status).toBe(200);
    const rows = checkinPageSchema.parse(await page.json());
    if (rows.section !== "notMerged") expect.unreachable();
    expect(rows.page.rows.length).toBeGreaterThan(0);
    // The control: a read that shows the merges still reads them, so it cannot answer now.
    expect((await f.get("", groupQuery())).status).toBe(500);
  } finally {
    f.close();
  }
});

test("Check-in withholds old review holds before the saved Pulls observation", async () => {
  const f = await fixture([], readPullHolds);
  try {
    for (const number of [48, 49]) {
      f.db.run(
        "INSERT INTO pulls_credit VALUES ('MAPLE-3001', 'example/elm', ?, 'MAPLE', NULL, NULL)",
        [number]
      );
      f.db.run(
        `INSERT INTO pulls_snapshot (repo, number, received, id, updated, state, head_sha, title, search)
        VALUES ('example/elm', ?, ?, 'opened', ?, 'open', 'abc123', 'Sort seeds', 'sort seeds')`,
        [number, epoch + 11, epoch + 10]
      );
      f.db.run(
        `INSERT INTO pulls_event (repo, number, undated, timeline, id, visible, received, kind, label, outcome)
        VALUES ('example/elm', ?, 0, ?, 'decision:41', ?, ?, 'decision', 'orchard', 'changes_requested')`,
        [number, epoch + 50, epoch + 51, epoch + 51]
      );
    }
    f.db.run(
      `INSERT INTO pulls_snapshot (repo, number, received, id, updated, state, head_sha, title, search)
      VALUES ('example/elm', 49, ?, 'edited', ?, 'open', 'abc123', 'Sort seeds', 'sort seeds')`,
      [epoch + 191, epoch + 190]
    );
    f.db.run(
      `INSERT INTO pulls_event (repo, number, undated, timeline, id, visible, received, kind,
        label, outcome, revision, run_id, attempt)
      VALUES ('example/elm', 49, 0, ?, 'attempt:17:1', ?, ?, 'attempt',
        'Check seed order', 'failure', 'abc123', '17', 1)`,
      [epoch + 40, epoch + 41, epoch + 41]
    );
    f.db.run(
      `INSERT INTO pulls_newest_cut
        (singleton, observed_at, includes_checked_jobs, eligibility_version, window_from, window_to)
      VALUES (1, ?, 1, 2, ?, ?)`,
      [cut.observedAt, cut.from, cut.to]
    );
    f.db.run(`INSERT INTO pulls_load (repo, number, window_from)
      VALUES ('example/elm', 48, ${epoch}), ('example/elm', 49, ${epoch})`);
    preparePulls(
      f.db,
      { generation: "first", captured: cut.observedAt, observedAt: cut.observedAt },
      "all"
    );

    const checkinAt = async (observed: number) => {
      const response = await f.get("", groupQuery({ observedAt: iso(observed) }));
      expect(response.status).toBe(200);
      return checkinSchema.parse(await response.json());
    };
    const atSavedCut = await checkinAt(300);
    expect(grouped(atSavedCut)).toEqual([
      { reason: "changes_requested", count: 2, rows: [48, 49], more: false },
    ]);

    for (const observed of [100, 230]) {
      const historical = await checkinAt(observed);
      expect(grouped(historical)).toEqual([
        { reason: "failing_check", count: 1, rows: [49], more: false },
        { reason: "reason_not_known", count: 1, rows: [48], more: false },
      ]);
      expect(
        historical.notMerged?.groups.find(({ reason }) => reason === "reason_not_known")?.rows[0]
          ?.hold
      ).toBeNull();
      expect(historical.coverage.find(({ source }) => source === "GitHub reviews")).toMatchObject({
        state: "unknown",
        through: null,
      });
    }
  } finally {
    f.close();
  }
});
