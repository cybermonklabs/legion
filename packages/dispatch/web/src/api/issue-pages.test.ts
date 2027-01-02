import { expect, test } from "bun:test";
import type { IssueSummary, IssueSummaryPage } from "@legion/contracts";
import { ISSUE_STATUSES } from "@legion/contracts/dispatch-tools-constants";
import { turn } from "@legion/test-fixtures/fake-clock";
import { issuePageOf } from "../features/project/issue-page-fixture";
import { everyIssue, everyIssueInOwnSlots } from "./issue-pages";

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

test.each([
  [0, 1],
  [1, 1],
  [249, 1],
  [250, 2],
  [251, 2],
  [499, 3],
  [5655, 23],
])("a list of %i issues comes back whole and in order from %i pages", async (count, pages) => {
  const list = issueList(count);
  let asked = 0;
  const issues = await everyIssue(async (page) => {
    asked += 1;
    return list.page(page);
  });
  expect(keysOf(issues)).toEqual(keys(1, count));
  expect(asked).toBe(pages);
});

const toLaterPage = issue(20, { rank: rankAfter(550), status: "in_progress" });
const toFirstPage = issue(500, { rank: rankAfter(5), status: "todo" });
const atFront = issue(601, { rank: rankAfter(0), status: "todo" });
const atEnd = issue(601);

interface ChangedList {
  readonly name: string;
  readonly before?: Change;
  readonly change: Change;
  readonly expected: string[];
}

const changedLists: ChangedList[] = [
  {
    name: "one already read moves to a later page",
    change: { puts: [toLaterPage] },
    expected: [...keys(1, 19), ...keys(21, 550), "CORE-20", ...keys(551, 600)],
  },
  {
    name: "one not yet read moves to the first page",
    change: { puts: [toFirstPage] },
    expected: [...keys(1, 5), "CORE-500", ...keys(6, 499), ...keys(501, 600)],
  },
  {
    name: "one is created at the front",
    change: { puts: [atFront] },
    expected: ["CORE-601", ...keys(1, 600)],
  },
  {
    name: "one moves to a later page, one moves to the first and one is created at the front",
    change: { puts: [toLaterPage, toFirstPage, atFront] },
    expected: [
      "CORE-601",
      ...keys(1, 5),
      "CORE-500",
      ...keys(6, 19),
      ...keys(21, 499),
      ...keys(501, 550),
      "CORE-20",
      ...keys(551, 600),
    ],
  },
  {
    name: "one already read leaves, another moves to a later page and one joins at the end",
    change: { leaves: "CORE-10", puts: [toLaterPage, atEnd] },
    expected: [...keys(1, 9), ...keys(11, 19), ...keys(21, 550), "CORE-20", ...keys(551, 601)],
  },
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
  {
    name: "one not yet read moves to the first page and one already read leaves",
    change: { leaves: "CORE-10", puts: [toFirstPage] },
    expected: [...keys(1, 5), "CORE-500", ...keys(6, 9), ...keys(11, 499), ...keys(501, 600)],
  },
  {
    name: "one already read moves to a later page and one is created at the front",
    change: { puts: [toLaterPage, atFront] },
    expected: ["CORE-601", ...keys(1, 19), ...keys(21, 550), "CORE-20", ...keys(551, 600)],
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

test("a list that changes in every walk fails after the third", async () => {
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
  await expect(walk).rejects.toThrow();
  expect(walks).toBe(3);
});

function heldPages() {
  const list = issueList(1460);
  const asked: number[] = [];
  const out: ReturnType<typeof Promise.withResolvers<void>>[] = [];
  let mostOut = 0;
  return {
    asked,
    out,
    mostOut: () => mostOut,
    async readPage(page: Pick<IssueSummaryPage, "limit" | "offset">) {
      const held = Promise.withResolvers<void>();
      asked.push(page.offset);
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

test("a list read in its own slots waits for no page of another walk, and has four pages out itself", async () => {
  const shared = heldPages();
  const walks = Promise.all([everyIssue(shared.readPage), everyIssue(shared.readPage)]);
  await turn();
  for (const page of [...shared.out]) page.resolve();
  await turn();
  expect(shared.out).toHaveLength(4);

  const own = heldPages();
  const walk = everyIssueInOwnSlots(own.readPage);
  await own.answerEach();
  expect(own.mostOut()).toBe(4);
  expect(keysOf(await walk)).toEqual(keys(1, 1460));
  expect(shared.out).toHaveLength(4);

  await shared.answerEach();
  await walks;
});

async function failedWalk(failure: Error) {
  const pages = heldPages();
  const ended = everyIssue(pages.readPage).then(
    () => undefined,
    (error: unknown) => error
  );
  await turn();
  pages.out[0]?.resolve();
  await turn();
  pages.out[1]?.reject(failure);
  await pages.answerEach();
  await ended;
}

test("the walk after a failed one has four pages out again", async () => {
  await failedWalk(new Error("refused"));
  const pages = heldPages();
  const walk = everyIssue(pages.readPage);
  await pages.answerEach();
  expect(pages.mostOut()).toBe(4);
  expect(keysOf(await walk)).toEqual(keys(1, 1460));
});

test("pages that answer out of order still meet in offset order", async () => {
  const list = issueList(600);
  const later = Promise.withResolvers<void>();
  const issues = await everyIssue(async (page) => {
    if (page.offset === 249) await later.promise;
    if (page.offset === 498) later.resolve();
    return list.page(page);
  });
  expect(keysOf(issues)).toEqual(keys(1, 600));
});

test("a failed page rejects while other pages stay held and its queued page never starts", async () => {
  const pages = heldPages();
  const failure = new Error("refused");
  const ended: unknown[] = [];
  const walk = everyIssue(pages.readPage).then(
    () => ended.push(undefined),
    (error: unknown) => ended.push(error)
  );
  try {
    await turn();
    expect(pages.asked).toEqual([0]);
    pages.out[0]?.resolve();
    await turn();
    expect(pages.asked).toEqual([0, 249, 498, 747, 996]);
    pages.out[1]?.reject(failure);
    await turn();
    expect(ended).toHaveLength(1);
    expect(ended[0]).toBe(failure);
    expect(pages.out).toHaveLength(3);
  } finally {
    await pages.answerEach();
    await walk;
  }
  expect(pages.asked).toEqual([0, 249, 498, 747, 996]);
});

test("a failed first page keeps its error and starts no later page", async () => {
  const failure = new Error("first page refused");
  const asked: number[] = [];
  const walk = everyIssue(async ({ offset }) => {
    asked.push(offset);
    throw failure;
  });
  await expect(walk).rejects.toBe(failure);
  expect(asked).toEqual([0]);
});
