import { expect, test } from "bun:test";
import { ISSUE_STATUSES } from "@legion/contracts/dispatch-tools-constants";
import { turn } from "@legion/test-fixtures/fake-clock";

import { issuePageOf } from "../features/project/issue-page-fixture";
import { everyIssue } from "./issue-pages";
import type { IssueSummary, IssueSummaryPage } from "./types";

const rank = (place: number) => String(place).padStart(4, "0");
const rankAfter = (place: number) => `${rank(place)}V`;

const issue = (number: number, change: Partial<IssueSummary> = {}) =>
  ({
    key: `CORE-${number}`,
    rank: rank(number),
    status: number <= 251 ? "todo" : "in_progress",
    ...change,
  }) as IssueSummary;

const keys = (from: number, to: number) =>
  Array.from({ length: to - from + 1 }, (_, index) => `CORE-${from + index}`);
const keysOf = (issues: readonly IssueSummary[]) => issues.map(({ key }) => key);

const statusPlace = ({ status }: IssueSummary) =>
  (ISSUE_STATUSES as readonly string[]).indexOf(status);
const inListOrder = (a: IssueSummary, b: IssueSummary) =>
  statusPlace(a) - statusPlace(b) || a.rank.localeCompare(b.rank);

interface Change {
  readonly leaves?: string;
  readonly puts?: readonly IssueSummary[];
}

function issueList(count: number) {
  let rows = Array.from({ length: count }, (_, index) => issue(index + 1));
  return {
    page: (page: Pick<IssueSummaryPage, "limit" | "offset">) => issuePageOf(rows, page),
    change({ leaves, puts = [] }: Change) {
      const replaced = new Set([leaves, ...puts.map(({ key }) => key)]);
      rows = [...rows.filter(({ key }) => !replaced.has(key)), ...puts].sort(inListOrder);
    },
  };
}

test("a list of 5655 issues comes back whole and in order from 23 pages", async () => {
  const list = issueList(5655);
  let asked = 0;
  const issues = await everyIssue(async (page) => {
    asked += 1;
    return list.page(page);
  });
  expect(keysOf(issues)).toEqual(keys(1, 5655));
  expect(asked).toBe(23);
});

const toLaterPage = issue(20, { rank: rankAfter(550), status: "in_progress" });
const atEnd = issue(601);

interface ChangedList {
  readonly name: string;
  readonly before?: Change;
  readonly change: Change;
  readonly expected: string[];
}

const changedLists: ChangedList[] = [
  {
    name: "a row tied with its last on status and rank takes that row's place and one joins",
    before: {
      puts: [251, 252].map((number) => issue(number, { rank: rank(250), status: "todo" })),
    },
    change: { leaves: "CORE-10", puts: [toLaterPage, atEnd] },
    expected: [...keys(1, 9), ...keys(11, 19), ...keys(21, 550), "CORE-20", ...keys(551, 601)],
  },
  {
    name: "its last row's rank moves it one place down, one already read leaves and one joins",
    change: { leaves: "CORE-10", puts: [issue(250, { rank: rankAfter(251) }), atEnd] },
    expected: [...keys(1, 9), ...keys(11, 249), "CORE-251", "CORE-250", ...keys(252, 601)],
  },
  {
    name: "its last row's status moves it one place down, one already read leaves and one joins",
    change: { leaves: "CORE-10", puts: [issue(250, { status: "in_progress" }), atEnd] },
    expected: [...keys(1, 9), ...keys(11, 249), "CORE-251", "CORE-250", ...keys(252, 601)],
  },
];

test.each(changedLists)(
  "every issue comes back once when, after the first page, $name",
  async ({ before = {}, change, expected }) => {
    const list = issueList(600);
    list.change(before);
    let asked = 0;
    const issues = await everyIssue(async (page) => {
      const answer = list.page(page);
      asked += 1;
      if (asked === 1) list.change(change);
      return answer;
    });
    expect(keysOf(issues)).toEqual(expected);
  }
);

test("the issue where two pages meet comes back as the later page gave it, in one walk", async () => {
  const list = issueList(600);
  const asked: number[] = [];
  const issues = await everyIssue(async (page) => {
    const answer = list.page(page);
    asked.push(page.offset);
    if (asked.length === 1) list.change({ puts: [issue(250, { title: "Renamed" })] });
    return answer;
  });
  expect(issues[249]?.title).toBe("Renamed");
  expect(keysOf(issues)).toEqual(keys(1, 600));
  expect(asked).toEqual([0, 249, 498]);
});

test("a list that changes in every walk fails with its text", async () => {
  const list = issueList(600);
  let walks = 0;
  const walk = everyIssue(async (page) => {
    const answer = list.page(page);
    if (page.offset === 0) {
      walks += 1;
      list.change({ leaves: `CORE-${walks}` });
    }
    return answer;
  });
  await expect(walk).rejects.toThrow("The issues kept changing while they were read. Try again.");
});

function heldPages() {
  const list = issueList(1460);
  const out: ReturnType<typeof Promise.withResolvers<void>>[] = [];
  let mostOut = 0;
  return {
    mostOut: () => mostOut,
    async readPage(page: Pick<IssueSummaryPage, "limit" | "offset">) {
      const held = Promise.withResolvers<void>();
      out.push(held);
      mostOut = Math.max(mostOut, out.length);
      try {
        await held.promise;
      } finally {
        out.splice(out.indexOf(held), 1);
      }
      return list.page(page);
    },
    async answerEach() {
      await turn();
      while (out.length > 0) {
        out[0]?.resolve();
        await turn();
      }
    },
  };
}

test("two walks at once have four pages out between them, and never more", async () => {
  const pages = heldPages();
  const walks = Promise.all([everyIssue(pages.readPage), everyIssue(pages.readPage)]);
  await pages.answerEach();
  expect(pages.mostOut()).toBe(4);
  expect((await walks).map(keysOf)).toEqual([keys(1, 1460), keys(1, 1460)]);
});
