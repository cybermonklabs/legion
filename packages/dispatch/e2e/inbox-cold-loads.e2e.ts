import { appendFileSync } from "node:fs";

import type { InboxRowType } from "../web/src/features/inbox/list-row";
import { setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject, getInbox, requestApproval } from "./api";
import { asSession, seedAgentThread, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { type BrowserContext, expect, test } from "./test";
import { asUser } from "./users";

/**
 * Cold loads of each Inbox view, each one recorded as the agent live view's cold-load probe
 * records a load. Each load records the page's elements and its reads. Every element of the page
 * that holds text of its own is marked for Element Timing as it is added, and each add, removal
 * and paint is kept with the element's tag, its parent's tag, its text length, a hash of its text,
 * the row it is drawn in and whether it is in the empty state. Each read the page sends under
 * `/api/` or `/auth/` is kept when it is sent and when it is answered, with the answer's status.
 *
 * A load fails on either of two rules. An element that has painted is removed while the page
 * draws another element of the same tag with the same text (`redrawsOf`). Or the page paints its
 * empty state and then a row (`emptyThenRow`). Every second load holds the Inbox's thread read
 * `HOLD_MS` before it lets it go. Nothing writes while the loads run, so no row's data changes
 * under them.
 *
 * It is the measurement of c-redraw-once, not a row of the browser lane: twenty loads of seven
 * views, eight seconds each, are about twenty minutes. So it runs only when
 * `DISPATCH_E2E_COLD_LOADS` names how many loads each view makes, alone and in Chromium:
 *
 *   DISPATCH_E2E_COLD_LOADS=20 bunx playwright test --config e2e/playwright.config.ts \
 *     --project=chromium --workers=1 e2e/inbox-cold-loads.e2e.ts
 *
 * Each view's records are written to `<view>.jsonl` under the row's output directory, one line a
 * load. `DISPATCH_E2E_COLD_LOAD_CLONE=1` is the recorder's negative control: the page clones the
 * first row that paints, takes the row out and puts the clone in its place, and every load of
 * that run must fail.
 */

const LOADS = Number(process.env.DISPATCH_E2E_COLD_LOADS ?? 0);
const CLONE = process.env.DISPATCH_E2E_COLD_LOAD_CLONE === "1";
/** How long each load is recorded for, from the navigation's start. */
const RECORD_MS = 8_000;
/** How long every second load holds the Inbox's thread read before it lets it go: the order a
 *  slow server gives, where the thread read answers after the asks read. The page starts the
 *  thread read only once the sign-in read has answered (`useInboxThreadRows.ts`). */
const HOLD_MS = 200;
/** The reading column stands beside the list from 1280 px: the expert's desktop. */
const VIEWPORT = { height: 950, width: 1440 };

/** The views R2 names: the Inbox, each type's filter, and the old Replies address. Each one lands
 *  on the Inbox's own address, `/`, with its type in the query, or with no type for `/`. */
const VIEWS: readonly { path: string; type: InboxRowType | undefined }[] = [
  { path: "/", type: undefined },
  { path: "/?type=reply", type: "reply" },
  { path: "/?type=question", type: "question" },
  { path: "/?type=decision", type: "decision" },
  { path: "/?type=approval", type: "approval" },
  { path: "/?type=agent", type: "agent" },
  { path: "/replies", type: "reply" },
];

/** What the recorder keeps of one marked element. */
interface Shown {
  /** The recorder's own number for the element, one per DOM node. */
  readonly n: number;
  readonly tag: string;
  readonly ptag: string | null;
  /** The Inbox row the element is drawn in (`data-inbox-row`), and that row's type. */
  readonly row: string | null;
  readonly type: string | null;
  /** Whether the element is in the Inbox's empty state (`data-inbox-empty`). */
  readonly empty: boolean;
  readonly len: number;
  /** FNV-1a of the element's text. */
  readonly hash: number;
}

/** What the recorder keeps of one read the page sent under `/api/` or `/auth/`: its path and
 *  query, when it was sent, and when it was answered with the answer's status. A read that ends
 *  with no answer, such as one the page aborts, has no `answered` record. */
type Read = { readonly kind: "read"; readonly at: number; readonly path: string } & (
  | { readonly phase: "sent" }
  | { readonly phase: "answered"; readonly status: number }
);

type ColdLoadRecord =
  | (Shown & { readonly kind: "add" | "remove"; readonly at: number })
  | (Shown & { readonly kind: "paint"; readonly at: number; readonly rt: number })
  | Read;

type Paint = Extract<ColdLoadRecord, { kind: "paint" }>;

declare global {
  interface Window {
    /** What the recorder below kept of this load, in the order it saw it. */
    __inboxColdLoad?: ColdLoadRecord[];
  }
}

/** The fields of a `PerformanceElementTiming` entry the recorder reads, which TypeScript's DOM
 *  library does not declare. */
interface ElementTimingEntry {
  readonly element: Element | null;
  readonly id: string;
  readonly identifier: string;
  readonly renderTime: number;
}

/** One redraw: the painted element that went, and the element of the same tag and text the page
 *  drew instead, or the same element put back (`moved`). */
interface Redraw {
  readonly old: Shown & { readonly rt: number };
  readonly removedAt: number;
  readonly drawn: (Shown & { readonly rt: number }) | "moved";
}

/**
 * Runs in the page before any of its own scripts. It is serialised into the page, so it reads
 * nothing from this module.
 */
function recordColdLoad({ clone }: { clone: boolean }): void {
  const mark = "inbox-cold-load";
  const log: ColdLoadRecord[] = [];
  window.__inboxColdLoad = log;
  const numbers = new WeakMap<Element, number>();
  const last = new WeakMap<Element, Shown>();
  const byProbeId = new Map<string, Shown>();
  let next = 0;
  const holdsText = (element: Element): boolean => {
    for (let child = element.firstChild; child !== null; child = child.nextSibling) {
      if (child.nodeType === Node.TEXT_NODE && (child.nodeValue ?? "").trim() !== "") return true;
    }
    return false;
  };
  const describe = (element: Element): Shown => {
    const n = numbers.get(element) ?? ++next;
    numbers.set(element, n);
    const text = element.textContent ?? "";
    let hash = 2166136261;
    for (let i = 0; i < text.length; i++) hash = Math.imul(hash ^ text.charCodeAt(i), 16777619);
    const row = element.closest("[data-inbox-row]");
    // A removed element is no longer under its row or the empty state, so it is described as it
    // was last seen.
    const seen = last.get(element);
    return {
      empty: element.closest("[data-inbox-empty]") !== null || (seen?.empty ?? false),
      hash: hash >>> 0,
      len: text.length,
      n,
      ptag: element.parentElement?.tagName ?? seen?.ptag ?? null,
      row: row?.getAttribute("data-inbox-row") ?? seen?.row ?? null,
      tag: element.tagName,
      type:
        row?.querySelector("[data-inbox-kind]")?.getAttribute("data-inbox-kind") ??
        seen?.type ??
        null,
    };
  };
  const scan = (node: Node, kind: "add" | "remove"): void => {
    if (!(node instanceof Element)) return;
    for (const element of [node, ...node.querySelectorAll(`[elementtiming="${mark}"]`)]) {
      if (element.getAttribute("elementtiming") !== mark) continue;
      const shown =
        kind === "remove" ? (last.get(element) ?? describe(element)) : describe(element);
      last.set(element, shown);
      if (!element.id) element.id = `${mark}-${shown.n}`;
      byProbeId.set(element.id, shown);
      log.push({ at: Math.round(performance.now()), kind, ...shown });
    }
  };
  const markIn = (node: Node): void => {
    if (!(node instanceof Element)) return;
    for (const element of [node, ...node.querySelectorAll("*")]) {
      if (!element.hasAttribute("elementtiming") && holdsText(element)) {
        element.setAttribute("elementtiming", mark);
      }
    }
  };
  let cloned = false;
  /** The recorder's negative control: the first row that paints is taken out and a copy of it,
   *  which no data put there, drawn in its place. */
  const cloneRow = (painted: Element): void => {
    const row = painted.closest("[data-inbox-row]");
    if (cloned || row === null) return;
    cloned = true;
    setTimeout(() => {
      // `cloneNode` is typed as a `Node`; a clone of an element is an element.
      const copy = row.cloneNode(true) as Element;
      for (const element of [copy, ...copy.querySelectorAll(`[id^="${mark}-"]`)]) {
        if (element.id.startsWith(`${mark}-`)) element.removeAttribute("id");
      }
      row.replaceWith(copy);
    }, 50);
  };
  new MutationObserver((mutations) => {
    for (const mutation of mutations) {
      for (const node of mutation.removedNodes) scan(node, "remove");
      if (
        mutation.target instanceof Element &&
        !mutation.target.hasAttribute("elementtiming") &&
        holdsText(mutation.target)
      ) {
        mutation.target.setAttribute("elementtiming", mark);
      }
      for (const node of mutation.addedNodes) markIn(node);
      for (const node of mutation.addedNodes) scan(node, "add");
    }
  }).observe(document, { childList: true, subtree: true });
  new PerformanceObserver((list) => {
    // Element Timing's entries, which the DOM library types as plain `PerformanceEntry`.
    const entries = list.getEntries() as unknown as readonly ElementTimingEntry[];
    for (const entry of entries) {
      if (entry.identifier !== mark) continue;
      const shown = entry.element === null ? byProbeId.get(entry.id) : describe(entry.element);
      if (shown === undefined) continue;
      if (entry.element !== null) {
        last.set(entry.element, shown);
        if (clone) cloneRow(entry.element);
      }
      log.push({
        at: Math.round(performance.now()),
        kind: "paint",
        rt: Math.round(entry.renderTime),
        ...shown,
      });
    }
  }).observe({ buffered: true, type: "element" });
  // Each read under `/api/` or `/auth/`, as it is sent and as it is answered. The page's own
  // `Request` is read off `window`, as the page's own `fetch` is.
  const send = window.fetch;
  const reading = async (
    input: Parameters<typeof window.fetch>[0],
    init?: Parameters<typeof window.fetch>[1]
  ): Promise<Response> => {
    const url = new URL(
      input instanceof window.Request ? input.url : String(input),
      window.location.href
    );
    if (!url.pathname.startsWith("/api/") && !url.pathname.startsWith("/auth/")) {
      return send(input, init);
    }
    const path = `${url.pathname}${url.search}`;
    log.push({ at: Math.round(performance.now()), kind: "read", path, phase: "sent" });
    const answer = await send(input, init);
    log.push({
      at: Math.round(performance.now()),
      kind: "read",
      path,
      phase: "answered",
      status: answer.status,
    });
    return answer;
  };
  window.fetch = reading as typeof window.fetch;
}

/**
 * Each painted element of one load that was removed while the page drew an element of the same
 * tag with the same text: a later paint of another element, added after the first one painted, or
 * the same element put back after its removal.
 */
function redrawsOf(records: readonly ColdLoadRecord[]): Redraw[] {
  const paints = records.flatMap((record) =>
    record.kind === "paint" && record.len > 0 ? [record] : []
  );
  const firstPaint = new Map<number, (typeof paints)[number]>();
  for (const paint of paints) if (!firstPaint.has(paint.n)) firstPaint.set(paint.n, paint);
  const adds = new Map<number, number[]>();
  for (const record of records) {
    if (record.kind === "add") adds.set(record.n, [...(adds.get(record.n) ?? []), record.at]);
  }
  const redraws: Redraw[] = [];
  for (const removal of records) {
    if (removal.kind !== "remove") continue;
    const old = firstPaint.get(removal.n);
    if (old === undefined || old.rt > removal.at) continue;
    if ((adds.get(removal.n) ?? []).some((at) => at >= removal.at)) {
      redraws.push({ drawn: "moved", old, removedAt: removal.at });
      continue;
    }
    const drawn = paints.find(
      (paint) =>
        paint.n !== old.n &&
        paint.rt >= removal.at &&
        paint.tag === old.tag &&
        paint.len === old.len &&
        paint.hash === old.hash &&
        (adds.get(paint.n) ?? []).some((at) => at >= old.rt)
    );
    if (drawn !== undefined) redraws.push({ drawn, old, removedAt: removal.at });
  }
  return redraws;
}

/**
 * The first paint of the Inbox's empty state in one load when the page paints a row after it:
 * the page said that nothing needs the reader, and then listed something that does.
 */
function emptyThenRow(records: readonly ColdLoadRecord[]): Paint | undefined {
  const paints = records.flatMap((record) =>
    record.kind === "paint" && record.len > 0 ? [record] : []
  );
  const empty = paints.find((paint) => paint.empty);
  if (empty === undefined) return undefined;
  return paints.some((paint) => paint.row !== null && paint.rt > empty.rt) ? empty : undefined;
}

/** One word for each seeded row of a type, ten of them: the server refuses an issue whose title
 *  and text are a near copy of one it holds (409 POSSIBLE_DUPLICATE), so a number alone does not
 *  tell two issues apart. */
const WORDS = [
  "Harbor",
  "Lantern",
  "Quarry",
  "Meadow",
  "Falcon",
  "Copper",
  "Juniper",
  "Basalt",
  "Orchid",
  "Tundra",
] as const;

/** Ten rows of each of the Inbox's five types for alice (`WORDS`), each written as
 *  a person and a session write them, and every one of them listed before the loads begin. */
async function seedEveryType(): Promise<void> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  for (const word of WORDS) {
    const issue = await createIssue({ project: "CORE", title: `${word} lease rule` });
    await createAsk(issue.key, { question: `Which ${word} lease rule holds?` }, asSession());
  }
  const decisions = WORDS.flatMap((word) => [
    `:::ask{#order-${word.toLowerCase()} urgency="med" multiple="false" state="open"}`,
    `Which ${word} service moves first?`,
    "",
    "- Ledger first",
    "- Mirror first",
    ":::",
    "",
  ]);
  await createIssue({
    project: "CORE",
    spec: ["# Rollout order", "", ...decisions].join("\n"),
    title: "Rollout order",
  });
  for (const word of WORDS) {
    const issue = await createIssue({
      project: "CORE",
      spec: `# ${word}\n\nThe ${word} draft.\n`,
      title: `${word} runbook`,
    });
    await requestApproval(
      issue.primary_artifact_id,
      { summary: `The ${word} draft.` },
      asSession()
    );
  }
  for (const word of WORDS) {
    const issue = await createIssue({ project: "CORE", title: `${word} audit clock` });
    await seedCommentThread(
      issue.key,
      `Please fix the flaky ${word} clock test.`,
      `Done: the ${word} clock test is green.`
    );
  }
  for (const word of WORDS) {
    await seedAgentThread({ body: `What is the ${word} rollout's status?`, replies: ["Green."] });
  }
  // Every write above has answered; the asks and the decision blocks are listed once the server
  // has indexed them, so the loads wait for that rather than reading a list still filling.
  await expect
    .poll(async () => {
      const asks = await getInbox();
      return {
        approvals: asks.filter((ask) => ask.kind === "approval").length >= WORDS.length,
        decisions: asks.filter((ask) => ask.block_id != null).length >= WORDS.length,
      };
    })
    .toEqual({ approvals: true, decisions: true });
}

/** One cold load: a new context with the HTTP cache off, recorded for `RECORD_MS`. A held load
 *  (`hold`) holds each of the Inbox's thread reads `HOLD_MS` before it lets it go. */
async function coldLoad(
  context: BrowserContext,
  path: string,
  hold: boolean
): Promise<{ landed: URL; records: ColdLoadRecord[] }> {
  await context.addInitScript(recordColdLoad, { clone: CLONE });
  const page = await context.newPage();
  const cdp = await context.newCDPSession(page);
  await cdp.send("Network.setCacheDisabled", { cacheDisabled: true });
  if (hold) {
    // The Inbox's own thread read (`inboxThreadsQuery`).
    await page.route(
      (url) => url.pathname === "/api/v1/me/replies" && url.searchParams.get("state") === "inbox",
      async (route) => {
        await page.waitForTimeout(HOLD_MS);
        await route.continue();
      }
    );
  }
  const started = Date.now();
  await page.goto(path, { waitUntil: "commit" });
  await page.waitForTimeout(Math.max(0, RECORD_MS - (Date.now() - started)));
  const records = await page.evaluate(() => window.__inboxColdLoad ?? []);
  // A thread read still held as the load ends is let go with its page.
  await page.unrouteAll({ behavior: "ignoreErrors" });
  return { landed: new URL(page.url()), records };
}

for (const view of VIEWS) {
  // SLOW(>=2s): the seed of fifty rows, then twenty cold loads of eight seconds each.
  test(`a cold load of ${view.path} draws each painted element once`, async ({
    browser,
  }, testInfo) => {
    test.skip(LOADS < 1, "Set DISPATCH_E2E_COLD_LOADS to the number of cold loads of each view");
    test.skip(testInfo.project.name !== "chromium", "Element Timing is Chromium's alone");
    test.setTimeout(120_000 + LOADS * (RECORD_MS + 5_000));
    await seedEveryType();
    const file = testInfo.outputPath(`${view.path.replace(/[^a-z]+/g, "-")}.jsonl`);
    const failures: string[] = [];
    for (let load = 1; load <= LOADS; load++) {
      const context = await asUser(browser, "alice", { viewport: VIEWPORT });
      try {
        const hold = load % 2 === 0;
        const { landed, records } = await coldLoad(context, view.path, hold);
        const address = `${landed.pathname}${landed.search}`;
        const painted = records.flatMap((record) =>
          record.kind === "paint" && record.len > 0 && record.row !== null ? [record] : []
        );
        const types = [...new Set(painted.map((record) => record.type))];
        const redraws = redrawsOf(records);
        const emptyFirst = emptyThenRow(records);
        const line = { address, emptyThenRow: emptyFirst ?? null, hold, load, records, redraws };
        appendFileSync(file, `${JSON.stringify(line)}\n`);
        // The page applies the filter its address names, and paints a row of that type and of
        // no other. It writes the selected row into the address too (`?item=`), so only the path
        // and the type are read.
        if (landed.pathname !== "/" || landed.searchParams.get("type") !== (view.type ?? null)) {
          failures.push(`load ${load}: landed on ${address}`);
        }
        if (painted.length === 0) failures.push(`load ${load}: painted no row`);
        if (view.type !== undefined && types.some((type) => type !== view.type)) {
          failures.push(`load ${load}: painted rows of ${types.join(", ")}`);
        }
        if (redraws.length > 0) {
          failures.push(`load ${load}: ${redraws.length} redrawn, ${JSON.stringify(redraws[0])}`);
        }
        if (emptyFirst !== undefined) {
          const row = painted.find((paint) => paint.rt > emptyFirst.rt);
          failures.push(
            `load ${load}: painted the empty state at ${emptyFirst.rt} and then a row at ${row?.rt}`
          );
        }
      } finally {
        await context.close();
      }
    }
    await testInfo.attach("records", { contentType: "application/x-ndjson", path: file });
    expect(failures).toEqual([]);
  });
}
