/*
 * What `inbox-open-press.multiprocess.e2e.ts` writes under its output directory and
 * `acceptance/inbox-open-press-report.ts` reads:
 *
 * - `head.json`, written by `acceptance/inbox-open-press.sh`: the commit and the runner (`RunHead`);
 * - `run.json`, written by the spec: the mode, the seed, the cases and the browser (`RunShape`);
 * - `seed.json`: the seed (`PressSeed`, `inbox-open-press-seed.ts`);
 * - `rum.json`: every custom RUM action the proxy's receiver took, as the SDK sent it
 *   (`RumActionEvent`);
 * - `<layout>/<kind>/<sequence>-<index>.json`, one per press (`PressRecord`), with a screenshot
 *   `<sequence>-<index>.png` beside a press that reached the bound, and in profile mode its
 *   `.cpuprofile` and `.trace.json`.
 */

import { PRESS_LIMIT_MS } from "../web/src/lib/timing-contract";
import type { PressKind, PressRow } from "./inbox-open-press-seed";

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

export type Mode = "gate" | "profile";
/** `production`: owners as large as production's largest; `small`: a seed for loop runs, which no
 *  percentile gate is decided on. */
export type SeedSize = "production" | "small";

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
}

export interface RunShape {
  readonly mode: Mode;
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

/** A response of the page's, as the driver saw it: its timing ID, and for a comment read the ID of
 *  every comment its body holds. */
export interface ResponseEntry {
  readonly url: string;
  readonly method: string;
  readonly status: number;
  readonly timingId: string | null;
  readonly commentIds?: readonly string[];
}

/** What the selected result showed, read once: at the page's mark, and in profile mode at every
 *  frame of the press. */
export interface ResultSnapshot {
  /** Page clock. */
  readonly at: number;
  /** Whether an element of the result is visible in the pane's view, as the page's own mark reads
   *  visibility. */
  readonly visible: boolean;
  /** The `data-inbox-thread-turn` of each turn the result draws, in order. */
  readonly turns: readonly string[];
  /** The replies the result holds behind its fold, by the fold's own count; 0 with no fold. */
  readonly folded: number;
}

/** What the pane showed at the bound, for a press with no measured mark. */
export interface BoundEvidence {
  readonly matches: readonly {
    readonly box: { top: number; bottom: number; height: number } | null;
    readonly hiddenBy: string | null;
    readonly visible: boolean;
  }[];
  readonly scroller: { top: number; bottom: number; height: number } | null;
  readonly scrollTop: number | null;
  readonly paneText: string | null;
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
  /** Marks of opens the keys stepped over on the way to this press's row. */
  readonly passedMarks: readonly {
    readonly at: number;
    readonly context: Readonly<Record<string, unknown>>;
  }[];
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
}

/** The output path of a press record, under the run's directory. */
export function pressPath(layout: Layout, kind: PressKind, sequence: Sequence, index: number) {
  return `${layout}/${kind}/${sequence}-${index}`;
}
