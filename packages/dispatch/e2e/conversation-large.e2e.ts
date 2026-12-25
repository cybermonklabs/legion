/** @stack real the Threads list walks every page of the server's paged thread routes over 3,500
 *  comments the server holds, and opens the largest thread's record, and the rows bound the wall
 *  clock from the press, which neither a recording nor a builder can stand in for */
import type { CommentThreadPage } from "@legion/contracts";

import { getMyState, putIssueState } from "./api";
import { type LargeConversation, seedLargeConversation } from "./conversation-large-seed";
import {
  allPages,
  openedRecord,
  SELECTORS,
  showNextControl,
  threadRow,
  threadRows,
  threadsPath,
  threadsView,
} from "./issue-page-threads";
import { sql } from "./psql";
import { resetDatabase } from "./reset";
import { sqlLiteral } from "./seed";
import {
  type Browser,
  devices,
  expect,
  type Locator,
  type Page,
  type Response,
  test,
} from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";
import { asUser } from "./users";

test.use({ trace: "off" });

declare global {
  interface Window {
    __threadsLongTasks?: { duration: number; startTime: number }[];
    __threadsDraw?: {
      pressedAt?: number;
      every?: number;
      inBound?: { at: number; ids: string[] };
      done?: boolean;
    };
  }
}

const ROW_MS = 300_000;

const DRAW_BOUND_MS = 10_000;

const DRAW_WATCH_MS = 60_000;

const LONG_TASK_MS = 500;

const AFTER_DRAW_MS = 3_000;

const FAILED_READ_MS = 30_000;

const DESKTOP = { viewport: { height: 900, width: 1_440 } };

const { defaultBrowserType: _engine, ...PHONE } = devices["iPhone 13"];

const THREADS_TAB = /^Threads(?: |$)/;

const FAILED_LINE = "Could not load the threads.";

const THREADS_PAGE = 20;

type ContextOptions = Parameters<typeof asUser>[2];

interface CommentPage {
  readonly asked: string | null;
  readonly status: number;
  readonly threads: readonly string[];
  readonly before: string | null | undefined;
  readonly unread?: string;
}

interface PageWatch {
  readonly errors: { readonly at: number; readonly text: string }[];
  pages(): Promise<CommentPage[]>;
}

interface Want {
  readonly id: string;
  readonly words: string;
}

interface Drawn {
  readonly every: number | undefined;
  readonly inBound: { readonly at: number; readonly ids: readonly string[] };
}

interface Reveal {
  readonly drawn: Drawn;
  readonly want: number;
}

async function commentPage(response: Response, url: URL): Promise<CommentPage> {
  const asked = url.searchParams.get("before");
  const status = response.status();
  if (status !== 200) return { asked, before: undefined, status, threads: [] };
  try {
    const answer = (await response.json()) as CommentThreadPage;
    return {
      asked,
      before: answer.before,
      status,
      threads: (answer.threads ?? []).map((row) => row.comment.id),
    };
  } catch (error) {
    return { asked, before: undefined, status, threads: [], unread: String(error) };
  }
}

async function watchPage(page: Page, key: string): Promise<PageWatch> {
  await page.addInitScript(() => {
    const probe = window as unknown as {
      __probeArmed?: boolean;
      __probeCommits?: unknown[];
      __REACT_DEVTOOLS_GLOBAL_HOOK__?: unknown;
    };
    probe.__probeCommits = [];
    const signature = (type: unknown): string => {
      const inner =
        typeof type === "object" && type !== null && "type" in type
          ? (type as { type: unknown }).type
          : type;
      if (typeof inner !== "function") return String(inner);
      const fn = inner as { displayName?: string; name?: string; toString(): string };
      return `${fn.displayName ?? fn.name ?? "?"}{${fn.toString().slice(0, 90).replace(/\s+/g, " ")}}`;
    };
    type Fiber = {
      alternate: Fiber | null;
      child: Fiber | null;
      sibling: Fiber | null;
      return: Fiber | null;
      tag: number;
      flags: number;
      type: unknown;
      stateNode: unknown;
      memoizedProps: unknown;
      memoizedState: unknown;
    };
    const placeOf = (fiber: Fiber): string => {
      for (let up: Fiber | null = fiber.return; up !== null; up = up.return) {
        if (up.tag === 5 && (up.stateNode as Element | null)?.hasAttribute?.("data-thread-row"))
          return "in-row";
        if (up.tag === 5 && (up.stateNode as Element | null)?.hasAttribute?.("data-thread-record"))
          return "in-record";
        if (up.tag === 5 && (up.stateNode as Element | null)?.hasAttribute?.("data-thread-list"))
          break;
      }
      for (let down: Fiber | null = fiber.child; down !== null; down = down.child) {
        if (down.tag === 5) {
          return (down.stateNode as Element | null)?.hasAttribute?.("data-thread-row")
            ? "row-root"
            : "other";
        }
      }
      return "other";
    };
    const analyze = (root: Fiber) => {
      const counts = new Map<string, number>();
      let mounted = 0;
      const add = (key: string) => counts.set(key, (counts.get(key) ?? 0) + 1);
      const countMount = (fiber: Fiber | null) => {
        for (let f = fiber; f !== null; f = f.sibling) {
          mounted += 1;
          countMount(f.child);
        }
      };
      const walk = (fiber: Fiber | null) => {
        for (let f = fiber; f !== null; f = f.sibling) {
          const alt = f.alternate;
          if (alt === null) {
            mounted += 1;
            if ([0, 11, 14, 15].includes(f.tag)) add(`mount ${placeOf(f)} ${signature(f.type)}`);
            countMount(f.child);
            continue;
          }
          if ([0, 11, 14, 15].includes(f.tag) && (f.flags & 1) === 1) {
            add(
              `render ${placeOf(f)} props=${f.memoizedProps === alt.memoizedProps ? "same" : "new"} ${signature(f.type)}`
            );
          }
          if (f.child !== alt.child) walk(f.child);
        }
      };
      walk(root.child);
      return { counts: [...counts.entries()], mounted, at: performance.now() };
    };
    probe.__REACT_DEVTOOLS_GLOBAL_HOOK__ = {
      checkDCE() {},
      inject() {
        return 1;
      },
      isDisabled: false,
      onCommitFiberRoot(_id: number, root: { current: Fiber }) {
        if (probe.__probeArmed === true) probe.__probeCommits?.push(analyze(root.current));
      },
      onCommitFiberUnmount() {},
      onPostCommitFiberRoot() {},
      renderers: new Map(),
      supportsFiber: true,
    };
  });
  await page.addInitScript(() => {
    const tasks: { duration: number; startTime: number }[] = [];
    window.__threadsLongTasks = tasks;
    new PerformanceObserver((list) => {
      for (const entry of list.getEntries()) {
        tasks.push({ duration: entry.duration, startTime: entry.startTime });
      }
    }).observe({ buffered: true, type: "longtask" });
  });
  const errors: { at: number; text: string }[] = [];
  page.on("pageerror", (error) => {
    errors.push({ at: Date.now(), text: `${error.name}: ${error.message}` });
  });
  page.on("console", (message) => {
    if (message.type() === "error") errors.push({ at: Date.now(), text: message.text() });
  });
  page.on("crash", () => {
    errors.push({ at: Date.now(), text: "the page crashed" });
  });
  const path = `/api/v1/issues/${encodeURIComponent(key)}/comments`;
  const read: Promise<CommentPage>[] = [];
  page.on("response", (response) => {
    const url = new URL(response.url());
    if (
      response.request().method() === "GET" &&
      url.pathname === path &&
      url.searchParams.get("order") === "activity" &&
      url.searchParams.get("person") === "in" &&
      !url.searchParams.has("author")
    ) {
      read.push(commentPage(response, url));
    }
  });
  return { errors, pages: () => Promise.all(read) };
}

function threadsTab(page: Page): Locator {
  return page.getByRole("tab", { name: THREADS_TAB });
}

async function openIssue(page: Page, seed: LargeConversation): Promise<void> {
  const requests = watchApiRequests(page);
  await page.goto(`/issues/${seed.key}`);
  await expect(page.getByRole("heading", { level: 1, name: seed.title })).toBeVisible();
  await expectQueriesSettled(page, requests, () => expect(threadsTab(page)).toBeVisible());
}

async function pressAndWatch(
  target: Locator,
  drawn: { readonly selector: string; readonly attribute: string; readonly filled?: string },
  want: readonly Want[]
): Promise<number> {
  await target.evaluate(
    (element: HTMLElement, { attribute, bound, filled, selector, want, watch }) => {
      const record: NonNullable<Window["__threadsDraw"]> = {};
      window.__threadsDraw = record;
      const shown = (node: Element | null) =>
        node?.checkVisibility({ opacityProperty: true, visibilityProperty: true }) === true;
      const read = () =>
        Array.from(document.querySelectorAll(selector), (node) => {
          const part = filled === undefined ? node : node.querySelector(filled);
          return {
            id: node.getAttribute(attribute) ?? "",
            shown: shown(node) && shown(part),
            text: (part?.textContent ?? "").replace(/\s+/g, " ").trim(),
          };
        });
      element.addEventListener(
        "click",
        () => {
          const at = performance.now();
          record.pressedAt = at;
          const observer = new MutationObserver(() => {
            const now = read();
            if (now.length !== want.length) return;
            if (!now.every((one, index) => one.id === want[index]?.id)) return;
            if (
              !now.every(
                (one, index) =>
                  one.shown && one.text !== "" && one.text.includes(want[index]?.words ?? "")
              )
            ) {
              return;
            }
            const every = performance.now() - at;
            record.every = every;
            record.inBound ??= { at: every, ids: now.map((one) => one.id) };
            observer.disconnect();
          });
          observer.observe(document, { characterData: true, childList: true, subtree: true });
          setTimeout(() => {
            record.inBound ??= {
              at: performance.now() - at,
              ids: read().map((one) => one.id),
            };
          }, bound);
          setTimeout(() => {
            observer.disconnect();
            record.done = true;
          }, watch);
        },
        { capture: true, once: true }
      );
    },
    { ...drawn, bound: DRAW_BOUND_MS, want, watch: DRAW_WATCH_MS }
  );
  await target.click();
  const pressed = await target
    .page()
    .waitForFunction(() => window.__threadsDraw?.pressedAt, undefined, { timeout: 5_000 });
  return (await pressed.jsonValue()) as number;
}

const ROWS = {
  attribute: "data-thread-row",
  filled: SELECTORS.firstLine,
  selector: `[data-thread-list] ${SELECTORS.row}`,
};

async function drawnInPage(page: Page): Promise<Drawn> {
  const finished = await page.waitForFunction(
    () => {
      const record = window.__threadsDraw;
      return record !== undefined && (record.every !== undefined || record.done === true)
        ? record
        : false;
    },
    undefined,
    { polling: 250, timeout: DRAW_WATCH_MS + 5_000 }
  );
  const record = (await finished.jsonValue()) as NonNullable<Window["__threadsDraw"]>;
  return { every: record.every, inBound: record.inBound ?? { at: 0, ids: [] } };
}

function rowIds(page: Page): Promise<string[]> {
  return page.evaluate(
    (selector) =>
      Array.from(
        document.querySelectorAll<HTMLElement>(selector),
        (row) => row.getAttribute("data-thread-row") ?? ""
      ),
    ROWS.selector
  );
}

async function revealEvery(page: Page, order: readonly string[]): Promise<Reveal[]> {
  const reveals: Reveal[] = [];
  for (let shown = 2 * THREADS_PAGE; shown < order.length + THREADS_PAGE; shown += THREADS_PAGE) {
    const want = order.slice(0, shown);
    await expect(
      showNextControl(page),
      `the list offers no Show the next 20 under its first ${shown - THREADS_PAGE} rows`
    ).toHaveCount(1);
    await pressAndWatch(
      showNextControl(page),
      ROWS,
      want.map((id) => ({ id, words: "" }))
    );
    const drawn = await drawnInPage(page);
    reveals.push({ drawn, want: want.length });
    if (drawn.every === undefined) break;
  }
  return reveals;
}

function differ(ids: readonly string[], expected: ReadonlySet<string>) {
  const drawn = new Set(ids);
  return {
    extra: ids.filter((id) => !expected.has(id)).length + (ids.length - drawn.size),
    missing: [...expected].filter((id) => !drawn.has(id)).length,
  };
}

const ROW_KINDS = ["comment", "ask", "message"] as const;
type RowKind = (typeof ROW_KINDS)[number];

function rowsOfKinds(seed: LargeConversation, kinds: readonly RowKind[]): Set<string> {
  const ids = { ask: seed.asks, comment: seed.listed, message: seed.messages };
  return new Set(kinds.flatMap((kind) => ids[kind]));
}

function byKind(seed: LargeConversation, ids: readonly string[]): string {
  return ROW_KINDS.map((kind) => {
    const of = rowsOfKinds(seed, [kind]);
    return `${ids.filter((id) => of.has(id)).length} ${kind}`;
  }).join(", ");
}

function handoffLinks(page: Page): Locator {
  return threadsView(page)
    .locator("details", { has: page.locator("summary", { hasText: /^Handoffs$/ }) })
    .getByRole("link");
}

async function drawnHandoffs(page: Page, seed: LargeConversation): Promise<string[]> {
  await threadsView(page)
    .locator("summary", { hasText: /^Handoffs$/ })
    .click();
  await expect(handoffLinks(page)).toHaveCount(seed.handoffs.length);
  const hrefs = await handoffLinks(page).evaluateAll((links) =>
    links.map((link) => link.getAttribute("href") ?? "")
  );
  return hrefs.map((href) => new URL(href, page.url()).searchParams.get("handoff") ?? href);
}

async function longTasksFrom(
  page: Page,
  pressedAt: number
): Promise<{ duration: number; startTime: number }[]> {
  const tasks = await page.evaluate(async (settle) => {
    const settled = Promise.withResolvers<void>();
    setTimeout(settled.resolve, settle);
    await settled.promise;
    return window.__threadsLongTasks ?? null;
  }, AFTER_DRAW_MS);
  if (tasks === null) throw new Error("the page's long-task observer never started");
  return tasks.filter((task) => task.startTime + task.duration >= pressedAt);
}

function reachedIn(drawn: Drawn, bound: number): string {
  return drawn.every === undefined
    ? `no read within ${bound / 1000} s held them all`
    : `a read held them all ${Math.round(drawn.every)} ms after the press`;
}

async function drawsEveryThreadInBounds(
  browser: Browser,
  seed: LargeConversation,
  order: readonly string[],
  options: ContextOptions
): Promise<void> {
  const listed = rowsOfKinds(seed, ROW_KINDS);
  const firstScreen = order.slice(0, THREADS_PAGE);
  const context = await asUser(browser, "alice", options);
  try {
    const page = await context.newPage();
    const watch = await watchPage(page, seed.key);
    await openIssue(page, seed);
    const pressedWall = Date.now();
    const pressedAt = await pressAndWatch(
      threadsTab(page),
      ROWS,
      firstScreen.map((id) => ({ id, words: "" }))
    );
    const first = await drawnInPage(page);
    const reveals = await revealEvery(page, order);
    const walked = await rowIds(page);
    await expect
      .soft(showNextControl(page), "the list still offers rows after its last page")
      .toHaveCount(0);
    const handoffs = await drawnHandoffs(page, seed);
    await expect
      .soft(threadRows(page), "the list let a row go after it drew every thread")
      .toHaveCount(walked.length);
    const cdp = await page.context().newCDPSession(page);
    await cdp.send("Performance.enable");
    const metricsBefore = (await cdp.send("Performance.getMetrics")).metrics;
    await cdp.send("Profiler.enable");
    await cdp.send("Profiler.setSamplingInterval", { interval: 250 });
    await cdp.send("Profiler.start");
    await page.evaluate(() => {
      (window as unknown as { __probeArmed?: boolean }).__probeArmed = true;
    });
    const openedAt = await pressAndWatch(
      threadRow(page, seed.largest.id).getByRole("link"),
      {
        attribute: "data-thread-entry",
        selector: `[data-thread-record="${seed.largest.id}"] ${SELECTORS.entry}`,
      },
      seed.largest.entries
    );
    const opened = await drawnInPage(page);
    await page.evaluate(() => new Promise<void>((resolve) => setTimeout(resolve, 1_500)));
    const { profile } = await cdp.send("Profiler.stop");
    const commits = (await page.evaluate(() => {
      const probe = window as unknown as { __probeArmed?: boolean; __probeCommits?: unknown[] };
      probe.__probeArmed = false;
      return probe.__probeCommits ?? [];
    })) as { counts: [string, number][]; mounted: number; at: number }[];
    const summed = new Map<string, number>();
    for (const commit of commits)
      for (const [key, n] of commit.counts) summed.set(key, (summed.get(key) ?? 0) + n);
    console.log(
      `DIAG commits ${commits.length}: ${commits.map((c) => `${Math.round(c.at - openedAt)}ms/${c.counts.reduce((a, [, n]) => a + n, 0)}r/${c.mounted}m`).join(" ")}`
    );
    for (const [key, n] of [...summed.entries()].sort((a, b) => b[1] - a[1]).slice(0, 60)) {
      console.log(`DIAG fiber ${n} ${key}`);
    }
    const metricsAfter = (await cdp.send("Performance.getMetrics")).metrics;
    const metricDelta = metricsAfter
      .map((after) => {
        const before = metricsBefore.find((one) => one.name === after.name)?.value ?? 0;
        return `${after.name}=${Math.round((after.value - before) * (after.name.endsWith("Duration") ? 1000 : 1))}`;
      })
      .join(" ");
    console.log(`DIAG metrics delta over the record open: ${metricDelta}`);
    const byId = new Map(profile.nodes.map((node) => [node.id, node]));
    const parentOf = new Map<number, number>();
    for (const node of profile.nodes)
      for (const child of node.children ?? []) parentOf.set(child, node.id);
    const tick = new Map<number, number>();
    const deltas = profile.timeDeltas ?? [];
    (profile.samples ?? []).forEach((id, index) => {
      tick.set(id, (tick.get(id) ?? 0) + (deltas[index + 1] ?? 0) / 1000);
    });
    const self = new Map<
      string,
      { ms: number; frame: (typeof profile.nodes)[number]["callFrame"] }
    >();
    const total = new Map<
      string,
      { ms: number; frame: (typeof profile.nodes)[number]["callFrame"] }
    >();
    for (const [id, ms] of tick) {
      const node = byId.get(id);
      if (node === undefined) continue;
      const key = (frame: typeof node.callFrame) =>
        `${frame.functionName || "(anon)"} ${frame.url.split("/").pop()}:${frame.lineNumber}:${frame.columnNumber}`;
      const one = self.get(key(node.callFrame)) ?? { frame: node.callFrame, ms: 0 };
      one.ms += ms;
      self.set(key(node.callFrame), one);
      const seen = new Set<string>();
      for (let at: number | undefined = id; at !== undefined; at = parentOf.get(at)) {
        const up = byId.get(at);
        if (up === undefined) break;
        const k = key(up.callFrame);
        if (seen.has(k)) continue;
        seen.add(k);
        const sum = total.get(k) ?? { frame: up.callFrame, ms: 0 };
        sum.ms += ms;
        total.set(k, sum);
      }
    }
    await cdp.send("Debugger.enable");
    const sources = new Map<string, string>();
    const snippet = async (frame: (typeof profile.nodes)[number]["callFrame"]) => {
      if (frame.scriptId === "0" || frame.url === "") return "";
      if (!sources.has(frame.scriptId)) {
        try {
          sources.set(
            frame.scriptId,
            (await cdp.send("Debugger.getScriptSource", { scriptId: frame.scriptId })).scriptSource
          );
        } catch {
          sources.set(frame.scriptId, "");
        }
      }
      const lines = (sources.get(frame.scriptId) ?? "").split("\n");
      const line = lines[frame.lineNumber] ?? "";
      return line
        .slice(Math.max(0, frame.columnNumber - 40), frame.columnNumber + 160)
        .replace(/\s+/g, " ");
    };
    for (const [label, table] of [
      ["self", self],
      ["total", total],
    ] as const) {
      const top = [...table.entries()].sort((one, two) => two[1].ms - one[1].ms).slice(0, 40);
      for (const [key, { frame, ms }] of top) {
        console.log(`DIAG ${label} ${Math.round(ms)} ms ${key} :: ${await snippet(frame)}`);
      }
    }
    const tasks = await longTasksFrom(page, pressedAt);
    const pagesRead = await watch.pages();

    const longest = tasks.reduce((most, task) => (task.duration > most.duration ? task : most), {
      duration: 0,
      startTime: pressedAt,
    });
    const over = tasks.filter((task) => task.duration > LONG_TASK_MS);
    const held = Math.round(tasks.reduce((sum, task) => sum + task.duration, 0));
    const slowest = reveals.reduce(
      (most, reveal) => Math.max(most, reveal.drawn.every ?? Number.POSITIVE_INFINITY),
      0
    );
    const roots = new Set(seed.listed);
    const read = new Set(pagesRead.flatMap((one) => one.threads));
    const statuses = [...new Set(pagesRead.map((one) => one.status))].join(", ");
    const pageFaults = {
      endedOnNull: pagesRead.some((one) => one.status === 200 && one.before === null),
      extra: [...read].filter((id) => !roots.has(id)).length,
      missing: seed.listed.filter((id) => !read.has(id)).length,
      notFollowed: pagesRead.filter(
        (one) =>
          typeof one.before === "string" && !pagesRead.some((next) => next.asked === one.before)
      ).length,
      unread: pagesRead.filter((one) => one.unread !== undefined).length,
    };
    const firstAt = pressedAt + (first.every ?? DRAW_WATCH_MS);
    const longestIn = (from: number, to: number) =>
      Math.round(
        Math.max(
          0,
          ...tasks
            .filter((task) => task.startTime < to && task.startTime + task.duration >= from)
            .map((task) => task.duration)
        )
      );
    const readings = [
      {
        description: `${first.inBound.ids.length} of the first screen's ${firstScreen.length} rows at ${Math.round(first.inBound.at)} ms after the press; ${reachedIn(first, DRAW_WATCH_MS)}`,
        type: "first screen drawn",
      },
      {
        description: `${reveals.length} presses of Show the next 20 drew ${walked.length} of ${order.length} rows; the slowest press drew its rows in ${Math.round(slowest)} ms`,
        type: "every thread reached",
      },
      {
        description: `${opened.inBound.ids.length} of ${seed.largest.entries.length} entries of ${seed.largest.id} at ${Math.round(opened.inBound.at)} ms after the press; ${reachedIn(opened, DRAW_WATCH_MS)}`,
        type: "largest record drawn",
      },
      {
        description: `${tasks.length} long tasks, ${over.length} over ${LONG_TASK_MS} ms, ${held} ms in all; the longest ${Math.round(longest.duration)} ms; the longest before the first screen ${longestIn(pressedAt, firstAt)} ms, in the walk ${longestIn(firstAt, openedAt)} ms, from the record's press ${longestIn(openedAt, Number.POSITIVE_INFINITY)} ms`,
        type: "long tasks from the press on",
      },
      {
        description: `${pagesRead.length} pages, ${read.size} threads`,
        type: "pages of the paged comment threads route",
      },
      { description: `${watch.errors.length}`, type: "errors the page recorded" },
    ];
    test.info().annotations.push(...readings);
    console.log(
      readings.map(({ description, type }) => `LARGE ${type}: ${description}`).join("\n")
    );

    expect
      .soft(
        first.every ?? Number.POSITIVE_INFINITY,
        `the list drew ${first.inBound.ids.length} of its first screen's ${firstScreen.length} rows by its last read within ${DRAW_BOUND_MS} ms of the press, at ${Math.round(first.inBound.at)} ms; ${reachedIn(first, DRAW_WATCH_MS)}`
      )
      .toBeLessThanOrEqual(DRAW_BOUND_MS);
    expect
      .soft(
        slowest,
        `each press of Show the next 20 draws its next rows, with the older pages they need read and no further press, within ${DRAW_BOUND_MS} ms; past it: ${
          reveals
            .filter((reveal) => (reveal.drawn.every ?? Number.POSITIVE_INFINITY) > DRAW_BOUND_MS)
            .map((reveal) => `${reveal.want} rows: ${reachedIn(reveal.drawn, DRAW_WATCH_MS)}`)
            .join("; ") || "none"
        }`
      )
      .toBeLessThanOrEqual(DRAW_BOUND_MS);
    expect
      .soft(walked, `the list drew ${byKind(seed, walked)} of the seed's ${byKind(seed, order)}`)
      .toEqual(order);
    expect
      .soft(
        differ(walked, listed),
        `every thread the list draws is the seed's, once: ${byKind(seed, [...listed])}`
      )
      .toEqual({ extra: 0, missing: 0 });
    expect
      .soft(
        pageFaults,
        `the page read ${pagesRead.length} pages of GET /api/v1/issues/${seed.key}/comments?order=activity&person=in (status ${statuses || "none"}), holding ${read.size} threads where the seed wrote ${roots.size} with a person in them`
      )
      .toEqual({ endedOnNull: true, extra: 0, missing: 0, notFollowed: 0, unread: 0 });
    expect
      .soft(new Set(handoffs), "the Handoffs list holds every handoff version, once")
      .toEqual(new Set(seed.handoffs));
    expect
      .soft(
        opened.every ?? Number.POSITIVE_INFINITY,
        `the largest record drew ${opened.inBound.ids.length} of its ${seed.largest.entries.length} entries within ${DRAW_BOUND_MS} ms of the press, at ${Math.round(opened.inBound.at)} ms; ${reachedIn(opened, DRAW_WATCH_MS)}`
      )
      .toBeLessThanOrEqual(DRAW_BOUND_MS);
    expect
      .soft(
        longest.duration,
        `from the press on the page ran ${tasks.length} long tasks, ${over.length} of them over ${LONG_TASK_MS} ms, ${held} ms in all; the longest ran ${Math.round(longest.duration)} ms from ${Math.round(longest.startTime - pressedAt)} ms after the press`
      )
      .toBeLessThanOrEqual(LONG_TASK_MS);
    expect
      .soft(
        watch.errors.map(({ at, text }) => `${at - pressedWall} ms from the press: ${text}`),
        `the page recorded ${watch.errors.length} errors`
      )
      .toEqual([]);

    const quiet = seed.agentsOnly[0];
    if (quiet === undefined) throw new Error("the seed planned no thread between agents alone");
    await page.goto(threadsPath(seed.key, quiet));
    await expect
      .soft(
        openedRecord(page),
        "a thread between agents alone, which the list leaves out, opens at its own address"
      )
      .toHaveAttribute("data-thread-record", quiet, { timeout: DRAW_BOUND_MS });
  } finally {
    await context.close();
  }
}

interface ReaderMarks {
  readonly issue: number;
  readonly threads: string;
}

async function readerMarks(key: string): Promise<ReaderMarks> {
  const [state, threads] = await Promise.all([
    getMyState("alice"),
    sql(
      `select coalesce(jsonb_agg(jsonb_build_object('thread_id', thread_id, 'read_through', read_through)), '[]') from user_threads where login = 'alice' and issue_key = ${sqlLiteral(key)}`
    ),
  ]);
  return { issue: state[key]?.last_read_seq ?? 0, threads };
}

async function restoreReaderMarks(key: string, marks: ReaderMarks): Promise<void> {
  await Promise.all([
    putIssueState(key, { last_read_seq: marks.issue }),
    sql(
      `update user_threads set read_through = saved.read_through from jsonb_to_recordset(${sqlLiteral(marks.threads)}::jsonb) as saved(thread_id uuid, read_through timestamptz) where user_threads.login = 'alice' and user_threads.thread_id = saved.thread_id`
    ),
  ]);
}

test.describe(() => {
  test.describe.configure({ mode: "serial" });
  test.use({
    // biome-ignore lint/correctness/noEmptyPattern: the override takes no fixture.
    freshDatabase: async ({}, use) => {
      await use(undefined);
    },
  });

  let seed: LargeConversation;
  let marks: ReaderMarks;
  let rows: readonly { readonly id: string; readonly route: string }[];

  test.beforeAll(async () => {
    test.setTimeout(ROW_MS);
    await resetDatabase();
    seed = await seedLargeConversation();
    marks = await readerMarks(seed.key);
    rows = (await allPages(seed.key)).flatMap((one) => one.rows);
    const listed = rowsOfKinds(seed, ROW_KINDS);
    const order = rows.map((row) => row.id);
    expect(
      differ(order, listed),
      `the server's pages of All hold ${byKind(seed, order)} where the seed wrote ${byKind(seed, [...listed])}`
    ).toEqual({ extra: 0, missing: 0 });
  });

  test.beforeEach(async () => {
    await restoreReaderMarks(seed.key, marks);
  });

  // SLOW(>=2s): walks every page of the largest issue's Threads list and opens its largest record
  test("at 1440 px the Threads list of the largest issue draws its first screen within 10 s of the press with every thread reachable, and its largest record within 10 s of its press, with no long task over 500 ms and no error", async ({
    browser,
  }) => {
    test.setTimeout(ROW_MS);
    await drawsEveryThreadInBounds(
      browser,
      seed,
      rows.map((row) => row.id),
      DESKTOP
    );
  });

  // SLOW(>=2s): walks every page of the largest issue's Threads list and opens its largest record
  test("at 390 px the Threads list of the largest issue draws its first screen within 10 s of the press with every thread reachable, and its largest record within 10 s of its press, with no long task over 500 ms and no error", async ({
    browser,
  }) => {
    test.setTimeout(ROW_MS);
    await drawsEveryThreadInBounds(
      browser,
      seed,
      rows.map((row) => row.id),
      PHONE
    );
  });

  // SLOW(>=2s): opens the largest issue, then waits out the page's retries of the failed comments
  test("when the largest issue's comments read fails, its Threads list says so and draws the asks, messages and handoffs the other reads returned", async ({
    browser,
  }) => {
    test.setTimeout(ROW_MS);
    const expected = rowsOfKinds(seed, ["ask", "message"]);
    const order = rows.filter((row) => row.route !== "comments").map((row) => row.id);
    const firstScreen = order.slice(0, THREADS_PAGE);
    const context = await asUser(browser, "alice", DESKTOP);
    try {
      const page = await context.newPage();
      const path = `/api/v1/issues/${encodeURIComponent(seed.key)}/comments`;
      await page.route(
        (url) => url.pathname === path,
        (route) =>
          route.request().method() === "GET"
            ? route.fulfill({
                body: JSON.stringify({ code: "SERVER_ERROR", error: "boom" }),
                contentType: "application/json",
                status: 500,
              })
            : route.fallback()
      );
      await openIssue(page, seed);
      const pressedWall = Date.now();
      await threadsTab(page).click();
      const view = threadsView(page);
      await Promise.all([
        expect
          .soft(view.getByText(FAILED_LINE), "the Threads list says its comments read failed")
          .toBeVisible({ timeout: FAILED_READ_MS }),
        expect.soft
          .poll(
            async () => {
              const drawn = await rowIds(page);
              return { drawn: byKind(seed, drawn), ...differ(drawn, new Set(firstScreen)) };
            },
            {
              message: `the Threads list draws the first ${firstScreen.length} of the seed's ${byKind(seed, [...expected])} rows and no other`,
              timeout: FAILED_READ_MS,
            }
          )
          .toEqual({ drawn: byKind(seed, firstScreen), extra: 0, missing: 0 }),
      ]);
      const reveals = await revealEvery(page, order);
      const walked = await rowIds(page);
      const slowest = reveals.reduce(
        (most, reveal) => Math.max(most, reveal.drawn.every ?? Number.POSITIVE_INFINITY),
        0
      );
      expect
        .soft(
          slowest,
          `each press of Show the next 20 draws the next asks and messages within ${DRAW_BOUND_MS} ms`
        )
        .toBeLessThanOrEqual(DRAW_BOUND_MS);
      expect
        .soft(walked, `the list draws ${byKind(seed, walked)} of the seed's ${byKind(seed, order)}`)
        .toEqual(order);
      expect
        .soft(differ(walked, expected), "every ask and message the list draws is the seed's, once")
        .toEqual({ extra: 0, missing: 0 });
      const handoffs = await drawnHandoffs(page, seed);
      const elapsed = Date.now() - pressedWall;
      expect
        .soft(new Set(handoffs), "the Handoffs list holds every handoff version")
        .toEqual(new Set(seed.handoffs));
      expect
        .soft(
          elapsed,
          `the Threads list said its comments read failed and drew every ask, message and handoff the other reads returned ${elapsed} ms after the press`
        )
        .toBeLessThanOrEqual(FAILED_READ_MS);
      const said = (await view.getByText(/^Could not load/).allTextContents()).join(" | ");
      test.info().annotations.push({ description: said, type: "what the Threads list said" });
      console.log(`LARGE what the Threads list said: ${said}`);
    } finally {
      await context.close();
    }
  });
});
