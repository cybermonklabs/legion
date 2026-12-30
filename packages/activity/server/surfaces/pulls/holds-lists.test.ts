import { describe, expect, test } from "bun:test";
import assert from "node:assert/strict";
import type { Selection } from "../../../shared/contract";
import { apiRoutes } from "../../../shared/routes";
import type { PullHolds } from "./holds";
import {
  at,
  credited,
  generationTo,
  iso,
  openState as open,
  type PullsRows,
  publishRows,
  pullUrl,
  refusal,
  fixtureRepo as repo,
  fixtureSelection as root,
} from "./rows-fixture";

const ms = Date.parse;
const alpha = "cybermonklabs/alpha";

describe("the open list", () => {
  const rows: PullsRows = {
    credits: [...credited(40, 41, 42, 43, 44, 45, 46, 47, 48), { repo: alpha, number: 99 }],
    snapshots: [
      open(40, at("08:00:00")),
      { ...open(41, at("08:00:00"), "h41"), state: "draft", title: "Draft change" },
      open(42, at("15:00:00")),
      open(43, at("13:00:00")),
      open(44, at("15:00:00")),
      { ...open(45, at("09:00:00")), state: "merged" },
      { ...open(46, at("09:00:00")), state: "closed" },
      open(47, at("08:00:00")),
      open(48, null),
      { ...open(99, at("08:00:00")), repo: alpha },
    ],
    events: [
      {
        number: 41,
        id: "job:411",
        kind: "job",
        label: "build",
        outcome: "failure",
        native: at("12:00:00"),
        received: at("12:00:05"),
        revision: "h41",
        runId: "9",
      },
    ],
    queue: [
      {
        number: 40,
        action: "dequeued",
        reason: "CI_FAILURE",
        native: at("10:00:00"),
        received: at("10:00:05"),
      },
      {
        number: 47,
        action: "dequeued",
        reason: "MERGE_CONFLICT",
        native: at("10:00:00"),
        received: at("10:00:05"),
      },
      {
        repo: alpha,
        number: 99,
        action: "dequeued",
        reason: "CI_FAILURE",
        native: at("10:00:00"),
        received: at("10:00:05"),
      },
    ],
  };

  test("puts held pull requests first by hold time, then the rest by last update", async () => {
    await publishRows(rows, ({ holds }) => {
      const { open: list } = holds();
      expect(list.rows.map((row) => `${row.repo}#${row.number}`)).toEqual([
        `${repo}#41`,
        `${alpha}#99`,
        `${repo}#40`,
        `${repo}#47`,
        `${repo}#42`,
        `${repo}#44`,
        `${repo}#43`,
        `${repo}#48`,
      ]);
      expect([list.total, list.held, list.unknown, list.next]).toEqual([8, 4, 0, null]);
      expect(list.rows[0]).toEqual({
        repo,
        number: 41,
        title: "Draft change",
        draft: true,
        issueKeys: ["STARLING-7502"],
        updatedAt: iso(at("08:00:00")),
        url: pullUrl(41),
        behind: false,
        decision: null,
        hold: {
          kind: "check",
          label: "build",
          outcome: "failure",
          at: iso(at("12:00:00")),
          receivedAt: iso(at("12:00:05")),
          url: `https://github.com/${repo}/actions/runs/9/job/411`,
        },
      });
      expect(list.rows.find((row) => row.number === 48)).toMatchObject({
        draft: false,
        updatedAt: null,
        hold: null,
      });
    });
  });

  test("reads the same lists at an earlier cutoff, from the receipts of pull requests changed after it, as at the generation cutoff", async () => {
    const repeats = (rows.snapshots ?? []).map((row) => ({ ...row, received: generationTo }));
    const changed = { ...rows, snapshots: [...(rows.snapshots ?? []), ...repeats] };
    await publishRows(changed, ({ holds }) => {
      const prepared = holds();
      const computed = holds({ observedAt: generationTo - 1 });
      expect(computed.open).toEqual(prepared.open);
      expect(computed.merged).toEqual(prepared.merged);
    });
  });

  test("counts a credited pull request whose state at the cutoff is unknown in neither list but in open.unknown", async () => {
    const unknownRows: PullsRows = {
      credits: [
        ...credited(120, 121, 122),
        { number: 123, terminal: "merged", terminalAt: at("10:00:00") },
      ],
      snapshots: [open(120, at("08:00:00")), open(122, at("15:00:00"))],
    };
    await publishRows(unknownRows, ({ holds }) => {
      const listed = (result: PullHolds) =>
        [...result.open.rows, ...result.merged.rows].map(({ number }) => number).sort();
      const now = holds();
      expect([now.open.total, now.open.unknown, now.merged.total]).toEqual([2, 1, 1]);
      expect(listed(now)).toEqual([120, 122, 123]);
      const earlier = holds({ observedAt: at("12:00:00") });
      expect([earlier.open.total, earlier.open.unknown, earlier.merged.total]).toEqual([1, 3, 0]);
      expect(listed(earlier)).toEqual([120]);
      const maple: Selection = {
        scope: { kind: "project", project: "MAPLE" },
        window: { hours: 24 },
      };
      expect(holds({}, maple).open.unknown).toBe(0);
    });
  });

  test("marks each open and merged pull request a refresh has not read again since it changed, and counts them from the earliest change", async () => {
    const behindRows: PullsRows = {
      credits: [
        ...credited(130, 131),
        { number: 132, terminal: "merged", terminalAt: at("11:00:00") },
        { number: 133, issue: "MAPLE-2", project: "MAPLE" },
      ],
      snapshots: [
        open(130, at("08:00:00")),
        open(131, at("09:00:00")),
        open(132, at("09:00:00")),
        open(133, at("09:00:00")),
      ],
      behind: [
        { number: 130, changedAt: at("14:20:00") },
        { number: 132, changedAt: at("14:05:00") },
        { number: 133, changedAt: at("13:00:00") },
      ],
    };
    await publishRows(behindRows, ({ holds }) => {
      const now = holds();
      expect(now.behind).toEqual({ count: 2, since: iso(at("14:05:00")) });
      expect(now.open.rows.map(({ number, behind }) => [number, behind])).toEqual([
        [131, false],
        [130, true],
      ]);
      expect(now.merged.rows.map(({ number, behind }) => [number, behind])).toEqual([[132, true]]);
      const maple: Selection = {
        scope: { kind: "project", project: "MAPLE" },
        window: { hours: 24 },
      };
      expect(holds({}, maple).behind).toEqual({ count: 1, since: iso(at("13:00:00")) });
      expect(holds({}, maple).open.rows.map(({ number, behind }) => [number, behind])).toEqual([
        [133, true],
      ]);
      const earlier = holds({ observedAt: at("12:00:00") });
      expect(earlier.behind).toEqual({ count: 2, since: iso(at("14:05:00")) });
      expect(earlier.open.rows.find(({ number }) => number === 132)?.behind).toBe(true);
    });
  });

  test("with nothing behind, each row reads false and the count is null", async () => {
    const rows: PullsRows = {
      credits: [...credited(140), { number: 141, terminal: "merged", terminalAt: at("11:00:00") }],
      snapshots: [open(140, at("08:00:00")), open(141, at("09:00:00"))],
    };
    await publishRows(rows, ({ holds }) => {
      const now = holds();
      expect(now.behind).toBeNull();
      expect(now.open.rows.map(({ behind }) => behind)).toEqual([false]);
      expect(now.merged.rows.map(({ behind }) => behind)).toEqual([false]);
    });
  });
});

describe("the merged list", () => {
  const rows: PullsRows = {
    credits: [
      { number: 60, terminal: "merged", terminalAt: at("12:00:00") },
      { number: 61 },
      { number: 62, terminal: "merged", terminalAt: at("11:00:00") },
      { number: 63, terminal: "merged", terminalAt: ms("2026-12-22T20:00:00Z") },
      { number: 64, terminal: "merged", terminalAt: generationTo },
      { number: 66, terminal: "closed", terminalAt: at("10:00:00") },
      { number: 67 },
    ],
    snapshots: [
      open(60, at("09:00:00")),
      { ...open(60, at("12:00:30")), state: "merged", merged: at("12:00:30") },
      { ...open(60, at("13:00:00")), state: "merged", merged: at("12:00:30") },
      { ...open(61, at("10:00:00")), title: "Merge me" },
      { ...open(61, at("11:00:00")), state: "merged", merged: at("11:00:00"), title: "Merge me" },
      { ...open(61, at("12:00:00")), state: "merged", merged: at("11:00:00"), title: "Merge me" },
      { ...open(61, at("14:00:00")), state: "merged", merged: at("11:00:00"), title: "Merge me" },
      { ...open(66, at("10:00:00")), state: "closed" },
      open(67, at("10:00:00")),
    ],
  };
  const merged = (result: PullHolds) =>
    result.merged.rows.map(({ number, mergedAt }) => [number, mergedAt]);
  const editedAfterMerge: PullsRows = {
    credits: [...rows.credits, { number: 68 }, { number: 69 }],
    snapshots: [
      ...(rows.snapshots ?? []),
      { ...open(68, at("13:00:00")), state: "merged", merged: at("10:30:00") },
      { ...open(69, at("12:30:00")), state: "merged", merged: ms("2026-12-22T18:00:00Z") },
    ],
  };

  test("an edit received after the merge does not move a pull request's merge time", async () => {
    await publishRows(editedAfterMerge, ({ holds }) => {
      expect(merged(holds())).toEqual([
        [68, iso(at("10:30:00"))],
        [61, iso(at("11:00:00"))],
        [62, iso(at("11:00:00"))],
        [60, iso(at("12:00:00"))],
      ]);
      expect(merged(holds({ observedAt: at("13:30:00") }))).toContainEqual([
        68,
        iso(at("10:30:00")),
      ]);
    });
  });

  test("the merged list's since bound reads the merge time, not the time of a later edit", async () => {
    await publishRows(editedAfterMerge, ({ holds }) => {
      expect(merged(holds({ since: at("12:00:00") })).map(([number]) => number)).toEqual([60]);
      expect(
        merged(holds({ since: ms("2026-12-22T17:00:00Z") })).map(([number]) => number)
      ).toEqual([69, 63, 68, 61, 62, 60]);
    });
  });

  test("lists merges in [since, window end) by census time, else the first merged snapshot's merge time", async () => {
    await publishRows(rows, ({ holds }) => {
      const now = holds();
      expect(merged(now)).toEqual([
        [61, iso(at("11:00:00"))],
        [62, iso(at("11:00:00"))],
        [60, iso(at("12:00:00"))],
      ]);
      expect([now.merged.total, now.merged.next]).toEqual([3, null]);
      expect(now.merged.rows[0]).toEqual({
        repo,
        number: 61,
        title: "Merge me",
        issueKeys: ["STARLING-7502"],
        mergedAt: iso(at("11:00:00")),
        url: pullUrl(61),
        behind: false,
      });
      expect(merged(holds({ since: at("11:00:00") })).map(([number]) => number)).toEqual([
        61, 62, 60,
      ]);
      expect(merged(holds({ since: at("11:00:00") + 1 })).map(([number]) => number)).toEqual([60]);
      expect(
        merged(holds({ since: ms("2026-12-22T19:00:00Z") })).map(([number]) => number)
      ).toEqual([63, 61, 62, 60]);
    });
  });

  test("uses only GitHub pull states at an earlier cutoff", async () => {
    await publishRows(rows, ({ holds }) => {
      const before = holds({ observedAt: at("11:30:00") });
      expect(merged(before)).toEqual([[61, iso(at("11:00:00"))]]);
      expect(before.open.rows.map(({ number }) => number).sort()).toEqual([60, 67]);
      expect(merged(holds({ observedAt: at("13:00:00") }))).toEqual([
        [61, iso(at("11:00:00"))],
        [60, iso(at("12:00:30"))],
      ]);
      expect(merged(holds({ observedAt: at("14:30:00") }))).toEqual([
        [61, iso(at("11:00:00"))],
        [60, iso(at("12:00:30"))],
      ]);
    });
  });
});

describe("pages", () => {
  const unheld = Array.from({ length: 50 }, (_, i) => 103 + i);
  const minute = 60_000;
  const updated = (number: number) =>
    at("08:00:00") + (number === 151 ? 150 - 103 : number - 103) * minute;
  const mergedNumbers = Array.from({ length: 53 }, (_, i) => 200 + i);
  const rows: PullsRows = {
    credits: [
      ...credited(100, 101, 102, ...unheld, 153),
      ...mergedNumbers.map((number) => ({
        number,
        terminal: "merged" as const,
        terminalAt: at("09:00:00") + Math.floor((number - 200) / 2) * minute,
      })),
    ],
    snapshots: [
      ...[100, 101, 102, ...unheld].map((number) => open(number, updated(number))),
      open(153, null),
    ],
    queue: [
      [100, "07:00:00"],
      [101, "07:00:00"],
      [102, "07:30:00"],
    ].map(([number, clock]) => ({
      number: Number(number),
      action: "dequeued",
      reason: "CI_FAILURE",
      native: at(String(clock)),
      received: at(String(clock)),
    })),
  };
  const openOrder = [
    102,
    100,
    101,
    152,
    150,
    151,
    ...Array.from({ length: 47 }, (_, i) => 149 - i),
    153,
  ];

  test("hold 50 rows by default and every row up to a larger limit, and continue one list at a time", async () => {
    await publishRows(rows, ({ holds }) => {
      const first = holds();
      expect(first.open.rows.map(({ number }) => number)).toEqual(openOrder.slice(0, 50));
      expect(first.merged.rows.map(({ number }) => number)).toEqual(mergedNumbers.slice(0, 50));
      expect([first.open.total, first.open.held, first.merged.total]).toEqual([54, 3, 53]);
      const whole = holds({ limit: 500 });
      expect(whole.open.rows.map(({ number }) => number)).toEqual(openOrder);
      expect([whole.open.next, whole.merged.next]).toEqual([null, null]);
      assert(first.open.next && first.merged.next, "Both lists must continue.");
      const opened = holds({ openAfter: first.open.next });
      expect(opened.open.rows.map(({ number }) => number)).toEqual(openOrder.slice(50));
      expect(opened.open.next).toBeNull();
      expect(opened.merged).toEqual({ rows: [], next: null, total: 53 });
      const merged = holds({ mergedAfter: first.merged.next });
      expect(merged.merged.rows.map(({ number }) => number)).toEqual(mergedNumbers.slice(50));
      expect(merged.merged.next).toBeNull();
      expect(merged.open).toEqual({ rows: [], next: null, total: 54, held: 3, unknown: 0 });
    });
  });

  test("walk each whole list in small pages across ties, the held boundary and an unknown update", async () => {
    await publishRows(rows, ({ holds }) => {
      const walk = (list: "open" | "merged", limit: number) => {
        const seen: number[] = [];
        let after: string | null | undefined;
        do {
          const page = holds({ limit, ...(after ? { [`${list}After`]: after } : {}) })[list];
          seen.push(...page.rows.map(({ number }) => number));
          after = page.next;
        } while (after);
        return seen;
      };
      for (const limit of [2, 3]) {
        expect(walk("open", limit)).toEqual(openOrder);
        expect(walk("merged", limit)).toEqual(mergedNumbers);
      }
    });
  });

  test("refuse a continuation from another generation with 409 and from another selection with 400", async () => {
    await publishRows(rows, async ({ holds, republish }) => {
      const first = holds({ limit: 2 });
      const openNext = first.open.next;
      const mergedNext = first.merged.next;
      assert(openNext && mergedNext, "Both lists must continue.");
      const invalid: [number, string] = [400, "invalid_cursor"];
      expect(refusal(() => holds({ openAfter: "not-a-token" }))).toEqual(invalid);
      expect(refusal(() => holds({ mergedAfter: openNext }))).toEqual(invalid);
      expect(refusal(() => holds({ openAfter: openNext, mergedAfter: mergedNext }))).toEqual(
        invalid
      );
      expect(refusal(() => holds({ openAfter: openNext, since: at("10:00:00") }))).toEqual(invalid);
      expect(refusal(() => holds({ openAfter: openNext, observedAt: at("20:00:00") }))).toEqual(
        invalid
      );
      expect(
        refusal(() =>
          holds(
            { openAfter: openNext },
            { scope: { kind: "project", project: "STARLING" }, window: { hours: 24 } }
          )
        )
      ).toEqual(invalid);
      const since = at("10:00:00");
      const sinceNext = holds({ limit: 2, since }).open.next;
      assert(sinceNext, "The open list must continue.");
      expect(
        refusal(() =>
          holds(
            { openAfter: sinceNext, since },
            { ...root, window: { from: iso(at("00:00:00")), to: iso(at("20:00:00")) } }
          )
        )
      ).toEqual(invalid);
      expect(holds({ openAfter: openNext, limit: 2 }).open.rows).toHaveLength(2);
      await republish();
      expect(refusal(() => holds({ openAfter: openNext }))).toEqual([409, "stale_generation"]);
      expect(refusal(() => holds({ mergedAfter: mergedNext }))).toEqual([409, "stale_generation"]);
    });
  });
});

test("scope selects the credited pull requests and their credited issues in scope", async () => {
  const rows: PullsRows = {
    credits: [
      { number: 70 },
      { number: 70, issue: "MAPLE-1", project: "MAPLE" },
      { number: 71, issue: "MAPLE-2", project: "MAPLE" },
    ],
    snapshots: [open(70, at("08:00:00")), open(71, at("09:00:00"))],
  };
  const keys = (result: PullHolds) =>
    result.open.rows.map(({ number, issueKeys }) => [number, issueKeys]);
  await publishRows(rows, ({ holds }) => {
    expect(keys(holds())).toEqual([[70, ["STARLING-7502"]]]);
    const project: Selection = {
      scope: { kind: "project", project: "MAPLE" },
      window: { hours: 24 },
    };
    expect(keys(holds({}, project))).toEqual([
      [71, ["MAPLE-2"]],
      [70, ["MAPLE-1"]],
    ]);
    const ancestor: Selection = { ...root, scope: { kind: "roots", roots: ["STARLING-55"] } };
    expect(keys(holds({}, ancestor))).toEqual([[70, ["STARLING-7502"]]]);
    const other: Selection = { ...root, scope: { kind: "roots", roots: ["STARLING-7501"] } };
    expect(holds({}, other).open.total).toBe(0);
  });
});

test(`coverage is the Pulls coverage ${apiRoutes.pulls} adds to its receipt at the same cutoff`, async () => {
  const rows: PullsRows = {
    credits: credited(80, 81, 82),
    snapshots: [open(80, at("09:00:00"), "h80"), open(81, at("15:00:00"), "h81")],
    unloaded: [`${repo}#82`],
    events: [
      {
        number: 80,
        id: "review:1",
        kind: "review",
        outcome: "approved",
        native: at("10:00:00"),
        received: at("10:00:05"),
      },
      {
        number: 81,
        id: "review:2",
        kind: "review",
        outcome: "approved",
        native: at("16:00:00"),
        received: at("16:00:05"),
      },
      {
        number: 80,
        id: "job:3",
        kind: "job",
        outcome: "failure",
        native: at("11:00:00"),
        received: at("11:00:05"),
        revision: "h80",
      },
    ],
  };
  await publishRows(rows, async ({ withBase, pullsCoverage }) => {
    for (const observedAt of [generationTo, at("12:00:00")]) {
      const [base, holds] = withBase({ observedAt });
      expect(holds.coverage.length).toBeGreaterThan(0);
      expect([...base, ...holds.coverage]).toEqual(
        await pullsCoverage({ observedAt: iso(observedAt) })
      );
    }
  });
});

test("a cutoff after the generation's, an invalid since or an invalid limit is refused", async () => {
  const rows: PullsRows = { credits: credited(90), snapshots: [open(90, at("08:00:00"))] };
  await publishRows(rows, ({ holds }) => {
    expect(refusal(() => holds({ observedAt: generationTo + 1 }))).toEqual([
      400,
      "invalid_observation",
    ]);
    expect(refusal(() => holds({ since: Number.NaN }))).toEqual([400, "invalid_parameter"]);
    expect(refusal(() => holds({ limit: 0 }))).toEqual([400, "invalid_parameter"]);
    expect(refusal(() => holds({ limit: 1.5 }))).toEqual([400, "invalid_parameter"]);
  });
});
