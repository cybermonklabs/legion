/*
 * What `inbox-open-press.multiprocess.e2e.ts` writes under its output directory and
 * `acceptance/inbox-open-press-report.ts` reads:
 *
 * - `head.json`, written by `acceptance/inbox-open-press.sh`: the commit, the runner and the node
 *   it ran on (`RunHead`);
 * - `run.json`, written by the spec: the mode, the seed, the cases, the browser and the node's and
 *   the run's own disk and processor pressure at each end of the timed presses (`RunShape`);
 * - `seed.json`: the seed (`PressSeed`), as `inbox-open-press-seed.ts` wrote it, with its sizing
 *   figures and their provenance, and the reply IDs of each answered ask, and of each row whose
 *   known thread figure names no members, as the API read them once seeded (`RecordedSeed`);
 * - `rum.json`: every custom RUM action the proxy's receiver took, as the SDK sent it
 *   (`RumActionEvent`);
 * - `<layout>/<kind>/<sequence>-<index>.json`, one per press (`PressRecord`), with a screenshot
 *   `<sequence>-<index>.png` beside a press that reached the bound, and in profile mode its
 *   `.cpuprofile` and `.trace.json`.
 *
 * It also holds the judgement of a thread as the page drew it (an answered ask, a comment thread,
 * an issue-message conversation or an Agent conversation), which the report makes at each press's
 * mark and `inbox-ask-view-moves.multiprocess.e2e.ts` makes at the mark and at every frame of a
 * move: `drawnThread` reads it in the page, and `threadViewProblems` holds it to the thread the
 * page's own read answered, laid out by the base's fold rule (`baseLayout`).
 */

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

/** Each layout of the Inbox the Verification names: the reading column beside the list from 1280
 *  px, the reading view below it, and the phone's own view below 768 px. */
export const LAYOUTS = {
  desktop: { height: 900, width: 1440 },
  intermediate: { height: 768, width: 1024 },
  phone: { height: 844, width: 390 },
} as const;
export type Layout = keyof typeof LAYOUTS;
export const LAYOUT_NAMES = Object.keys(LAYOUTS) as Layout[];

/** `first`: one press in a fresh context once the list settled; `repeated`: presses one after
 *  another in one context, with the cache the earlier presses left. */
export const SEQUENCES = ["first", "repeated"] as const;
export type Sequence = (typeof SEQUENCES)[number];

/**
 * Where the result of a press of `id` stands in the reading column, for the seed's rows, the
 * probes' reads and the snapshots. It is the selector the application's watcher reads the result
 * by (`inboxOpenResultSelector`, whose module pulls the product, so its text stands here and a
 * unit test holds the two equal), with the parts of the same words `main` draws outside it: for
 * a thread, an Agent thread's line of an ended session (`pressEndedLineClause`); for an ask, its
 * decision block (`pressBlockClause`), by the block's id `block` where the seed knows it, a
 * phone's request state (`pressRequestStateClause`), its thread (`pressAskThreadClause`) and a
 * settled card's Referenced by (`pressReferencedByClause`). An ID is a UUID or a seed's block id,
 * with a prefix or none, so it needs no escape inside quotes.
 */
export function pressResultSelector(id: string, target: "thread" | "ask", block?: string): string {
  if (target === "thread") {
    return `#inbox-pane :is([data-inbox-thread="${id}"], [data-inbox-thread-ended="${id}"]), ${pressEndedLineClause(id)}`;
  }
  const approval = `[data-inbox-approval-question="${id}"]`;
  return `#inbox-pane :is([data-ask-card="${id}"], [data-ask-record="${id}"], [data-inbox-ask-references="${id}"], [data-inbox-ask-thread="${id}"], ${approval}, [data-inbox-request-state="${id}"], [data-inbox-decision="${id}"]), #inbox-pane:has(${approval}) > header, ${pressBlockClause(id, block)}, ${pressRequestStateClause(id)}, ${pressAskThreadClause(id)}, ${pressReferencedByClause(id)}`;
}

/**
 * The decision block of the ask `id`, where `main` draws its question, in the block's own
 * content beside the card, and marks the block with nothing of the Inbox's. By its id `block`,
 * which `main`'s node view stamps on the block (`data-dispatch-ask-block`) before the block is put
 * in, so the question is part of the result from its insertion; with no id, the block that holds
 * the card, which is part of it only once the card comes. While the pane holds the candidate's
 * own result (`data-inbox-decision`, its early form or its placed block), the block by its id is
 * not, so the candidate's result is the application's.
 */
export function pressBlockClause(id: string, block?: string): string {
  return block === undefined
    ? `#inbox-pane [data-proof-block-type="ask"]:has([data-ask-card="${id}"], [data-ask-record="${id}"])`
    : `#inbox-pane:not(:has([data-inbox-decision="${id}"])) [data-dispatch-ask-block="${block}"]`;
}

/**
 * The line under the replies of the approval request `id` where `main` draws the request's state
 * on a phone, which it marks with nothing of the Inbox's: the first block of the box under the
 * replies (`data-approval-held`), holding the document's chip or the pill naming what waits. Only
 * while the pane holds that request's question and no candidate line of its state
 * (`data-inbox-request-state`), so the candidate's result is the application's.
 */
export function pressRequestStateClause(id: string): string {
  const line = `#inbox-pane:has([data-inbox-approval-question="${id}"]):not(:has([data-inbox-request-state="${id}"])) [data-approval-held] > div > div:first-child`;
  return `${line}:has(> [data-request-awaits]), ${line}:has(> div > button[aria-haspopup="dialog"])`;
}

/**
 * The thread of the ask `id` where `main` draws it, which it marks with nothing of the Inbox's:
 * `AskThread`'s section, by its test id, which holds the replies and the reply box, beside a
 * settled card's record or under an approval's question. Only while the pane holds no candidate
 * thread of the ask (`data-inbox-ask-thread`), so the candidate's result is the application's.
 */
export function pressAskThreadClause(id: string): string {
  return `#inbox-pane:not(:has([data-inbox-ask-thread="${id}"])) [data-testid="thread-${id}"]`;
}

/**
 * A settled card's Referenced by where `main` draws it, which it marks with nothing of the
 * Inbox's: the block after the card's record that holds the toggle naming its panel, and the panel
 * once open. Only while the pane holds no candidate Referenced by of the ask
 * (`data-inbox-ask-references`), so the candidate's result is the application's.
 */
export function pressReferencedByClause(id: string): string {
  return `#inbox-pane:not(:has([data-inbox-ask-references="${id}"])) [data-ask-record="${id}"] ~ div:has(> button[aria-controls])`;
}

/**
 * The line after the Agent thread `id` where `main` says its session is not in the live list,
 * which it marks with nothing of the Inbox's: the pane shows one result, so the line is the one in
 * the pane that holds the thread. The candidate draws its line in the same place and marks it
 * (`data-inbox-thread-ended`), so there this names the line the application's result holds.
 * Named through the pane rather than as the next sibling of the box around the thread
 * (`QuotableText`'s): happy-dom, which the lab's unit rows run the probe in, misreads a `:has()`
 * followed by a combinator in a later part of a selector list.
 */
export function pressEndedLineClause(id: string): string {
  return `#inbox-pane:has([data-inbox-thread="${id}"]) [data-testid="agent-session-ended"]`;
}

/** The holder kinds the application times in the pane's head (`INBOX_OPEN_HOLDER_KINDS`). */
const PANE_HEAD_PARTS: readonly string[] = ["approval", "chip", "earlier", "request"];

/** The pane's head, which an approval's result takes in, and the parts of it the application
 *  times there: Approve, each requested document's line, the lead document's chip and the
 *  earlier approval's line, by the base's elements, each of which holds the candidate's box. */
export const PANE_HEAD = "#inbox-pane > header";
export const PANE_HEAD_TIMED = INBOX_OPEN_HOLDER_KINDS.filter(({ part }) =>
  PANE_HEAD_PARTS.includes(part)
)
  .map(({ base }) => base)
  .join(", ");

/**
 * Whether the result whose pieces are `results` shows, by `visible`, the page's own visibility
 * rule: whether a piece of it other than the pane's head is visible. The head stands outside the
 * pane's scroller, so it is visible wherever the question is in the page, hidden or scrolled out.
 *
 * Serialized into the page (`RESULT_SHOWN_SCRIPT`), so it names nothing outside its arguments.
 */
function resultShown(
  results: readonly Element[],
  visible: (element: Element) => boolean,
  head: string
): boolean {
  return results.some((result) => !result.matches(head) && visible(result));
}

/** The source text that installs `resultShown` in a page as `window.__resultShown(results,
 *  visible)`, for an init script. */
export const RESULT_SHOWN_SCRIPT = `window.__resultShown = (results, visible) => (${resultShown.toString()})(results, visible, ${JSON.stringify(PANE_HEAD)});`;

/**
 * The replies a thread's shut fold holds, by its label as `EarlierReplies.tsx` draws it
 * (**Show N earlier replies**), or null for any other control: **Show fewer replies**, the
 * Referenced by toggle and every other button that counts something in its label.
 *
 * Serialized into the page (`DRAWN_THREAD_SCRIPT`, `RESULT_COUNTS_SCRIPT`), so it names nothing
 * outside its argument.
 */
function earlierRepliesFolded(label: string): number | null {
  const shut = /^Show (\d+) earlier repl(?:y|ies)$/.exec(label.trim());
  return shut === null ? null : Number(shut[1]);
}

/**
 * What the result whose pieces are `results` holds, each element once: the replies behind its
 * shut earlier-replies folds (`folded` by `earlier`), each turn of a thread it draws (`turns`)
 * and each stand-in for replies still to draw (`standIn`). A piece that another piece contains,
 * as an ask's thread stands inside its open card or a decision's block, adds nothing of its own.
 *
 * Serialized into the page (`RESULT_COUNTS_SCRIPT`), so it names nothing outside its arguments.
 */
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

/** The source text that installs `resultCounts` in a page as `window.__resultCounts(results)`,
 *  for an init script. */
export const RESULT_COUNTS_SCRIPT = `{
  const counts = ${resultCounts.toString()};
  window.__resultCounts = (results) =>
    counts(results, ${JSON.stringify(`[${INBOX_OPEN_LATER_ATTRIBUTE}]`)}, ${earlierRepliesFolded.toString()});
}`;

/**
 * Whether the Inbox open mark the page sent at `at`, by its own clock, with `context`, is the mark
 * of an open pressed at or after `since`, on that clock: its own press, `press_to_mark_ms` back
 * from `at`, stands at `since` or after it, less 2 ms. A harness takes its press's mark by it: an
 * open whose watch took its frame estimate ends there when the next press stops that watch, so the
 * mark of the open before can come after the press, under the pressed row.
 *
 * Serialized into the page (`MARK_PRESSED_SINCE_SCRIPT`), so it names nothing outside its
 * arguments.
 */
export function markPressedSince(
  at: number,
  context: Readonly<Record<string, unknown>>,
  since: number
): boolean {
  const pressToMark = context.press_to_mark_ms;
  return typeof pressToMark === "number" && at - pressToMark >= since - 2;
}

/** The source text that installs `markPressedSince` in a page as `window.__markPressedSince`, for
 *  an init script. */
export const MARK_PRESSED_SINCE_SCRIPT = `window.__markPressedSince = ${markPressedSince.toString()};`;

declare global {
  interface Window {
    /** Installed by `MARK_PRESSED_SINCE_SCRIPT`. */
    __markPressedSince: typeof markPressedSince;
  }
}

export type Mode = "gate" | "profile";
/** `insertion`: the insertion probe (`insertionProbeScript`) watches every press, in either
 *  mode; `off`: the page gets no probe of the recorder but profile mode's. */
export type ProbeSetting = "off" | "insertion";
/** `production`: owners as large as production's largest; `small`: a seed for loop runs, which no
 *  percentile gate is decided on. */
export type SeedSize = "production" | "small";

/** A list as one read answers it: `wire`, its body as it goes on the wire to the browser, gzip
 *  with display trees (`Dispatch-Trees: 1`), the bytes production's request log counts for a
 *  browser read; `decoded`, that body decompressed, the bytes the page parses; `plain`, the body
 *  read with neither display trees nor gzip, the bytes the request log counted for a browser read
 *  before display trees and counts for a client that takes neither; `items`, the comments or
 *  messages it holds; and `roots`, the threads it holds. */
export interface ListSize {
  readonly wire: number;
  readonly decoded: number;
  readonly plain: number;
  readonly items: number;
  readonly roots: number;
}

/** A unit a sizing figure counts in: one of a list's (`ListSize`), a thread's replies, or a
 *  generated document's sections or text bytes. */
export type SizingUnit = keyof ListSize | "replies" | "sections" | "text";

/** How sure a figure is: `measured`, a logged value or a whole read of the route; `reconstructed`,
 *  today's data cut back to an earlier time; `lower bound`, reads that cover only part of what
 *  exists; `unknown`, no figure, with the reason. */
export const SIZING_LABELS = ["measured", "reconstructed", "lower bound", "unknown"] as const;
export type SizingLabel = (typeof SIZING_LABELS)[number];

/** The only reads a sizing figure may come from, each read-only and with the reader's own
 *  access: no other identity and no person's grant. */
export const SIZING_READS = {
  "request log": "the deployment's request log, read with the implementer's own grant",
  "Dispatch read": "a GET of a Dispatch route with the reading session's own Dispatch credential",
} as const;
export type SizingRead = keyof typeof SIZING_READS;

/** The read a figure came from: which permitted read (`SIZING_READS`), what it read (the log's
 *  query or the route's method and path template, never a production identifier), with whose
 *  access (`own`, the reader's own), the unit it measured, and how it ended. */
export interface SizingSource {
  readonly read: SizingRead;
  readonly request: string;
  readonly credential: "own";
  readonly unit: SizingUnit;
  readonly ended: "complete" | "refused" | "partial";
}

/** One production figure the production seed is held to, with its provenance: its label, its
 *  value (none where unknown, with the reason), its source, the Dispatch comment that records it
 *  (`record`), when the figure stood, the body's encoding and display trees, the read's scope and
 *  the figure's limits. A figure still to be measured has no source and no provenance, so it
 *  holds coverage until it is. The judge reads each field of a stored figure as possibly
 *  missing. */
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

/** What one list grows to: in each unit it names, at least production's figure, where the figure
 *  is known. */
export type ListTarget = Partial<Record<keyof ListSize, SizingFigure>>;

/** How many conversations alice's read of hers with the session keeps whatever their read state
 *  (`listAgentMessages`): the newest by activity. An older one stands in the read only while it
 *  holds a reply she has not read. */
export const AGENT_READ_WINDOW = 50;

/** How near each end of a generated document one of its anchored threads stands, in sections. */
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
/** The kinds whose base completes an open, so the thread comparison holds the candidate to it:
 *  every kind but a retired question, whose open the base never completes. */
export const PARITY_KINDS = PRESS_KINDS.filter(
  (kind): kind is Exclude<PressKind, "retired-decision"> => kind !== "retired-decision"
);

/** Whether a kind's result is a comment thread, whose comment reads must hold no other thread's
 *  comments. */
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

/** Whether a kind's row opens an ask, whose result draws the ask's question, its options and its
 *  thread from `GET /api/v1/asks/{id}`. */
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

/** The ask a row of `kind` opens: the row's ID, less the `reply:` of an answered ask's or a
 *  decision's Reply row; null for a kind whose row opens no ask. */
export function askOfRow(kind: PressKind, row: string): string | null {
  return ASK_KINDS[kind] ? row.replace(/^reply:/, "") : null;
}

/** The kinds whose history is one thread, each held to a figure of production's longest such
 *  thread in replies: the long issue comment thread and agent conversation, the answered ask's
 *  thread, and the kinds production gave no figure for until one is measured. A comment kind on a
 *  document, or on the issue's spec, is held to its owner's list. */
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

/** The kinds whose longest thread production gives a figure for on the wire as well, which the
 *  seed's second row of the kind is held to in its ask's read. */
export const WIRE_FIGURE_KINDS = [
  "approval",
  "decision",
  "decision-reply",
] as const satisfies readonly ThreadFigureKind[];

/** One pressable row: its Inbox row id and the selector its drawn result matches in the pane. */
export interface PressRow {
  readonly row: string;
  readonly drawn: string;
}

export interface PressSeed {
  readonly size: SeedSize;
  readonly issue: string;
  readonly documentId: string;
  /** The decoy row the page opens at. */
  readonly decoy: PressRow;
  readonly rows: Readonly<Record<PressKind, readonly [PressRow, PressRow]>>;
  /** For each row whose result is a thread (the decoy's included): the ID of every comment or
   *  message the thread holds, its root first, each as its result's `data-inbox-thread-turn`; for
   *  a decision-reply row, its ask's replies, which have no root. */
  readonly members: Readonly<Record<string, readonly string[]>>;
  /** Each list the seed grew, as it measured it once grown, beside the figures it grew it to. */
  readonly lists: Readonly<
    Record<
      "issueComments" | "documentComments" | "messages" | "agents" | "ask",
      { readonly size: ListSize; readonly target: ListTarget }
    >
  >;
  /** For each kind of `THREAD_FIGURE_KINDS`: the row whose thread its figure counts, the kind's
   *  second, beside the figure in replies (none in a small seed). The report counts that row's
   *  replies from `members`, or, for an ask's row with none, from the ask's replies `seed.json`
   *  holds (`askThreads`). Where production's longest such thread has a figure in wire bytes too,
   *  `wire` holds it beside the bytes of the row's own read on the wire, as the seed measured it. */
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
  /** The sections each generated document holds and the bytes of each one's text as the seed
   *  wrote it, beside production's largest spec and decision document in sections and in text
   *  bytes (none in a small seed); the retired decisions' document is a decision document. */
  readonly documents: {
    readonly sections: number;
    readonly text: Readonly<Record<"spec" | "decisions" | "retiredDecisions", number>>;
    readonly figures: Readonly<
      Partial<Record<"spec" | "decisions" | "specText" | "decisionsText", SizingFigure>>
    >;
  };
  /** The section, counted from 0, that each anchored row's thread is anchored in, by document. */
  readonly anchors: Readonly<Record<"spec" | "projectDocument", Readonly<Record<string, number>>>>;
  /** Alice's read of her conversations with the session as `lists.agents` measured it: how many
   *  of its roots come before her older unread conversation, the second agent row, in its
   *  activity order (null where it holds none), and whether that is `AGENT_READ_WINDOW` or more,
   *  which puts that conversation outside the newest the read keeps whatever their read state. */
  readonly agentWindow: {
    readonly newerRoots: number | null;
    readonly olderOutsideNewest: boolean;
  };
}

/** The presses of each sequence of a case that the Verification's `c-open` counts. */
export const REQUIRED_PRESSES = 20;
/** The 90th percentile each sequence of a case must not pass. */
export const GATE_P90_MS = 200;
/** The page's own bound: a press with no draw by then is marked over the bound. */
export const BOUND_MS = PRESS_LIMIT_MS;

export interface RunHead {
  readonly commit: string;
  readonly runnerClass: string | null;
  readonly image: string | null;
  readonly gvisor: boolean;
  readonly cpus: number;
  /** The Kubernetes node the run's pod ran on, where the script could read it; absent from a run
   *  recorded before the script read it. */
  readonly node?: string | null;
  /** The run's pod (its host name), which the remote-test runner's log places on a node. */
  readonly pod?: string | null;
}

export interface RunShape {
  readonly mode: Mode;
  /** Absent from a run recorded before the insertion probe, which ran none. */
  readonly probe?: ProbeSetting;
  readonly seed: SeedSize;
  readonly samples: number;
  readonly kinds: readonly PressKind[];
  readonly layouts: readonly Layout[];
  readonly chromium: string;
  /** Whether the page's browser reports Element Timing (`PerformanceObserver.supportedEntryTypes`). */
  readonly elementTiming: boolean;
  readonly viewports: Readonly<Partial<Record<Layout, { width: number; height: number }>>>;
  readonly processes: number;
  readonly workers: number;
  readonly startedAt: string;
  readonly endedAt: string;
  /** The pressure read just before the first timed press and just after the last; absent from a
   *  run recorded before the spec read it. */
  readonly pressure?: { readonly start: PressureReading; readonly end: PressureReading };
}

/** One line of a pressure stall file: the share of wall time, in percent, over the last 10, 60
 *  and 300 s in which some task (`some`) or every non-idle task (`full`) waited on the resource,
 *  and the whole of that waiting since the count began, in microseconds. */
export interface PressureLine {
  readonly avg10: number;
  readonly avg60: number;
  readonly avg300: number;
  readonly total: number;
}

/** A pressure stall file: its `some` line, and its `full` line where the kernel writes one. */
export interface PressureFile {
  readonly some: PressureLine;
  readonly full: PressureLine | null;
}

/** The node's disk and processor pressure (`/proc/pressure`), which every pod on the node adds
 *  to, and the run's own container's (its cgroup's), at one moment; each null where this host
 *  keeps no such file. */
export interface PressureReading {
  readonly at: string;
  readonly node: { readonly io: PressureFile | null; readonly cpu: PressureFile | null };
  readonly cgroup: { readonly io: PressureFile | null; readonly cpu: PressureFile | null };
}

/** `text` of a pressure stall file as its lines, or null where it holds no `some` line. */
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

/** The pressure this process's host and cgroup report now. */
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

/** A custom action as the RUM SDK sent it to the proxy's receiver: the SDK's own event, of which
 *  these are the fields the report reads. */
export interface RumActionEvent {
  readonly type: "action";
  /** The SDK's epoch milliseconds of the action. */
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

/** An `/api/` read or write the page made, from its Resource Timing (page clock). */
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

/** A body read error is evidence that the required comment proof was unavailable. */
export interface ResponseEntry {
  readonly url: string;
  readonly method: string;
  readonly status: number;
  readonly timingId: string | null;
  readonly commentIds?: readonly string[];
  readonly bodyError?: string;
}

/** What the selected result showed, read once: at the page's mark, and in profile mode at every
 *  frame of the press. */
export interface ResultSnapshot {
  /** Page clock. */
  readonly at: number;
  /** Whether a piece of the result other than the pane's head is visible in the pane's view, as
   *  the page's own mark reads visibility (`resultShown`). */
  readonly visible: boolean;
  /** The `data-inbox-thread-turn` of each turn the result draws, in order. */
  readonly turns: readonly string[];
  /** The replies the result holds behind its fold, by the fold's own count; 0 with no fold. */
  readonly folded: number;
  /** Only collected after the application's mark computation, never in the profile probe. */
  readonly thread?: ThreadView | null;
  readonly standIns?: number;
  /** At the page's mark alone (`MARK_END_SCRIPT`): every element entry Chromium reported since
   *  the page's navigation whose element was, at the mark, still in the page under the entry's
   *  identifier, in view and demanded (the shared rules), and was painted in view. Absent from a
   *  record made before the page kept them. */
  readonly ending?: readonly MarkEndEntry[];
  /** At the page's mark alone (`MARK_HOLDERS_SCRIPT`): every element in view and demanded there
   *  (the shared rules), painted or not, that carried an Inbox open's identifier of the newest
   *  generation in the page, wherever it stood, or stood in the result and a holder kind's
   *  candidate selector names, tagged or not. Absent from a record made before the page kept them. */
  readonly holders?: readonly HolderAtMark[];
  /** At the page's mark alone: every post of the result (a thread's turn or an ask's reply) in view
   *  there. Absent from a record made before the page kept them. */
  readonly posts?: readonly PostAtMark[];
}

/** One element the page kept at its mark (`ResultSnapshot.holders`): the part of
 *  `INBOX_OPEN_HOLDER_KINDS` whose candidate selector names it (null where none does), its tag, all
 *  its words, uncut; for an element carrying an Inbox open's identifier, whether it held those same
 *  words when it, or an element around it, last went into the page (null for any other, whose
 *  paint nothing times); the post it stands in (the turn's or the reply's ID; null outside every
 *  post); and whether it stands in an ask's question (`[data-ask-question]`). */
export interface HolderAtMark {
  readonly part: string | null;
  readonly tag: string;
  readonly words: string;
  readonly whole: boolean | null;
  readonly post: string | null;
  readonly question: boolean;
}

/** A post of the result in view at the page's mark (`ResultSnapshot.posts`): its ID, and how many
 *  elements in it are shown, demanded and hold its body's words or its deleted line: none where
 *  the post held its byline alone. */
export interface PostAtMark {
  readonly id: string;
  readonly body: number;
}

/** One element entry the page kept at its mark: its identifier and paint time (page clock), its
 *  element's tag and first words, the part of `INBOX_OPEN_HOLDER_KINDS` whose candidate selector
 *  names the element (null where none does, as for a header, which the application never times),
 *  and whether the element stands in a header. */
export interface MarkEndEntry {
  readonly identifier: string;
  readonly renderTime: number;
  readonly tag: string;
  readonly words: string;
  readonly holder: string | null;
  readonly header: boolean;
}

/** The selection generation of an Inbox open's identifier (`inboxOpenPrefix`), NaN for any other
 *  identifier. */
export function openGeneration(identifier: string): number {
  return isInboxOpenIdentifier(identifier) ? Number(identifier.split(":")[1]) : Number.NaN;
}

/**
 * Installs `window.__markEnd()` in `page`, which the recorder calls at each of the page's marks.
 * From the page's navigation it observes every element entry and keeps it, since element entries
 * are not on the timeline and their buffer holds 150, fewer than a repeated sequence's opens
 * paint; at a mark it gives each kept entry whose element is still in the page under that
 * identifier, in view and demanded by the shared rules (`shown`, `demanded`) and painted in view,
 * with the holder kind `holders` names (the candidate's selectors) and whether it stands in a
 * header, wherever in the page it stands: an element carrying the open's identifier outside the
 * result would end the open as surely. It drops the entries of elements no longer in the page.
 * It reads the page alone, so it adds no eligibility and no paint entry. Serialized into the
 * page, so it names nothing outside itself and its arguments.
 */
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
      // The ending element's own attribute at this instant is what the mark is judged on.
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

/** The source text that installs `window.__markEnd` (`installMarkEnd`) with the candidate's holder
 *  selectors and the shared in-view and demand rules, for an init script, which runs before the
 *  page's own scripts. */
export const MARK_END_SCRIPT = `(${installMarkEnd.toString()})(window, ${JSON.stringify(
  INBOX_OPEN_HOLDER_KINDS.map(({ candidate, part }) => ({ part, selector: candidate }))
)}, ${inboxOpenInView.toString()}, ${inboxOpenDemanded.toString()});`;

/** What stands for a post of a result: a thread's turn, or an ask's reply in an Inbox scope. */
const POST_SELECTOR = "[data-inbox-thread-turn], [data-inbox-ask-reply]";

/**
 * Installs `window.__markHolders(target)` in `page`, which the recorder calls at each of the
 * page's marks. From the page's navigation it keeps, for every element carrying an `elementtiming`
 * as it or an element around it goes into the page, all its words then, as
 * `inbox-open-completion-page.ts` keeps them. At a mark it gives every element in view and
 * demanded by the shared rules (`shown`, `demanded`), painted or not, that carries an Inbox open's
 * identifier of the newest generation in the page, wherever it stands, or stands in the result
 * `target` names and a holder kind's candidate selector (`holders`) names, tagged or not: with the
 * part `holders` names it by, all its words, whether it held the same words when it last went into
 * the page where it carries an Inbox open's identifier, the post it stands in (`post`, a
 * `POST_SELECTOR`), and whether it stands in an ask's question. It gives as well each post of the
 * result in view, with how many elements in it that are shown and demanded hold its body's words
 * or its deleted line (the `markdown` and `deletion` holder kinds). It reads the page alone.
 * Serialized into the page, so it names nothing outside itself and its arguments.
 */
function installMarkHolders(
  page: Window & typeof globalThis,
  holders: readonly { readonly part: string; readonly selector: string }[],
  shown: (element: Element) => boolean,
  demanded: (element: Element) => boolean,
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
      posts: [...posts]
        .filter((each) => shown(each))
        .map((each) => ({
          body: [...each.querySelectorAll(body)].filter((held) => shown(held) && demanded(held))
            .length,
          id: postOf(each) ?? "",
        })),
    };
  };
  Object.assign(page, { __markHolders: markHolders });
}

/** The source text that installs `window.__markHolders` (`installMarkHolders`) with the candidate's
 *  holder selectors, the shared in-view and demand rules and what stands for a post, for an init
 *  script, which runs before the page's own scripts. */
export const MARK_HOLDERS_SCRIPT = `(${installMarkHolders.toString()})(window, ${JSON.stringify(
  INBOX_OPEN_HOLDER_KINDS.map(({ candidate, part }) => ({ part, selector: candidate }))
)}, ${inboxOpenInView.toString()}, ${inboxOpenDemanded.toString()}, ${JSON.stringify(POST_SELECTOR)});`;

/** What the pane showed at the bound, for a press with no measured mark. A record from before the
 *  bound kept its card evidence has neither `card` nor `cardInView`. */
export interface BoundEvidence {
  readonly matches: readonly {
    readonly box: { top: number; bottom: number; height: number } | null;
    readonly hiddenBy: string | null;
    readonly visible: boolean;
    /** Whether this piece of the result is the ask's card itself (`[data-ask-card]`,
     *  `[data-ask-record]`). */
    readonly card?: boolean;
  }[];
  readonly scroller: { top: number; bottom: number; height: number } | null;
  readonly scrollTop: number | null;
  readonly paneText: string | null;
  /** The ask whose card stands in the scroller's view at the bound, where one does. */
  readonly cardInView?: string | null;
}

/** The Element Timing probe of profile mode: the result's first visible frame, the task after the
 *  frame after it, and the first element paint it saw, each on the page clock. */
export interface ProbeRecord {
  readonly found: number | null;
  readonly painted: number | null;
  readonly native: number | null;
  readonly timeline: readonly ResultSnapshot[];
  /** Each `/api/` JSON body the page read in the press, with when its read and its parse ended
   *  (page clock): the page's `Response.prototype.json` is wrapped to measure them. The
   *  dashboard's client reads each body through a Response of its own, whose URL is empty. */
  readonly jsonReads: readonly {
    readonly url: string;
    readonly start: number;
    readonly read: number;
    readonly parsed: number;
    readonly chars: number;
  }[];
  /** Every element entry Chromium reported in the press: the application's own `inbox-open:`
   *  identifiers and the probe's, each with its element's tag. */
  readonly entries?: readonly {
    readonly identifier: string;
    readonly renderTime: number;
    readonly tag: string | null;
    /** Whether the entry's element is still in the page when the probe stops, and still carries
     *  the entry's identifier: an entry of a replaced or retagged element completes nothing. */
    readonly connected?: boolean;
    readonly current?: boolean;
  }[];
  /** What the application offered Element Timing once the probe stopped: each body boundary of
   *  the result (`data-inbox-open-body`) with its `inbox-open:` witnesses. */
  readonly bodies?: readonly {
    readonly tag: string;
    readonly attributes: string;
    readonly parent: string | null;
    readonly closed: boolean;
    readonly visible: boolean;
    readonly pending: boolean;
    readonly text: string;
    /** Up to five of the body's text nodes, each with the tag and display of its nearest block. */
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
  /** Page clock of the frame drawn outside the result. */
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
  /** `pointer`: a click on the row's age; `keys`: the keys pressed, `j` and `k` steps and an `Enter`
   *  that opens the focused row. */
  readonly input:
    | { readonly kind: "pointer" }
    | { readonly kind: "keys"; readonly keys: readonly string[] };
  readonly userAgent: string;
  /** The context's RUM session, as the SDK names it. */
  readonly session: string | null;
  /** Epoch milliseconds just before the input. */
  readonly clickedAt: number;
  /** Page clock of the input event that started the open: the click's `pointerdown`, or the last
   *  key's `keydown`. */
  readonly inputAt: number | null;
  /** The page's own `dispatch.inbox.open` mark of this press, as the page made it: its page-clock
   *  time and context. */
  readonly mark: {
    readonly at: number;
    readonly context: Readonly<Record<string, unknown>>;
  } | null;
  /** The page's other marks from the end of the previous press to the end of this one: opens of
   *  other rows, as the driver's move off the row before the press or a row the press's keys passed. */
  readonly passedMarks: readonly {
    readonly at: number;
    readonly context: Readonly<Record<string, unknown>>;
  }[];
  /** Each change of the page's visibility (`document.visibilityState`) from the end of the
   *  previous press to the end of this one; absent from a record made before the page kept them. */
  readonly visibility?: readonly { readonly at: number; readonly state: string }[];
  /** The row selected once the press was done. */
  readonly landed: string | null;
  readonly atMark: ResultSnapshot | null;
  /** `/api/` resources from the end of the previous press (or the page's start) to the input. */
  readonly prePress: readonly ResourceEntry[];
  /** `/api/` resources from the input to the end of the press. */
  readonly resources: readonly ResourceEntry[];
  readonly longTasks: readonly { readonly startTime: number; readonly duration: number }[];
  /** Every `/api/` response from the end of the previous press to the end of this one. */
  readonly responses: readonly ResponseEntry[];
  /** Page clock when the driver stopped waiting for the press. */
  readonly endedAt: number;
  readonly atBound: BoundEvidence | null;
  readonly probe: ProbeRecord | null;
  /** The insertion probe's record of the press, in a run whose probe setting is `insertion`. */
  readonly insertionProbe?: InsertionProbeRecord | null;
  /** The read-only record of the press's result (`LAYOUT_MOVE_SCRIPT`), which every run keeps;
   *  absent from a record made before the recorder kept it. */
  readonly layoutMoves?: LayoutMoveRecord | null;
  /** Only after a mark that is not the result's own paint: the element entries the page received
   *  in the 3 s after the driver drew one frame outside the result. It says whether the result's
   *  paint was reported late or never; it decides nothing. */
  readonly afterEstimate?: AfterEstimate | null;
  /** The selected thread's own GET; the wire name also reads older answered-ask captures. */
  readonly askRead?: AskThreadSeen | null;
  readonly threadRow?: ThreadRowSeen | null;
}

/** The output path of a press record, under the run's directory. */
export function pressPath(layout: Layout, kind: PressKind, sequence: Sequence, index: number) {
  return `${layout}/${kind}/${sequence}-${index}`;
}

/** Playwright fetches JSON bytes through Chromium; retain the call rather than starting its Promise. */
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

/** Reads and decodes a wire body retained by `round-robin-proxy.ts`, rejecting on any loss or
 *  truncation so unavailable comment membership proof fails closed. */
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

/** The seed as `seed.json` holds it: beside the seed, the reply IDs of each answered ask's row,
 *  and of each row of a known thread figure (`PressSeed.threads`) that names no members, as
 *  `GET /api/v1/asks/{id}` answered them once the seed was written, oldest first; and `texts`, the
 *  words of each block (`blockWords`) of each post of each pressed row's thread, by the post's ID,
 *  and of each pressed ask's question with each of its options' labels, by the ask's ID, as the
 *  reader's reads with display trees answered them once the seed was written. A seed recorded
 *  before it kept its texts has none. */
export type RecordedSeed = PressSeed & {
  readonly askThreads: Readonly<Record<string, readonly string[]>>;
  readonly texts: Readonly<Record<string, readonly string[]>>;
};

// --- the insertion probe -----------------------------------------------------------------------

/** What starts every identifier the insertion probe writes. No Inbox open's identifier starts so
 *  (`isInboxOpenIdentifier`), so the application's own watcher never takes a probe's tag. */
const INSERTION_PROBE_IDENTIFIER = "inbox-open-probe:";

/** The prefix of the identifiers the insertion probe writes in one press: that press's own, so an
 *  element an earlier press tagged reads as another selection's. */
export function insertionProbePrefix(
  layout: Layout,
  kind: PressKind,
  sequence: Sequence,
  index: number
): string {
  return `${INSERTION_PROBE_IDENTIFIER}${pressPath(layout, kind, sequence, index)}:`;
}

/** An element entry of an element inside the result, as the probe took it (page clock). The
 *  probe names each element it records by a number of its own. */
interface InsertionProbeEntry {
  readonly element: number;
  readonly identifier: string;
  readonly renderTime: number;
  /** When the entry's frame began its paint, where the browser says. */
  readonly paintTime?: number;
  readonly intersectionRect: { readonly width: number; readonly height: number };
}

/** The view of a press's result at one moment (page clock): each element of the result that
 *  carried an `elementtiming` then and was in view (`inboxOpenInView`) and demanded
 *  (`inboxOpenDemanded`), with that identifier, its tag and its first words. */
interface InsertionProbeView {
  readonly moment: number;
  readonly inView: readonly {
    readonly element: number;
    readonly identifier: string;
    readonly name: string;
  }[];
}

/** The insertion probe's record of one press. */
export interface InsertionProbeRecord {
  /** The prefix of every identifier the probe wrote in the press (`insertionProbePrefix`). */
  readonly prefix: string;
  /** How many elements the probe tagged, by each part of `INBOX_OPEN_HOLDER_KINDS` that names
   *  one. */
  readonly tagged: Readonly<Record<string, number>>;
  /** Each time an element a view or an entry names was put into the page, itself or inside an
   *  element put in (page clock). */
  readonly insertions: readonly { readonly element: number; readonly at: number }[];
  readonly entries: readonly InsertionProbeEntry[];
  /** The view at the page's mark; null where the page made no mark of the press. */
  readonly decision: InsertionProbeView | null;
  /** On the candidate, whose estimate is sent after its decision moment (`probeDecisionMoment`):
   *  the view at the press's arming, then at the start of each frame (its animation-frame time)
   *  whose view differed from the last kept. The base sends its mark at its decision moment, so
   *  its page keeps none. */
  readonly frames?: readonly InsertionProbeView[];
  /** What the probe saw of the result's elements painted out of view (`watchMoves`); absent from a
   *  record made before the probe kept it. */
  readonly moves?: MovesSeen;
}

/** What `watchMoves` saw of a press's elements Chromium painted out of view (page clock): the
 *  time of each animation frame from the first such paint on (`frameSamples`), each entering
 *  transition of such an element that showed it as recorded (`entered`), and each one it set
 *  aside because something that could move the layout came between the record and its reading
 *  (`unsettled`), which says neither that the element showed nor that it did not. A record made
 *  before the watch kept `unsettled` lacks it. */
export interface MovesSeen {
  readonly frameSamples: readonly number[];
  readonly entered: readonly { readonly element: number; readonly at: number }[];
  readonly unsettled?: readonly { readonly element: number; readonly at: number }[];
}

/** The read-only record of one press's result (`LAYOUT_MOVE_SCRIPT`): every element entry of an
 *  element inside the result, each time an element an entry names, or an element around it, was
 *  put into the page since the press, and what `watchMoves` saw. It writes nothing to the page,
 *  so every run keeps it, the candidate's gates included. */
export type LayoutMoveRecord = MovesSeen & {
  readonly entries: readonly InsertionProbeEntry[];
  readonly insertions: readonly { readonly element: number; readonly at: number }[];
};

/** The read-only recorder's handle in a page, `window.__layoutMoveRecord`. */
export interface LayoutMoveRecorder {
  /** Starts the record of one press of the result `target` names, and stops an earlier press's. */
  arm(target: string): void;
  /** Stops the press's record and gives it; null where no press is armed. */
  stop(): LayoutMoveRecord | null;
}

/** A watch of the elements a record names as painted out of view (`paintedOut`), and what it saw
 *  once stopped. */
export interface MoveWatch {
  paintedOut(element: Element, number: number): void;
  stop(): MovesSeen;
}

/**
 * Watches, read only, the elements `paintedOut` names: those Chromium painted out of view. As the
 * application's watch does, one `IntersectionObserver` observes each from the arrival of that
 * paint's entry, and keeps each entering transition: a record that shows the element (it
 * intersects with some area) after one of it that did not, its first record never counting, since
 * it may have come into view before it was observed. A record counts only where the element showed
 * in the frame the record was made in: read as the record arrives, its box stands where the record
 * found it and it is in view by `liesInView`, the shared rule; its box can reach into the view while
 * its words lie outside it. Where something that could move the layout came since the record (a
 * mutation anywhere in the page, a scroll of a scroller around it, the page's own included, or a
 * resize of the window), the reading says nothing of that frame, and the record is set aside as
 * unsettled: the application's watch reads fewer changes, so it may have counted it. While one is
 * observed it takes the time of every animation frame (`performance.now()` in the frame's
 * callback, which runs before the frame's layout and paint), so the end rule places a move in its
 * frame (`frameSampledAt`). Serialized into a page with the scripts that call it, so it names
 * nothing outside itself and its arguments.
 */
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

/** The insertion probe's handle in a page, `window.__insertionProbe`. */
export interface InsertionProbe {
  /** Starts the probe of one press of the result `target` names, tagging with `prefix`, and stops
   *  an earlier press's. */
  arm(target: string, prefix: string): void;
  /** Reads the view at the page's mark, made at `moment`. */
  decide(moment: number): void;
  /** Stops the press's probe and gives its record with the decision made at `moment`; null where
   *  no press is armed. */
  stop(moment: number | null): InsertionProbeRecord | null;
}

/** The build a run times: the candidate, which carries the application's tags (or, in the
 *  eligibility control, the same markup without them), or the frozen base, `main`. */
export type BuildSide = "candidate" | "base";

/**
 * Installs the insertion probe in `page` as `__insertionProbe`. Serialized into the page, so it
 * names nothing outside itself and its arguments: `kinds`, the shared holder list, `side`, the
 * build the page runs, `shown` and `demanded`, the shared in-view and demand rules, `head` and
 * `headTimed`, the pane's head and the parts of it the application times (`PANE_HEAD`,
 * `PANE_HEAD_TIMED`), `changes`, what changes those rules' answers (`VIEW_CHANGES`), and `moves`,
 * the read-only watch of what the page's layout moves into view (`watchMoves`).
 *
 * Its `MutationObserver` runs in the microtask after each insertion, before the frame that first
 * paints what was put in, and gives each element inside the result that a kind names on `side`'s
 * build and that carries no `elementtiming` the press's identifier, so Chromium reports that first
 * paint and another tag is never displaced. Each kind's other build's selector names elements this
 * build does not time (`main`'s Send button holds its words; the candidate's holds a text box that
 * does), so it is not read. In the pane's head it tags only the parts the application times there
 * and what they hold, whether or not the head is part of the result yet. It notes when each tagged
 * element inside the result was put in, observes element paints, watches each element painted
 * out of view as it moves into view, and reads the view at each mark of the page and, on the
 * candidate, at its arming and in each frame after a change.
 */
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
      // When each element the list names was put in since the press, inside the result or not,
      // and the pieces of the result already read: those standing at the press, and each read
      // since. A block can become a piece of the result after its words were put in, as `main`'s
      // decision block does once its card comes, where the result names the block by its card
      // alone (`pressBlockClause` with no block id).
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
              // Chromium gives no entry for a paint before the tag, so such an element painted
              // before its block joined the result leaves a missing observation, never an end.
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
            // A view records the page as it stands at the one moment it is read for, so one
            // instant's tag is the answer it means to read.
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
      // The candidate's estimate is sent after its decision moment, so its view then is read from
      // the frame that held that moment. Only a change of the page asks for a frame, as with the
      // application's own watch (`watchFrames`), so an unchanged page gets no frame of the probe's;
      // the base sends its mark at its decision moment and asks for none.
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

/** What changes the answers of the shared in-view and demand rules besides a page's nodes and
 *  words: the attributes that style, hide or tag an element or make it an owner's text box, and a
 *  scroll, a picture's load or failure, and an animation's or a transition's end. */
const VIEW_CHANGES = {
  attributes: ["class", "elementtiming", "hidden", "style", INBOX_OPEN_TEXT_BOX_ATTRIBUTE],
  events: ["scroll", "load", "error", "transitionend", "animationend"],
};

/** The source text that installs the insertion probe in a page of the build `side` runs
 *  (`installInsertionProbe`) with the shared holder list, the shared in-view and demand rules,
 *  the pane's head, what changes those rules' answers and the move watch, for an init script. */
export function insertionProbeScript(side: BuildSide): string {
  return `(${installInsertionProbe.toString()})(window, ${JSON.stringify(INBOX_OPEN_HOLDER_KINDS)}, ${JSON.stringify(side)}, ${inboxOpenInView.toString()}, ${inboxOpenDemanded.toString()}, ${JSON.stringify(PANE_HEAD)}, ${JSON.stringify(PANE_HEAD_TIMED)}, ${JSON.stringify(VIEW_CHANGES)}, ${watchMoves.toString()});`;
}

/**
 * Installs the read-only press record in `page` as `__layoutMoveRecord` (`LayoutMoveRecord`).
 * Serialized into the page, so it names nothing outside itself and its arguments: `shown`, the
 * shared in-view rule, and `moves`, the move watch (`watchMoves`). From its arming at a press
 * until it stops, it observes element paints and keeps each of an element inside the result
 * `target` names, notes when each node was put into the page, and watches each element of the
 * result painted out of view as the page's layout moves it into view. It writes nothing to the
 * page.
 */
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
            // Moving an element puts everything inside it into the page again.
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

/** The source text that installs the read-only press record (`installLayoutMoveRecord`), for an
 *  init script of every run. */
export const LAYOUT_MOVE_SCRIPT = `(${installLayoutMoveRecord.toString()})(window, ${inboxOpenInView.toString()}, ${watchMoves.toString()});`;

/** A press's end by its insertion probe's record: the end the shared end rule gives (page clock)
 *  with the elements it credited, by their probe numbers, or why there is none: the elements in
 *  view at the decision with no valid entry and why, the shared rule's `nothing_in_view` where no
 *  demanded element in view carried an identifier (the probe's in-view set holds only tagged
 *  elements, so words the shared list misses give this too), or `noFreshElement` where each
 *  element in view carried another press's or selection's identifier, or was put in before the
 *  press, as when a repeated press finds its result kept. */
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

/** The moment a press's end rule reads at: where its page mark arrived, except for an estimate the
 *  candidate's application marked, which it sends only after waiting for a native entry, so that
 *  open completed at the estimate, its press's start plus `duration_ms`. `main` writes no
 *  `element_timing` and sends its estimate at completion, so a base mark is read where it arrived. */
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

/** The view the end rule judges at `moment`: the one read at the page's mark where `moment` is
 *  the mark's own or the page kept no frames, else that of the latest frame kept at or before
 *  `moment`, which is the view of the frame that held it. */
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

/** The keys that scroll the scroller they act in, as a reader's scroll keys do. */
export const SCROLL_KEYS: Readonly<Record<string, true>> = {
  " ": true,
  ArrowDown: true,
  ArrowUp: true,
  End: true,
  Home: true,
  PageDown: true,
  PageUp: true,
};

/** The end rule's credit inputs (`inboxOpenEnd`) from what `watchMoves` saw of a press, and from
 *  `readerActs`, the times of the reader's acts the press's record names (page clock): none where
 *  the record kept no moves, so an element painted out of view stays missing. */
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

/** The end rule over the elements in view at the press's decision moment (`probeDecisionMoment`,
 *  `probeViewAt`) that carry this open's application identifier or the press's probe identifier,
 *  on either build, with its credit from what the probe saw move into view and `readerActs`, the
 *  times of the reader's acts the press's record names; null where the page made no mark. */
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
  // The press minted the newest generation the result carries (`openGeneration`). The page names
  // no thread the probe could read, and every scope of the selected result names its one thread.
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
  // The probe records only insertions from its arming at the press on.
  const fresh = inView.some(
    ({ element, identifier }) => ours(identifier) && latestInsertion(element, moment) !== undefined
  );
  if (inView.length > 0 && !fresh) return { noFreshElement: true };
  // The probe keeps entries until it stops, past the decision; an entry painted after the element
  // was put in again past the decision is that later draw's, which the page had not shown.
  const drawn = entries.filter((entry) => {
    const next = entry.element === null ? undefined : nextInsertion(entry.element);
    return next === undefined || (entry.paintTime ?? entry.renderTime) <= next;
  });
  // The end rule takes one prefix: each identifier of this open is read under one of its own.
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

// --- the thread --------------------------------------------------------------------------------

/** Display-tree words, or stored text where the read came with no tree. */
export interface AskReplySeen {
  readonly id: string;
  readonly created_at: string;
  readonly words: string;
}

/** An ask's card is not a turn; comment and message roots must be judged alongside replies. */
export interface AskThreadSeen {
  readonly root?: AskReplySeen;
  readonly replies: readonly AskReplySeen[];
}

/** The reader's Inbox row of a thread as one `GET /api/v1/me/replies` answered it: whether it is
 *  unread, the reader's read mark on it, and the time of its newest reply. */
export interface ThreadRowSeen {
  readonly unread: boolean;
  readonly read_through: string | null;
  readonly reply_at: string | null;
  readonly unread_reply_ids?: readonly string[];
}

/** `index` counts turns outside the normal fold, including a comment or message root. */
interface DrawnReply {
  readonly index: number;
  readonly id: string | null;
  readonly text: string;
  readonly inView: boolean;
}

/** In view means inside both the window and the pane scroller. */
export interface ThreadView {
  /** How many replies it draws outside its fold. */
  readonly drawn: number;
  /** Each drawn reply, or only those in view where the reader read those alone. */
  readonly replies: readonly DrawnReply[];
  /** Each fold control: the count its label names while it is shut (null while it is open), and
   *  whether it is open. */
  readonly folds: readonly { readonly count: number | null; readonly open: boolean }[];
  /** The stand-ins for replies still to draw (`INBOX_OPEN_LATER_ATTRIBUTE`), and those in view. */
  readonly standIns: number;
  readonly standInsInView: number;
  /** The result's Markdown placed in view still waiting to be drawn, by the application's own
   *  in-view rule (`inboxOpenInView`), and its bodies in view drawn as raw Markdown. */
  readonly pendingInView: number;
  readonly rawInView: number;
  /** Whether the view reaches below the last drawn reply, where an undrawn reply would stand. */
  readonly tailInView: boolean;
  /** The pane scroller's offset, and the offset at its end. */
  readonly scrollTop: number | null;
  readonly scrollEnd: number | null;
}

/** A bounded prefix avoids copying full thread bodies into every press record. */
const WORDS_KEPT = 200;

function field(value: unknown, name: string): unknown {
  return value !== null && typeof value === "object"
    ? (value as Record<string, unknown>)[name]
    : undefined;
}

/** The words a display tree renders, in order. */
function treeWords(node: unknown): string {
  if (field(node, "type") === "text") {
    const text = field(node, "text");
    return typeof text === "string" ? text : "";
  }
  const content = field(node, "content");
  return Array.isArray(content) ? content.map(treeWords).join(" ") : "";
}

/** The node types of a display tree that the page draws each as one holder of words: a paragraph, a
 *  heading, a code block, a list item, a table's header or body cell, and front matter. */
const BLOCK_TYPES: Readonly<Record<string, true>> = {
  code_block: true,
  frontmatter: true,
  heading: true,
  list_item: true,
  paragraph: true,
  table_cell: true,
  table_header: true,
};

/** The text of a display tree's node as its element's text reads it: its text runs joined as they
 *  stand, with nothing between them. */
function runText(node: unknown): string {
  if (field(node, "type") === "text") {
    const text = field(node, "text");
    return typeof text === "string" ? text : "";
  }
  const content = field(node, "content");
  return Array.isArray(content) ? content.map(runText).join("") : "";
}

/** The words of each block of a display tree (`BLOCK_TYPES`), with spaces collapsed, as
 *  `MARK_HOLDERS_SCRIPT` reads a holder's words. */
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

/** The display tree of every post a read's body holds, by the post's ID: each object with a string
 *  `id` and a `body_tree`, wherever it stands (a thread's root and replies, a list's comments, a
 *  read of several records' items). It walks into no display tree. */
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

/** `RecordedSeed.texts` of a read with display trees: the words of each block of each post the
 *  read holds (`displayTreesOf`) by the post's ID, and, for an ask's read (`GET
 *  /api/v1/asks/{id}`), those of its question's blocks and each option's label by the ask's ID. */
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

/** The thread an answer of `GET /api/v1/asks/{id}` holds, or null for a body that holds none. */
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

/** The threads an answer of `address` holds: a thread's own read, alice's conversations, or each
 *  member of a read of several records (`GET /api/v1/reference-reads`, whose `items` hold each
 *  read as written, its status and its body), as the page's gathered reads answer an ask before
 *  a press, so a press that finds its thread already read sends no read of its own. */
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

/** The reader's row of the thread `threadId` an answer of `GET /api/v1/me/replies` holds, or null
 *  where it holds none. */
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

/** Serialized into the page, so this reader must name nothing outside itself: the shared in-view
 *  rule comes in as `shown`, and the fold's label rule as `earlier`. */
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
    // A body waiting for its engine stands empty at no size, so it counts where it is placed, as
    // the application's watch holds for it.
    pendingInView: [...result.querySelectorAll("[data-markdown-pending]")].filter((pending) =>
      shown(pending, "placed")
    ).length,
    rawInView: [...result.querySelectorAll("[data-markdown-fallback]")].filter(inView).length,
    replies: replies.flatMap((reply, index) => {
      // The snapshot is of this one instant, the mark or the input, by design.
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

/** The source text that installs `drawnThread` in a page as `window.__drawnThread(result, every)`,
 *  with the shared in-view rule and the fold's label rule, for an init script, which the page runs
 *  before its own scripts. */
export const DRAWN_THREAD_SCRIPT = `{
  const read = ${drawnThread.toString()};
  window.__drawnThread = (result, every) =>
    read(result, every, ${JSON.stringify(`[${INBOX_OPEN_LATER_ATTRIBUTE}]`)}, ${inboxOpenInView.toString()}, ${earlierRepliesFolded.toString()});
}`;

/** A text's letters and digits alone, in lower case: a drawn reply and the read's words of it are
 *  compared so, whatever spaces, marks and punctuation each puts between its words. */
function wordKey(text: string): string {
  return text
    .normalize("NFKC")
    .toLowerCase()
    .replace(/[^\p{L}\p{N}]+/gu, "");
}

/** How many letters and digits of a reply's words name it in what the page drew. */
const KEY_KEPT = 48;

/** Whether a drawn reply's text begins with the words the read holds of `reply`. A reply whose
 *  words hold no letter or digit names nothing, so it matches no drawn text. */
export function drawnIsReply(text: string, reply: AskReplySeen): boolean {
  const opening = wordKey(reply.words).slice(0, KEY_KEPT);
  return opening !== "" && wordKey(text).startsWith(opening);
}

/** How many of the newest replies a thread always keeps out of its fold (`thread-layout.ts`). */
const KEPT_REPLIES = 2;

/** What the base draws of the thread read oldest first, the order of a reader who chose
 *  none: how many replies its fold holds, and the replies it shows, in their order. */
export interface ExpectedThread {
  readonly folded: number;
  readonly shown: readonly AskReplySeen[];
}

/** The base's fold over `replies` for a reader whose row of the thread is `row`, as
 *  `thread-layout.ts` states it: from the oldest on, every reply but the newest two folds, up to
 *  the first reply the reader has not read: one the row's unread reply IDs name, or, where those
 *  IDs are absent, one written after an unread row's read mark. */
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

/** The retained seed IDs keep a truncated or foreign read from becoming its own oracle. */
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

/**
 * Where `view` departs from `expected`, each problem `<what>` or `<what>: <detail>`: a fold other
 * than the base's; a drawn reply whose ID or words are not those of the read's reply at its place;
 * more replies drawn than the read shows; replies left undrawn with no stand-in for them, or with
 * the view reaching below the last drawn reply; and a stand-in, a body waiting on its Markdown or
 * a body drawn as raw Markdown in view.
 */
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

// --- a move over a thread at its open mark -------------------------------------------------------

/** The moves `inbox-ask-view-moves.multiprocess.e2e.ts` makes, each from the mark of a fresh open:
 *  the End key and the PageDown key in the pane, and one wheel turn over it. */
export const VIEW_MOVES = ["End", "PageDown", "wheel"] as const;
export type ViewMove = (typeof VIEW_MOVES)[number];

/** The view-input listeners of `useStagedReplies` (`web/src/features/threads/staged-replies.tsx`),
 *  shared by `AskThread.tsx` and `ThreadBody.tsx`: the negative control drops them so a move can
 *  expose deferred content. */
export const VIEW_FLUSH_LISTENERS = [
  "pointerdown",
  "touchstart",
  "wheel",
  "keydown",
  "scroll",
] as const;

/** What a reader holds besides the view, read before the input and at each frame after it:
 *  whether the focus is still on the element it was on before the input, the row the Inbox shows,
 *  the page's text selection, and the text of the thread's reply box. */
export interface ViewState {
  readonly focusKept: boolean;
  readonly item: string | null;
  readonly selection: string;
  readonly draft: string | null;
}

/** One frame after the input, on the page clock: the thread as it stood (its replies in view
 *  alone) and what the reader held. */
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

/** The watch is on the turn's parent; measuring only the body would omit its head and actions. */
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
  /** Whether the page ran with the staging's view-input listeners dropped (the negative control). */
  readonly control: boolean;
  readonly kind?: "answered-ask" | "issue-comment" | "agent";
  readonly session?: string;
  readonly ask: string;
  /** Includes the root for comments and message conversations, but not an ask's card. */
  readonly seedReplies: readonly string[];
  /** Only reads answered before the mark and a reader row answered before the press qualify. */
  readonly askRead: AskThreadSeen | null;
  readonly threadRow: ThreadRowSeen | null;
  /** The page's own `dispatch.inbox.open` mark of the press, page clock and context. */
  readonly mark: {
    readonly at: number;
    readonly context: Readonly<Record<string, unknown>>;
  } | null;
  /** The thread at the mark, read in the same task as the mark, every drawn reply with it. */
  readonly atMark: ThreadView | null;
  /** What the reader held once the driver set the draft and the focus, just before the input. */
  readonly before: ViewState | null;
  /** The input as the page took it, in a listener that ran before the page's own. */
  readonly input: {
    readonly at: number;
    readonly type: string;
    readonly key: string | null;
  } | null;
  /** The thread as the input reached the page, before any listener of the page's ran. */
  readonly atInput: ThreadView | null;
  /** Every frame from the input until the view stood still. */
  readonly frames: readonly ViewFrame[];
  readonly settled: boolean;
  /** The thread once the view stood still, every drawn reply with it. */
  readonly settledView: ThreadView | null;
  readonly readTarget?: ReadTarget | null;
  readonly readObservedMs?: number;
  /** Every thread read mark the page wrote in the context. */
  readonly readMarks: readonly (
    | { readonly readThrough: string | null; readonly thread: string }
    | { readonly replyIds: readonly string[]; readonly session: string }
  )[];
  /** The staging's listeners the control dropped, by event. */
  readonly dropped: readonly string[];
  /** A failed body read leaves required thread or row proof unavailable. */
  readonly bodyErrors?: readonly { readonly url: string; readonly error: string }[];
}

/** Whether the move went where it was made to go, from the thread at the input to the thread once
 *  still: End to the end of the pane, the wheel to a reply that was undrawn at the input, and
 *  PageDown further down the pane. */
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

/**
 * What a move did that the base's rules forbid, or that leaves the move unproved, each a line.
 * The thread must be the page's own read, the seed's replies in the seed's order, laid
 * out by the base's fold for the reader's row (`expectedThread`), at the mark, at the input, at
 * every frame after it and once still (`threadViewProblems`). Something must still be undrawn at
 * the input, or the move exercised no staging. At every frame the focus stays where it was, and
 * the Inbox's row, the text selection and the reply box's draft stay what they were before the
 * input. Where the row was unread, an ask or comment thread writes one read-through mark at the
 * row's newest reply, and an Agent conversation writes one mark naming exactly its unread reply
 * IDs; a read row gets none. A comment or Agent thread owes its mark only where its newest turn's
 * read target has at least 75% of its own height, or of its scroll container's, in view, and its
 * record must have watched for read marks for at least one second, the page's dwell. A frame's
 * problems are listed once by what they are, at the first frame that had them, with the count of
 * the frames after it that did.
 * A missing mark, read, row, draft, input, frame or view is a problem, never a pass.
 */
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
  // An ask watches its whole card; a comment or Agent tail must meet the normal 75% dwell rule.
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
