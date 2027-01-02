import { afterEach, expect, setSystemTime, test } from "bun:test";
import type { IssueStatus, IssueSummary } from "@legion/contracts";
import { turn } from "@legion/test-fixtures/fake-clock";

import { issueListAnswer } from "../__tests__/issue-list-answers";
import { issueSummary } from "../__tests__/issue-picks";
import { inIssueListOrder } from "../lib/issue-order";
import { issueStatuses } from "../lib/issue-status";
import { everyIssue, type IssueFilters, type IssuePages } from "./issue-pages";
import { routeUrl } from "./paths";
import { backgroundRead, claimedRead, readingAs } from "./read-purpose";

const NOW = Date.parse("2027-01-02T00:00:00Z");
const MINUTE_MS = 60_000;

afterEach(() => {
  setSystemTime();
});

const rank = (place: number) => String(place).padStart(6, "0");

const issue = (number: number, change: Partial<IssueSummary> = {}): IssueSummary => ({
  ...issueSummary,
  closed_at: change.status === "done" ? new Date(NOW - number * MINUTE_MS).toISOString() : null,
  created_at: new Date(NOW - 1_000_000 * MINUTE_MS + ((number * 7919) % 20_000)).toISOString(),
  key: `CORE-${number}`,
  last_seq: 1,
  rank: rank(number),
  status: "todo",
  ...change,
});

const keysOf = (issues: readonly IssueSummary[]) => issues.map(({ key }) => key);

const spread = (counts: Partial<Record<IssueStatus, number>>): IssueSummary[] => {
  let number = 0;
  return Object.entries(counts).flatMap(([status, count]) =>
    Array.from({ length: count }, () => issue(++number, { status: status as IssueStatus }))
  );
};

function server(initial: readonly IssueSummary[]) {
  let rows = [...initial];
  const asked: URLSearchParams[] = [];
  const answered: (() => void)[] = [];
  const answer = async (address: string) => {
    asked.push(new URL(address, "http://dispatch.test").searchParams);
    const page = issueListAnswer(rows, address);
    for (const then of answered) then();
    return page;
  };
  const pages: IssuePages = {
    first: (query) => answer(routeUrl("/api/v2/issues", {}, query)),
    next: answer,
  };
  return {
    asked,
    pages,
    put(...changed: readonly IssueSummary[]) {
      const keys = new Set(keysOf(changed));
      rows = [...rows.filter(({ key }) => !keys.has(key)), ...changed];
    },
    rows: () => rows,
    afterAnswer(count: number, run: () => void) {
      let seen = 0;
      answered.push(() => {
        seen += 1;
        if (seen === count) run();
      });
    },
  };
}

const inOrder = (rows: readonly IssueSummary[]) => keysOf([...rows].sort(inIssueListOrder));

const mixed = { triage: 30, backlog: 1_120, todo: 260, in_progress: 90, retro: 1, done: 1_300 };

test.each<[string, IssueFilters, Partial<Record<IssueStatus, number>>]>([
  ["no issue", { open: true }, {}],
  ["one page", { open: true }, { backlog: 120, todo: 130 }],
  ["one row more than a page", { open: true }, { backlog: 120, todo: 131 }],
  ["open issues in many statuses", { open: true }, mixed],
  ["every issue", {}, mixed],
  ["one long status", { status: ["backlog"] }, mixed],
  ["two named statuses", { status: ["in_progress", "backlog"] }, mixed],
  ["done issues", { status: ["done"] }, mixed],
  [
    "done issues of a window",
    {
      closed_from: new Date(NOW - 2_700 * MINUTE_MS).toISOString(),
      closed_to: new Date(NOW - 1_600 * MINUTE_MS).toISOString(),
      status: ["done"],
    },
    mixed,
  ],
])(
  "a list of %s comes back whole, once each and in the list's order",
  async (_, filters, counts) => {
    setSystemTime(NOW);
    const dispatch = server(spread(counts));
    const { asked, pages, rows } = dispatch;
    const issues = await everyIssue(pages, filters);
    const wanted = rows().filter(
      ({ closed_at: at, status }) =>
        (filters.status?.includes(status) ?? true) &&
        (filters.open !== true || status !== "done") &&
        (filters.closed_from === undefined || (at !== null && at >= filters.closed_from)) &&
        (filters.closed_to === undefined || (at !== null && at < filters.closed_to))
    );
    expect(keysOf(issues)).toEqual(inOrder(wanted));
    expect(asked.every((params) => ["0", "250"].includes(params.get("limit") ?? ""))).toBe(true);
    expect(asked.some((params) => params.has("offset"))).toBe(false);
  }
);

test("a list of one page is one request in the background and a count more for a person, a list of two has a final count, and both ends of a longer one share its pages", async () => {
  const one = server(spread({ backlog: 250 }));
  await readingAs(backgroundRead(), () => everyIssue(one.pages, { open: true }));
  expect(one.asked).toHaveLength(1);
  await everyIssue(one.pages, { open: true });
  expect(one.asked.slice(1).map((params) => params.get("limit"))).toEqual(["0", "250"]);
  await everyIssue(one.pages, { pinned: true });
  expect(one.asked).toHaveLength(4);
  const two = server(spread({ todo: 500 }));
  await everyIssue(two.pages, { status: ["todo"] });
  expect(two.asked).toHaveLength(3);
  expect(two.asked.at(-1)?.get("limit")).toBe("0");
  const three = server(spread({ backlog: 700 }));
  await everyIssue(three.pages, { status: ["backlog"] });
  expect(three.asked.map((params) => `${params.get("sort")} ${params.get("limit")}`)).toEqual([
    "created 250",
    "created 250",
    "-created 250",
    "created 0",
  ]);
});

test("a server that reports more rows without next fails instead of returning its first page", async () => {
  const partial = spread({ todo: 50 });
  const pages: IssuePages = {
    first: async ({ limit }) => ({
      items: limit === 0 ? [] : partial,
      next: null,
      total: 600,
    }),
    next: async () => {
      throw new Error("there is no next address to follow");
    },
  };
  await expect(everyIssue(pages, { status: ["todo"] })).rejects.toThrow("kept changing");
});

test("issues closed in the same second, or all at once, are all in the list", async () => {
  setSystemTime(NOW);
  const closed_at = new Date(NOW - 5_000).toISOString();
  const together = spread({ done: 700 }).map((row) => ({ ...row, closed_at }));
  const { pages } = server(together);
  expect(keysOf(await everyIssue(pages, { status: ["done"] }))).toEqual(inOrder(together));
});

test("an issue closed where one window of close times ends and the next begins is read in the first walk", async () => {
  setSystemTime(NOW + MINUTE_MS);
  const { asked, pages, rows } = server(spread({ done: 750 }));
  const issues = await everyIssue(pages, { status: ["done"] });
  expect(keysOf(issues)).toEqual(inOrder(rows()));
  const ends = asked.map((params) => params.get("closed_to"));
  expect(rows().filter(({ closed_at }) => ends.includes(closed_at))).toHaveLength(1);
  expect(asked.filter((params) => params.get("limit") === "0")).toHaveLength(1);
});

test("an issue closed after this browser's clock says now is in the list", async () => {
  setSystemTime(NOW - 3_000 * MINUTE_MS);
  const { pages, rows } = server(spread({ done: 900 }));
  expect(keysOf(await everyIssue(pages, { status: ["done"] }))).toEqual(inOrder(rows()));
});

test("a status that this build does not know is in the list", async () => {
  const unknown = Array.from({ length: 3 }, (_, index) =>
    issue(5_000 + index, { status: "parked" as IssueStatus })
  );
  const { pages } = server([...spread(mixed), ...unknown]);
  const issues = await everyIssue(pages, {});
  expect(keysOf(issues).filter((key) => keysOf(unknown).includes(key))).toHaveLength(3);
});

test("a row that joins while the parts are out makes the reader try again", async () => {
  const dispatch = server(spread({ backlog: 600 }));
  dispatch.afterAnswer(1, () => dispatch.put(issue(900, { status: "backlog" })));
  const issues = await everyIssue(dispatch.pages, { status: ["backlog"] });
  expect(keysOf(issues).sort()).toEqual(keysOf(dispatch.rows()).sort());
});

test("a count that changes on every walk fails after three walks", async () => {
  const dispatch = server(spread({ todo: 600 }));
  let counts = 0;
  const pages: IssuePages = {
    ...dispatch.pages,
    first: async (query, signal) => {
      if (query.limit === 0) {
        counts += 1;
        dispatch.put(issue(1_000 + counts));
      }
      return dispatch.pages.first(query, signal);
    },
  };
  await expect(everyIssue(pages, { status: ["todo"] })).rejects.toThrow("kept changing");
  expect(counts).toBe(3);
});

test("an unread issue that moves into a status already read is recovered without an event", async () => {
  const moved = issue(1_100, { status: "todo", created_at: new Date(NOW).toISOString() });
  const dispatch = server([...spread({ backlog: 500, todo: 599 }), moved]);
  const oldStatus = Promise.withResolvers<void>();
  const pages: IssuePages = {
    first: async (query, signal) => {
      if (query.status?.[0] === "todo") await oldStatus.promise;
      return dispatch.pages.first(query, signal);
    },
    next: async (address, signal) => {
      const page = await dispatch.pages.next(address, signal);
      if (
        new URL(address, "http://dispatch.test").searchParams.get("status") === "backlog" &&
        page.next === null
      ) {
        dispatch.put({ ...moved, status: "backlog", last_seq: 2 });
        oldStatus.resolve();
      }
      return page;
    },
  };
  const issues = await everyIssue(pages, { open: true });
  expect(keysOf(issues).sort()).toEqual(keysOf(dispatch.rows()).sort());
  expect(issues.find(({ key }) => key === moved.key)?.status).toBe("backlog");
  expect(dispatch.asked.filter((query) => query.get("limit") === "0")).toHaveLength(3);
});

const size = 2 * 250 + 320;
const moves: readonly (readonly [string, () => readonly IssueSummary[], readonly string[]])[] = [
  [
    "one moves to an earlier status",
    () => [issue(700, { last_seq: 2, rank: rank(0), status: "backlog" })],
    [],
  ],
  ["one moves to a later status", () => [issue(3, { last_seq: 2, status: "retro" })], []],
  ["one moves to the front of its status", () => [issue(200, { last_seq: 2, rank: "0" })], []],
  ["one moves to the end of its status", () => [issue(200, { last_seq: 2, rank: "9" })], []],
  ["one closes", () => [issue(40, { last_seq: 2, status: "done" })], ["CORE-40"]],
  [
    "one closes, one moves and one is created",
    () => [
      issue(40, { last_seq: 2, status: "done" }),
      issue(3, { last_seq: 2, status: "retro" }),
      issue(9_000, { created_at: new Date(NOW).toISOString() }),
    ],
    ["CORE-40", "CORE-3", "CORE-9000"],
  ],
];

test.each(moves)(
  "when %s during the read, the list with the changed issues read again is exact, whichever page it lands between",
  async (_, change, uncertain) => {
    const start = () =>
      server(
        Array.from({ length: size }, (_row, index) =>
          issue(index + 1, { status: index < 400 ? "todo" : "in_progress" })
        )
      );
    const quiet = start();
    await everyIssue(quiet.pages, { open: true });
    const wanted = keysOf(quiet.rows())
      .filter((key) => !uncertain.includes(key))
      .sort();
    for (let after = 1; after <= quiet.asked.length; after += 1) {
      const dispatch = start();
      dispatch.afterAnswer(after, () => dispatch.put(...change()));
      const issues = await everyIssue(dispatch.pages, { open: true });
      const keys = keysOf(issues);
      expect(new Set(keys).size).toBe(keys.length);
      expect(keys).toEqual(inOrder(issues));
      expect(keys.filter((key) => !uncertain.includes(key)).sort()).toEqual(wanted);

      const changed = keysOf(change());
      const again = dispatch.rows().filter((row) => changed.includes(row.key));
      const kept = issues.filter(({ key }) => !changed.includes(key));
      const open = (rows: readonly IssueSummary[]) =>
        rows.filter(({ status }) => status !== "done");
      expect(inOrder(open([...kept, ...again]))).toEqual(inOrder(open(dispatch.rows())));
    }
  }
);

const entering = {
  "is created": issue(9_000, { created_at: new Date(NOW).toISOString() }),
  "moves into it from another status": issue(9_001, { last_seq: 2 }),
};

test.each(
  [749, 750, 751, 998, 1_000].flatMap((count) => [
    ["is created", count] as const,
    ["moves into it from another status", count] as const,
  ])
)(
  "when one issue %s while a status of %i is read, each issue that did not change is in the list, with no event",
  async (how, count) => {
    const entered = entering[how];
    const unchanged = spread({ todo: count });
    const start = () =>
      server([
        ...unchanged,
        ...(how === "is created" ? [] : [{ ...entered, last_seq: 1, status: "retro" as const }]),
      ]);
    const quiet = start();
    await everyIssue(quiet.pages, { open: true });
    for (let after = 1; after <= quiet.asked.length; after += 1) {
      const dispatch = start();
      dispatch.afterAnswer(after, () => dispatch.put(entered));
      const keys = new Set(keysOf(await everyIssue(dispatch.pages, { open: true })));
      expect(keysOf(unchanged).filter((key) => !keys.has(key))).toEqual([]);
    }
  }
);

test.each(["older", "newer"])(
  "an issue that two pages hold stands in the list as it last changed when the %s page lands last",
  async (last) => {
    const dispatch = server(spread({ todo: 600 }));
    const middle = issueListAnswer(
      dispatch.rows(),
      "/api/v2/issues?sort=created&limit=1&offset=400"
    ).items[0];
    if (middle === undefined) throw new Error("no issue in both pages");
    dispatch.afterAnswer(2, () => dispatch.put({ ...middle, last_seq: 5, title: "Renamed" }));
    const landed = Promise.withResolvers<void>();
    const land = async (isNewer: boolean) => {
      if (isNewer === (last === "older")) return landed.resolve();
      await landed.promise;
      await turn();
    };
    const holding: string[] = [];
    const pages: IssuePages = {
      first: async (query, signal) => {
        const page = await dispatch.pages.first(query, signal);
        if (query.sort !== "-created") return page;
        holding.push(...keysOf(page.items ?? []));
        await land(true);
        return page;
      },
      next: async (address, signal) => {
        const page = await dispatch.pages.next(address, signal);
        holding.push(...keysOf(page.items ?? []));
        await land(false);
        return page;
      },
    };
    const issues = await everyIssue(pages, { status: ["todo"] });
    expect(holding.filter((key) => key === middle.key)).toHaveLength(2);
    expect(issues.find(({ key }) => key === middle.key)?.title).toBe("Renamed");
    expect(issues).toHaveLength(600);
  }
);

function heldServer() {
  const { asked, pages } = server(spread(mixed));
  const out: ReturnType<typeof Promise.withResolvers<void>>[] = [];
  const signals: AbortSignal[] = [];
  let mostOut = 0;
  const held = async <Page>(signal: AbortSignal, answer: () => Promise<Page>): Promise<Page> => {
    const hold = Promise.withResolvers<void>();
    out.push(hold);
    signals.push(signal);
    mostOut = Math.max(mostOut, out.length);
    const page = answer();
    try {
      await hold.promise;
    } finally {
      out.splice(out.indexOf(hold), 1);
    }
    return page;
  };
  const heldPages: IssuePages = {
    first: (query, signal) => held(signal, () => pages.first(query, signal)),
    next: (address, signal) => held(signal, () => pages.next(address, signal)),
  };
  return {
    asked,
    out,
    signals,
    pages: heldPages,
    mostOut: () => mostOut,
    async answerEach() {
      await turn();
      while (out.length > 0) {
        out[0]?.resolve();
        await turn();
      }
    },
  };
}

test("two reads at once have eight pages out between them, and never more", async () => {
  setSystemTime(NOW);
  const dispatch = heldServer();
  const lists = Promise.all([everyIssue(dispatch.pages, {}), everyIssue(dispatch.pages, {})]);
  await dispatch.answerEach();
  expect(dispatch.mostOut()).toBe(8);
  expect((await lists).map(({ length }) => length)).toEqual([2_801, 2_801]);
});

test("background reads that get no answer leave a person's list its own places", async () => {
  const stuck = heldServer();
  const background = readingAs(claimedRead(20), () => everyIssue(stuck.pages, {}));
  await turn();
  stuck.out[0]?.resolve();
  await turn();
  const second = readingAs(claimedRead(20), () => everyIssue(stuck.pages, {}));
  await turn();
  expect(stuck.mostOut()).toBe(4);

  const dispatch = server(spread(mixed));
  expect(await everyIssue(dispatch.pages, {})).toHaveLength(2_801);

  await stuck.answerEach();
  expect(await background).toHaveLength(2_801);
  expect(await second).toHaveLength(2_801);
});

test("a large list reads its parts after one count, and no first page beside them", async () => {
  const dispatch = heldServer();
  const list = everyIssue(dispatch.pages, { open: true });
  await turn();
  dispatch.out[0]?.resolve();
  await turn();
  expect(dispatch.asked).toHaveLength(9);
  expect(dispatch.asked.filter((query) => query.has("status"))).toHaveLength(8);
  await dispatch.answerEach();
  expect(await list).toHaveLength(1_501);
});

test("the parts of a large list wait until its page has drawn a table", async () => {
  const dispatch = heldServer();
  const drawn = Promise.withResolvers<void>();
  const list = everyIssue(dispatch.pages, { open: true }, { partsAfter: drawn.promise });
  await turn();
  dispatch.out[0]?.resolve();
  await turn();
  expect(dispatch.asked).toHaveLength(1);
  drawn.resolve();
  await turn();
  expect(dispatch.asked).toHaveLength(9);
  expect(dispatch.asked.filter((query) => query.has("status"))).toHaveLength(8);
  await dispatch.answerEach();
  expect(await list).toHaveLength(1_501);
});

test("a failed page fails the read at once, stops the pages that are out, and starts no later one", async () => {
  const dispatch = heldServer();
  const failure = new Error("refused");
  const ended: unknown[] = [];
  const list = everyIssue(dispatch.pages, {}).then(
    () => ended.push(undefined),
    (error: unknown) => ended.push(error)
  );
  await turn();
  dispatch.out[0]?.resolve();
  await turn();
  expect(dispatch.asked).toHaveLength(9);
  dispatch.out[1]?.reject(failure);
  await turn();
  expect(ended).toEqual([failure]);
  expect(dispatch.signals.slice(1).every(({ aborted }) => aborted)).toBe(true);
  await dispatch.answerEach();
  await list;
  expect(dispatch.asked).toHaveLength(9);

  const later = heldServer();
  const whole = everyIssue(later.pages, {});
  await later.answerEach();
  expect(later.mostOut()).toBe(8);
  expect(await whole).toHaveLength(2_801);
});

test("a failed first page keeps its error and starts no later page", async () => {
  const failure = new Error("first page refused");
  let asked = 0;
  const list = everyIssue(
    {
      first: async () => {
        asked += 1;
        throw failure;
      },
      next: async () => {
        throw new Error("no page comes before the first");
      },
    },
    { open: true }
  );
  await expect(list).rejects.toBe(failure);
  expect(asked).toBe(1);
});

test("the caller's signal stops the pages that are out and every later one", async () => {
  const dispatch = heldServer();
  const caller = new AbortController();
  const list = everyIssue(dispatch.pages, {}, { signal: caller.signal }).catch(
    (error: unknown) => error
  );
  await turn();
  dispatch.out[0]?.resolve();
  await turn();
  const left = new Error("the page left");
  caller.abort(left);
  expect(dispatch.signals.every(({ aborted }) => aborted)).toBe(true);
  await dispatch.answerEach();
  expect(await list).toBe(left);
  expect(dispatch.asked).toHaveLength(9);
});

test("the page's order is the order in which Dispatch lists issues", () => {
  const created = "2026-12-01T10:00:00";
  const wanted = [
    issue(1, { rank: "b", status: issueStatuses[0] }),
    issue(2, { rank: "B", status: "todo" }),
    issue(3, { created_at: `${created}Z`, rank: "a", status: "todo" }),
    issue(9, { created_at: `${created}.4Z`, rank: "a", status: "todo" }),
    issue(10, { created_at: `${created}.400001Z`, rank: "a", status: "todo" }),
    issue(5, { created_at: `${created}.4000010Z`, rank: "a", status: "todo" }),
    issue(6, { rank: "A", status: "done" }),
  ];
  expect(keysOf([...wanted].reverse().sort(inIssueListOrder))).toEqual(keysOf(wanted));
});
