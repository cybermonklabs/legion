import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { ApiError, api } from "../../api/client";
import { legionIssueQuery } from "../../api/legion-issue";
import { issueCoverageQuery, issueQuery, issueResultsQuery, whoAmIQuery } from "../../api/queries";
import type {
  Comment,
  IssueAskRow,
  IssueCheckResults,
  IssueCoverage,
  IssueDecisions,
  IssueDetails,
  LegionIssueResponse,
  MyRepliesResponse,
} from "../../api/types";
import { decisionsDocumentId } from "../decision-card/change-anchor";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { CONTROL_LABELS, DASHBOARD_WORDS, VIEW_LOADING_LINES } from "../issue-page/page-words";
import { AppProviders } from "../issue-page/slots/stage-fixtures";
import { VIEW_LOADING } from "../issue-page/view-loading-line";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import type { DashboardRead } from "./count-waits";
import DashboardTab from "./DashboardTab";
import asksOpenBody from "./fixtures/asks-open.json";
import changesBody from "./fixtures/changes.json";
import coverageBody from "./fixtures/coverage.json";
import decisionsBody from "./fixtures/decisions.json";
import issueBody from "./fixtures/issue.json";
import legionBody from "./fixtures/legion-issue/configured-false.json";
import myRepliesBody from "./fixtures/my-replies.json";
import resultsBody from "./fixtures/results.json";
import { childrenTile, metTile, passedTile, questionsTile } from "./tiles";
import {
  dashboardRepliesQuery,
  decisionChangesQuery,
  openAsksQuery,
  waitingItems,
} from "./useWaitingItems";

// Each count Dashboard draws waits for the reads it is made from. While one is out, the count's
// place draws one status line naming the reads still out and no number; a read that failed draws
// its failed line with a Retry that reads it alone again, and that hands the focus on as the line
// leaves; once all have answered, an empty answer included, the number is drawn, and it stays
// drawn while its reads are read again. Each case draws Dashboard on today's page over a fake
// client whose reads a case holds, fails, or answers empty or with the captured server's entries
// (`fixtures/README.md`).

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const KEY = "ACME-1";
const READER = "alice";

/** How a read answers one request: with the captured entries, with an empty answer, with a
 *  refusal (a 500), not until the case lets it go and then as the read's answers do, or not until
 *  the case lets it go and then with a refusal. */
type Mode = "entries" | "empty" | "failed" | "held" | "held, then failed";

const ISSUE = issueBody as unknown as IssueDetails;
const DECISIONS = decisionsBody as unknown as IssueDecisions;

/** Each read's answers: its captured entries, and what it answers where it holds none. The
 *  identity and the issue hold no entries a count counts; the issue's empty answer holds no
 *  approval, so no stale approval waits on the reader. */
const BODIES: Readonly<Record<DashboardRead, Readonly<Record<"empty" | "entries", unknown>>>> = {
  asks: { empty: [], entries: asksOpenBody as unknown as IssueAskRow[] },
  changes: { empty: [], entries: changesBody as unknown as Comment[] },
  coverage: {
    empty: { ...(coverageBody as unknown as IssueCoverage), gaps: [], requirements: [] },
    entries: coverageBody as unknown as IssueCoverage,
  },
  decisions: { empty: { ...DECISIONS, decisions: [] }, entries: DECISIONS },
  issue: {
    empty: {
      ...ISSUE,
      artifacts: (ISSUE.artifacts ?? []).map((artifact) => ({ ...artifact, approval: undefined })),
    },
    entries: ISSUE,
  },
  replies: {
    empty: { ...(myRepliesBody as unknown as MyRepliesResponse), rows: [], total: 0 },
    entries: myRepliesBody as unknown as MyRepliesResponse,
  },
  results: {
    empty: { ...(resultsBody as unknown as IssueCheckResults), checks: [] },
    entries: resultsBody as unknown as IssueCheckResults,
  },
  viewer: {
    empty: { kind: "user", login: READER },
    entries: { kind: "user", login: READER },
  },
};

/** The client method each read is made with. */
const METHODS: Readonly<Record<DashboardRead, string>> = {
  asks: "listIssueAsks",
  changes: "listComments",
  coverage: "getIssueCoverage",
  decisions: "getIssueDecisions",
  issue: "getIssue",
  replies: "listMyReplies",
  results: "getIssueResults",
  viewer: "whoAmI",
};

/** Each read's query key, as the hooks read it (`useWaitingItems.ts`, `api/queries.ts`): the
 *  decisions document's comments under the document the captured decisions name. */
const QUERY_KEYS: Readonly<Record<DashboardRead, readonly unknown[]>> = {
  asks: openAsksQuery(KEY).queryKey,
  changes: decisionChangesQuery(KEY, decisionsDocumentId(ISSUE.artifacts, DECISIONS) ?? "")
    .queryKey,
  coverage: issueCoverageQuery(KEY).queryKey,
  decisions: issueDecisionsQuery(KEY, true).queryKey,
  issue: issueQuery(KEY).queryKey,
  replies: dashboardRepliesQuery(KEY).queryKey,
  results: issueResultsQuery(KEY).queryKey,
  viewer: whoAmIQuery().queryKey,
};

/** One read as a case serves it. */
interface Served {
  /** The requests made of it. */
  calls: number;
  /** How each next request is answered, first to last; once they are spent, as `settled`. */
  readonly modes: Mode[];
  /** Lets every request held so far answer. */
  release(): void;
}

const spies: { mockRestore: () => void }[] = [];
afterEach(() => {
  for (const spy of spies.splice(0)) spy.mockRestore();
});

/** The fake client: each read answers its first requests as `modes` says, and every request
 *  after them, a held one once let go, as `settled` (`entries` unless a case says `empty`).
 *  `bodies` stands in for a read's captured answers. */
function serve({
  bodies = {},
  modes = {},
  settled = "entries",
}: {
  bodies?: Partial<Record<DashboardRead, unknown>>;
  modes?: Partial<Record<DashboardRead, readonly Mode[]>>;
  settled?: "empty" | "entries";
} = {}): Readonly<Record<DashboardRead, Served>> {
  const served = {} as Record<DashboardRead, Served>;
  for (const read of Object.keys(METHODS) as DashboardRead[]) {
    let gate = Promise.withResolvers<void>();
    const one: Served = {
      calls: 0,
      modes: [...(modes[read] ?? [])],
      release() {
        gate.resolve();
        gate = Promise.withResolvers<void>();
      },
    };
    served[read] = one;
    const client = api as unknown as Record<string, (...args: unknown[]) => Promise<unknown>>;
    spies.push(
      spyOn(client, METHODS[read] as string).mockImplementation(async () => {
        one.calls += 1;
        const mode = one.modes.shift() ?? settled;
        if (mode === "held" || mode === "held, then failed") await gate.promise;
        if (mode === "failed" || mode === "held, then failed") {
          throw new ApiError(500, { code: "INTERNAL", error: "The read failed." });
        }
        const body = mode === "empty" ? "empty" : settled;
        return bodies[read] ?? BODIES[read][body];
      })
    );
  }
  spies.push(
    spyOn(api, "listHandoffs").mockImplementation(async () => []),
    spyOn(api, "getReferenceTargets").mockImplementation(async () => ({ targets: [] }) as never),
    // The threads drawn read their own routes, which no count is made from.
    spyOn(api, "getComment").mockImplementation(async () => {
      throw new Error("no thread read here");
    }),
    spyOn(api, "getMessage").mockImplementation(async () => {
      throw new Error("no thread read here");
    })
  );
  return served;
}

/** Lets the page draw what the answers given so far bring, inside `act`: three macrotasks, after
 *  which every answer the fake client gave, and every read an answer starts, has reached the
 *  cache. */
async function drawn(): Promise<void> {
  await act(async () => {
    for (let task = 0; task < 3; task += 1) {
      const { promise, resolve } = Promise.withResolvers<void>();
      setTimeout(resolve, 0);
      await promise;
    }
  });
}

/** Today's Dashboard over the fake client. */
function draw() {
  const client = new QueryClient({
    // The app's own stale time (`main.tsx`), so a part that mounts as a read lands reads nothing
    // again.
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, staleTime: 30_000 } },
  });
  // Legion's state comes over the live socket, which this case does not open: no daemon runs.
  client.setQueryData(legionIssueQuery(KEY).queryKey, legionBody as LegionIssueResponse);
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>
        <DashboardTab issueKey={KEY} page="today" />
      </AppProviders>
    </MemoryRouter>
  );
  return { client, view };
}

/** Lets `reads`' held requests answer, and the page draw their answers. */
async function release(served: Readonly<Record<DashboardRead, Served>>, ...reads: DashboardRead[]) {
  for (const read of reads) served[read].release();
  await drawn();
}

/** The tile named `name`: the box of the grid of Progress that holds the name. */
function tileOf(name: string): HTMLElement {
  const progress = screen.getByRole("region", { name: DASHBOARD_WORDS.parts.progress });
  let box: HTMLElement = within(progress).getByText(name, { exact: true });
  while (box.parentElement !== null && box.parentElement.parentElement !== progress) {
    box = box.parentElement;
  }
  return box;
}

/** One count under test: where it is drawn, the reads it is made from in the count's order, the
 *  line it draws while each of them is out, the number its words read, and what it counts. */
interface Count {
  readonly name: string;
  readonly reads: readonly DashboardRead[];
  /** The line while every read but the issue's is out, the issue's among them for Waiting on
   *  you, which the decisions document's comments join once the decisions have answered. */
  readonly line: string;
  /** The read that fails where a case fails one. */
  readonly fails: DashboardRead;
  /** The words of the read that failed, as its line says them. */
  readonly failed: string;
  readonly place: () => HTMLElement;
  /** What the focus goes to once the line of a read that failed leaves with the focus on its
   *  Retry, in words and as the element. */
  readonly handsTo: string;
  readonly focusTo: () => Element | null;
  /** The number the count's place draws, as its words read, or null where it draws none. */
  readonly number: () => string | null;
  /** The number over the reads' entries, and over their empty answers. */
  readonly counts: () => string;
  readonly none: string;
}

/** A tile's number: its meter's, with the `N / M` beside it, or any `N / M` its box draws. */
function tileNumber(name: string): string | null {
  const box = tileOf(name);
  const meter = within(box).queryByRole("meter");
  const words = /\d+ \/ \d+/.exec(box.textContent ?? "")?.[0] ?? null;
  if (meter === null) return words;
  const read = `${meter.getAttribute("aria-valuenow")} / ${meter.getAttribute("aria-valuemax")}`;
  return words === read ? read : `${read} beside ${words}`;
}

const COUNTS: readonly Count[] = [
  {
    counts: () =>
      String(
        waitingItems({
          asks: BODIES.asks.entries as IssueAskRow[],
          changes: BODIES.changes.entries as Comment[],
          coverage: BODIES.coverage.entries as IssueCoverage,
          decisions: DECISIONS,
          issue: ISSUE,
          replies: BODIES.replies.entries as MyRepliesResponse,
          viewer: READER,
        }).length
      ),
    failed: "Could not load your unread threads.",
    fails: "replies",
    line: "Loading who you are, the issue, the questions, the decisions, which checks serve each statement and your unread threads…",
    name: DASHBOARD_WORDS.parts.waiting,
    none: "0",
    number: () => screen.queryByTestId("dashboard-waiting-count")?.textContent ?? null,
    place: () => screen.getByRole("region", { name: DASHBOARD_WORDS.parts.waiting }),
    handsTo: "the list's heading",
    focusTo: () => screen.getByRole("heading", { name: DASHBOARD_WORDS.parts.waiting }),
    reads: ["viewer", "issue", "asks", "decisions", "coverage", "replies", "changes"],
  },
  {
    counts: () => {
      const met = metTile(
        ISSUE,
        BODIES.coverage.entries as IssueCoverage,
        BODIES.results.entries as IssueCheckResults
      );
      return `${met.counted.length} / ${met.whole}`;
    },
    failed: "Could not load which checks serve each statement.",
    fails: "coverage",
    line: "Loading which checks serve each statement and the checks' results…",
    name: DASHBOARD_WORDS.tiles.met,
    none: "0 / 0",
    number: () => tileNumber(DASHBOARD_WORDS.tiles.met),
    place: () => tileOf(DASHBOARD_WORDS.tiles.met),
    handsTo: "the tile's button",
    focusTo: () => within(tileOf(DASHBOARD_WORDS.tiles.met)).queryByRole("button"),
    reads: ["coverage", "results"],
  },
  {
    counts: () => {
      const passed = passedTile(BODIES.results.entries as IssueCheckResults);
      return `${passed.counted.length} / ${passed.whole}`;
    },
    failed: "Could not load the checks' results.",
    fails: "results",
    line: "Loading the checks' results…",
    name: DASHBOARD_WORDS.tiles.passed,
    none: "0 / 0",
    number: () => tileNumber(DASHBOARD_WORDS.tiles.passed),
    place: () => tileOf(DASHBOARD_WORDS.tiles.passed),
    handsTo: "the tile's button",
    focusTo: () => within(tileOf(DASHBOARD_WORDS.tiles.passed)).queryByRole("button"),
    reads: ["results"],
  },
  {
    counts: () => {
      const questions = questionsTile(BODIES.asks.entries as IssueAskRow[], READER);
      return `${questions.counted.length} / ${questions.whole}`;
    },
    failed: "Could not load the questions.",
    fails: "asks",
    line: "Loading the questions and who you are…",
    name: DASHBOARD_WORDS.tiles.questions,
    none: "0 / 0",
    number: () => tileNumber(DASHBOARD_WORDS.tiles.questions),
    place: () => tileOf(DASHBOARD_WORDS.tiles.questions),
    handsTo: "the tile's button",
    focusTo: () => within(tileOf(DASHBOARD_WORDS.tiles.questions)).queryByRole("button"),
    reads: ["asks", "viewer"],
  },
];

/** The status line `count`'s place draws, or null where it draws none. */
function lineOf(count: Count): HTMLElement | null {
  return count.place().querySelector<HTMLElement>(VIEW_LOADING);
}

/** The line that names `reads` as out: "Loading " and their words, joined by commas and "and". */
function loading(reads: readonly DashboardRead[]): string {
  const names = reads.map((read) => VIEW_LOADING_LINES.dashboard[read]);
  const last = names.pop() ?? "";
  return `Loading ${names.length === 0 ? last : `${names.join(", ")} and ${last}`}…`;
}

/** Fails unless `count`'s place draws the status line naming `out` and no number. */
function expectWaiting(count: Count, out: readonly DashboardRead[]): void {
  expect(count.number(), `${count.name} draws a number while ${out.join(", ")} are out`).toBeNull();
  const line = lineOf(count);
  expect(line?.getAttribute("role"), `${count.name} draws no status line`).toBe("status");
  expect(line?.textContent).toBe(loading(out));
}

/** Fails unless `count`'s place draws `number` and no status line. */
function expectCounted(count: Count, number: string): void {
  expect(count.number(), `${count.name} draws another number`).toBe(number);
  expect(lineOf(count), `${count.name} draws a status line beside its number`).toBeNull();
}

for (const count of COUNTS) {
  const issueFirst = count.reads.includes("issue");
  test(`${count.name} says it loads each of its reads still out, and draws no number, until the last one answers`, async () => {
    const served = serve({
      modes: Object.fromEntries(count.reads.map((read) => [read, ["held"]])),
    });
    const { view } = draw();
    try {
      await drawn();
      // Waiting on you waits on the issue read as well, which every tile needs drawn: it lets
      // the issue answer first, and reads what the line said while it was out after the line's
      // first claim, that no number stands.
      const before = issueFirst ? lineOf(count)?.textContent : undefined;
      const answered = new Set<DashboardRead>();
      if (issueFirst) {
        await release(served, "issue");
        answered.add("issue");
      }
      for (const read of count.reads.filter((one) => !answered.has(one))) {
        // The decisions document's comments are read once the decisions name the document.
        const out = count.reads.filter(
          (one) => !answered.has(one) && (one !== "changes" || answered.has("decisions"))
        );
        expectWaiting(count, out);
        if (answered.size === (issueFirst ? 1 : 0)) {
          expect(issueFirst ? before : lineOf(count)?.textContent).toBe(count.line);
        }
        await release(served, read);
        answered.add(read);
      }
      expectCounted(count, count.counts());
    } finally {
      view.unmount();
    }
  });

  test(`${count.name} draws the line that says a read failed, with its Retry, and no loading line`, async () => {
    const served = serve({ modes: { [count.fails]: ["failed"] } });
    const { view } = draw();
    try {
      await drawn();
      const place = count.place();
      expect(
        place.querySelector(VIEW_LOADING),
        `a loading line stands where the line that says ${count.fails} failed should`
      ).toBeNull();
      const failed = [...place.querySelectorAll<HTMLElement>("[data-failed-read]")];
      expect(failed, `${count.name} draws no line for the read that failed`).toHaveLength(1);
      const line = failed[0] as HTMLElement;
      expect(within(line).getByRole("alert").textContent).toBe(count.failed);
      expect(count.number(), `${count.name} draws a number with a read failed`).toBeNull();
      const calls = Object.fromEntries(
        (Object.keys(served) as DashboardRead[]).map((read) => [read, served[read].calls])
      );
      await userEvent
        .setup()
        .click(within(line).getByRole("button", { name: CONTROL_LABELS.retry }));
      await drawn();
      expect(served[count.fails].calls, "Retry did not read the failed read again").toBe(
        (calls[count.fails] ?? 0) + 1
      );
      for (const read of Object.keys(served) as DashboardRead[]) {
        if (read === count.fails) continue;
        expect(served[read].calls, `Retry read ${read} again`).toBe(calls[read] ?? 0);
      }
      expectCounted(count, count.counts());
    } finally {
      view.unmount();
    }
  });

  test(`${count.name} hands the focus to ${count.handsTo} once its failed line leaves after a Retry by keyboard`, async () => {
    serve({ modes: { [count.fails]: ["failed"] } });
    const { view } = draw();
    try {
      await drawn();
      const retry = within(count.place()).getByRole("button", { name: CONTROL_LABELS.retry });
      act(() => retry.focus());
      await userEvent.setup().keyboard("{Enter}");
      await drawn();
      expectCounted(count, count.counts());
      expect(document.activeElement, `the focus is not on ${count.handsTo}`).toBe(count.focusTo());
    } finally {
      view.unmount();
    }
  });

  test(`${count.name}: a Retry keeps the failed line, with a busy Retry and the focus on it, while its read runs again, and again when the read fails again`, async () => {
    const served = serve({ modes: { [count.fails]: ["failed", "held, then failed"] } });
    const { view } = draw();
    try {
      await drawn();
      const failedLine = () => count.place().querySelector<HTMLElement>("[data-failed-read]");
      const retry = within(count.place()).getByRole("button", { name: CONTROL_LABELS.retry });
      act(() => retry.focus());
      await userEvent.setup().keyboard("{Enter}");
      // The read again is held, so the place has had the time to draw a loading line.
      await drawn();
      expect(served[count.fails].calls, "Retry did not read the failed read again").toBe(2);
      expect(failedLine(), "the failed line left while its read ran again").not.toBeNull();
      expect(lineOf(count), "a loading line stands while the failed read runs again").toBeNull();
      expect(retry.getAttribute("aria-busy"), "the Retry does not read busy").toBe("true");
      expect(document.activeElement, "the focus left the Retry while its read ran again").toBe(
        retry
      );
      // The read fails again.
      await release(served, count.fails);
      const line = failedLine();
      expect(line, "the failed line left when its read failed again").not.toBeNull();
      expect(within(line as HTMLElement).getByRole("alert").textContent).toBe(count.failed);
      expect(retry.getAttribute("aria-busy"), "the Retry reads busy after the failure").toBeNull();
      expect(document.activeElement, "the focus left the Retry when its read failed again").toBe(
        retry
      );
    } finally {
      view.unmount();
    }
  });

  test(`${count.name} draws its number once its reads answer empty`, async () => {
    serve({ settled: "empty" });
    const { view } = draw();
    try {
      await drawn();
      expect(lineOf(count), "the status line stays after the empty answers").toBeNull();
      expectCounted(count, count.none);
    } finally {
      view.unmount();
    }
  });

  test(`${count.name} draws the number it counts once its reads answer with entries, and no number before`, async () => {
    const last = count.reads.at(-1) as DashboardRead;
    const served = serve({ modes: { [last]: ["held"] } });
    const { view } = draw();
    try {
      await drawn();
      expect(served[last].calls, `${last} was not read`).toBe(1);
      expectWaiting(count, [last]);
      await release(served, last);
      expectCounted(count, count.counts());
    } finally {
      view.unmount();
    }
  });

  test(`${count.name} stays drawn while its reads are read again`, async () => {
    const served = serve();
    const { client, view } = draw();
    try {
      await drawn();
      expectCounted(count, count.counts());
      for (const read of count.reads) served[read].modes.push("held");
      act(() => {
        for (const read of count.reads) {
          void client.invalidateQueries({ exact: true, queryKey: QUERY_KEYS[read] });
        }
      });
      await drawn();
      for (const read of count.reads) {
        expect(served[read].calls, `${read} was not read again`).toBe(2);
      }
      expect(count.number(), "the status line replaces the drawn count").toBe(count.counts());
      expect(lineOf(count), `${count.name} draws a status line while it is read again`).toBeNull();
      await release(served, ...count.reads);
      expectCounted(count, count.counts());
    } finally {
      view.unmount();
    }
  });
}

const WAITING = COUNTS[0] as Count;

/** The test id of each item Waiting on you draws, in the order drawn. */
function waitingIds(): string[] {
  return [...WAITING.place().querySelectorAll('[data-testid^="dashboard-item-"]')].map(
    (item) => item.getAttribute("data-testid") ?? ""
  );
}

test("a decisions document that appears while Waiting on you is drawn keeps its count, its items and the focus in one of them while the decision changes read is out, then the count changes once", async () => {
  // The issue has no decisions document at first: its decisions read names none.
  const none = { ...DECISIONS, document: null } as unknown as IssueDecisions;
  const bodies: Partial<Record<DashboardRead, unknown>> = { decisions: none };
  const served = serve({ bodies });
  const { client, view } = draw();
  const numbers: (string | null)[] = [];
  const observer = new MutationObserver(() => {
    const number = WAITING.number();
    if (numbers.at(-1) !== number) numbers.push(number);
  });
  try {
    await drawn();
    const before = String(
      waitingItems({
        asks: BODIES.asks.entries as IssueAskRow[],
        changes: undefined,
        coverage: BODIES.coverage.entries as IssueCoverage,
        decisions: none,
        issue: ISSUE,
        replies: BODIES.replies.entries as MyRepliesResponse,
        viewer: READER,
      }).length
    );
    const after = WAITING.counts();
    expect(before, "the decision changes would not change the count").not.toBe(after);
    expectCounted(WAITING, before);
    const items = waitingIds();
    const focused = WAITING.place().querySelector<HTMLElement>('[data-testid^="dashboard-item-"]');
    act(() => focused?.focus());
    expect(document.activeElement, "no item of Waiting on you took the focus").toBe(focused);
    numbers.push(WAITING.number());
    observer.observe(WAITING.place(), { characterData: true, childList: true, subtree: true });
    // A later read of the decisions names the document, whose changes read is then held.
    bodies.decisions = DECISIONS;
    served.changes.modes.push("held");
    act(() => {
      void client.invalidateQueries({ exact: true, queryKey: QUERY_KEYS.decisions });
    });
    await drawn();
    expect(served.changes.calls, "the decisions document's changes were not read").toBe(1);
    expect(
      WAITING.number(),
      "Waiting on you took back its count while the decision changes read was out"
    ).toBe(before);
    expect(
      lineOf(WAITING),
      "a status line stands while the decision changes read is out"
    ).toBeNull();
    expect(waitingIds(), "the items changed while the decision changes read was out").toEqual(
      items
    );
    expect(document.activeElement, "the focus left the item while the read was out").toBe(focused);
    await release(served, "changes");
    expectCounted(WAITING, after);
    expect(numbers, "the count did not change once").toEqual([before, after]);
  } finally {
    observer.disconnect();
    view.unmount();
  }
});

test("Waiting on you waits on the decision changes read where the issue has a decisions document, and names it", async () => {
  const served = serve({ modes: { changes: ["held"] } });
  const { view } = draw();
  try {
    await drawn();
    expect(served.changes.calls, "the decisions document's comments were not read").toBe(1);
    expect(WAITING.number(), "a number is drawn while the changes read is held").toBeNull();
    expect(lineOf(WAITING)?.textContent).toBe("Loading the changes asked of the decisions…");
    await release(served, "changes");
    expectCounted(WAITING, WAITING.counts());
  } finally {
    view.unmount();
  }
});

test("Waiting on you draws its number with no decision changes read where the issue has no decisions document", async () => {
  const decisions = { ...DECISIONS, document: null } as unknown as IssueDecisions;
  const served = serve({ bodies: { decisions } });
  const { view } = draw();
  try {
    await drawn();
    const counted = waitingItems({
      asks: BODIES.asks.entries as IssueAskRow[],
      changes: undefined,
      coverage: BODIES.coverage.entries as IssueCoverage,
      decisions,
      issue: ISSUE,
      replies: BODIES.replies.entries as MyRepliesResponse,
      viewer: READER,
    }).length;
    expect(WAITING.number(), "no number is drawn after the six reads answer").toBe(String(counted));
    expect(lineOf(WAITING)).toBeNull();
    expect(served.changes.calls, "a decisions document's comments were read").toBe(0);
  } finally {
    view.unmount();
  }
});

test("Children done draws its count once the issue read answers, with the other reads out", async () => {
  const served = serve({ modes: { asks: ["held"], coverage: ["held"], results: ["held"] } });
  const { view } = draw();
  try {
    await drawn();
    const children = childrenTile(ISSUE);
    expect(
      tileNumber(DASHBOARD_WORDS.tiles.children),
      "Children done draws a status line, not its number"
    ).toBe(`${children.counted.length} / ${children.whole}`);
    expect(tileOf(DASHBOARD_WORDS.tiles.children).querySelector(VIEW_LOADING)).toBeNull();
    await release(served, "asks", "coverage", "results");
  } finally {
    view.unmount();
  }
});
