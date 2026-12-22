import { expect, test } from "bun:test";

import { ISSUE_TABS } from "../../web/src/features/refs/page-routes";
import {
  exitCodeOf,
  type FirstLoadGroup,
  firstLoadQueries,
  groupsFromAnswers,
  judgeGroup,
  type RumAnswer,
  type RumQuery,
} from "../acceptance/page-reads-verdict";

function group(overrides: Partial<FirstLoadGroup>): FirstLoadGroup {
  return {
    first_screen_p75: 700,
    first_screen_p90: 900,
    first_screen_p99: 1_200,
    group: "issue=CORE-1",
    kind: "issue",
    not_drawn: 0,
    over: 0,
    refetch_sum: 0,
    total_max: 400_000,
    total_p50: 300_000,
    total_p90: 350_000,
    total_p99: 390_000,
    total_sum: 8_000_000,
    unreadable: 0,
    views: 20,
    ...overrides,
  };
}

test("a record of total 2,200,000 with refetch 1,100,000 is over", () => {
  const judged = judgeGroup(
    group({ over: 1, refetch_sum: 1_100_000, total_max: 2_200_000, total_sum: 9_800_000 }),
    20
  );
  expect(judged).toMatchObject({ broken: ["total_max"], verdict: "FAIL" });
  expect(judged.line).toContain("refetch_share=0.1122");

  // A group short of the views asked for, with no record over the bound, is no pass.
  expect(judgeGroup(group({ views: 5 }), 20)).toMatchObject({ broken: [], verdict: "UNKNOWN" });
});

test("a named issue's one record over the bound fails at any count of views", () => {
  // Its first screen's quantiles over 5 views are judged only at the count asked for.
  expect(
    judgeGroup(group({ first_screen_p90: 3_000, over: 2, total_max: 3_000_000, views: 5 }), 20)
  ).toMatchObject({ broken: ["total_max"], verdict: "FAIL" });
});

test("a quantile a group is held to that no record gave is UNKNOWN, never a pass", () => {
  const tab = group({ group: "view=issue tab=spec", kind: "issue-tab", total_p99: null });
  expect(judgeGroup(tab, 20)).toMatchObject({ broken: [], verdict: "UNKNOWN" });
  const issue = group({ first_screen_p90: null, first_screen_p99: null, unreadable: 0 });
  expect(judgeGroup(issue, 20)).toMatchObject({ verdict: "UNKNOWN" });
});

test("loads that drew no first screen count as slower than every drawn one; unreadable loads count in neither", () => {
  // 3 of 20 not drawn (15%) breaks p90 and p99 though every drawn load was fast.
  expect(judgeGroup(group({ not_drawn: 3 }), 20)).toMatchObject({
    broken: ["first_screen_p90", "first_screen_p99"],
    verdict: "FAIL",
  });
  // 1 of 20 (5%) breaks p99 alone.
  expect(judgeGroup(group({ not_drawn: 1 }), 20).broken).toEqual(["first_screen_p99"]);
  // With 19 of 20 unreadable, the one readable load drew: it holds its bounds.
  expect(judgeGroup(group({ unreadable: 19 }), 20)).toMatchObject({ broken: [], verdict: "PASS" });
});

type FakeRecord = Record<string, string | number | boolean>;

/** Datadog's aggregate over `records` as RUM answers it: the records the query's scope selects,
 *  bucketed by the query's group-by fields, each record that lacks one of them left out. */
function aggregate(records: readonly FakeRecord[], query: RumQuery): RumAnswer {
  const kept = records.filter((record) => {
    if (query.query.includes("@context.view:board") && record.view !== "board") return false;
    if (query.query.includes("@context.view:issue") && record.view !== "issue") return false;
    if (query.name.endsWith("-over") && Number(record.total_bytes) <= 2_000_000) return false;
    if (query.name.endsWith("-not-drawn") && record.first_screen_missing !== true) return false;
    if (query.name.endsWith("-unreadable") && record.first_screen_readable !== false) return false;
    return true;
  });
  const fields = query.groupBy.split(",").map((field) => field.replace("@context.", ""));
  const buckets = new Map<string, FakeRecord[]>();
  for (const record of kept) {
    if (fields.some((field) => record[field] === undefined)) continue;
    const key = JSON.stringify(fields.map((field) => record[field]));
    buckets.set(key, [...(buckets.get(key) ?? []), record]);
  }
  return {
    data: {
      buckets: [...buckets.values()].map((members) => {
        const totals = members.map((member) => Number(member.total_bytes)).sort((a, b) => a - b);
        const at = (share: number) =>
          totals[Math.min(totals.length - 1, Math.ceil(share * totals.length) - 1)] ?? 0;
        return {
          by: Object.fromEntries(
            fields.map((field) => [`@context.${field}`, String(members[0]?.[field])])
          ),
          computes: {
            c0: members.length,
            c1: at(0.5),
            c2: at(0.9),
            c3: at(0.99),
            c4: totals.at(-1) ?? 0,
            c5: totals.reduce((sum, value) => sum + value, 0),
            c6: 0,
            c7: 800,
            c8: 900,
            c9: 1_000,
          },
        };
      }),
    },
  };
}

/** 25 records of each tab but Steps, and 25 of the Board with lanes off and with lanes on, as the
 *  page sends them: an issue's record has a tab and no lanes, a Board's lanes and no tab. */
function records(): FakeRecord[] {
  const issue = ISSUE_TABS.filter((tab) => tab !== "steps").flatMap((tab) =>
    Array.from({ length: 25 }, (_value, index) => ({
      first_screen_missing: false,
      issue_key: index % 2 === 0 ? "CORE-1" : "CORE-2",
      tab,
      total_bytes: 300_000 + index,
      view: "issue",
    }))
  );
  const board = [false, true].flatMap((lanes) =>
    Array.from({ length: 25 }, (_value, index) => ({
      first_screen_missing: false,
      lanes,
      total_bytes: 500_000 + index,
      view: "board",
    }))
  );
  return [...issue, ...board];
}

function answersOf(all: readonly FakeRecord[], queries: readonly RumQuery[]) {
  return Object.fromEntries(queries.map((query) => [query.name, aggregate(all, query)]));
}

test("each aggregate groups by one field every record of its kind carries, so every view is judged", () => {
  const queries = firstLoadQueries("app", ["CORE-1"]);
  for (const query of queries) expect(query.groupBy).not.toContain(",");
  const groups = groupsFromAnswers(answersOf(records(), queries), ["CORE-1"]);
  expect(groups.map(({ group: name, views }) => `${name}:${views}`)).toEqual([
    ...ISSUE_TABS.map((tab) => `view=issue tab=${tab}:${tab === "steps" ? 0 : 25}`),
    "view=board lanes=false:25",
    "view=board lanes=true:25",
    `issue=CORE-1:${13 * (ISSUE_TABS.length - 1)}`,
  ]);
  const judged = groups.map((each) => judgeGroup(each, 20));
  // The tab with no record is UNKNOWN; every other view holds its bounds.
  expect(judged.filter(({ verdict }) => verdict !== "PASS").map(({ line }) => line)).toEqual([
    "UNKNOWN view=issue tab=steps: 0 views",
  ]);
  expect(
    exitCodeOf(
      groups,
      judged.map(({ verdict }) => verdict)
    )
  ).toBe(3);
});

test("exit 1 on a failed group, 2 when nothing matched, 3 on UNKNOWN, 0 when all held", () => {
  const passing = group({ group: "view=issue tab=spec", kind: "issue-tab" });
  const none = group({ group: "view=issue tab=plan", kind: "issue-tab", views: 0 });
  expect(exitCodeOf([passing], ["PASS"])).toBe(0);
  expect(exitCodeOf([passing, none], ["PASS", "UNKNOWN"])).toBe(3);
  expect(exitCodeOf([passing, none], ["FAIL", "UNKNOWN"])).toBe(1);
  expect(exitCodeOf([none], ["UNKNOWN"])).toBe(2);
});
