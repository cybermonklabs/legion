/**
 * The `tab-work` line of one page and the summary block of a run.
 *
 * A line is `tab-work <json>`, one per page, printed before any bound is judged, and written into
 * the run directory's `tab-work.jsonl`. Its fields:
 *
 * - `page`, `shape`: the page and the data shape it was measured on.
 * - `drewAt`: the address that drew the page's mark; `entryChunk` and `entryChunkHash`: the module
 *   script the page's document named and the SHA-256 of its body, so a run shows which web build it
 *   measured.
 * - `load`: the page's requests from its navigation until it settled, each read by its key with its
 *   requests and their bytes.
 * - Every read's and the load's `bytes` count the requests whose response size was read; where any
 *   size could not be read, `unknownSizes` says how many requests' bytes are UNKNOWN. It is absent
 *   where every size was read. Each such read of a span the page measured to its end is also the
 *   run's own UNKNOWN, naming the page, the class or step and the read (`judgeBytes`).
 * - `classes`: one entry per event class, in `DISPATCH_EVENT_TYPES`'s order: its `source` (`write`
 *   or `hook`), its `call` (the `e2e/api.ts` helper, or `publishTestEvent` and its owner), its
 *   `eventId`, each read the page requested in the window with its requests, its bytes and how it
 *   was judged (`owner`, `changed`, `unchanged`, `unchanged-broad`, `new`), the frames it received
 *   and how many carried the class event, the shown reads the event changed by the server's
 *   answers, and `unknown`, why the window is UNKNOWN for this page, or null. A window in which
 *   the page crashes, goes silent or stops answering, and every later window, is UNKNOWN for that
 *   loss beside any other cause. It retains the work measured before the loss.
 * - `classes[].settles`: each settle of the page clock in the window, the class's settle and each
 *   flush step after it, in the order they ran: its clock call (`what`), how its wait ended
 *   (`ended`: `returned`, `failed` or `unanswered`) and `waitedMs`, the wall time it waited,
 *   measured from the start and on the clock its 600 s bound measures (`SettleTime`,
 *   `e2e/tab-work/window.ts`), for every settle and not only one that reached the bound. A settle
 *   moves every tab's clock, so each page the measure still read at a settle holds it; a clock call
 *   run twice, after a crash or a hung tab, holds one entry for each run. A line an earlier run
 *   wrote holds no `settles`.
 * - `hidden`: the requests while hidden, the views and agent streams held at 5 minutes, and each
 *   read once shown with its requests and their bytes; `polls`: each read of the quiet step with
 *   its kind, requests and bytes; null where the step did not run, or where the page was lost in
 *   it or before it.
 * - `docSockets`, `liveSockets`: the `/ws/doc` and `/ws/live` sockets the page opened.
 * - `unknowns`: why the page is UNKNOWN, beside its classes'. A renderer crash names where it
 *   crashed and Chromium's words. Silence and a renderer that stopped answering name their own
 *   causes. A run's stop names each unmeasured class and group separately from earlier losses.
 *   Every other field retains the work observed before the loss or stop.
 */

import type { EventType } from "@legion/contracts";

import type {
  Breach,
  GroupUnknown,
  GroupVerdict,
  HiddenTab,
  ReadJudgment,
  TabWorkGroup,
} from "./bounds";
import type { TabWorkPage } from "./pages";
import type { RequestKind } from "./reads";
import type { SettleTime } from "./window";

/** One read of a span of a page, as a line prints it: `unknownSizes` only where a request's
 *  response size is UNKNOWN (`SpanRead`). */
export interface LineRead {
  readonly key: string;
  readonly requests: number;
  readonly bytes: number;
  readonly unknownSizes?: number;
}

/** One event class of a page's line. */
export interface ClassLine {
  readonly classType: EventType;
  readonly source: "write" | "hook";
  readonly call: string;
  readonly eventId: string | null;
  readonly reads: readonly (LineRead & { readonly judged: ReadJudgment })[];
  readonly framesReceived: number;
  readonly eventFrames: number;
  readonly changedReads: readonly string[];
  readonly unknown: string | null;
  /** Each settle of the page clock in the window, as this file's header says. */
  readonly settles: readonly SettleTime[];
}

/** One page's `tab-work` line. */
export interface TabWorkLine {
  readonly page: TabWorkPage;
  readonly shape: string;
  readonly drewAt: string;
  readonly entryChunk: string | null;
  readonly entryChunkHash: string | null;
  readonly load: {
    readonly requests: number;
    readonly bytes: number;
    readonly unknownSizes?: number;
    readonly reads: readonly LineRead[];
  };
  readonly classes: readonly ClassLine[];
  readonly hidden: {
    readonly requestsWhileHidden: readonly string[];
    readonly viewsAtFiveMinutes: number;
    readonly agentStreamsAtFiveMinutes: number;
    readonly readsAfterShow: readonly LineRead[];
  } | null;
  readonly polls: {
    readonly reads: readonly (LineRead & { readonly kind: RequestKind })[];
  } | null;
  readonly docSockets: number;
  readonly liveSockets: number;
  readonly unknowns: readonly string[];
}

/** The prefix of every line, which a reader of the output and of `tab-work.jsonl` finds it by. */
export const LINE_PREFIX = "tab-work ";

/** `line` as the measure prints it. */
export function formatLine(line: TabWorkLine): string {
  return `${LINE_PREFIX}${JSON.stringify(line)}`;
}

/** The `unknownSizes` part of a line's read or total: absent where `count` is none, so a line of a
 *  run that read every response size is printed as before. */
export function unknownSizesPart(count: number | undefined): { readonly unknownSizes?: number } {
  return count === undefined || count === 0 ? {} : { unknownSizes: count };
}

/** The `hidden` part of a tab's line: what the hidden step counted of the tab, each read once
 *  shown with its requests and their bytes. */
export function hiddenPart(tab: HiddenTab): NonNullable<TabWorkLine["hidden"]> {
  return {
    agentStreamsAtFiveMinutes: tab.agentStreamsAtFiveMinutes,
    readsAfterShow: tab.readsAfterShow,
    requestsWhileHidden: tab.requestsWhileHidden,
    viewsAtFiveMinutes: tab.viewsAtFiveMinutes,
  };
}

function breachText(item: Breach): string {
  const where = [item.page, item.classType, item.read].filter((part) => part !== null).join(" ");
  const hook = item.hookWindow ? " (hook window)" : "";
  return `breach ${item.group}${hook}: ${where === "" ? "" : `${where}: `}${item.why}, ${item.count}`;
}

function unknownText(item: GroupUnknown): string {
  const where = [item.page, item.classType].filter((part) => part !== null).join(" ");
  return `UNKNOWN ${item.group}: ${where === "" ? "" : `${where}: `}${item.why}`;
}

/** Every breach of `breaches`, each as a line naming its group, page, class, read and count. */
export function breachLines(breaches: readonly Breach[]): string[] {
  return breaches.map(breachText);
}

/** Every UNKNOWN of `unknowns`, each as a line naming what it is UNKNOWN for. */
export function unknownLines(unknowns: readonly GroupUnknown[]): string[] {
  return unknowns.map(unknownText);
}

/** The fields of a page's `tab-work` line that its totals line reads. */
export interface PageTotalsInput {
  readonly page: TabWorkPage;
  readonly load: {
    readonly requests: number;
    readonly bytes: number;
    readonly unknownSizes?: number;
  };
  readonly classes: readonly {
    readonly reads: readonly {
      readonly requests: number;
      readonly bytes: number;
      readonly unknownSizes?: number;
    }[];
  }[];
  readonly liveSockets: number;
  readonly docSockets: number;
}

/** One page's totals line, as the summary block and `measure:tab-work:compare` print it. Bytes
 *  count the requests whose response size was read, and the others are named as UNKNOWN. */
export function pageTotalsLine(line: PageTotalsInput): string {
  let classRequests = 0;
  let classBytes = 0;
  let classUnknown = 0;
  for (const window of line.classes) {
    for (const read of window.reads) {
      classRequests += read.requests;
      classBytes += read.bytes;
      classUnknown += read.unknownSizes ?? 0;
    }
  }
  const loadUnknown = line.load.unknownSizes ?? 0;
  return (
    `${line.page}: load ${line.load.requests} requests ${line.load.bytes} bytes` +
    `${loadUnknown === 0 ? "" : ` + UNKNOWN bytes of ${loadUnknown} requests`}; ` +
    `${line.classes.length} classes ${classRequests} requests ${classBytes} bytes` +
    `${classUnknown === 0 ? "" : ` + UNKNOWN bytes of ${classUnknown} requests`}; ` +
    `/ws/live ${line.liveSockets}, /ws/doc ${line.docSockets}`
  );
}

/** The summary block: for each page, its totals and each of its breaches and UNKNOWNs by name;
 *  then for each judged group, its counts, whether it is checked, what it lists apart, and its
 *  breaches of no page; and last each UNKNOWN of no page, and each of a page that has no line, as
 *  the `empty` shape's per-page UNKNOWNs are. */
export function summaryBlock(
  lines: readonly TabWorkLine[],
  verdicts: readonly GroupVerdict[],
  unknowns: readonly GroupUnknown[],
  checked: readonly TabWorkGroup[]
): string[] {
  const out: string[] = ["tab-work summary"];
  for (const line of lines) {
    out.push(pageTotalsLine(line));
    for (const group of verdicts) {
      for (const item of group.breaches)
        if (item.page === line.page) out.push(`  ${breachText(item)}`);
    }
    for (const item of unknowns) if (item.page === line.page) out.push(`  ${unknownText(item)}`);
    for (const item of line.classes) {
      if (item.unknown !== null) out.push(`  UNKNOWN ${item.classType}: ${item.unknown}`);
    }
  }
  for (const group of verdicts) {
    const judged = checked.includes(group.group) ? "checked" : "printed, not checked";
    out.push(
      `${group.group} (${judged}): ${group.breaches.length} breaches, ${group.unknowns.length} UNKNOWN`
    );
    for (const apart of group.listedApart) out.push(`  listed apart: ${apart}`);
    for (const item of group.breaches) if (item.page === null) out.push(`  ${breachText(item)}`);
  }
  const linePages = new Set(lines.map((line) => line.page));
  for (const item of unknowns) {
    if (item.page === null || !linePages.has(item.page)) out.push(`  ${unknownText(item)}`);
  }
  return out;
}
