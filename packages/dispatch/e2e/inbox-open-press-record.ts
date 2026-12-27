import { readFileSync } from "node:fs";
import { brotliDecompressSync, gunzipSync, inflateSync } from "node:zlib";

import {
  INBOX_OPEN_HOLDER_KINDS,
  INBOX_OPEN_LATER_ATTRIBUTE,
  type INBOX_OPEN_MISSING,
  INBOX_OPEN_TEXT_BOX_ATTRIBUTE,
  type InboxOpenCredit,
  type InboxOpenElementMissing,
  type InboxOpenHolderKind,
  inboxOpenDemanded,
  inboxOpenEnd,
  inboxOpenInView,
  isInboxOpenIdentifier,
} from "../web/src/lib/inbox-open-end";
import { compareTimestamps } from "../web/src/lib/timestamps";
import { PRESS_LIMIT_MS, RENDER_SOURCE } from "../web/src/lib/timing-contract";

export const LAYOUTS = {
  desktop: { height: 900, width: 1440 },
  intermediate: { height: 768, width: 1024 },
  phone: { height: 844, width: 390 },
} as const;
export type Layout = keyof typeof LAYOUTS;
export const LAYOUT_NAMES = Object.keys(LAYOUTS) as Layout[];

export const SEQUENCES = ["first", "repeated"] as const;
export type Sequence = (typeof SEQUENCES)[number];

export function pressResultSelector(id: string, target: "thread" | "ask", block?: string): string {
  if (target === "thread") {
    return `#inbox-pane :is([data-inbox-thread="${id}"], [data-inbox-thread-ended="${id}"]), ${pressEndedLineClause(id)}`;
  }
  const approval = `[data-inbox-approval-question="${id}"]`;
  return `#inbox-pane :is([data-ask-card="${id}"], [data-ask-record="${id}"], [data-inbox-ask-references="${id}"], [data-inbox-ask-thread="${id}"], ${approval}, [data-inbox-request-state="${id}"], [data-inbox-decision="${id}"]), #inbox-pane:has(${approval}) > header, ${pressBlockClause(id, block)}, ${pressRequestStateClause(id)}, ${pressAskThreadClause(id)}, ${pressReferencedByClause(id)}`;
}

export function pressBlockClause(id: string, block?: string): string {
  return block === undefined
    ? `#inbox-pane [data-proof-block-type="ask"]:has([data-ask-card="${id}"], [data-ask-record="${id}"])`
    : `#inbox-pane:not(:has([data-inbox-decision="${id}"])) [data-dispatch-ask-block="${block}"]`;
}

export function pressRequestStateClause(id: string): string {
  const line = `#inbox-pane:has([data-inbox-approval-question="${id}"]):not(:has([data-inbox-request-state="${id}"])) [data-approval-held] > div > div:first-child`;
  return `${line}:has(> [data-request-awaits]), ${line}:has(> div > button[aria-haspopup="dialog"])`;
}

export function pressAskThreadClause(id: string): string {
  return `#inbox-pane:not(:has([data-inbox-ask-thread="${id}"])) [data-testid="thread-${id}"]`;
}

export function pressReferencedByClause(id: string): string {
  return `#inbox-pane:not(:has([data-inbox-ask-references="${id}"])) [data-ask-record="${id}"] ~ div:has(> button[aria-controls])`;
}

export function pressEndedLineClause(id: string): string {
  return `#inbox-pane:has([data-inbox-thread="${id}"]) [data-testid="agent-session-ended"]`;
}

const PANE_HEAD_PARTS: readonly string[] = ["approval", "chip", "earlier", "request"];

export const PANE_HEAD = "#inbox-pane > header";
export const PANE_HEAD_TIMED = INBOX_OPEN_HOLDER_KINDS.filter(({ part }) =>
  PANE_HEAD_PARTS.includes(part)
)
  .map(({ base }) => base)
  .join(", ");

function resultShown(
  results: readonly Element[],
  visible: (element: Element) => boolean,
  head: string
): boolean {
  return results.some((result) => !result.matches(head) && visible(result));
}

export const RESULT_SHOWN_SCRIPT = `window.__resultShown = (results, visible) => (${resultShown.toString()})(results, visible, ${JSON.stringify(PANE_HEAD)});`;

function earlierRepliesFolded(label: string): number | null {
  const shut = /^Show (\d+) earlier repl(?:y|ies)$/.exec(label.trim());
  return shut === null ? null : Number(shut[1]);
}

function resultCounts(
  results: readonly Element[],
  standIn: string,
  earlier: typeof earlierRepliesFolded
): { folded: number; standIns: number; turns: string[] } {
  const outermost = results.filter(
    (result) => !results.some((other) => other !== result && other.contains(result))
  );
  let folded = 0;
  let standIns = 0;
  const turns: string[] = [];
  for (const result of outermost) {
    for (const fold of result.querySelectorAll('button[aria-controls][aria-expanded="false"]')) {
      folded += earlier(fold.textContent ?? "") ?? 0;
    }
    for (const turn of result.querySelectorAll("[data-inbox-thread-turn]")) {
      turns.push(turn.getAttribute("data-inbox-thread-turn") ?? "");
    }
    standIns += result.querySelectorAll(standIn).length;
  }
  return { folded, standIns, turns };
}

export const RESULT_COUNTS_SCRIPT = `{
  const counts = ${resultCounts.toString()};
  window.__resultCounts = (results) =>
    counts(results, ${JSON.stringify(`[${INBOX_OPEN_LATER_ATTRIBUTE}]`)}, ${earlierRepliesFolded.toString()});
}`;

export function markPressedSince(
  at: number,
  context: Readonly<Record<string, unknown>>,
  since: number
): boolean {
  const pressToMark = context.press_to_mark_ms;
  return typeof pressToMark === "number" && at - pressToMark >= since - 2;
}

export const MARK_PRESSED_SINCE_SCRIPT = `window.__markPressedSince = ${markPressedSince.toString()};`;

declare global {
  interface Window {
    __markPressedSince: typeof markPressedSince;
  }
}

export type Mode = "gate" | "profile";
export type ProbeSetting = "off" | "insertion";
export type SeedSize = "production" | "small";

export interface ListSize {
  readonly wire: number;
  readonly decoded: number;
  readonly plain: number;
  readonly items: number;
  readonly roots: number;
}

export type SizingUnit = keyof ListSize | "replies" | "sections" | "text";

export const SIZING_LABELS = ["measured", "reconstructed", "lower bound", "unknown"] as const;
export type SizingLabel = (typeof SIZING_LABELS)[number];

export const SIZING_READS = {
  "request log": "the deployment's request log, read with the implementer's own grant",
  "Dispatch read": "a GET of a Dispatch route with the reading session's own Dispatch credential",
} as const;
export type SizingRead = keyof typeof SIZING_READS;

export interface SizingSource {
  readonly read: SizingRead;
  readonly request: string;
  readonly credential: "own";
  readonly unit: SizingUnit;
  readonly ended: "complete" | "refused" | "partial";
}

export interface SizingFigure {
  readonly label: SizingLabel;
  readonly value?: number;
  readonly reason?: string;
  readonly source?: SizingSource;
  readonly record?: string;
  readonly time?: string;
  readonly encoding?: string;
  readonly scope?: string;
  readonly limits?: string;
}

export type ListTarget = Partial<Record<keyof ListSize, SizingFigure>>;

export const AGENT_READ_WINDOW = 50;

export const ANCHOR_REACH = 2;

export const PRESS_KINDS = [
  "issue-comment",
  "spec-comment",
  "document-comment",
  "unanchored-document-comment",
  "answered-ask",
  "issue-message",
  "agent",
  "open-ask",
  "approval",
  "decision",
  "retired-decision",
  "decision-reply",
] as const;
export type PressKind = (typeof PRESS_KINDS)[number];
export const PARITY_KINDS = PRESS_KINDS.filter(
  (kind): kind is Exclude<PressKind, "retired-decision"> => kind !== "retired-decision"
);

export const COMMENT_KINDS: Readonly<Record<PressKind, boolean>> = {
  agent: false,
  "answered-ask": false,
  approval: false,
  decision: false,
  "decision-reply": false,
  "document-comment": true,
  "issue-comment": true,
  "issue-message": false,
  "open-ask": false,
  "retired-decision": false,
  "spec-comment": true,
  "unanchored-document-comment": true,
};

export const ASK_KINDS: Readonly<Record<PressKind, boolean>> = {
  agent: false,
  "answered-ask": true,
  approval: true,
  decision: true,
  "decision-reply": true,
  "document-comment": false,
  "issue-comment": false,
  "issue-message": false,
  "open-ask": true,
  "retired-decision": true,
  "spec-comment": false,
  "unanchored-document-comment": false,
};

export function askOfRow(kind: PressKind, row: string): string | null {
  return ASK_KINDS[kind] ? row.replace(/^reply:/, "") : null;
}

export const THREAD_FIGURE_KINDS = [
  "issue-comment",
  "agent",
  "answered-ask",
  "decision",
  "decision-reply",
  "retired-decision",
  "open-ask",
  "approval",
  "issue-message",
] as const satisfies readonly PressKind[];
export type ThreadFigureKind = (typeof THREAD_FIGURE_KINDS)[number];

export const WIRE_FIGURE_KINDS = [
  "approval",
  "decision",
  "decision-reply",
] as const satisfies readonly ThreadFigureKind[];

export interface PressRow {
  readonly row: string;
  readonly drawn: string;
}

export interface PressSeed {
  readonly size: SeedSize;
  readonly issue: string;
  readonly documentId: string;
  readonly decoy: PressRow;
  readonly rows: Readonly<Record<PressKind, readonly [PressRow, PressRow]>>;
  readonly members: Readonly<Record<string, readonly string[]>>;
  readonly lists: Readonly<
    Record<
      "issueComments" | "documentComments" | "messages" | "agents" | "ask",
      { readonly size: ListSize; readonly target: ListTarget }
    >
  >;
  readonly threads: Readonly<
    Record<
      ThreadFigureKind,
      {
        readonly row: string;
        readonly figure?: SizingFigure;
        readonly wire?: { readonly figure: SizingFigure; readonly size: number };
      }
    >
  >;
  readonly documents: {
    readonly sections: number;
    readonly text: Readonly<Record<"spec" | "decisions" | "retiredDecisions", number>>;
    readonly figures: Readonly<
      Partial<Record<"spec" | "decisions" | "specText" | "decisionsText", SizingFigure>>
    >;
  };
  readonly anchors: Readonly<Record<"spec" | "projectDocument", Readonly<Record<string, number>>>>;
  readonly agentWindow: {
    readonly newerRoots: number | null;
    readonly olderOutsideNewest: boolean;
  };
}

export const REQUIRED_PRESSES = 20;
export const GATE_P90_MS = 200;
export const BOUND_MS = PRESS_LIMIT_MS;

export interface RunHead {
  readonly commit: string;
  readonly runnerClass: string | null;
  readonly image: string | null;
  readonly gvisor: boolean;
  readonly cpus: number;
  readonly node?: string | null;
  readonly pod?: string | null;
}

export interface RunShape {
  readonly mode: Mode;
  readonly probe?: ProbeSetting;
  readonly seed: SeedSize;
  readonly samples: number;
  readonly kinds: readonly PressKind[];
  readonly layouts: readonly Layout[];
  readonly chromium: string;
  readonly elementTiming: boolean;
  readonly viewports: Readonly<Partial<Record<Layout, { width: number; height: number }>>>;
  readonly processes: number;
  readonly workers: number;
  readonly startedAt: string;
  readonly endedAt: string;
  readonly pressure?: { readonly start: PressureReading; readonly end: PressureReading };
}

export interface PressureLine {
  readonly avg10: number;
  readonly avg60: number;
  readonly avg300: number;
  readonly total: number;
}

export interface PressureFile {
  readonly some: PressureLine;
  readonly full: PressureLine | null;
}

export interface PressureReading {
  readonly at: string;
  readonly node: { readonly io: PressureFile | null; readonly cpu: PressureFile | null };
  readonly cgroup: { readonly io: PressureFile | null; readonly cpu: PressureFile | null };
}

export function parsePressure(text: string): PressureFile | null {
  const lines: Partial<Record<"some" | "full", PressureLine>> = {};
  for (const line of text.split("\n")) {
    const match = /^(some|full) avg10=([\d.]+) avg60=([\d.]+) avg300=([\d.]+) total=(\d+)$/.exec(
      line.trim()
    );
    if (match === null) continue;
    lines[match[1] as "some" | "full"] = {
      avg10: Number(match[2]),
      avg60: Number(match[3]),
      avg300: Number(match[4]),
      total: Number(match[5]),
    };
  }
  return lines.some === undefined ? null : { full: lines.full ?? null, some: lines.some };
}

function pressureAt(path: string): PressureFile | null {
  try {
    return parsePressure(readFileSync(path, "utf8"));
  } catch {
    return null;
  }
}

export function readPressure(): PressureReading {
  return {
    at: new Date().toISOString(),
    cgroup: {
      cpu: pressureAt("/sys/fs/cgroup/cpu.pressure"),
      io: pressureAt("/sys/fs/cgroup/io.pressure"),
    },
    node: { cpu: pressureAt("/proc/pressure/cpu"), io: pressureAt("/proc/pressure/io") },
  };
}

export interface RumActionEvent {
  readonly type: "action";
  readonly date: number;
  readonly application: { readonly id: string };
  readonly session: { readonly id: string };
  readonly view: { readonly id: string; readonly name?: string; readonly url?: string };
  readonly usr?: { readonly id?: string };
  readonly action: {
    readonly id?: string;
    readonly type: string;
    readonly target?: { readonly name: string };
  };
  readonly context?: Readonly<Record<string, unknown>>;
}

export interface ResourceEntry {
  readonly name: string;
  readonly startTime: number;
  readonly requestStart: number;
  readonly responseStart: number;
  readonly responseEnd: number;
  readonly transferSize: number;
  readonly encodedBodySize: number;
  readonly decodedBodySize: number;
}

export const COMMENT_READ =
  /\/api\/v[12]\/(?:issues\/[^/]+\/comments|artifacts\/[^/]+\/comments|comments\/[^/]+)$/;

export interface ResponseEntry {
  readonly url: string;
  readonly method: string;
  readonly status: number;
  readonly timingId: string | null;
  readonly commentIds?: readonly string[];
  readonly bodyError?: string;
}

export interface ResultSnapshot {
  readonly at: number;
  readonly visible: boolean;
  readonly turns: readonly string[];
  readonly folded: number;
  readonly thread?: ThreadView | null;
  readonly standIns?: number;
  readonly ending?: readonly MarkEndEntry[];
  readonly holders?: readonly HolderAtMark[];
  readonly posts?: readonly PostAtMark[];
}

export interface HolderAtMark {
  readonly part: string | null;
  readonly tag: string;
  readonly words: string;
  readonly whole: boolean | null;
  readonly post: string | null;
  readonly question: boolean;
}

export interface PostAtMark {
  readonly id: string;
  readonly body: number;
}

export interface MarkEndEntry {
  readonly identifier: string;
  readonly renderTime: number;
  readonly tag: string;
  readonly words: string;
  readonly holder: string | null;
  readonly header: boolean;
}

export function openGeneration(identifier: string): number {
  return isInboxOpenIdentifier(identifier) ? Number(identifier.split(":")[1]) : Number.NaN;
}

function installMarkEnd(
  page: Window & typeof globalThis,
  holders: readonly { readonly part: string; readonly selector: string }[],
  shown: (element: Element) => boolean,
  demanded: (element: Element) => boolean
): void {
  let kept: {
    readonly element: Element;
    readonly identifier: string;
    readonly renderTime: number;
    readonly painted: boolean;
  }[] = [];
  const take = (list: PerformanceEntryList) => {
    for (const entry of list as (PerformanceEntry & {
      element: Element | null;
      identifier: string;
      intersectionRect: DOMRectReadOnly;
      loadTime: number;
      renderTime: number;
    })[]) {
      if (entry.element === null) continue;
      kept.push({
        element: entry.element,
        identifier: entry.identifier,
        painted: entry.intersectionRect.width > 0 && entry.intersectionRect.height > 0,
        renderTime: entry.renderTime || entry.loadTime,
      });
    }
  };
  const observer = new page.PerformanceObserver((list) => take(list.getEntries()));
  observer.observe({ buffered: true, type: "element" });
  const markEnd = (): MarkEndEntry[] => {
    take(observer.takeRecords());
    kept = kept.filter(({ element }) => element.isConnected);
    return kept.flatMap(({ element, identifier, painted, renderTime }) => {
      const tagged = element.getAttribute("elementtiming") === identifier;
      return painted && tagged && shown(element) && demanded(element)
        ? [
            {
              header: element.closest("header") !== null,
              holder: holders.find(({ selector }) => element.matches(selector))?.part ?? null,
              identifier,
              renderTime,
              tag: element.localName,
              words: (element.textContent ?? "").trim().slice(0, 40),
            },
          ]
        : [];
    });
  };
  Object.assign(page, { __markEnd: markEnd });
}

export const MARK_END_SCRIPT = `(${installMarkEnd.toString()})(window, ${JSON.stringify(
  INBOX_OPEN_HOLDER_KINDS.map(({ candidate, part }) => ({ part, selector: candidate }))
)}, ${inboxOpenInView.toString()}, ${inboxOpenDemanded.toString()});`;

const POST_SELECTOR = "[data-inbox-thread-turn], [data-inbox-ask-reply]";

// The judge reads posts from geometry, not through the application's own in-view rule, which the
// gate checks. A post's box crosses the pane's edge by its padding with none of its words in view.
function postInView(post: Element): boolean {
  const owner = post.ownerDocument;
  const page = owner.defaultView;
  if (page === null) return false;
  type Box = { top: number; bottom: number; left: number; right: number };
  // What the window and each clipping box above an element leave open to it.
  const opens = new Map<Element, Box>();
  const openTo = (element: Element | null): Box => {
    if (element === null || element === owner.documentElement || element === owner.body) {
      return { bottom: page.innerHeight, left: 0, right: page.innerWidth, top: 0 };
    }
    const known = opens.get(element);
    if (known !== undefined) return known;
    const open = { ...openTo(element.parentElement) };
    const style = page.getComputedStyle(element);
    const flows = style.display === "contents" || style.display === "inline";
    const clipsX = !flows && style.overflowX !== "visible" && style.overflowX !== "";
    const clipsY = !flows && style.overflowY !== "visible" && style.overflowY !== "";
    if (clipsX || clipsY) {
      const outer = element.getBoundingClientRect();
      const left = outer.left + element.clientLeft;
      const top = outer.top + element.clientTop;
      if (clipsX) {
        open.left = Math.max(open.left, left);
        open.right = Math.min(open.right, left + element.clientWidth);
      }
      if (clipsY) {
        open.top = Math.max(open.top, top);
        open.bottom = Math.min(open.bottom, top + element.clientHeight);
      }
    }
    opens.set(element, open);
    return open;
  };
  const meets = (rect: Box, open: Box) =>
    Math.min(rect.bottom, open.bottom) - Math.max(rect.top, open.top) >= 1 &&
    Math.min(rect.right, open.right) - Math.max(rect.left, open.left) >= 1;
  const words = owner.createTreeWalker(post, page.NodeFilter.SHOW_TEXT);
  for (let text = words.nextNode(); text !== null; text = words.nextNode()) {
    if ((text.nodeValue ?? "").trim() === "") continue;
    const open = openTo(text.parentElement);
    const line = owner.createRange();
    line.selectNodeContents(text);
    if ([...line.getClientRects()].some((rect) => meets(rect, open))) return true;
  }
  return [...post.querySelectorAll("img")].some(
    (picture) =>
      picture.complete &&
      picture.naturalWidth > 0 &&
      meets(picture.getBoundingClientRect(), openTo(picture.parentElement))
  );
}

function installMarkHolders(
  page: Window & typeof globalThis,
  holders: readonly { readonly part: string; readonly selector: string }[],
  shown: (element: Element) => boolean,
  demanded: (element: Element) => boolean,
  inView: (post: Element) => boolean,
  post: string
): void {
  const wordsOf = (element: Element) => (element.textContent ?? "").replace(/\s+/g, " ");
  const inserted = new WeakMap<Element, string>();
  const take = (records: readonly MutationRecord[]) => {
    for (const record of records) {
      for (const node of record.addedNodes) {
        if (!(node instanceof page.Element)) continue;
        const tagged = node.hasAttribute("elementtiming") ? [node] : [];
        for (const element of [...tagged, ...node.querySelectorAll("[elementtiming]")]) {
          inserted.set(element, wordsOf(element));
        }
      }
    }
  };
  const observer = new page.MutationObserver(take);
  observer.observe(page.document, { childList: true, subtree: true });
  const postOf = (element: Element): string | null => {
    const around = element.closest(post);
    return (
      around?.getAttribute("data-inbox-thread-turn") ??
      around?.getAttribute("data-inbox-ask-reply") ??
      null
    );
  };
  const named = holders.map(({ selector }) => selector).join(", ");
  const body = holders
    .filter(({ part }) => part === "markdown" || part === "deletion")
    .map(({ selector }) => selector)
    .join(", ");
  const markHolders = (target: string): Pick<ResultSnapshot, "holders" | "posts"> => {
    take(observer.takeRecords());
    const opens = [...page.document.querySelectorAll('[elementtiming^="inbox-open:"]')]
      .map((element) => ({
        element,
        generation: Number(element.getAttribute("elementtiming")?.split(":")[1]),
      }))
      .filter(({ generation }) => Number.isFinite(generation));
    const newest = Math.max(...opens.map(({ generation }) => generation));
    const found = new Set(
      opens.filter(({ generation }) => generation === newest).map(({ element }) => element)
    );
    const posts = new Set<Element>();
    for (const result of page.document.querySelectorAll(target)) {
      if (result.matches(named)) found.add(result);
      for (const each of result.querySelectorAll(named)) found.add(each);
      if (result.matches(post)) posts.add(result);
      for (const each of result.querySelectorAll(post)) posts.add(each);
    }
    return {
      holders: [...found]
        .filter((element) => shown(element) && demanded(element))
        .map((element) => {
          const words = wordsOf(element);
          return {
            part: holders.find(({ selector }) => element.matches(selector))?.part ?? null,
            post: postOf(element),
            question: element.closest("[data-ask-question]") !== null,
            tag: element.localName,
            whole:
              element.getAttribute("elementtiming")?.startsWith("inbox-open:") === true
                ? inserted.get(element) === words
                : null,
            words: words.trim(),
          };
        }),
      posts: [...posts].filter(inView).map((each) => ({
        body: [...each.querySelectorAll(body)].filter((held) => shown(held) && demanded(held))
          .length,
        id: postOf(each) ?? "",
      })),
    };
  };
  Object.assign(page, { __markHolders: markHolders });
}

export const MARK_HOLDERS_SCRIPT = `(${installMarkHolders.toString()})(window, ${JSON.stringify(
  INBOX_OPEN_HOLDER_KINDS.map(({ candidate, part }) => ({ part, selector: candidate }))
)}, ${inboxOpenInView.toString()}, ${inboxOpenDemanded.toString()}, ${postInView.toString()}, ${JSON.stringify(POST_SELECTOR)});`;

export interface BoundEvidence {
  readonly matches: readonly {
    readonly box: { top: number; bottom: number; height: number } | null;
    readonly hiddenBy: string | null;
    readonly visible: boolean;
    readonly card?: boolean;
  }[];
  readonly scroller: { top: number; bottom: number; height: number } | null;
  readonly scrollTop: number | null;
  readonly paneText: string | null;
  readonly cardInView?: string | null;
}

export interface ProbeRecord {
  readonly found: number | null;
  readonly painted: number | null;
  readonly native: number | null;
  readonly timeline: readonly ResultSnapshot[];
  readonly jsonReads: readonly {
    readonly url: string;
    readonly start: number;
    readonly read: number;
    readonly parsed: number;
    readonly chars: number;
  }[];
  readonly entries?: readonly {
    readonly identifier: string;
    readonly renderTime: number;
    readonly tag: string | null;
    readonly connected?: boolean;
    readonly current?: boolean;
  }[];
  readonly bodies?: readonly {
    readonly tag: string;
    readonly attributes: string;
    readonly parent: string | null;
    readonly closed: boolean;
    readonly visible: boolean;
    readonly pending: boolean;
    readonly text: string;
    readonly holders: readonly string[];
    readonly witnesses: readonly {
      readonly tag: string;
      readonly identifier: string;
      readonly display: string;
      readonly parent: string | null;
      readonly rects: number;
      readonly visible: boolean;
      readonly text: string;
    }[];
  }[];
}

export interface AfterEstimate {
  readonly forcedAt: number;
  readonly entries: readonly {
    readonly at: number;
    readonly identifier: string;
    readonly renderTime: number;
    readonly paintTime: number | null;
    readonly presentationTime: number | null;
    readonly connected: boolean | null;
  }[];
}

export interface PressRecord {
  readonly layout: Layout;
  readonly kind: PressKind;
  readonly sequence: Sequence;
  readonly index: number;
  readonly row: PressRow;
  readonly input:
    | { readonly kind: "pointer" }
    | { readonly kind: "keys"; readonly keys: readonly string[] };
  readonly userAgent: string;
  readonly session: string | null;
  readonly clickedAt: number;
  readonly inputAt: number | null;
  readonly mark: {
    readonly at: number;
    readonly context: Readonly<Record<string, unknown>>;
  } | null;
  readonly passedMarks: readonly {
    readonly at: number;
    readonly context: Readonly<Record<string, unknown>>;
  }[];
  readonly visibility?: readonly { readonly at: number; readonly state: string }[];
  readonly landed: string | null;
  readonly atMark: ResultSnapshot | null;
  readonly prePress: readonly ResourceEntry[];
  readonly resources: readonly ResourceEntry[];
  readonly longTasks: readonly { readonly startTime: number; readonly duration: number }[];
  readonly responses: readonly ResponseEntry[];
  readonly endedAt: number;
  readonly atBound: BoundEvidence | null;
  readonly probe: ProbeRecord | null;
  readonly insertionProbe?: InsertionProbeRecord | null;
  readonly layoutMoves?: LayoutMoveRecord | null;
  readonly afterEstimate?: AfterEstimate | null;
  readonly askRead?: AskThreadSeen | null;
  readonly threadRow?: ThreadRowSeen | null;
}

export function pressPath(layout: Layout, kind: PressKind, sequence: Sequence, index: number) {
  return `${layout}/${kind}/${sequence}-${index}`;
}

export function deferredResponseBody(
  response: { json(): Promise<unknown> },
  record: (body: unknown) => void,
  failed: (error: unknown) => void
): () => Promise<void> {
  return async () => {
    try {
      record(await response.json());
    } catch (error) {
      failed(error);
    }
  };
}

export async function readProxyBody(origin: string, id: string): Promise<unknown> {
  const response = await fetch(new URL(`/_proxy/bodies/${encodeURIComponent(id)}`, origin));
  if (!response.ok) {
    const body = (await response.json().catch(() => null)) as { error?: unknown } | null;
    throw new Error(
      typeof body?.error === "string" ? body.error : `proxy body ${id} answered ${response.status}`
    );
  }
  const raw = Buffer.from(await response.arrayBuffer());
  const expected = response.headers.get("x-proxy-body-bytes");
  if (expected !== null && /^\d+$/.test(expected) && Number(expected) !== raw.byteLength) {
    throw new Error(`proxy body ${id} transferred ${raw.byteLength} of ${expected} bytes`);
  }
  const encoding = (response.headers.get("x-proxy-body-encoding") ?? "identity")
    .trim()
    .toLowerCase();
  const decoded =
    encoding === "" || encoding === "identity"
      ? raw
      : encoding === "gzip"
        ? gunzipSync(raw)
        : encoding === "br"
          ? brotliDecompressSync(raw)
          : encoding === "deflate"
            ? inflateSync(raw)
            : null;
  if (decoded === null) throw new Error(`unsupported proxy body encoding ${encoding}`);
  return JSON.parse(decoded.toString("utf8")) as unknown;
}

export async function drainResponseBodies(reads: (() => Promise<void>)[]): Promise<void> {
  while (reads.length > 0) await Promise.all(reads.splice(0).map((read) => read()));
}

export type RecordedSeed = PressSeed & {
  readonly askThreads: Readonly<Record<string, readonly string[]>>;
  readonly texts: Readonly<Record<string, readonly string[]>>;
};

const INSERTION_PROBE_IDENTIFIER = "inbox-open-probe:";

export function insertionProbePrefix(
  layout: Layout,
  kind: PressKind,
  sequence: Sequence,
  index: number
): string {
  return `${INSERTION_PROBE_IDENTIFIER}${pressPath(layout, kind, sequence, index)}:`;
}

interface InsertionProbeEntry {
  readonly element: number;
  readonly identifier: string;
  readonly renderTime: number;
  readonly paintTime?: number;
  readonly intersectionRect: { readonly width: number; readonly height: number };
}

interface InsertionProbeView {
  readonly moment: number;
  readonly inView: readonly {
    readonly element: number;
    readonly identifier: string;
    readonly name: string;
  }[];
}

export interface InsertionProbeRecord {
  readonly prefix: string;
  readonly tagged: Readonly<Record<string, number>>;
  readonly insertions: readonly { readonly element: number; readonly at: number }[];
  readonly entries: readonly InsertionProbeEntry[];
  readonly decision: InsertionProbeView | null;
  readonly frames?: readonly InsertionProbeView[];
  readonly moves?: MovesSeen;
}

export interface MovesSeen {
  readonly frameSamples: readonly number[];
  readonly entered: readonly { readonly element: number; readonly at: number }[];
  readonly unsettled?: readonly { readonly element: number; readonly at: number }[];
}

export type LayoutMoveRecord = MovesSeen & {
  readonly entries: readonly InsertionProbeEntry[];
  readonly insertions: readonly { readonly element: number; readonly at: number }[];
};

export interface LayoutMoveRecorder {
  arm(target: string): void;
  stop(): LayoutMoveRecord | null;
}

export interface MoveWatch {
  paintedOut(element: Element, number: number): void;
  stop(): MovesSeen;
}

export function watchMoves(
  page: Window & typeof globalThis,
  liesInView: (element: Element) => boolean
): MoveWatch {
  const numbers = new Map<Element, number>();
  const shown = new Map<Element, boolean>();
  const entered: { element: number; at: number }[] = [];
  const unsettled: { element: number; at: number }[] = [];
  const frameSamples: number[] = [];
  const shifts: { readonly at: number; readonly scroller?: EventTarget }[] = [];
  let frame: number | undefined;
  let watching = false;
  let stopped = false;
  const sample = () => {
    frameSamples.push(page.performance.now());
    frame = page.requestAnimationFrame(sample);
  };
  const shifted = () => shifts.push({ at: page.performance.now() });
  const scrolled = (event: Event) => {
    if (event.target !== null) shifts.push({ at: page.performance.now(), scroller: event.target });
  };
  const changes = new page.MutationObserver(shifted);
  const take = (records: readonly IntersectionObserverEntry[]) => {
    for (const record of records) {
      const { target } = record;
      const number = numbers.get(target);
      if (number === undefined) continue;
      const { height, width } = record.intersectionRect;
      const shows = record.isIntersecting && width > 0 && height > 0;
      if (shows && shown.get(target) === false) {
        const moved = shifts.some(
          ({ at, scroller }) =>
            at > record.time && (!(scroller instanceof page.Node) || scroller.contains(target))
        );
        const box = target.getBoundingClientRect();
        const was = record.boundingClientRect;
        if (moved) unsettled.push({ at: record.time, element: number });
        else if (
          box.left === was.left &&
          box.top === was.top &&
          box.width === was.width &&
          box.height === was.height &&
          liesInView(target)
        ) {
          entered.push({ at: record.time, element: number });
        }
      }
      shown.set(target, shows);
    }
  };
  const crossings = new page.IntersectionObserver(take);
  return {
    paintedOut(element, number) {
      if (stopped || numbers.has(element)) return;
      numbers.set(element, number);
      crossings.observe(element);
      if (watching) return;
      watching = true;
      changes.observe(page.document.documentElement, {
        attributes: true,
        characterData: true,
        childList: true,
        subtree: true,
      });
      page.document.addEventListener("scroll", scrolled, { capture: true, passive: true });
      page.addEventListener("resize", shifted);
      frame = page.requestAnimationFrame(sample);
    },
    stop() {
      stopped = true;
      if (changes.takeRecords().length > 0) shifted();
      take(crossings.takeRecords());
      crossings.disconnect();
      changes.disconnect();
      page.document.removeEventListener("scroll", scrolled, { capture: true });
      page.removeEventListener("resize", shifted);
      if (frame !== undefined) page.cancelAnimationFrame(frame);
      return { entered, frameSamples, unsettled };
    },
  };
}

export interface InsertionProbe {
  arm(target: string, prefix: string): void;
  decide(moment: number): void;
  stop(moment: number | null): InsertionProbeRecord | null;
}

export type BuildSide = "candidate" | "base";

function installInsertionProbe(
  page: Window & typeof globalThis,
  kinds: readonly InboxOpenHolderKind[],
  side: BuildSide,
  shown: (element: Element) => boolean,
  demanded: (element: Element) => boolean,
  head: string,
  headTimed: string,
  changes: { readonly attributes: readonly string[]; readonly events: readonly string[] },
  moves: (page: Window & typeof globalThis, inView: (element: Element) => boolean) => MoveWatch
): void {
  const named = kinds.map((kind) => ({ part: kind.part, selector: kind[side] }));
  const watched = `${named.map(({ selector }) => selector).join(", ")}, [elementtiming]`;
  const numbers = new WeakMap<Element, number>();
  let numbered = 0;
  const numberOf = (element: Element): number => {
    let number = numbers.get(element);
    if (number === undefined) {
      numbered += 1;
      number = numbered;
      numbers.set(element, number);
    }
    return number;
  };
  let armed: Omit<InsertionProbe, "arm"> | undefined;
  const probe: InsertionProbe = {
    arm(target, prefix) {
      armed?.stop(null);
      const tagged: Record<string, number> = {};
      const insertions: { element: number; at: number }[] = [];
      const entries: InsertionProbeEntry[] = [];
      const decisions: InsertionProbeView[] = [];
      let written = 0;
      const moving = moves(page, shown);
      const addedAt = new WeakMap<Element, number>();
      const read = new WeakSet<Element>(page.document.querySelectorAll(target));
      const note = (
        element: Element,
        at: number | undefined,
        inResult = element.closest(target) !== null
      ) => {
        const timed =
          element.closest(head) === null ? inResult : element.closest(headTimed) !== null;
        if (!timed) return;
        if (!element.hasAttribute("elementtiming")) {
          written += 1;
          element.setAttribute("elementtiming", `${prefix}${written}`);
          for (const { part, selector } of named) {
            if (element.matches(selector)) tagged[part] = (tagged[part] ?? 0) + 1;
          }
        }
        if (at !== undefined) insertions.push({ at, element: numberOf(element) });
      };
      const tagger = new page.MutationObserver((records) => {
        const at = page.performance.now();
        for (const record of records) {
          for (const node of record.addedNodes) {
            if (node.nodeType !== 1) continue;
            const added = node as Element;
            const found = [...added.querySelectorAll(watched)];
            if (added.matches(watched)) found.unshift(added);
            for (const element of found) {
              addedAt.set(element, at);
              note(element, at);
            }
            if (added.matches(target)) read.add(added);
            for (
              let around = added.parentElement?.closest(target) ?? null;
              around !== null;
              around = around.parentElement?.closest(target) ?? null
            ) {
              if (read.has(around)) continue;
              read.add(around);
              const held = [...around.querySelectorAll(watched)];
              if (around.matches(watched)) held.unshift(around);
              for (const element of held) note(element, addedAt.get(element), true);
            }
          }
        }
      });
      tagger.observe(page.document.documentElement, { childList: true, subtree: true });
      const take = (list: PerformanceEntryList) => {
        for (const entry of list as (PerformanceEntry & {
          element: Element | null;
          identifier: string;
          intersectionRect: DOMRectReadOnly;
          loadTime: number;
          paintTime?: number;
          renderTime: number;
        })[]) {
          const { element, intersectionRect } = entry;
          if (element === null || element.closest(target) === null) continue;
          const number = numberOf(element);
          entries.push({
            element: number,
            identifier: entry.identifier,
            intersectionRect: { height: intersectionRect.height, width: intersectionRect.width },
            ...(typeof entry.paintTime === "number" && entry.paintTime > 0
              ? { paintTime: entry.paintTime }
              : {}),
            renderTime: entry.renderTime || entry.loadTime,
          });
          if (intersectionRect.width <= 0 || intersectionRect.height <= 0) {
            moving.paintedOut(element, number);
          }
        }
      };
      const painted = new page.PerformanceObserver((list) => take(list.getEntries()));
      painted.observe({ type: "element" });
      const view = (): InsertionProbeView["inView"][number][] => {
        const seen = new Set<Element>();
        const inView: InsertionProbeView["inView"][number][] = [];
        for (const result of page.document.querySelectorAll(target)) {
          for (const element of [result, ...result.querySelectorAll("[elementtiming]")]) {
            const identifier = element.getAttribute("elementtiming");
            if (identifier === null || seen.has(element)) continue;
            seen.add(element);
            if (!shown(element) || !demanded(element)) continue;
            const words = (element.textContent ?? "").trim().slice(0, 40);
            inView.push({
              element: numberOf(element),
              identifier,
              name: `${element.localName}: ${words}`,
            });
          }
        }
        return inView;
      };
      const keepsFrames = side === "candidate";
      const frames: InsertionProbeView[] = [];
      let frame: number | undefined;
      const queue = () => {
        frame ??= page.requestAnimationFrame((at) => {
          frame = undefined;
          const inView = view();
          const last = frames.at(-1)?.inView ?? [];
          if (
            inView.length !== last.length ||
            inView.some(
              ({ element, identifier }, index) =>
                element !== last[index]?.element || identifier !== last[index]?.identifier
            )
          ) {
            frames.push({ inView, moment: at });
          }
        });
      };
      const changed = keepsFrames ? new page.MutationObserver(queue) : undefined;
      if (changed !== undefined) {
        changed.observe(page.document.documentElement, {
          attributeFilter: [...changes.attributes],
          attributes: true,
          characterData: true,
          childList: true,
          subtree: true,
        });
        for (const type of changes.events) {
          page.document.addEventListener(type, queue, { capture: true, passive: true });
        }
        frames.push({ inView: view(), moment: page.performance.now() });
      }
      armed = {
        decide(moment) {
          decisions.push({ inView: view(), moment });
        },
        stop(moment) {
          take(painted.takeRecords());
          tagger.disconnect();
          painted.disconnect();
          if (changed !== undefined) {
            changed.disconnect();
            for (const type of changes.events) {
              page.document.removeEventListener(type, queue, { capture: true });
            }
            if (frame !== undefined) page.cancelAnimationFrame(frame);
          }
          armed = undefined;
          const decision = decisions.find((each) => each.moment === moment) ?? null;
          const named = new Set(entries.map(({ element }) => element));
          for (const { inView } of decision === null ? frames : [decision, ...frames]) {
            for (const { element } of inView) named.add(element);
          }
          return {
            decision,
            entries,
            ...(keepsFrames ? { frames } : {}),
            insertions: insertions.filter(({ element }) => named.has(element)),
            moves: moving.stop(),
            prefix,
            tagged,
          };
        },
      };
    },
    decide: (moment) => armed?.decide(moment),
    stop: (moment) => armed?.stop(moment) ?? null,
  };
  Object.assign(page, { __insertionProbe: probe });
}

const VIEW_CHANGES = {
  attributes: ["class", "elementtiming", "hidden", "style", INBOX_OPEN_TEXT_BOX_ATTRIBUTE],
  events: ["scroll", "load", "error", "transitionend", "animationend"],
};

export function insertionProbeScript(side: BuildSide): string {
  return `(${installInsertionProbe.toString()})(window, ${JSON.stringify(INBOX_OPEN_HOLDER_KINDS)}, ${JSON.stringify(side)}, ${inboxOpenInView.toString()}, ${inboxOpenDemanded.toString()}, ${JSON.stringify(PANE_HEAD)}, ${JSON.stringify(PANE_HEAD_TIMED)}, ${JSON.stringify(VIEW_CHANGES)}, ${watchMoves.toString()});`;
}

function installLayoutMoveRecord(
  page: Window & typeof globalThis,
  shown: (element: Element) => boolean,
  moves: (page: Window & typeof globalThis, inView: (element: Element) => boolean) => MoveWatch
): void {
  let armed: Pick<LayoutMoveRecorder, "stop"> | undefined;
  const recorder: LayoutMoveRecorder = {
    arm(target) {
      armed?.stop();
      const moving = moves(page, shown);
      const entries: InsertionProbeEntry[] = [];
      const elements: Element[] = [];
      const numbers = new Map<Element, number>();
      const numberOf = (element: Element): number => {
        let number = numbers.get(element);
        if (number === undefined) {
          number = elements.push(element);
          numbers.set(element, number);
        }
        return number;
      };
      const insertedAt = new WeakMap<Node, number[]>();
      const inserted = new page.MutationObserver((records) => {
        const at = page.performance.now();
        for (const record of records) {
          for (const node of record.addedNodes)
            insertedAt.set(node, [...(insertedAt.get(node) ?? []), at]);
        }
      });
      inserted.observe(page.document.documentElement, { childList: true, subtree: true });
      const take = (list: PerformanceEntryList) => {
        for (const entry of list as (PerformanceEntry & {
          element: Element | null;
          identifier: string;
          intersectionRect: DOMRectReadOnly;
          loadTime: number;
          paintTime?: number;
          renderTime: number;
        })[]) {
          const { element, intersectionRect } = entry;
          if (element === null || element.closest(target) === null) continue;
          const number = numberOf(element);
          entries.push({
            element: number,
            identifier: entry.identifier,
            intersectionRect: { height: intersectionRect.height, width: intersectionRect.width },
            ...(typeof entry.paintTime === "number" && entry.paintTime > 0
              ? { paintTime: entry.paintTime }
              : {}),
            renderTime: entry.renderTime || entry.loadTime,
          });
          if (intersectionRect.width <= 0 || intersectionRect.height <= 0) {
            moving.paintedOut(element, number);
          }
        }
      };
      const painted = new page.PerformanceObserver((list) => take(list.getEntries()));
      painted.observe({ type: "element" });
      armed = {
        stop() {
          take(painted.takeRecords());
          painted.disconnect();
          inserted.disconnect();
          armed = undefined;
          const insertions: { element: number; at: number }[] = [];
          for (const number of new Set(entries.map(({ element }) => element))) {
            for (
              let node: Node | null = elements[number - 1] ?? null;
              node !== null;
              node = node.parentNode
            ) {
              for (const at of insertedAt.get(node) ?? []) insertions.push({ at, element: number });
            }
          }
          return { ...moving.stop(), entries, insertions };
        },
      };
    },
    stop: () => armed?.stop() ?? null,
  };
  Object.assign(page, { __layoutMoveRecord: recorder });
}

export const LAYOUT_MOVE_SCRIPT = `(${installLayoutMoveRecord.toString()})(window, ${inboxOpenInView.toString()}, ${watchMoves.toString()});`;

export type InsertionProbeEnd =
  | { readonly end: number; readonly credited: readonly InboxOpenCredit<number>[] }
  | {
      readonly missing: readonly {
        readonly name: string;
        readonly reason: InboxOpenElementMissing;
      }[];
    }
  | { readonly missing: readonly []; readonly reason: typeof INBOX_OPEN_MISSING.nothingInView }
  | { readonly noFreshElement: true };

export function probeDecisionMoment(
  decision: InsertionProbeView,
  mark: PressRecord["mark"] | undefined
): number {
  const context = mark?.context;
  const duration = context?.duration_ms;
  const toMark = context?.press_to_mark_ms;
  if (
    context?.render_source !== RENDER_SOURCE.frameBound ||
    typeof context.element_timing !== "string" ||
    typeof duration !== "number" ||
    typeof toMark !== "number"
  ) {
    return decision.moment;
  }
  return decision.moment - toMark + duration;
}

function probeViewAt(
  decision: InsertionProbeView,
  frames: readonly InsertionProbeView[] | undefined,
  moment: number
): InsertionProbeView["inView"] {
  if (frames === undefined || moment >= decision.moment) return decision.inView;
  let view: InsertionProbeView["inView"] = [];
  for (const frame of frames) {
    if (frame.moment <= moment) view = frame.inView;
  }
  return view;
}

export const SCROLL_KEYS: Readonly<Record<string, true>> = {
  " ": true,
  ArrowDown: true,
  ArrowUp: true,
  End: true,
  Home: true,
  PageDown: true,
  PageUp: true,
};

export function movesInputs(
  moves: MovesSeen | undefined,
  readerActs: readonly number[]
): Pick<
  Parameters<typeof inboxOpenEnd<number>>[0],
  "enteredView" | "frameSampledAt" | "readerActed"
> {
  if (moves === undefined) return {};
  return {
    enteredView: (element, after, moment) =>
      moves.entered.find((each) => each.element === element && each.at > after && each.at <= moment)
        ?.at,
    frameSampledAt: (time) => {
      let sampled: number | undefined;
      for (const at of moves.frameSamples) if (at <= time) sampled = at;
      return sampled;
    },
    readerActed: (_element, from, to) => readerActs.some((at) => at > from && at <= to),
  };
}

export function insertionProbeEnd(
  { decision, entries, frames, insertions, moves, prefix }: InsertionProbeRecord,
  mark?: PressRecord["mark"],
  readerActs: readonly number[] = []
): InsertionProbeEnd | null {
  if (decision === null) return null;
  const moment = probeDecisionMoment(decision, mark);
  const inView = probeViewAt(decision, frames, moment).filter(
    ({ identifier }) =>
      isInboxOpenIdentifier(identifier) || identifier.startsWith(INSERTION_PROBE_IDENTIFIER)
  );
  const newest = Math.max(
    ...[...inView, ...entries]
      .map(({ identifier }) => openGeneration(identifier))
      .filter(Number.isFinite)
  );
  const ours = (identifier: string) =>
    (identifier.startsWith(prefix) && identifier.length > prefix.length) ||
    openGeneration(identifier) === newest;
  const inserted = new Map<number, number[]>();
  for (const { element, at } of insertions) {
    inserted.set(element, [...(inserted.get(element) ?? []), at]);
  }
  const latestInsertion = (element: number, moment: number) => {
    let latest: number | undefined;
    for (const at of inserted.get(element) ?? []) {
      if (at <= moment && (latest === undefined || at > latest)) latest = at;
    }
    return latest;
  };
  const nextInsertion = (element: number) => {
    let next: number | undefined;
    for (const at of inserted.get(element) ?? []) {
      if (at > moment && (next === undefined || at < next)) next = at;
    }
    return next;
  };
  const fresh = inView.some(
    ({ element, identifier }) => ours(identifier) && latestInsertion(element, moment) !== undefined
  );
  if (inView.length > 0 && !fresh) return { noFreshElement: true };
  const drawn = entries.filter((entry) => {
    const next = entry.element === null ? undefined : nextInsertion(entry.element);
    return next === undefined || (entry.paintTime ?? entry.renderTime) <= next;
  });
  const open = "open:";
  const result = inboxOpenEnd<number>({
    entries: drawn.map((entry) => ({
      ...entry,
      identifier: ours(entry.identifier) ? `${open}${entry.identifier}` : entry.identifier,
    })),
    inView: inView.map(({ element }) => element),
    latestInsertion,
    moment,
    prefix: open,
    ...movesInputs(moves, readerActs),
  });
  if ("end" in result || "reason" in result) return result;
  const names = new Map(inView.map(({ element, name }) => [element, name]));
  return {
    missing: result.missing.map(({ element, reason }) => ({
      name: names.get(element) ?? String(element),
      reason,
    })),
  };
}

export interface AskReplySeen {
  readonly id: string;
  readonly created_at: string;
  readonly words: string;
}

export interface AskThreadSeen {
  readonly root?: AskReplySeen;
  readonly replies: readonly AskReplySeen[];
}

export interface ThreadRowSeen {
  readonly unread: boolean;
  readonly read_through: string | null;
  readonly reply_at: string | null;
  readonly unread_reply_ids?: readonly string[];
}

interface DrawnReply {
  readonly index: number;
  readonly id: string | null;
  readonly text: string;
  readonly inView: boolean;
}

export interface ThreadView {
  readonly drawn: number;
  readonly replies: readonly DrawnReply[];
  readonly folds: readonly { readonly count: number | null; readonly open: boolean }[];
  readonly standIns: number;
  readonly standInsInView: number;
  readonly pendingInView: number;
  readonly rawInView: number;
  readonly tailInView: boolean;
  readonly scrollTop: number | null;
  readonly scrollEnd: number | null;
}

const WORDS_KEPT = 200;

function field(value: unknown, name: string): unknown {
  return value !== null && typeof value === "object"
    ? (value as Record<string, unknown>)[name]
    : undefined;
}

function treeWords(node: unknown): string {
  if (field(node, "type") === "text") {
    const text = field(node, "text");
    return typeof text === "string" ? text : "";
  }
  const content = field(node, "content");
  return Array.isArray(content) ? content.map(treeWords).join(" ") : "";
}

const BLOCK_TYPES: Readonly<Record<string, true>> = {
  code_block: true,
  frontmatter: true,
  heading: true,
  list_item: true,
  paragraph: true,
  table_cell: true,
  table_header: true,
};

function runText(node: unknown): string {
  if (field(node, "type") === "text") {
    const text = field(node, "text");
    return typeof text === "string" ? text : "";
  }
  const content = field(node, "content");
  return Array.isArray(content) ? content.map(runText).join("") : "";
}

function blockWords(tree: unknown): string[] {
  const blocks: string[] = [];
  const walk = (node: unknown): void => {
    const type = field(node, "type");
    if (typeof type === "string" && BLOCK_TYPES[type] === true) {
      blocks.push(runText(node).replace(/\s+/g, " ").trim());
    }
    const content = field(node, "content");
    if (Array.isArray(content)) for (const child of content) walk(child);
  };
  walk(tree);
  return blocks;
}

function displayTreesOf(body: unknown): Map<string, unknown> {
  const trees = new Map<string, unknown>();
  const walk = (value: unknown): void => {
    if (Array.isArray(value)) {
      for (const each of value) walk(each);
      return;
    }
    if (value === null || typeof value !== "object") return;
    const id = field(value, "id");
    const tree = field(value, "body_tree");
    if (typeof id === "string" && tree !== undefined && tree !== null) trees.set(id, tree);
    for (const [key, inner] of Object.entries(value)) if (!key.endsWith("_tree")) walk(inner);
  };
  walk(body);
  return trees;
}

export function seededTextsOf(body: unknown): [string, string[]][] {
  const texts = [...displayTreesOf(body)].map(([id, tree]): [string, string[]] => [
    id,
    blockWords(tree),
  ]);
  const ask = field(body, "ask");
  const id = field(ask, "id");
  const question = field(ask, "question_tree");
  if (typeof id !== "string" || question === undefined || question === null) return texts;
  const options = field(ask, "options");
  const labels = (Array.isArray(options) ? options : []).flatMap((option) => {
    const tree = field(option, "label_tree");
    const label = tree === undefined || tree === null ? field(option, "label") : runText(tree);
    return typeof label === "string" ? [label.replace(/\s+/g, " ").trim()] : [];
  });
  return [...texts, [id, [...blockWords(question), ...labels]]];
}

export function askThreadOf(body: unknown): AskThreadSeen | null {
  const replies = field(body, "replies");
  if (!Array.isArray(replies)) return null;
  return {
    replies: replies.map((reply) => {
      const tree = field(reply, "body_tree");
      const words = tree === undefined || tree === null ? field(reply, "body") : treeWords(tree);
      return {
        created_at: String(field(reply, "created_at")),
        id: String(field(reply, "id")),
        words: (typeof words === "string" ? words : "").slice(0, WORDS_KEPT),
      };
    }),
  };
}

export function threadReadsOf(
  address: string,
  body: unknown
): { readonly id: string; readonly read: AskThreadSeen }[] {
  const url = new URL(address);
  if (url.pathname === "/api/v1/reference-reads") {
    const items = field(body, "items");
    return (Array.isArray(items) ? items : []).flatMap((item) => {
      const read = field(item, "read");
      const status = field(item, "status");
      return typeof read === "string" && typeof status === "number" && status >= 200 && status < 300
        ? threadReadsOf(new URL(read, url.origin).href, field(item, "body"))
        : [];
    });
  }
  const own =
    /^\/api\/v1\/(?:asks|comments)\/([^/]+)$/.exec(url.pathname) ??
    /^\/api\/v1\/issues\/[^/]+\/messages\/([^/]+)$/.exec(url.pathname);
  const agent = /^\/api\/v1\/agents\/[^/]+\/messages$/.test(url.pathname);
  if (own === null && !agent) return [];
  const entries = agent && Array.isArray(body) ? body : [body];
  return entries.flatMap((entry) => {
    const read = askThreadOf(entry);
    if (read === null) return [];
    const root = field(entry, "comment") ?? field(entry, "message");
    const id = root === undefined ? own?.[1] : field(root, "id");
    if (typeof id !== "string" || (own !== null && own[1] !== id)) return [];
    if (agent && url.searchParams.has("root") && url.searchParams.get("root") !== id) return [];
    const rootRead = root === undefined ? undefined : askThreadOf({ replies: [root] })?.replies[0];
    return [{ id, read: { ...read, ...(rootRead === undefined ? {} : { root: rootRead }) } }];
  });
}

export function threadRowOf(body: unknown, threadId: string): ThreadRowSeen | null {
  const rows = field(body, "rows");
  if (!Array.isArray(rows)) return null;
  const row: unknown = rows.find((entry) => field(entry, "thread_id") === threadId);
  if (row === undefined) return null;
  const readThrough = field(row, "read_through");
  const replyAt = field(field(row, "reply"), "created_at");
  const unreadIds = field(row, "unread_reply_ids");
  return {
    ...(Array.isArray(unreadIds)
      ? { unread_reply_ids: unreadIds.filter((id): id is string => typeof id === "string") }
      : {}),
    read_through: typeof readThrough === "string" ? readThrough : null,
    reply_at: typeof replyAt === "string" ? replyAt : null,
    unread: field(row, "unread") === true,
  };
}

function drawnThread(
  result: Element,
  every: boolean,
  standIn: string,
  shown: typeof inboxOpenInView,
  earlier: typeof earlierRepliesFolded
): ThreadView | null {
  const ask = result.querySelector("[data-ask-thread]");
  const section =
    ask ??
    (result.matches("[data-inbox-thread]") ? result : result.querySelector("[data-inbox-thread]"));
  if (section === null) return null;
  const scroller = result.closest("[data-inbox-pane-scroller]");
  const clip = scroller?.getBoundingClientRect();
  const top = Math.max(0, clip?.top ?? 0);
  const bottom = Math.min(window.innerHeight, clip?.bottom ?? window.innerHeight);
  const inView = (element: Element): boolean => {
    if (element.closest("[hidden], [aria-hidden=true]") !== null) return false;
    const rect = element.getBoundingClientRect();
    return (
      rect.width > 0 &&
      rect.height > 0 &&
      rect.bottom > top &&
      rect.top < bottom &&
      rect.right > 0 &&
      rect.left < window.innerWidth
    );
  };
  const folds: { count: number | null; open: boolean; list: Element | null }[] = [];
  for (const button of section.querySelectorAll("button[aria-controls][aria-expanded]")) {
    const label = (button.textContent ?? "").trim();
    const count = earlier(label);
    if (count === null && label !== "Show fewer replies") continue;
    folds.push({
      count,
      list: document.getElementById(button.getAttribute("aria-controls") ?? ""),
      open: button.getAttribute("aria-expanded") === "true",
    });
  }
  const replies = [
    ...section.querySelectorAll(ask === null ? "[data-inbox-thread-turn]" : "[data-reply]"),
  ].filter((reply) => !folds.some(({ list }) => list?.contains(reply) === true));
  const last = replies.at(-1);
  const standIns = [...section.querySelectorAll(standIn)];
  return {
    drawn: replies.length,
    folds: folds.map(({ count, open }) => ({ count, open })),
    pendingInView: [...result.querySelectorAll("[data-markdown-pending]")].filter((pending) =>
      shown(pending, "placed")
    ).length,
    rawInView: [...result.querySelectorAll("[data-markdown-fallback]")].filter(inView).length,
    replies: replies.flatMap((reply, index) => {
      const seen = inView(reply);
      return every || seen
        ? [
            {
              id: reply.getAttribute(
                ask === null ? "data-inbox-thread-turn" : "data-inbox-ask-reply"
              ),
              inView: seen,
              index,
              text: (
                (ask === null ? reply.querySelector(":scope > div") : reply)?.textContent ?? ""
              ).slice(0, 400),
            },
          ]
        : [];
    }),
    scrollEnd: scroller === null ? null : scroller.scrollHeight - scroller.clientHeight,
    scrollTop: scroller?.scrollTop ?? null,
    standIns: standIns.length,
    standInsInView: standIns.filter(inView).length,
    tailInView:
      last === undefined ||
      last.getBoundingClientRect().bottom < bottom ||
      standIns.some((place) => place.getBoundingClientRect().top < bottom),
  };
}

export const DRAWN_THREAD_SCRIPT = `{
  const read = ${drawnThread.toString()};
  window.__drawnThread = (result, every) =>
    read(result, every, ${JSON.stringify(`[${INBOX_OPEN_LATER_ATTRIBUTE}]`)}, ${inboxOpenInView.toString()}, ${earlierRepliesFolded.toString()});
}`;

function wordKey(text: string): string {
  return text
    .normalize("NFKC")
    .toLowerCase()
    .replace(/[^\p{L}\p{N}]+/gu, "");
}

const KEY_KEPT = 48;

export function drawnIsReply(text: string, reply: AskReplySeen): boolean {
  const opening = wordKey(reply.words).slice(0, KEY_KEPT);
  return opening !== "" && wordKey(text).startsWith(opening);
}

const KEPT_REPLIES = 2;

export interface ExpectedThread {
  readonly folded: number;
  readonly shown: readonly AskReplySeen[];
}

export function baseLayout(replies: readonly AskReplySeen[], row: ThreadRowSeen): ExpectedThread {
  const mark = row.unread ? row.read_through : null;
  let folded = 0;
  for (const reply of replies.slice(0, Math.max(0, replies.length - KEPT_REPLIES))) {
    if (
      row.unread_reply_ids !== undefined
        ? row.unread_reply_ids.includes(reply.id)
        : mark !== null && compareTimestamps(reply.created_at, mark) > 0
    )
      break;
    folded += 1;
  }
  return { folded, shown: replies.slice(folded) };
}

export function expectedThread(
  read: AskThreadSeen | null | undefined,
  row: ThreadRowSeen | null | undefined,
  seedReplies: readonly string[] | undefined
): { readonly expected?: ExpectedThread; readonly problems: readonly string[] } {
  const problems: string[] = [];
  if (read === null || read === undefined) problems.push("no thread read");
  const turns =
    read === null || read === undefined
      ? []
      : [...(read.root === undefined ? [] : [read.root]), ...read.replies];
  if (seedReplies === undefined) {
    problems.push("no seed replies");
  } else if (read != null && turns.map(({ id }) => id).join(" ") !== seedReplies.join(" ")) {
    problems.push(
      `thread read differs from the seed: ${turns.length} replies read where the seed holds ${seedReplies.length}`
    );
  }
  if (row === null || row === undefined) problems.push("no Inbox row");
  else if (row.unread && row.read_through === null && row.unread_reply_ids === undefined)
    problems.push("no read mark on an unread row");
  if (problems.length > 0 || read == null || !row) return { problems };
  const layout = baseLayout(read.replies, row);
  return {
    expected: {
      folded: layout.folded,
      shown: [...(read.root === undefined ? [] : [read.root]), ...layout.shown],
    },
    problems,
  };
}

export function threadViewProblems(expected: ExpectedThread, view: ThreadView): string[] {
  const problems: string[] = [];
  if (
    ![view.drawn, view.standIns, view.standInsInView, view.pendingInView, view.rawInView].every(
      (count) => Number.isSafeInteger(count) && count >= 0
    ) ||
    typeof view.tailInView !== "boolean"
  ) {
    problems.push("thread view observations unavailable");
  }
  const folds = expected.folded === 0 ? [] : [{ count: expected.folded, open: false }];
  if (JSON.stringify(view.folds) !== JSON.stringify(folds)) {
    problems.push(
      `fold differs from the base: ${JSON.stringify(view.folds)} where the base folds ${expected.folded}`
    );
  }
  if (view.drawn > expected.shown.length) {
    problems.push(
      `more replies drawn than the read shows: ${view.drawn} of ${expected.shown.length}`
    );
  }
  const wrong = view.replies.filter((reply) => {
    const want = expected.shown[reply.index];
    return want !== undefined && (reply.id !== want.id || !drawnIsReply(reply.text, want));
  });
  const [first] = wrong;
  if (first !== undefined) {
    problems.push(
      `wrong reply drawn: ${wrong.length} not the read's at their place, the first at ${first.index + 1}${first.inView ? " in view" : ""}, where the read holds ${expected.shown[first.index]?.id}`
    );
  }
  const undrawn = expected.shown.length - view.drawn;
  if (undrawn > 0 && view.standIns === 0) problems.push(`undrawn with no stand-in: ${undrawn}`);
  if (undrawn > 0 && view.tailInView) problems.push(`undrawn replies in view: ${undrawn}`);
  if (view.standInsInView > 0) problems.push("stand-in in view");
  if (view.pendingInView > 0) problems.push(`pending body in view: ${view.pendingInView}`);
  if (view.rawInView > 0) problems.push(`raw Markdown in view: ${view.rawInView}`);
  return problems;
}

export const VIEW_MOVES = ["End", "PageDown", "wheel"] as const;
export type ViewMove = (typeof VIEW_MOVES)[number];

export const VIEW_FLUSH_LISTENERS = [
  "pointerdown",
  "touchstart",
  "wheel",
  "keydown",
  "scroll",
] as const;

export interface ViewState {
  readonly focusKept: boolean;
  readonly item: string | null;
  readonly selection: string;
  readonly draft: string | null;
}

export interface ViewFrame {
  readonly at: number;
  readonly thread: ThreadView | null;
  readonly state: ViewState;
}

export interface ReadTarget {
  readonly id: string;
  readonly top: number;
  readonly bottom: number;
  readonly height: number;
  readonly clipTop: number;
  readonly clipBottom: number;
  readonly viewportHeight: number;
}

function readTargetOf(result: Element, id: string): ReadTarget | null {
  const turn = [...result.querySelectorAll("[data-inbox-thread-turn]")].find(
    (element) => element.getAttribute("data-inbox-thread-turn") === id
  );
  const target = turn?.parentElement;
  if (target === null || target === undefined) return null;
  const rect = target.getBoundingClientRect();
  let clipTop = 0;
  let clipBottom = window.innerHeight;
  let viewportHeight = window.innerHeight;
  let nearest = false;
  for (
    let parent = target.parentElement;
    parent !== null && parent !== document.body && parent !== document.documentElement;
    parent = parent.parentElement
  ) {
    const overflow = window.getComputedStyle(parent).overflowY;
    if (overflow === "visible") continue;
    const clip = parent.getBoundingClientRect();
    clipTop = Math.max(clipTop, clip.top);
    clipBottom = Math.min(clipBottom, clip.bottom);
    if (!nearest && overflow !== "clip") {
      viewportHeight =
        parent.clientHeight > 0
          ? Math.min(window.innerHeight, parent.clientHeight)
          : window.innerHeight;
      nearest = true;
    }
  }
  return {
    id,
    top: rect.top,
    bottom: rect.bottom,
    height: rect.height,
    clipTop,
    clipBottom,
    viewportHeight,
  };
}

export const READ_TARGET_SCRIPT = `window.__readTarget = ${readTargetOf.toString()};`;

export function readTargetIsReadable(target: ReadTarget): boolean {
  const visible = Math.max(
    0,
    Math.min(target.bottom, target.clipBottom) - Math.max(target.top, target.clipTop)
  );
  return (
    target.height > 0 &&
    target.viewportHeight > 0 &&
    (visible >= 0.75 * target.height || visible >= 0.75 * target.viewportHeight)
  );
}

export interface MoveRecord {
  readonly move: ViewMove;
  readonly control: boolean;
  readonly kind?: "answered-ask" | "issue-comment" | "agent";
  readonly session?: string;
  readonly ask: string;
  readonly seedReplies: readonly string[];
  readonly askRead: AskThreadSeen | null;
  readonly threadRow: ThreadRowSeen | null;
  readonly mark: {
    readonly at: number;
    readonly context: Readonly<Record<string, unknown>>;
  } | null;
  readonly atMark: ThreadView | null;
  readonly before: ViewState | null;
  readonly input: {
    readonly at: number;
    readonly type: string;
    readonly key: string | null;
  } | null;
  readonly atInput: ThreadView | null;
  readonly frames: readonly ViewFrame[];
  readonly settled: boolean;
  readonly settledView: ThreadView | null;
  readonly readTarget?: ReadTarget | null;
  readonly readObservedMs?: number;
  readonly readMarks: readonly (
    | { readonly readThrough: string | null; readonly thread: string }
    | { readonly replyIds: readonly string[]; readonly session: string }
  )[];
  readonly dropped: readonly string[];
  readonly bodyErrors?: readonly { readonly url: string; readonly error: string }[];
}

function moveReached(record: MoveRecord): string[] {
  const { atInput, settledView } = record;
  if (atInput === null || settledView === null) return [];
  if (record.move === "End") {
    return settledView.scrollEnd !== null &&
      settledView.scrollTop !== null &&
      settledView.scrollTop >= settledView.scrollEnd - 2
      ? []
      : ["End left the pane short of its end"];
  }
  if (record.move === "wheel") {
    return settledView.replies.some((reply) => reply.inView && reply.index >= atInput.drawn)
      ? []
      : ["the wheel brought no reply undrawn at the input into view"];
  }
  return (settledView.scrollTop ?? 0) > (atInput.scrollTop ?? 0)
    ? []
    : ["PageDown scrolled nothing"];
}

export function judgeMove(record: MoveRecord): string[] {
  const problems: string[] = [];
  for (const { url, error } of record.bodyErrors ?? [])
    problems.push(`body proof unavailable: ${url}: ${error}`);
  const dropped = new Set(record.dropped);
  const kept = VIEW_FLUSH_LISTENERS.filter((type) => !dropped.has(type));
  if (record.control && kept.length > 0) {
    problems.push(`control dropped no listener of the staging for ${kept.join(", ")}`);
  }
  if (!record.control && dropped.size > 0) {
    problems.push(`listeners dropped outside the control: ${[...dropped].join(", ")}`);
  }
  const context = record.mark?.context;
  if (
    context === undefined ||
    typeof context.duration_ms !== "number" ||
    context.over_bound_ms !== undefined
  ) {
    problems.push("no completed open mark");
  }
  const { expected, problems: unread } = expectedThread(
    record.askRead,
    record.threadRow,
    record.seedReplies
  );
  problems.push(...unread);
  if (record.before === null) problems.push("no state read before the input");
  else if (!record.before.draft) problems.push("no draft in the reply box before the input");
  if (record.input === null) problems.push("the input never reached the page");
  if (expected === undefined) return problems;
  const views = [
    ["at the mark", record.atMark],
    ["at the input", record.atInput],
    ["once still", record.settledView],
  ] as const;
  for (const [when, view] of views) {
    if (view === null) problems.push(`no thread view ${when}`);
    else
      for (const problem of threadViewProblems(expected, view))
        problems.push(`${when}: ${problem}`);
  }
  if (record.atInput !== null && record.atInput.drawn >= expected.shown.length) {
    problems.push("nothing left to draw at the input");
  }
  if (record.frames.length === 0) problems.push("no frame after the input");
  const seen = new Map<string, { first: number; count: number; text: string }>();
  record.frames.forEach((frame, index) => {
    const found =
      frame.thread === null ? ["no thread view"] : threadViewProblems(expected, frame.thread);
    if (!frame.state.focusKept) found.push("focus moved");
    if (record.before !== null) {
      if (frame.state.item !== record.before.item) {
        found.push(`selected row changed: ${frame.state.item}`);
      }
      if (frame.state.selection !== record.before.selection) found.push("text selection changed");
      if (frame.state.draft !== record.before.draft) found.push("draft changed");
    }
    for (const problem of found) {
      const what = problem.split(":")[0] ?? problem;
      const entry = seen.get(what);
      if (entry === undefined) seen.set(what, { count: 1, first: index, text: problem });
      else entry.count += 1;
    }
  });
  for (const { count, first, text } of seen.values()) {
    problems.push(`frame ${first + 1}${count > 1 ? ` and ${count - 1} more` : ""}: ${text}`);
  }
  if (!record.settled) problems.push(`not still after ${record.frames.length} frames`);
  problems.push(...moveReached(record));
  const newest = expected.shown.at(-1)?.id;
  const watchesTurn = record.kind !== undefined && record.kind !== "answered-ask";
  if (watchesTurn) {
    const target = record.readTarget;
    if (target == null || target.id !== newest) {
      problems.push("no geometry of the newest turn's read target");
    } else if (
      ![
        target.top,
        target.bottom,
        target.height,
        target.clipTop,
        target.clipBottom,
        target.viewportHeight,
      ].every(Number.isFinite) ||
      target.height <= 0 ||
      target.viewportHeight <= 0
    ) {
      problems.push("invalid geometry of the newest turn's read target");
    }
    if (
      record.readObservedMs === undefined ||
      !Number.isFinite(record.readObservedMs) ||
      record.readObservedMs < 1_000
    )
      problems.push("read marks not observed for the normal one-second dwell");
  }
  const owesMark =
    record.threadRow?.unread === true &&
    (!watchesTurn || (record.readTarget != null && readTargetIsReadable(record.readTarget)));
  const unreadSet = new Set(record.threadRow?.unread_reply_ids ?? []);
  const expectedAgentIds = (record.askRead?.replies ?? [])
    .filter((reply) => unreadSet.has(reply.id))
    .map(({ id }) => id);
  const normalizeMark = (mark: MoveRecord["readMarks"][number]) =>
    "replyIds" in mark
      ? {
          duplicate: new Set(mark.replyIds).size !== mark.replyIds.length,
          replyIds: [...mark.replyIds].sort(),
          session: mark.session,
        }
      : mark;
  const marks: MoveRecord["readMarks"][number][] =
    !owesMark || record.threadRow == null
      ? []
      : record.kind === "agent"
        ? [{ replyIds: expectedAgentIds, session: record.session ?? "" }]
        : [{ readThrough: record.threadRow.reply_at, thread: record.ask }];
  if (
    JSON.stringify(record.readMarks.map(normalizeMark)) !== JSON.stringify(marks.map(normalizeMark))
  ) {
    problems.push(
      `read marks differ from the base: ${JSON.stringify(record.readMarks)} where the base writes ${JSON.stringify(marks)}`
    );
  }
  return problems;
}
