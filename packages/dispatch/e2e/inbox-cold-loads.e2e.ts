/** @stack real the server decides what each view lists (the asks, decision blocks and approval
 *  requests it indexes from the seeded writes, and the threads its Inbox read answers) and the
 *  order in which its reads answer; a cold load paints as its reads answer, so a recording cannot
 *  answer a cold load's paints */

import { appendFileSync } from "node:fs";

import type { InboxThreadType } from "@legion/contracts";
import { setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject, getInbox, requestApproval } from "./api";
import { decisionBlock } from "./inbox-reading-pane";
import { asSession, seedAgentThread, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { type BrowserContext, expect, test } from "./test";
import { asUser } from "./users";

function coldLoadCount(): number {
  const requested = process.env.DISPATCH_E2E_COLD_LOADS;
  if (requested === undefined || requested === "") return 0;
  if (/^[1-9][0-9]*$/.test(requested)) return Number(requested);
  throw new Error(
    "DISPATCH_E2E_COLD_LOADS must be a whole number above 0 written in digits alone, such as 20, " +
      `or unset, not ${JSON.stringify(requested)}. Leave it unset to skip the cold loads, or set ` +
      "it to the number of cold loads each view makes."
  );
}

const LOADS = coldLoadCount();
const CLONE = process.env.DISPATCH_E2E_COLD_LOAD_CLONE === "1";
const RECORD_MS = 8_000;
const HOLD_MS = 200;
const VIEWPORT = { height: 950, width: 1440 };

const VIEWS: readonly {
  path: string;
  query: string | null;
  types: readonly InboxThreadType[] | undefined;
}[] = [
  { path: "/", query: null, types: undefined },
  { path: "/?type=reply", query: "comment,message", types: ["comment", "message"] },
  { path: "/?type=question", query: "question", types: ["question"] },
  { path: "/?type=decision", query: "decision", types: ["decision"] },
  { path: "/?type=approval", query: "approval", types: ["approval"] },
  { path: "/?type=comment", query: "comment", types: ["comment"] },
  { path: "/?type=agent", query: "agent", types: ["agent"] },
  { path: "/replies", query: "comment,message", types: ["comment", "message"] },
];

interface Shown {
  readonly n: number;
  readonly tag: string;
  readonly ptag: string | null;
  readonly row: string | null;
  readonly type: string | null;
  readonly empty: boolean;
  readonly len: number;
  readonly hash: number;
}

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
    __inboxColdLoad?: ColdLoadRecord[];
  }
}

interface ElementTimingEntry {
  readonly element: Element | null;
  readonly id: string;
  readonly identifier: string;
  readonly renderTime: number;
}

interface Redraw {
  readonly old: Paint;
  readonly removedAt: number;
  readonly drawn: Paint | "moved";
}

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
      if (!element.matches(`[elementtiming="${mark}"]`)) continue;
      const shown =
        kind === "remove" ? (last.get(element) ?? describe(element)) : describe(element);
      last.set(element, shown);
      if (!element.id) element.id = `${mark}-${shown.n}`;
      byProbeId.set(element.id, shown);
      log.push({ at: Math.round(performance.now()), kind, ...shown });
    }
  };
  const markOne = (element: Element): void => {
    if (!element.hasAttribute("elementtiming") && holdsText(element)) {
      element.setAttribute("elementtiming", mark);
    }
  };
  const markIn = (node: Node): void => {
    if (!(node instanceof Element)) return;
    for (const element of [node, ...node.querySelectorAll("*")]) markOne(element);
  };
  let cloned = false;
  const cloneRow = (painted: Element): void => {
    const row = painted.closest("[data-inbox-row]");
    if (cloned || row === null) return;
    cloned = true;
    setTimeout(() => {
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
      if (mutation.target instanceof Element) markOne(mutation.target);
      for (const node of mutation.addedNodes) markIn(node);
      for (const node of mutation.addedNodes) scan(node, "add");
    }
  }).observe(document, { childList: true, subtree: true });
  new PerformanceObserver((list) => {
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

function paintsOf(records: readonly ColdLoadRecord[]): Paint[] {
  return records.flatMap((record) => (record.kind === "paint" && record.len > 0 ? [record] : []));
}

function redrawsOf(records: readonly ColdLoadRecord[]): Redraw[] {
  const paints = paintsOf(records);
  const firstPaint = new Map<number, Paint>();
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

function emptyThenRow(
  records: readonly ColdLoadRecord[]
): { empty: Paint; row: Paint } | undefined {
  const paints = paintsOf(records);
  const empty = paints.find((paint) => paint.empty);
  if (empty === undefined) return undefined;
  const row = paints.find((paint) => paint.row !== null && paint.rt > empty.rt);
  return row === undefined ? undefined : { empty, row };
}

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

async function seedEveryType(): Promise<void> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  for (const word of WORDS) {
    const issue = await createIssue({ project: "CORE", title: `${word} lease rule` });
    await createAsk(issue.key, { question: `Which ${word} lease rule holds?` }, asSession());
  }
  const decisions = WORDS.flatMap((word) =>
    decisionBlock(`order-${word.toLowerCase()}`, `Which ${word} service moves first?`, [
      "Ledger first",
      "Mirror first",
    ])
  );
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

async function coldLoad(
  context: BrowserContext,
  path: string,
  hold: boolean
): Promise<{ held: number; landed: URL; records: ColdLoadRecord[] }> {
  await context.addInitScript(recordColdLoad, { clone: CLONE });
  const page = await context.newPage();
  const cdp = await context.newCDPSession(page);
  await cdp.send("Network.setCacheDisabled", { cacheDisabled: true });
  let held = 0;
  if (hold) {
    await page.route(
      (url) => url.pathname === "/api/v1/me/replies" && url.searchParams.get("state") === "inbox",
      async (route) => {
        held += 1;
        // The hold is the measured condition: the thread read answers `HOLD_MS` late, after the
        // asks read, as a slow server answers it.
        await page.waitForTimeout(HOLD_MS);
        await route.continue();
      }
    );
  }
  const started = Date.now();
  await page.goto(path, { waitUntil: "commit" });
  // The recording window is the measurement: every add, removal, paint and read in the
  // `RECORD_MS` after the navigation starts is kept.
  await page.waitForTimeout(Math.max(0, RECORD_MS - (Date.now() - started)));
  const records = await page.evaluate(() => window.__inboxColdLoad ?? []);
  await page.unrouteAll({ behavior: "ignoreErrors" });
  return { held, landed: new URL(page.url()), records };
}

test.skip(LOADS < 1, "Set DISPATCH_E2E_COLD_LOADS to the number of cold loads of each view");

for (const view of VIEWS) {
  // SLOW(>=2s): the seed of fifty rows, then DISPATCH_E2E_COLD_LOADS cold loads of eight seconds
  test(`a cold load of ${view.path} draws each painted element once`, async ({
    browser,
  }, testInfo) => {
    test.skip(testInfo.project.name !== "chromium", "Element Timing is Chromium's alone");
    test.setTimeout(120_000 + LOADS * (RECORD_MS + 5_000));
    await seedEveryType();
    const file = testInfo.outputPath(`${view.path.replace(/[^a-z]+/g, "-")}.jsonl`);
    const failures: string[] = [];
    for (let load = 1; load <= LOADS; load++) {
      const context = await asUser(browser, "alice", { viewport: VIEWPORT });
      try {
        const hold = load % 2 === 0;
        const { held, landed, records } = await coldLoad(context, view.path, hold);
        const address = `${landed.pathname}${landed.search}`;
        const painted = paintsOf(records).filter((paint) => paint.row !== null);
        const types = [...new Set(painted.map((record) => record.type))];
        const redraws = redrawsOf(records);
        const emptyFirst = emptyThenRow(records);
        const line = {
          address,
          emptyThenRow: emptyFirst?.empty ?? null,
          held,
          hold,
          load,
          records,
          redraws,
        };
        appendFileSync(file, `${JSON.stringify(line)}\n`);
        if (landed.pathname !== "/" || landed.searchParams.get("type") !== view.query) {
          failures.push(`load ${load}: landed on ${address}`);
        }
        if (hold && held === 0) failures.push(`load ${load}: held no thread read`);
        if (painted.length === 0) failures.push(`load ${load}: painted no row`);
        const allowed: readonly (string | null)[] | undefined = view.types;
        if (allowed !== undefined && types.some((type) => !allowed.includes(type))) {
          failures.push(`load ${load}: painted rows of ${types.join(", ")}`);
        }
        if (redraws.length > 0) {
          failures.push(`load ${load}: ${redraws.length} redrawn, ${JSON.stringify(redraws[0])}`);
        }
        if (emptyFirst !== undefined) {
          const { empty, row } = emptyFirst;
          failures.push(
            `load ${load}: painted the empty state at ${empty.rt} and then a row at ${row.rt}`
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
