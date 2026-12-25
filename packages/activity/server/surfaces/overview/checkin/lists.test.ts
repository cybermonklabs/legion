import { expect, test } from "bun:test";
import type { Selection } from "../../../../shared/contract";
import type { OpenPull } from "../../pulls/holds";
import { type Checkin, checkinPageSchema, checkinSchema } from "./contract";
import { bounds, cut, dispatch, epoch, failure, fixture, iso, origin, selection } from "./fixture";
import type { PullHoldsReader } from "./index";
import { dispatchLink } from "./links";
import { holdReasons } from "./pulls";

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
