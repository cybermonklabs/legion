/*
 * The report of `inbox-open-press.multiprocess.e2e.ts`, and the gates of the Verification's check
 * `c-open` over its stored run:
 *
 *   bun e2e/acceptance/inbox-open-press-report.ts <out> [<dist>]
 *   bun e2e/acceptance/inbox-open-press-report.ts --compare-stored <out>
 *   bun e2e/acceptance/inbox-open-press-report.ts --eligibility <control out> <candidate out>
 *
 * <out> is the spec's output directory, whose files `inbox-open-press-record.ts` names, with
 * `server.log`, the access log of the stack the spec ran against. The report prints Markdown,
 * writes `<out>/report.json`, and exits 1 when a gate failed, otherwise 3 when a percentile gate was
 * not decided (never a pass), otherwise 0.
 * With `--compare-stored`, it prints JSON comparing the stored `report.json` with a fresh
 * judgement, writes no `report.json`, and exits 0 when unchanged or 1 when changed.
 * With `--eligibility`, it prints, cell by cell (layout, kind and sequence), the median and the
 * 90th percentile of the eligibility control's insertion-probe ends (a run with the application's
 * `elementtiming` removed and `PROBE=insertion`) beside the candidate gates' application ends
 * (a run without the probe), and names each cell whose 90th percentiles differ by more than
 * `LIKE_FOR_LIKE_MS` as base-against-candidate figures not like for like; a cell where the
 * control holds fewer presses than the candidate is not compared. It is a diagnostic: it exits 0.
 *
 * The gates (`judgeRun`) read the stored run alone, with no web build, for each case (layout and
 * kind) the run names or holds presses of, in each sequence:
 * - `marks`: the receiver took a copy of the page's own `dispatch.inbox.open` mark (same RUM
 *   session, the page's context, with the SDK's `web_build`). A copy the receiver never took
 *   fails, and so does a press the page made no mark for that is neither failed (its own read
 *   answered only errors) nor abandoned (the page was hidden after its input): an unexplained
 *   run. Each other open's mark in the press's interval is placed by its receiver copy against
 *   the press's first input (`passedOpens`); one no key of the press explains, or one the
 *   receiver never took, fails.
 * - `native`: a measured mark is Chromium's element paint of the whole result: at the mark the
 *   result was visible and held every turn of its thread, drawn or behind its fold. A staged
 *   thread is held, at the mark, to its own complete GET, the seed's IDs, and the base's fold for
 *   the reader's row as the driver last read it
 *   before the press (`expectedThread`, `threadViewProblems`): each reply drawn carries the read's
 *   ID and words at its place, the fold is the base's, every reply not drawn has a stand-in that
 *   is out of view and stands below the view, and no body in view waits on its Markdown or is
 *   drawn as raw Markdown. A missing read, row, seed or thread is a failure. The element that
 *   ended the mark (`endingOf`), the latest paint among the entries the page kept at the mark of
 *   the open's own generation, is one a holder kind names: a mark that ended on a header, or on
 *   any element no holder kind names, fails, and so does one whose page kept no such entry. A
 *   frame estimate, or a mark the production reader reads no timing from, has no element paint:
 *   a missing observation, counted with unknown time, never dropped. A mark whose end the page
 *   credited from the frame that moved an element painted out of view into view
 *   (`moved_into_view`) is held to the press's read-only record (`PressRecord.layoutMoves`,
 *   `creditOf`): each credited element painted out of view after its latest insertion, its first
 *   entering record after that paint at `entered_ms`, and `paint_id`'s entry painted in the frame
 *   of that record, between the frame's sample and the record, at `render_ms`. A credit the
 *   record refutes fails, and one it cannot check, as in a record made before the recorder kept
 *   it, leaves the press of unknown time, never a pass.
 * - `whole`: a native mark showed its data whole, by the rule of the completion rows'
 *   `expectWholeHolders` (`inbox-open-completion-page.ts`) over what the page kept at the mark
 *   (`ResultSnapshot.holders` and `.posts`) and the texts the seed wrote (`RecordedSeed.texts`), as
 *   `wholeOf` holds it: every element of the open in view held, when it last went into the page,
 *   the words it holds at the mark; each element in view of a post's body, or of the pressed ask's
 *   question or options, that holds words holds the whole of one block of that post's or that
 *   ask's text; and no post in view holds its byline alone where the seed wrote it words. A record
 *   that kept none of this, as one made before the recorder kept it, a seed that kept no texts, or
 *   a post or an ask whose text the seed did not keep, leaves the press of unknown time, never a
 *   pass.
 * - `membership`: a comment read that holds any comment of the selected thread holds no other,
 *   whether the page made it from the press's input or before it.
 * - `bound`: a run over the bound (a mark at the bound, or, with no copy the receiver took, the
 *   pane's state at the bound or a press that lasted the bound) is late content, a missing paint
 *   observation, or unknown from its evidence; an unknown one is unexplained and fails, and on
 *   the candidate so does late content with no recorded cause (`candidateBoundCause`), each
 *   naming the evidence it lacked (`boundOffence`). Late content ranks above every time; the
 *   others have unknown time.
 * - `coverage` (`coverageOf`), of a production seed alone: each list at production's figure in
 *   each unit, each kind's longest thread at its figure in replies, and the generated documents
 *   at the largest spec's and decision document's sections, wherever the figure is known; every
 *   figure carries its label and provenance, from a permitted read-only read in its own unit
 *   (`figureProblems`), and an unknown one gives its reason and is never a target or a maximum;
 *   the spec and the project document each hold an anchored row within `ANCHOR_REACH` sections of
 *   each end; and alice's read of her conversations with the session holds more roots than it
 *   keeps whatever their read state, her older unread conversation outside them.
 * - `driver`: the press selected the row it pressed. A press that did not is judged by this gate
 *   alone, with unknown time. A repeated sequence with enough samples must contain dispatched
 *   pointer and keyboard opens; a requested keyboard mode that fell back to clicks is insufficient.
 * - `scroll`: no missing observation's mark carries the reader's scroll before completion: the
 *   lab's driver never scrolls, so such a record is the lab's fault, not an observation.
 * - `p90`: the 90th percentile of the native times, a late-content run above every time, is at
 *   most `GATE_P90_MS`, decided only on the production seed with `REQUIRED_PRESSES` presses, and
 *   only where it holds whatever each open of unknown time took. A missing observation whose
 *   mark's lower bound passes `GATE_P90_MS` with the record that its hold kept that part of the
 *   view from being shown counts above the target here alone, never as a time; every other one
 *   has unknown time. A failed or abandoned attempt counts above the target too. Each sequence
 *   and the run count the opens counted by their lower bound.
 *
 * On the base (the run's placement names its side), with the probe or without it, no press of a
 * kind the base cannot complete at all (`BASE_CANNOT_COMPLETE`) has a figure, whatever the press
 * showed, though its run over the bound keeps the class its evidence gives; and a decision's run
 * over the bound whose evidence shows the view left at another
 * decision's card, with this one's card below the scroller's view, is late content with that
 * placement as its cause (`basePlacementCause`), though the block around the card reached into
 * the view.
 *
 * A run with the insertion probe (`PROBE=insertion`: the base's gates, the eligibility control's)
 * takes each press's time from the probe's record through the shared end rule
 * (`insertionProbeEnd`), with the same lower-bound rule and the rule's credit from what the probe
 * saw the page's layout move into view; a probe record made before the probe kept moves gives no
 * credit, so such an open is a missing observation of unknown time. Its own mark gives only the
 * moment the rule reads the view at, and a frame estimate there is not compared. The base records
 * no holds, so a missing observation there has no evidenced bound and keeps unknown time. Only a
 * repeated press whose view held nothing put in for its open (a card the base keeps mounted) has no
 * figure by the probe; every other press with no valid entry in view, one with no demanded element
 * in view (`nothing_in_view`) included, is a missing observation of unknown time and stays counted.
 * Such a run's percentiles are figures, never a verdict.
 *
 * <dist>, the web build the stack served with its source maps in `source-maps/`, adds the
 * attribution of each press that kept its CPU profile and trace (profile mode), from its input to
 * its probe's draw:
 * - `before_request`: from the input to the start of the row's own read (the read whose answer the
 *   result is drawn from, `OWN_READS`), or the whole press when it makes no such read;
 * - `request`: from the read's start to its first byte (Resource Timing), of which `server` is the
 *   handler's own time from the access log (`elapsed_ms`) and `network` the rest;
 * - `transfer`: from the first byte to the last;
 * - `parse`: the body's read and `JSON.parse` (the probe's wrapped `Response.prototype.json`);
 * - `draw`: from the parse's end to the draw.
 * Beside them: every other read the press waited on, the main thread's self time by trace event
 * in each phase of the press, and the CPU profile's self time in it by source module and
 * function, through the build's source maps.
 */

import { existsSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { basename, join } from "node:path";
import { isDeepStrictEqual } from "node:util";
import { aboveByLowerBound } from "../../scripts/expert-path/expert-path-inbox-open";
import {
  type Mark,
  projectMark,
  stamp,
  TimingError,
} from "../../scripts/expert-path/expert-path-inputs";
import {
  type AccessLine,
  accessLinesOf,
  checkPressReads,
  pressLines,
  serverLog,
} from "../../scripts/inbox-open-access-log";
import { ASK_FORM_WORDS } from "../../web/src/features/ask-body/ask-body-words";
import { INBOX_OPEN_HOLDER_KINDS, INBOX_OPEN_MISSING } from "../../web/src/lib/inbox-open-end";
import {
  type InboxOpenIncomplete,
  type InboxOpenMovedIntoView,
  type InboxOpenReaderAct,
  RENDER_SOURCE,
  TIMING_MARK,
} from "../../web/src/lib/timing-contract";
import {
  AGENT_READ_WINDOW,
  ANCHOR_REACH,
  askOfRow,
  BOUND_MS,
  COMMENT_KINDS,
  COMMENT_READ,
  expectedThread,
  GATE_P90_MS,
  type HolderAtMark,
  insertionProbeEnd,
  LAYOUT_NAMES,
  type Layout,
  type LayoutMoveRecord,
  type ListSize,
  type MarkEndEntry,
  type Mode,
  type MovesSeen,
  openGeneration,
  PRESS_KINDS,
  type PressKind,
  type PressRecord,
  type PressSeed,
  type PressureFile,
  type PressureLine,
  probeDecisionMoment,
  REQUIRED_PRESSES,
  type RecordedSeed,
  type ResourceEntry,
  type ResponseEntry,
  type ResultSnapshot,
  type RumActionEvent,
  type RunHead,
  type RunShape,
  SCROLL_KEYS,
  SEQUENCES,
  type Sequence,
  SIZING_LABELS,
  SIZING_READS,
  type SizingFigure,
  type SizingSource,
  type SizingUnit,
  THREAD_FIGURE_KINDS,
  threadViewProblems,
  WIRE_FIGURE_KINDS,
} from "../inbox-open-press-record";
import type { Placement } from "./timing-record-check";

// --- the gates ---------------------------------------------------------------------------------

type GateName =
  | "marks"
  | "native"
  | "whole"
  | "bound"
  | "membership"
  | "driver"
  | "scroll"
  | "resize"
  | "ambiguous"
  | "p90";
/** `not gating`: a profile run's percentile, which holds the profiler's and the trace's own work,
 *  or a probe run's, whose times are figures beside the candidate's; neither decides anything,
 *  and only a gate run's percentile without the probe is the qualifying one. */
type Decision = "pass" | "fail" | "not decided" | "not gating";
type BoundClass = "late content" | "missing paint observation" | "unknown";
/** How the production reader reads the receiver's copy of a mark: `native` a duration to the
 *  result's element paint, `estimate` a duration to a frame estimate, `bound` a run over the
 *  bound, `invalid` no timing. */
type MarkClass = "native" | "estimate" | "bound" | "invalid";
/** A native mark's readiness: `ready`, or why not. A mark whose ending element (`endingOf`) no
 *  holder kind names ended on what the application never times, a header where it stands in one;
 *  one whose page kept no entry of its open at the mark shows no element that ended it. */
type Readiness =
  | "ready"
  | "mark before the complete result"
  | "no element paint"
  | "mark ended on a header"
  | "mark ended on an untimed element"
  | "no kept ending entry";

interface PressJudgement {
  readonly layout: Layout;
  readonly kind: PressKind;
  readonly sequence: Sequence;
  readonly index: number;
  /** `failed`: the page made no mark while the press's own read answered only errors;
   *  `abandoned`: it made none and the page was hidden after the input. Both keep unknown time,
   *  and the p90 gate places them over its target. A press that made no mark with neither
   *  evidence is `no mark`, an unexplained run. */
  readonly outcome: "completed" | "bound" | "failed" | "abandoned" | "no mark" | "driver error";
  /** What classes a failed or abandoned attempt: its own read's statuses, or when the page was
   *  hidden. */
  readonly attemptEvidence: string | null;
  /** The page's other marks in the press's interval (`PressRecord.passedMarks`), each placed. */
  readonly passed: readonly PassedOpen[];
  readonly landed: string | null;
  readonly mark: "delivered" | "undelivered" | "none";
  readonly markClass: MarkClass | null;
  /** The judged time: a native duration (in a probe run, the probe's end), +Infinity for late
   *  content, null where unknown or where the press has no figure. */
  readonly ms: number | null;
  readonly boundClass: BoundClass | null;
  /** What the bound's evidence names as the cause of a run over the bound, where it names one:
   *  on the base, the placement that left the view at another decision's card; on the candidate,
   *  its own read still out at the bound, or the hidden part of the result (`candidateBoundCause`). */
  readonly boundCause: string | null;
  /** Why the run over the bound fails the bound gate, naming the evidence it lacked
   *  (`boundOffence`); null where it passes. */
  readonly boundOffence: string | null;
  /** Why the press has no figure, where it has none: a kind the base cannot complete, or, in a
   *  probe run, a repeated press that found nothing in view put in for its open. */
  readonly noFigure: string | null;
  readonly native: Readiness | null;
  /** The element that ended a native mark, among the entries the page kept at it (`endingOf`):
   *  one no holder kind names where such a one ended it; null where the page kept none, or the
   *  mark is not native. */
  readonly endedOn: MarkEndEntry | null;
  /** Why the thread is not proved complete at the mark; missing evidence is not an observation
   *  of zero turns or pending bodies. */
  readonly completeness: readonly string[];
  readonly thread: {
    readonly read: number;
    readonly drawn: number;
    readonly folded: number;
  } | null;
  /** A null foreign count with an error means the required body proof was unavailable. */
  readonly membership: readonly {
    readonly url: string;
    readonly foreign: number | null;
    readonly error?: string;
  }[];
  /** A missing observation counted above `GATE_P90_MS` by its mark's lower bound: its hold kept
   *  that part of the view from being shown until past the target. Its time stays unknown. */
  readonly byLowerBound: boolean;
  /** The reader's scroll before completion that the press's mark records, ms from the press, and
   *  whether the mark says it came before Chromium painted an element in view out of view. */
  readonly readerScroll: ReaderAct | null;
  /** The reader's resize of the window before completion that the press's mark records, as
   *  `readerScroll` gives it. */
  readonly readerResize: ReaderAct | null;
  /** The scroll before completion that the press's mark records as one the page could not tell
   *  from its own or the reader's, as `readerScroll` gives it, with the limit it hit; null where
   *  the mark records none. */
  readonly ambiguousScroll: (ReaderAct & { readonly limit: string }) | null;
  /** The completion check the page's watch last stopped at, for a missing observation whose mark
   *  records why: `nothing_in_view` where no demanded element was in view at all. */
  readonly missedCheck: InboxOpenIncomplete | null;
  /** A probe run's reading of the press; null in a run without the insertion probe. */
  readonly probe: ProbeJudgement | null;
  /** How the native mark's credited end stands against the press's read-only record
   *  (`creditOf`); null where the mark credits nothing. */
  readonly credit: CreditJudgement | null;
  /** How the native mark's data stands against what the page kept at the mark and the seed's text
   *  (`wholeOf`); null where the mark is not native. */
  readonly whole: WholeJudgement | null;
}

/** A credited end, against its press's read-only record: `borne out`; `not borne out`, which
 *  fails `native`, with why; or `unchecked`, where the record cannot tell, with why, which leaves
 *  the press of unknown time. */
interface CreditJudgement {
  readonly verdict: "borne out" | "not borne out" | "unchecked";
  readonly why: string | null;
}

/** A native mark's data, against what its page kept at the mark: `whole`; `short`, which fails
 *  `whole`, with each part of the view short of its data; or `unchecked`, where the record cannot
 *  tell, with why, which leaves the press of unknown time. */
interface WholeJudgement {
  readonly verdict: "whole" | "short" | "unchecked";
  readonly why: readonly string[];
}

/** An open of another row whose mark the page made in a press's interval, placed by its receiver
 *  copy's time against the press's first input (`clickedAt`, the driver's clock just before it):
 *  `driver move`, an open that started before the press, as the driver's move off the row;
 *  `abandoned`, one that started from a key of the press before its last, which the next key
 *  moved the selection on from; `unexplained`, one no key of the press explains; `undelivered`,
 *  one whose mark the receiver never took. None is a press of the case. */
interface PassedOpen {
  readonly outcome: "driver move" | "abandoned" | "unexplained" | "undelivered";
  /** From the press's first input to the open's start, ms; null where the receiver took no copy. */
  readonly startMs: number | null;
}

/** An act a press's mark records, ms from the press; `beforePaint` where the mark says it came
 *  before Chromium painted an element in view out of view. The lab's driver makes no reader's act,
 *  so either way the page recorded one that was not its own. */
interface ReaderAct {
  readonly at: number;
  readonly beforePaint: boolean;
}

function readerAct({ at_ms, before_paint }: InboxOpenReaderAct): ReaderAct {
  return { at: at_ms, beforePaint: before_paint === true };
}

const BEFORE_PAINT = ", before Chromium painted an element in view out of view";

/** How a gate's detail and an attempt's line say that `act` came before the out-of-view paint. */
function paintNote(act: ReaderAct): string {
  return act.beforePaint ? BEFORE_PAINT : "";
}

/** A press of a probe run, read from the insertion probe's record through the shared end rule. */
interface ProbeJudgement {
  /** The press to the probe's end, where the end rule gives one. */
  readonly ms: number | null;
  /** The press to the page's own mark, the moment the end rule reads the view at: all that the
   *  base's mark, a frame estimate, gives. */
  readonly decisionMs: number | null;
  /** A repeated press found nothing in view put in for this open, so it has no figure. */
  readonly noFigure: boolean;
  /** The probe tagged nothing anywhere in the press: on the base, a sign that the shared list's
   *  entries miss `main`'s markup. It decides nothing. */
  readonly taggedNothing: boolean;
  /** Why the press has no time, where it has none. */
  readonly cause: string | null;
}

interface SequenceJudgement {
  readonly layout: Layout;
  readonly kind: PressKind;
  readonly sequence: Sequence;
  readonly n: number;
  /** Over the judged times alone: native durations, and late content above every one. */
  readonly p50: number | null;
  readonly p90: number | null;
  readonly max: number | null;
  /** The 90th percentile with each open of unknown time taken as 0 and as over the bound. */
  readonly p90Range: readonly [number, number] | null;
  readonly p90Note: string | null;
  readonly gates: Readonly<Record<GateName, Decision>>;
  readonly counts: {
    readonly noElementPaint: number;
    /** Native marks whose record cannot tell whether they showed their data whole
     *  (`WholeJudgement`), each of unknown time. */
    readonly wholeUnchecked: number;
    readonly lateContent: number;
    readonly missingPaint: number;
    readonly unknownBound: number;
    readonly undelivered: number;
    readonly noMark: number;
    readonly driverErrors: number;
    /** Failed and abandoned attempts, which the p90 gate places over its target. */
    readonly failed: number;
    readonly abandoned: number;
    /** Missing observations counted above the target by their lower bound, never as a time;
     *  `lateContent` counts the runs over the bound. */
    readonly byLowerBound: number;
    readonly readerScroll: number;
    readonly readerResize: number;
    readonly ambiguousScroll: number;
    /** Presses with no figure (`PressJudgement.noFigure`). */
    readonly noFigure: number;
    /** Presses of a probe run in which the probe tagged nothing (`ProbeJudgement.taggedNothing`). */
    readonly taggedNothing: number;
  };
}

interface GateFailure {
  readonly gate: GateName;
  readonly layout: Layout;
  readonly kind: PressKind;
  readonly sequence: Sequence;
  readonly detail: string;
}

/** Where a production seed fails coverage, in one unit of one list (`issueComments`), thread
 *  figure (`threads.<kind>`), document figure (`documents.<spec or decisions>`), document's
 *  anchors (`anchors.<document>`) or the agent read's shape (`agents`): a shortfall under its
 *  figure (`size` null where the seed measured none, since an unknown size never meets a figure),
 *  or a `problem`: a figure whose provenance cannot stand, or a shape the seed must have. */
interface CoverageFailure {
  readonly list: string;
  readonly unit: SizingUnit;
  readonly size?: number | null;
  readonly target?: number;
  readonly problem?: string;
}

export interface Judgement {
  readonly verdict: Decision;
  readonly exitCode: 0 | 1 | 3;
  readonly failures: readonly GateFailure[];
  /** The `coverage` gate (`coverageOf`): a production seed at every known figure, each with its
   *  provenance, and in the shapes the check names. A small seed is held to none. */
  readonly coverage: readonly CoverageFailure[];
  readonly sequences: readonly SequenceJudgement[];
  readonly presses: readonly PressJudgement[];
  /** The opens of the run counted above the target by their lower bound. */
  readonly byLowerBound: number;
}

/** A seed recorded before the seed kept its thread and document figures, its anchors and the agent
 *  read's shape has none of them, which fails a production seed's coverage; one recorded before it
 *  kept its texts leaves every native mark's `whole` unchecked. */
type JudgedSeed = Pick<PressSeed, "size" | "members" | "lists"> &
  Partial<Pick<PressSeed, "threads" | "documents" | "anchors" | "agentWindow">> &
  Partial<Pick<RecordedSeed, "askThreads" | "texts">>;

export interface RunInput {
  /** A run named without a mode is a gate run, and one named without a probe setting ran none. */
  readonly run: Pick<RunShape, "layouts" | "kinds"> &
    Partial<Pick<RunShape, "mode" | "probe">> &
    SideOf;
  readonly seed: JudgedSeed;
  readonly rum: readonly RumActionEvent[];
  readonly presses: readonly PressRecord[];
}

const RUM_ENVIRONMENT = "inbox-open-press";

function quantile(values: readonly number[], q: number): number | null {
  if (values.length === 0) return null;
  const sorted = [...values].sort((left, right) => left - right);
  return sorted[Math.min(sorted.length - 1, Math.ceil(q * sorted.length) - 1)] ?? null;
}

const shown = (value: number | null) =>
  value === null ? "—" : value === Number.POSITIVE_INFINITY ? "over the bound" : value.toFixed(0);

/** The index in `rum` of the receiver's copy of `mark`, a mark the page of the RUM session
 *  `session` made, which no earlier press took. The SDK adds `web_build` from its global context to
 *  the page's context. */
function receiverCopy(
  mark: PressRecord["mark"],
  session: string | null,
  rum: readonly RumActionEvent[],
  taken: Set<number>
): number | undefined {
  if (mark === null || session === null) return undefined;
  const found = rum.findIndex((event, index) => {
    const context = event.context;
    return (
      !taken.has(index) &&
      event.action.type === "custom" &&
      event.action.target?.name === TIMING_MARK.inboxOpen &&
      event.session.id === session &&
      typeof context?.web_build === "string" &&
      Object.entries(mark.context).every(([key, value]) => isDeepStrictEqual(context[key], value))
    );
  });
  if (found === -1) return undefined;
  taken.add(found);
  return found;
}

/** The production reader's projection of a receiver copy, wrapped as the Datadog API event it
 *  reads: the SDK's event under `attributes.attributes`, beside its time and its env and version
 *  tags. */
function projected(event: RumActionEvent, index: number): Mark | undefined {
  const build = String(event.context?.web_build);
  try {
    return projectMark(
      {
        attributes: {
          attributes: event,
          tags: [`env:${RUM_ENVIRONMENT}`, `version:${build.toLowerCase()}`],
          timestamp: stamp(event.date),
        },
        id: `rum:${index}`,
        type: "rum",
      },
      { application: event.application.id, builds: [build], environment: RUM_ENVIRONMENT, site: "" }
    );
  } catch (error) {
    // The reader refuses an action with no signed-in login, which gives the press no timing.
    if (error instanceof TimingError) return undefined;
    throw error;
  }
}

function markClassOf(mark: Mark | undefined): MarkClass {
  if (mark?.overBound === true) return "bound";
  // A credit record out of its shape cannot be told from a direct end.
  if (mark?.movedIntoView === "out of shape") return "invalid";
  if (mark?.elapsed !== undefined && mark.render === RENDER_SOURCE.element) return "native";
  if (mark?.elapsed !== undefined && mark.render === RENDER_SOURCE.frameBound) return "estimate";
  return "invalid";
}

/** How far a credited element's times may stand from where its mark's times put them: the mark
 *  gives ms from the press to a tenth, and the press is read from the frame's entry. */
const CREDIT_TOLERANCE_MS = 1;

/**
 * How a native mark's credited end (`moved_into_view`) stands against its press's read-only
 * record (`PressRecord.layoutMoves`): null where the mark credits nothing; `unchecked` where the
 * press kept no such record, as one made before the recorder kept it, or the mark names only some
 * of its credited elements; `not borne out` where the mark's own times contradict a credit (its
 * frame presented at or before the press, or the open ending before the frame it credits) or the
 * record refutes one (`creditOf`'s per-element check); else `unchecked` where the record can only
 * bear a credit out by an entering record it set aside, and `borne out` where it bears out every
 * credited element.
 *
 * The end rule's fourth condition, no reader's act between the out-of-view paint and the entering
 * record, needs no check here: the lab's driver acts only at its input, before any paint of the
 * press, and a page records its reader's acts only on a missing observation's mark, never on a
 * credited native one, so no press record holds such an act.
 */
function creditOf(press: PressRecord, mark: Mark | undefined): CreditJudgement | null {
  const credit = mark?.movedIntoView;
  if (credit === undefined || credit === "out of shape") return null;
  const contradicted = credit.moved_into_view.flatMap((item) => {
    if (item.render_ms <= 0 || item.entered_ms <= 0) {
      return [
        `${item.id}: the mark puts its entering or its frame's presentation at or before the press`,
      ];
    }
    const end = mark?.elapsed;
    return end !== undefined && end + CREDIT_TOLERANCE_MS < item.render_ms
      ? [
          `${item.id}: the open ended ${end} ms after the press, before the frame it credits at ${item.render_ms} ms`,
        ]
      : [];
  });
  if (contradicted.length > 0) return { verdict: "not borne out", why: contradicted.join("; ") };
  const record = press.layoutMoves;
  if (record === undefined || record === null) {
    return {
      verdict: "unchecked",
      why: "the press's record keeps no frame samples or entering records",
    };
  }
  const named = credit.moved_into_view.length;
  const more = credit.moved_into_view_more ?? 0;
  if (more > 0) {
    return {
      verdict: "unchecked",
      why: `the mark names ${named} of ${named + more} credited elements`,
    };
  }
  // The press minted the newest generation the result carries (`openGeneration`).
  const own = record.entries.filter(({ identifier }) =>
    Number.isFinite(openGeneration(identifier))
  );
  const newest = Math.max(...own.map(({ identifier }) => openGeneration(identifier)));
  const prefix = own
    .find(({ identifier }) => openGeneration(identifier) === newest)
    ?.identifier.split(":")
    .slice(0, 3)
    .join(":");
  // The end rule reads an element's latest insertion at its decision, which the mark follows.
  const moment = press.mark?.at ?? Number.POSITIVE_INFINITY;
  const judged = credit.moved_into_view.map((item) => {
    const judgement: CreditJudgement =
      prefix === undefined
        ? { verdict: "not borne out", why: "the record holds no entry of the open" }
        : creditProblem(record, `${prefix}:`, item, moment, press.inputAt);
    return { ...judgement, why: judgement.why === null ? null : `${item.id}: ${judgement.why}` };
  });
  for (const verdict of ["not borne out", "unchecked"] as const) {
    const why = judged.flatMap((each) => (each.verdict === verdict ? [each.why] : []));
    if (why.length > 0) return { verdict, why: why.join("; ") };
  }
  return { verdict: "borne out", why: null };
}

/** How `record` stands to one credited element of a mark whose identifiers stand under `prefix`,
 *  decided at `moment` (page clock) on a press whose input came at `inputAt`: an element carrying
 *  the credited identifier, painted out of view after its latest insertion at `moment` (`p`),
 *  whose first entering record after `p` (`t`) stands where the mark's `entered_ms` puts it, and
 *  an entry of `paint_id` painted in the frame of `t`, at or after the frame's sample and at or
 *  before `t`, whose render time is the mark's `render_ms` after a press at or after the input.
 *  Only an entering record the record set aside for a layout change bearing it out leaves it
 *  unchecked. */
function creditProblem(
  record: LayoutMoveRecord,
  prefix: string,
  item: InboxOpenMovedIntoView,
  moment: number,
  inputAt: number | null
): CreditJudgement {
  const elements = new Set(
    record.entries
      .filter(({ identifier }) => identifier === `${prefix}${item.id}`)
      .map(({ element }) => element)
  );
  const refuted = (why: string): CreditJudgement => ({ verdict: "not borne out", why });
  if (elements.size === 0) return refuted("the record holds no entry of the credited element");
  const paints = record.entries.filter(
    ({ identifier, paintTime }) =>
      identifier === `${prefix}${item.paint_id}` && paintTime !== undefined
  );
  if (paints.length === 0) {
    return refuted(`the record holds no entry of ${item.paint_id} with a paint time`);
  }
  const reasons = [
    "the record holds no entering record of it",
    "the record holds no paint of it out of view after its latest insertion before the mark and before it entered view",
    "the record holds no frame sample at or before its entering record",
    `no entry of ${item.paint_id} was painted in the frame that moved it`,
    `its entering record stands elsewhere than ${item.entered_ms} ms after the press`,
    "the press its times give stands before the press's input",
  ];
  let reached = 0;
  let setAside = false;
  for (const element of elements) {
    const of = (list: MovesSeen["entered"], unsettled: boolean) =>
      list.filter((each) => each.element === element).map(({ at }) => ({ at, unsettled }));
    const candidates = [...of(record.entered, false), ...of(record.unsettled ?? [], true)];
    for (const { at, unsettled } of candidates) {
      const inserted = Math.max(
        Number.NEGATIVE_INFINITY,
        ...record.insertions
          .filter((each) => each.element === element && each.at <= moment)
          .map((each) => each.at)
      );
      const paintedOut = Math.max(
        Number.NEGATIVE_INFINITY,
        ...record.entries
          .filter(
            (entry) =>
              entry.element === element &&
              (entry.intersectionRect.width <= 0 || entry.intersectionRect.height <= 0)
          )
          .map((entry) => entry.paintTime ?? entry.renderTime)
          .filter((paintedAt) => paintedAt > inserted && paintedAt < at)
      );
      if (
        paintedOut === Number.NEGATIVE_INFINITY ||
        candidates.some((each) => each.at > paintedOut && each.at < at)
      ) {
        reached = Math.max(reached, 1);
        continue;
      }
      let sampled: number | undefined;
      for (const sample of record.frameSamples) if (sample <= at) sampled = sample;
      if (sampled === undefined) {
        reached = Math.max(reached, 2);
        continue;
      }
      const frame = sampled;
      const pressedAt = paints
        .filter(({ paintTime = Number.NaN }) => paintTime >= frame && paintTime <= at)
        .map(({ renderTime }) => renderTime - item.render_ms);
      if (pressedAt.length === 0) {
        reached = Math.max(reached, 3);
        continue;
      }
      const placed = pressedAt.filter(
        (pressed) => Math.abs(at - pressed - item.entered_ms) <= CREDIT_TOLERANCE_MS
      );
      if (placed.length === 0) {
        reached = Math.max(reached, 4);
        continue;
      }
      if (inputAt !== null && placed.every((pressed) => pressed < inputAt - CREDIT_TOLERANCE_MS)) {
        reached = Math.max(reached, 5);
        continue;
      }
      if (!unsettled) return { verdict: "borne out", why: null };
      setAside = true;
    }
  }
  return setAside
    ? {
        verdict: "unchecked",
        why: "only an entering record the record set aside, for a change that could move the layout before it read it, bears it out",
      }
    : refuted(reasons[reached] ?? reasons[0] ?? "");
}

/** The times of the reader's acts a press's record names (page clock): a scroll key among the
 *  driver's keys, at its input, and each act the page's mark names that came after Chromium's
 *  out-of-view paint. The lab's driver scrolls nothing, so the end rule's credit is refused only
 *  for an act the record shows. */
function readerActsOf(press: PressRecord, mark: Mark | undefined): number[] {
  const keyed =
    press.input.kind === "keys" &&
    press.inputAt !== null &&
    press.input.keys.some((key) => Object.hasOwn(SCROLL_KEYS, key))
      ? [press.inputAt]
      : [];
  const missed = mark?.missedPaint;
  const pressedAt =
    press.mark === null || mark?.pressToMark === undefined
      ? undefined
      : press.mark.at - mark.pressToMark;
  if (missed === undefined || pressedAt === undefined) return keyed;
  const acts = [missed.reader_scroll, missed.reader_resize, missed.ambiguous_scroll];
  return [
    ...keyed,
    ...acts.flatMap((act) =>
      act === undefined || act.before_paint === true ? [] : [pressedAt + act.at_ms]
    ),
  ];
}

function boundClassOf({ atBound, inputAt, probe }: PressRecord): BoundClass {
  if (probe !== null) {
    if (probe.found === null) return "late content";
    if (inputAt === null) return "unknown";
    return probe.found - inputAt < BOUND_MS ? "missing paint observation" : "late content";
  }
  if (atBound === null) return "unknown";
  const { scroller } = atBound;
  // A result in the scroller's view at the bound may have painted with no observation of it:
  // only profile mode's probe can tell.
  const inView = atBound.matches.some(
    ({ box, hiddenBy, visible }) =>
      visible &&
      hiddenBy === null &&
      box !== null &&
      (scroller === null || (box.bottom > scroller.top && box.top < scroller.bottom))
  );
  return inView ? "unknown" : "late content";
}

/** The element that ended a native mark: among the entries the page kept at it of the newest
 *  selection generation they carry, which the press minted (`openGeneration`), the latest paint,
 *  by the shared end rule; of several painted together, one no holder kind names. Null where the
 *  page kept no entry of an Inbox open. */
function endingOf(atMark: ResultSnapshot): MarkEndEntry | null {
  const opens = (atMark.ending ?? []).filter(({ identifier }) =>
    Number.isFinite(openGeneration(identifier))
  );
  const newest = Math.max(...opens.map(({ identifier }) => openGeneration(identifier)));
  const own = opens.filter(({ identifier }) => openGeneration(identifier) === newest);
  const end = Math.max(...own.map(({ renderTime }) => renderTime));
  const ending = own.filter(({ renderTime }) => renderTime === end);
  return ending.find(({ holder }) => holder === null) ?? ending[0] ?? null;
}

function readinessOf(
  { atMark }: PressRecord,
  markClass: MarkClass | null,
  thread: readonly string[] | undefined,
  completeness: readonly string[],
  endedOn: MarkEndEntry | null
): Readiness | null {
  if (markClass === "estimate" || markClass === "invalid") return "no element paint";
  if (markClass !== "native") return null;
  const complete =
    atMark?.visible === true &&
    completeness.length === 0 &&
    (thread === undefined ||
      atMark.thread != null ||
      (atMark.turns.every((turn) => thread.includes(turn)) &&
        atMark.turns.length + atMark.folded === thread.length));
  if (!complete) return "mark before the complete result";
  if (endedOn === null) return "no kept ending entry";
  if (endedOn.holder !== null) return "ready";
  return endedOn.header ? "mark ended on a header" : "mark ended on an untimed element";
}

/** How many characters of a holder's words a reason quotes. */
const QUOTED_WORDS = 60;

/**
 * Whether a native mark showed its data whole, by the rule of `expectWholeHolders`
 * (`inbox-open-completion-page.ts`) over what the page kept at the mark and the texts the seed
 * wrote (`RecordedSeed.texts`): every element of the open in view held, when it last went into the
 * page, the words it holds at the mark; each element in view of a post's body (`markdown`), or of
 * the pressed ask's question (`markdown`) or options (`option`) but the form's own Other row, that
 * holds words holds the whole of one block of that post's or that ask's text; and every post in
 * view whose text holds words holds more than its byline. A record that kept none of this, a seed
 * that kept no texts, or a post or an ask whose text the seed did not keep, cannot tell.
 */
function wholeOf({ atMark, kind, row }: PressRecord, texts: JudgedSeed["texts"]): WholeJudgement {
  if (atMark?.holders === undefined || atMark.posts === undefined) {
    return { verdict: "unchecked", why: ["the record kept no holders at the mark"] };
  }
  if (texts === undefined) return { verdict: "unchecked", why: ["the seed kept no texts"] };
  const ask = askOfRow(kind, row.row);
  const unknown = new Set<string>();
  const textOf = (id: string): readonly string[] | undefined => {
    const held = texts[id];
    if (held === undefined) unknown.add(id);
    return held;
  };
  const keyOf = ({ part, post, question }: HolderAtMark): string | null =>
    post !== null
      ? part === "markdown"
        ? post
        : null
      : ask !== null && (part === "option" || (part === "markdown" && question))
        ? ask
        : null;
  const quoted = ({ tag, words }: HolderAtMark) =>
    `${tag} ${JSON.stringify(words.slice(0, QUOTED_WORDS))}`;
  const short = [
    ...atMark.holders.flatMap((holder) => {
      const changed =
        holder.whole === false ? [`${quoted(holder)} changed after it went into the page`] : [];
      // The Other row is the form's own word, which no seed writes (`AskBody`'s `OTHER_OPTION`).
      const formsOwn = holder.part === "option" && holder.words === ASK_FORM_WORDS.other;
      const key = formsOwn ? null : keyOf(holder);
      if (key === null || holder.words === "") return changed;
      const held = textOf(key);
      return held === undefined || held.includes(holder.words)
        ? changed
        : [
            ...changed,
            `${quoted(holder)} of ${key} is not the whole of a block the seed wrote there`,
          ];
    }),
    ...atMark.posts.flatMap(({ body, id }) => {
      const held = textOf(id);
      return held === undefined || body > 0 || held.every((text) => text === "")
        ? []
        : [`${id} in view held its byline alone`];
    }),
  ];
  if (short.length > 0) return { verdict: "short", why: short };
  if (unknown.size > 0) {
    return { verdict: "unchecked", why: [`the seed kept no text of ${[...unknown].join(", ")}`] };
  }
  return { verdict: "whole", why: [] };
}

/** A thread is complete at the mark by the seed-order path only where its view at the mark was
 *  read and observed no deferred or incomplete content; a record with no view is not complete. */
function threadAtMark(
  press: PressRecord,
  seed: RunInput["seed"]
): Pick<PressJudgement, "completeness" | "thread"> {
  const members = seed.members[press.row.row];
  const view = press.atMark?.thread;
  if (
    press.kind !== "answered-ask" &&
    press.kind !== "decision-reply" &&
    !COMMENT_KINDS[press.kind] &&
    press.kind !== "issue-message" &&
    press.kind !== "agent"
  )
    return { completeness: [], thread: null };
  const unavailable = press.responses.flatMap(({ url, bodyError }) =>
    bodyError === undefined ? [] : [`body proof unavailable: ${url}: ${bodyError}`]
  );
  if (unavailable.length > 0) return { completeness: unavailable, thread: null };
  const atMark = press.atMark;
  const accounted =
    members !== undefined &&
    atMark !== null &&
    atMark.turns.length + atMark.folded === members.length &&
    atMark.turns.every((turn) => members.includes(turn));
  const observedComplete =
    view != null &&
    atMark !== null &&
    members !== undefined &&
    atMark.turns.every(
      (turn, index) =>
        index === 0 || members.indexOf(atMark.turns[index - 1] ?? "") < members.indexOf(turn)
    ) &&
    atMark.standIns === 0 &&
    view.drawn === atMark.turns.length &&
    view.replies.length === view.drawn &&
    view.replies.every(
      (reply, index) => reply.index === index && reply.id === atMark.turns[index]
    ) &&
    view.folds.every(
      ({ count, open }) => !open && count !== null && Number.isSafeInteger(count) && count >= 0
    ) &&
    view.folds.reduce((sum, fold) => sum + (fold.count ?? 0), 0) === atMark.folded &&
    view.standIns === 0 &&
    view.standInsInView === 0 &&
    view.pendingInView === 0 &&
    view.rawInView === 0 &&
    typeof view.tailInView === "boolean";
  if (press.kind !== "answered-ask" && accounted && observedComplete) {
    return { completeness: [], thread: null };
  }
  const { expected, problems } = expectedThread(
    press.askRead,
    press.threadRow,
    press.kind === "answered-ask" ? seed.askThreads?.[press.row.row] : members
  );
  const thread =
    view == null || press.askRead == null
      ? null
      : {
          drawn: view.drawn,
          folded: view.folds[0]?.count ?? 0,
          read: press.askRead.replies.length + (press.askRead.root === undefined ? 0 : 1),
        };
  const completeness = [...problems];
  if (view == null) completeness.push("no thread view at the mark");
  else if (expected !== undefined) completeness.push(...threadViewProblems(expected, view));
  return { completeness, thread };
}

function membershipOf(
  press: PressRecord,
  members: RunInput["seed"]["members"]
): PressJudgement["membership"] {
  if (!COMMENT_KINDS[press.kind]) return [];
  const thread = members[press.row.row];
  if (thread === undefined) {
    throw new Error(`The seed names no members of the ${press.kind} row ${press.row.row}.`);
  }
  const own = new Set(thread);
  return press.responses.flatMap<PressJudgement["membership"][number]>(
    ({ url, method, status, commentIds, bodyError }) => {
      const required =
        method === "GET" &&
        status >= 200 &&
        status < 300 &&
        COMMENT_READ.test(new URL(url).pathname);
      if (required && (bodyError !== undefined || commentIds === undefined)) {
        return [{ error: bodyError ?? "comment membership body unavailable", foreign: null, url }];
      }
      if (commentIds === undefined) return [];
      const foreign = commentIds.filter((id) => !own.has(id)).length;
      return foreign > 0 && foreign < commentIds.length ? [{ foreign, url }] : [];
    }
  );
}

/** Why a missing observation of the base has no evidenced bound: the base records no holds. */
const ONE_SIDED =
  "the build recorded no hold, so its lower bound is one-sided and evidences nothing: its time is unknown";

/** The run's side, as the placement `timing-placement.sh` adds to `run.json` records it; a run
 *  launched outside the launch path has none and is read as the candidate's. */
type SideOf = { readonly placement?: Pick<Placement, "side"> };

/** The kinds the frozen base cannot complete at all, with why. A press of one on the base has no
 *  figure, whatever its page did: neither its time nor its side of the target says anything of an
 *  open the base never makes. */
const BASE_CANNOT_COMPLETE: Partial<Record<PressKind, string>> = {
  "retired-decision":
    "the base cannot complete this kind: its room is refused and it mounts no result (spec R4's retired-document correction)",
};

/** Why the probe found nothing in view put in for a press's open, by the reason its end gives. */
const NOTHING_FRESH = {
  [INBOX_OPEN_MISSING.nothingInView]:
    "no demanded element carrying an identifier was in view at the decision, as where the shared list misses the words in view",
  [INBOX_OPEN_MISSING.otherSelection]:
    "each element in view at the decision carried another press's or selection's identifier, or was put in before the press",
} as const;

function probeJudgementOf(
  press: PressRecord,
  mark: Mark | undefined,
  cannotComplete: string | undefined
): ProbeJudgement {
  const record = press.insertionProbe ?? null;
  const fromInput = (at: number) => (press.inputAt === null ? null : at - press.inputAt);
  if (cannotComplete !== undefined) {
    return {
      cause: `no figure, ${cannotComplete}`,
      decisionMs:
        record?.decision === null || record?.decision === undefined
          ? null
          : fromInput(probeDecisionMoment(record.decision, press.mark)),
      ms: null,
      noFigure: true,
      taggedNothing: record !== null && Object.values(record.tagged).every((count) => count === 0),
    };
  }
  if (record === null) {
    return {
      cause: "the press kept no probe record",
      decisionMs: null,
      ms: null,
      noFigure: false,
      taggedNothing: false,
    };
  }
  const taggedNothing = Object.values(record.tagged).every((count) => count === 0);
  const decisionMs =
    record.decision === null ? null : fromInput(probeDecisionMoment(record.decision, press.mark));
  const end = insertionProbeEnd(record, press.mark, readerActsOf(press, mark));
  if (end === null) {
    return {
      cause:
        "the page made no mark of the press, so the end rule had no moment to read the view at",
      decisionMs,
      ms: null,
      noFigure: false,
      taggedNothing,
    };
  }
  const nothingFresh = (why: keyof typeof NOTHING_FRESH) =>
    `nothing in view was put in for this open (${why}): ${NOTHING_FRESH[why]}`;
  // Only a repeated press can find its result kept from an earlier press, which gives no figure;
  // every other open with no native entry is a missing observation of unknown time.
  if ("noFreshElement" in end && press.sequence === "repeated") {
    return {
      cause: `no figure, ${nothingFresh(INBOX_OPEN_MISSING.otherSelection)}`,
      decisionMs,
      ms: null,
      noFigure: true,
      taggedNothing,
    };
  }
  if ("end" in end) {
    const ms = fromInput(end.end);
    return {
      cause: ms === null ? "the press recorded no input" : null,
      decisionMs,
      ms,
      noFigure: false,
      taggedNothing,
    };
  }
  const unpainted =
    "noFreshElement" in end
      ? nothingFresh(INBOX_OPEN_MISSING.otherSelection)
      : "reason" in end
        ? nothingFresh(end.reason)
        : `${end.missing.length} in view at the decision with no valid entry: ${end.missing
            .slice(0, 5)
            .map(({ name, reason }) => `${name} (${reason})`)
            .join("; ")}`;
  const bound = mark?.missedPaint?.lower_bound;
  const evidence =
    bound === undefined
      ? ONE_SIDED
      : `lower bound ${bound.ms} ms at the release of ${bound.hold}, which ${bound.kept_view ? "kept that part of the view from being shown" : "only delayed the mark"}`;
  return {
    cause: `${unpainted}; ${evidence}`,
    decisionMs,
    ms: null,
    noFigure: false,
    taggedNothing,
  };
}

/** On the base, the placement that explains a decision's run over the bound, where the bound's
 *  evidence shows it: the view stood at another decision's card while this one's card stayed
 *  below the scroller's view, even where the block around the card reached into it. `main`'s own
 *  mark reads the card alone, so such a press never ends there. */
function basePlacementCause({ atBound }: PressRecord): string | null {
  if (atBound === null || atBound.scroller === null) return null;
  const { cardInView, scroller } = atBound;
  if (cardInView === undefined || cardInView === null) return null;
  const cards = atBound.matches.filter(({ card }) => card === true);
  const below =
    cards.length > 0 && cards.every(({ box }) => box !== null && box.top >= scroller.bottom);
  return below
    ? `the base left the view at another decision's card (${cardInView}), with this decision's card below the scroller's view`
    : null;
}

/** On the candidate, what records the cause of a run over the bound: its mark names its own read
 *  still out at the bound (`request_pending` with `request_route`), or the pane at the bound held
 *  a piece of the result in the page but hidden, which names the part that stalled. */
function candidateBoundCause({ atBound }: PressRecord, mark: Mark | undefined): string | null {
  if (mark?.requestPending === true && mark.requestRoute !== undefined) {
    return `the press's own read ${mark.requestRoute} was still out at the bound`;
  }
  const hiddenBy = atBound?.matches.find((match) => match.hiddenBy !== null)?.hiddenBy;
  return hiddenBy === undefined || hiddenBy === null
    ? null
    : `the result stood in the page hidden by ${hiddenBy} at the bound`;
}

/** Why a run over the bound fails the bound gate, naming the evidence it lacked, so the cause
 *  record can name the telemetry work that would have decided it: an unknown class, or, on the
 *  candidate, late content with no recorded cause. The base's runs are figures, never a verdict,
 *  so its late content needs none. */
function boundOffence(
  { atBound, inputAt, probe }: PressRecord,
  mark: Mark | undefined,
  boundClass: BoundClass | null,
  boundCause: string | null,
  base: boolean
): string | null {
  if (boundClass === "unknown") {
    const why =
      atBound === null
        ? "atBound null"
        : probe !== null && inputAt === null
          ? "the press recorded no input"
          : "the result stood visible in the scroller at the bound, which only profile mode's probe tells from a missing paint observation";
    const route = mark?.requestRoute === undefined ? ["no request_route"] : [];
    return `unexplained: ${[why, ...route].join(", and ")}`;
  }
  if (boundClass !== "late content" || base || boundCause !== null) return null;
  const missing = [
    mark?.requestRoute === undefined
      ? "no request_route"
      : `request_route ${mark.requestRoute} not pending at the bound`,
    atBound === null ? "atBound null" : "no hidden part of the result at the bound",
  ];
  return `no recorded cause: ${missing.join(", and ")}`;
}

/** The responses to the reads the press sent from its input: each resource, those before the
 *  input first, takes the first untaken response of its URL, as `pressLines` pairs them. */
function responsesFromInput({ prePress, resources, responses }: PressRecord): ResponseEntry[] {
  const left = [...responses];
  const take = (resource: ResourceEntry) => {
    const at = left.findIndex((response) => response.url === resource.name);
    return at === -1 ? [] : left.splice(at, 1);
  };
  for (const resource of prePress) take(resource);
  return resources.flatMap(take);
}

/** Why a press whose page made no mark is a failed or an abandoned attempt, where its record
 *  shows why: its own read (`OWN_READS`; every read it sent, for a kind drawn from the Inbox row)
 *  answered only errors, or the page was hidden after the input. */
function unmarkedAttempt(
  press: PressRecord
): { readonly outcome: "failed" | "abandoned"; readonly evidence: string } | null {
  const own = OWN_READS[press.kind];
  const reads = responsesFromInput(press).filter(
    ({ method, url }) => method === "GET" && (own === undefined || own.test(url))
  );
  if (reads.length > 0 && reads.every(({ status }) => status >= 400)) {
    const byPath = new Map<string, number[]>();
    for (const { status, url } of reads) {
      const path = new URL(url).pathname;
      byPath.set(path, [...(byPath.get(path) ?? []), status]);
    }
    return {
      evidence: [...byPath]
        .map(([path, statuses]) => `GET ${path} answered ${statuses.join(", ")}`)
        .join("; "),
      outcome: "failed",
    };
  }
  const { inputAt } = press;
  const hidden =
    inputAt === null
      ? undefined
      : press.visibility?.find(({ at, state }) => state === "hidden" && at >= inputAt);
  if (inputAt === null || hidden === undefined) return null;
  return {
    evidence: `the page was hidden ${(hidden.at - inputAt).toFixed(0)} ms after the press`,
    outcome: "abandoned",
  };
}

function passedOpens(
  press: PressRecord,
  rum: readonly RumActionEvent[],
  taken: Set<number>
): PassedOpen[] {
  return press.passedMarks.map((passed): PassedOpen => {
    const copy = receiverCopy(passed, press.session, rum, taken);
    const event = copy === undefined ? undefined : rum[copy];
    if (event === undefined) return { outcome: "undelivered", startMs: null };
    const pressToMark = passed.context.press_to_mark_ms;
    const lead = typeof pressToMark === "number" ? pressToMark : 0;
    const startMs = event.date - lead - press.clickedAt;
    const byKey =
      press.input.kind === "keys" && press.inputAt !== null && passed.at - lead < press.inputAt;
    return {
      outcome: startMs < 0 ? "driver move" : byKey ? "abandoned" : "unexplained",
      startMs,
    };
  });
}

function judgePress(
  press: PressRecord,
  seed: RunInput["seed"],
  rum: readonly RumActionEvent[],
  taken: Set<number>,
  probed: boolean,
  base: boolean,
  cannotComplete: string | undefined
): PressJudgement {
  const copy = receiverCopy(press.mark, press.session, rum, taken);
  const event = copy === undefined ? undefined : rum[copy];
  const mark = event === undefined || copy === undefined ? undefined : projected(event, copy);
  const markClass = event === undefined ? null : markClassOf(mark);
  const driverError = press.landed !== press.row.row;
  const attempt =
    !driverError && event === undefined && press.mark === null ? unmarkedAttempt(press) : null;
  const reachedBound = press.inputAt !== null && press.endedAt - press.inputAt >= BOUND_MS;
  const boundRun =
    attempt === null &&
    (markClass === "bound" || (event === undefined && (press.atBound !== null || reachedBound)));
  // A kind the base cannot complete keeps no figure, but each of its runs over the bound still
  // takes the class its own evidence gives, never one the kind decides.
  const boundCause = !boundRun
    ? null
    : base
      ? basePlacementCause(press)
      : candidateBoundCause(press, mark);
  const boundClass = boundRun
    ? base && boundCause !== null
      ? "late content"
      : boundClassOf(press)
    : null;
  const { completeness, thread } =
    markClass === "native" ? threadAtMark(press, seed) : { completeness: [], thread: null };
  const endedOn = markClass === "native" && press.atMark !== null ? endingOf(press.atMark) : null;
  const credit = markClass === "native" ? creditOf(press, mark) : null;
  const whole = markClass === "native" ? wholeOf(press, seed.texts) : null;
  const probe = probed ? probeJudgementOf(press, mark, cannotComplete) : null;
  const noFigure =
    cannotComplete !== undefined
      ? `no figure, ${cannotComplete}`
      : probe?.noFigure === true
        ? probe.cause
        : null;
  const missingObservation =
    !driverError &&
    !boundRun &&
    event !== undefined &&
    noFigure === null &&
    (probe === null ? markClass === "estimate" : probe.ms === null);
  const missed = mark?.missedPaint;
  return {
    attemptEvidence: attempt?.evidence ?? null,
    boundCause,
    boundClass,
    boundOffence: boundOffence(press, mark, boundClass, boundCause, base),
    byLowerBound: missingObservation && mark !== undefined && aboveByLowerBound(mark, GATE_P90_MS),
    completeness,
    credit,
    endedOn,
    index: press.index,
    kind: press.kind,
    landed: press.landed,
    layout: press.layout,
    mark: event !== undefined ? "delivered" : press.mark === null ? "none" : "undelivered",
    markClass,
    membership: driverError ? [] : membershipOf(press, seed.members),
    ms:
      driverError || noFigure !== null || attempt !== null
        ? null
        : boundClass === "late content"
          ? Number.POSITIVE_INFINITY
          : probe !== null
            ? boundRun
              ? null
              : probe.ms
            : markClass === "native" &&
                (credit === null || credit.verdict === "borne out") &&
                whole?.verdict !== "unchecked"
              ? (mark?.elapsed ?? null)
              : null,
    native: readinessOf(press, markClass, seed.members[press.row.row], completeness, endedOn),
    noFigure,
    outcome: driverError
      ? "driver error"
      : attempt !== null
        ? attempt.outcome
        : boundRun
          ? "bound"
          : event === undefined
            ? "no mark"
            : "completed",
    passed: passedOpens(press, rum, taken),
    missedCheck: missed?.incomplete ?? null,
    probe,
    readerResize: missed?.reader_resize === undefined ? null : readerAct(missed.reader_resize),
    ambiguousScroll:
      missed?.ambiguous_scroll === undefined
        ? null
        : { ...readerAct(missed.ambiguous_scroll), limit: missed.ambiguous_scroll.limit },
    readerScroll: missed?.reader_scroll === undefined ? null : readerAct(missed.reader_scroll),
    sequence: press.sequence,
    thread,
    whole,
  };
}

function judgeSequence(
  layout: Layout,
  kind: PressKind,
  sequence: Sequence,
  presses: readonly PressJudgement[],
  size: RunInput["seed"]["size"],
  mode: Mode,
  probed: boolean,
  cannotComplete: string | undefined,
  inputs: readonly PressRecord["input"][]
): { judgement: SequenceJudgement; failures: GateFailure[] } {
  const counted = presses.filter((press) => press.outcome !== "driver error");
  const offending: Record<Exclude<GateName, "p90">, [PressJudgement, string][]> = {
    bound: counted.flatMap((press): [PressJudgement, string][] =>
      press.boundOffence === null ? [] : [[press, press.boundOffence]]
    ),
    driver: presses.flatMap((press) =>
      press.outcome === "driver error" ? [[press, `landed on ${press.landed ?? "no row"}`]] : []
    ),
    marks: counted.flatMap((press) =>
      [
        ...(press.mark === "undelivered"
          ? ["undelivered"]
          : press.outcome === "no mark"
            ? ["none, unexplained: no error status of its own read and no visibility move"]
            : []),
        ...press.passed.flatMap(({ outcome, startMs }) =>
          outcome === "undelivered"
            ? ["an open of another row whose mark the receiver never took"]
            : outcome === "unexplained"
              ? [
                  `an open of another row ${shown(startMs)} ms after the press's first input that no key of the press passed`,
                ]
              : []
        ),
      ].map((why): [PressJudgement, string] => [press, why])
    ),
    membership: counted.flatMap((press) =>
      press.membership.map(({ url, foreign, error }): [PressJudgement, string] => [
        press,
        error === undefined
          ? `${url} held ${foreign} comments of other threads`
          : `${url}: ${error}`,
      ])
    ),
    native: counted.flatMap((press): [PressJudgement, string][] => {
      const refuted: [PressJudgement, string][] =
        press.credit?.verdict === "not borne out"
          ? [[press, `credited end not borne out by the press's record: ${press.credit.why}`]]
          : [];
      if (press.native === null || press.native === "ready") return refuted;
      const why = [
        ...press.completeness,
        ...(press.endedOn?.holder === null
          ? [`${press.endedOn.tag} ${JSON.stringify(press.endedOn.words)}`]
          : []),
      ];
      return [
        [press, why.length === 0 ? press.native : `${press.native}: ${why.join("; ")}`],
        ...refuted,
      ];
    }),
    whole: counted.flatMap((press): [PressJudgement, string][] =>
      press.whole?.verdict === "short" ? [[press, press.whole.why.join("; ")]] : []
    ),
    ambiguous: counted.flatMap((press) =>
      press.ambiguousScroll === null
        ? []
        : [
            [
              press,
              `a scroll ${press.ambiguousScroll.at} ms after the press${press.ambiguousScroll.beforePaint ? `${BEFORE_PAINT},` : ""} could not be told from the page's own (${press.ambiguousScroll.limit}), and the lab's driver never scrolls`,
            ],
          ]
    ),
    resize: counted.flatMap((press) =>
      press.readerResize === null
        ? []
        : [
            [
              press,
              `the reader resized the window ${press.readerResize.at} ms after the press${paintNote(press.readerResize)}, which the lab's driver never does`,
            ],
          ]
    ),
    scroll: counted.flatMap((press) =>
      press.readerScroll === null
        ? []
        : [
            [
              press,
              `the reader scrolled ${press.readerScroll.at} ms after the press${paintNote(press.readerScroll)}, which the lab's driver never does`,
            ],
          ]
    ),
  };
  const values = presses.flatMap((press) => (press.ms === null ? [] : [press.ms]));
  const attempts = counted.filter(
    (press) =>
      (press.outcome === "failed" || press.outcome === "abandoned") && press.noFigure === null
  ).length;
  // Above the target with no time: only its side of the target reaches the 90th percentile.
  const lowerBound = presses.filter((press) => press.byLowerBound).length;
  const above = lowerBound + attempts;
  const noFigure = counted.filter((press) => press.noFigure !== null).length;
  const unknown = presses.length - values.length - above - noFigure;
  const aboveTarget = Array<number>(above).fill(Number.POSITIVE_INFINITY);
  const low = quantile([...values, ...aboveTarget, ...Array<number>(unknown).fill(0)], 0.9);
  const high = quantile(
    [...values, ...aboveTarget, ...Array<number>(unknown).fill(Number.POSITIVE_INFINITY)],
    0.9
  );
  const range: [number, number] | null = low === null || high === null ? null : [low, high];
  const p90 = ((): { decision: Decision; note: string | null } => {
    if (cannotComplete !== undefined) {
      return { decision: "not gating", note: `no figure: ${cannotComplete}` };
    }
    if (probed) {
      return {
        decision: "not gating",
        note: "a probe run, whose times are the insertion probe's ends, figures beside the candidate's",
      };
    }
    if (mode === "profile") {
      return {
        decision: "not gating",
        note: "a profile run, whose times hold the profiler's and the trace's own work",
      };
    }
    if (size !== "production") return { decision: "not decided", note: `a ${size} seed` };
    if (presses.length < REQUIRED_PRESSES || range === null) {
      return { decision: "not decided", note: `${presses.length} presses of ${REQUIRED_PRESSES}` };
    }
    const [lowest, highest] = range;
    const between =
      unknown === 0 ? `${shown(lowest)} ms` : `${shown(lowest)} to ${shown(highest)} ms`;
    const byBound = [
      ...(lowerBound === 0
        ? []
        : [`, ${lowerBound} opens counted above the target by their lower bound`]),
      ...(attempts === 0
        ? []
        : [`, ${attempts} failed or abandoned attempts placed over the target`]),
    ].join("");
    if (highest <= GATE_P90_MS) return { decision: "pass", note: null };
    if (lowest > GATE_P90_MS)
      return { decision: "fail", note: `the 90th percentile is ${between}${byBound}` };
    return {
      decision: "not decided",
      note: `${unknown} opens of unknown time put the 90th percentile at ${between}${byBound}`,
    };
  })();
  const pointerInputs = inputs.filter((input) => input.kind === "pointer").length;
  const keyboardInputs = inputs.filter(
    (input) => input.kind === "keys" && input.keys.length > 0
  ).length;
  const missingMixedInputs =
    sequence === "repeated" &&
    presses.length >= REQUIRED_PRESSES &&
    (pointerInputs === 0 || keyboardInputs === 0);
  const gates: Record<GateName, Decision> = {
    bound: offending.bound.length > 0 ? "fail" : "pass",
    driver: offending.driver.length > 0 || missingMixedInputs ? "fail" : "pass",
    marks: offending.marks.length > 0 ? "fail" : "pass",
    membership: offending.membership.length > 0 ? "fail" : "pass",
    native: offending.native.length > 0 ? "fail" : "pass",
    whole: offending.whole.length > 0 ? "fail" : "pass",
    p90: p90.decision,
    resize: offending.resize.length > 0 ? "fail" : "pass",
    ambiguous: offending.ambiguous.length > 0 ? "fail" : "pass",
    scroll: offending.scroll.length > 0 ? "fail" : "pass",
  };
  const failures: GateFailure[] = Object.entries(offending).flatMap(([gate, entries]) =>
    entries.length === 0
      ? []
      : [
          {
            detail: entries
              .map(([press, why]) => `${press.sequence}-${press.index} (${why})`)
              .join(", "),
            gate: gate as GateName,
            kind,
            layout,
            sequence,
          },
        ]
  );
  if (p90.decision === "fail") {
    failures.push({ detail: p90.note ?? "", gate: "p90", kind, layout, sequence });
  }
  if (missingMixedInputs) {
    failures.push({
      detail: `mixed inputs required; dispatched ${pointerInputs} pointer and ${keyboardInputs} keyboard opens`,
      gate: "driver",
      kind,
      layout,
      sequence,
    });
  }
  const count = (test: (press: PressJudgement) => boolean) => presses.filter(test).length;
  return {
    failures,
    judgement: {
      counts: {
        abandoned: count((press) => press.outcome === "abandoned"),
        byLowerBound: lowerBound,
        driverErrors: offending.driver.length,
        failed: count((press) => press.outcome === "failed"),
        lateContent: count((press) => press.boundClass === "late content"),
        missingPaint: count((press) => press.boundClass === "missing paint observation"),
        noElementPaint: count((press) => press.native === "no element paint"),
        wholeUnchecked: counted.filter((press) => press.whole?.verdict === "unchecked").length,
        noFigure,
        noMark: count((press) => press.mark === "none"),
        readerResize: offending.resize.length,
        ambiguousScroll: offending.ambiguous.length,
        readerScroll: offending.scroll.length,
        taggedNothing: counted.filter((press) => press.probe?.taggedNothing === true).length,
        undelivered: count((press) => press.mark === "undelivered"),
        unknownBound: count((press) => press.boundClass === "unknown"),
      },
      gates,
      kind,
      layout,
      max: quantile(values, 1),
      n: presses.length,
      p50: quantile(values, 0.5),
      p90: quantile(values, 0.9),
      p90Note: p90.note,
      p90Range: range,
      sequence,
    },
  };
}

/** Whether `value` is text with something in it. */
const written = (value: unknown): value is string =>
  typeof value === "string" && value.trim() !== "";

/** Why a stored sizing figure in `unit` cannot stand as a coverage figure, each a problem; none
 *  where it can. Every figure, whatever its label, names its source and its provenance: the read
 *  that gave it, read-only, permitted (`SIZING_READS`) and with the reader's own access, in the
 *  figure's own unit, so no count or ratio is taken from another unit, and how that read ended,
 *  which a figure labelled measured needs complete, and the Dispatch comment that records it; an
 *  unknown figure holds no value and gives its reason. */
function figureProblems(stored: unknown, unit: SizingUnit): string[] {
  if (stored === null || typeof stored !== "object") return ["no figure"];
  const { label, value, reason, source, record, time, encoding, scope, limits } =
    stored as Partial<SizingFigure>;
  const problems: string[] = [];
  if (!SIZING_LABELS.some((known) => known === label)) problems.push("no label");
  if (label === "unknown") {
    if (value !== undefined) problems.push(`an unknown figure holds the value ${value}`);
    if (!written(reason)) problems.push("an unknown figure with no reason");
  } else if (typeof value !== "number" || !Number.isFinite(value)) {
    problems.push("no value");
  }
  const provenance: [string, unknown][] = [
    ["record", record],
    ["time", time],
    ["encoding", encoding],
    ["read scope", scope],
    ["limits", limits],
  ];
  for (const [name, field] of provenance) if (!written(field)) problems.push(`no ${name}`);
  if (source === null || typeof source !== "object") return [...problems, "no source"];
  const {
    read,
    request,
    credential,
    ended,
    unit: measured,
  } = source as Partial<Record<keyof SizingSource, unknown>>;
  if (!written(read)) problems.push("its source names no read");
  else if (!Object.hasOwn(SIZING_READS, read)) {
    problems.push(`its source's read ${read} is not a permitted read`);
  }
  if (!written(request)) problems.push("its source names no request");
  else if (read === "Dispatch read" && !request.startsWith("GET ")) {
    problems.push(`its read ${request} is not read-only`);
  }
  if (credential !== "own") {
    problems.push(
      `its read used ${written(credential) ? credential : "no named access"}, not the reader's own access`
    );
  }
  if (measured !== unit) problems.push(`its read measured ${measured ?? "no unit"}, not ${unit}`);
  if (ended !== "complete" && ended !== "refused" && ended !== "partial") {
    problems.push("its source says not how its read ended");
  } else if (label === "measured" && ended !== "complete") {
    problems.push(`a ${ended} read labelled measured`);
  }
  return problems;
}

/** The coverage of one figure, `list` in `unit`: each provenance problem, else, for a known figure,
 *  a shortfall where the seed's size `measured` is under it or unknown. */
function figureCoverage(
  list: string,
  unit: SizingUnit,
  figure: SizingFigure | undefined,
  measured: unknown
): CoverageFailure[] {
  const problems = figureProblems(figure, unit);
  if (problems.length > 0) return problems.map((problem) => ({ list, problem, unit }));
  if (figure?.label === "unknown" || figure?.value === undefined) return [];
  const target = figure.value;
  if (typeof measured !== "number" || !Number.isFinite(measured)) {
    return [{ list, size: null, target, unit }];
  }
  return measured < target ? [{ list, size: measured, target, unit }] : [];
}

/** The replies the seed recorded of a thread figure's row: its members past its root (a
 *  decision-reply's members are its ask's replies alone), or, for an ask's row with no members,
 *  the ask's replies `seed.json` holds; null where it recorded neither. */
function recordedReplies(seed: JudgedSeed, kind: PressKind, row: string): number | null {
  const members = seed.members[row];
  if (members !== undefined) return members.length - (kind === "decision-reply" ? 0 : 1);
  return seed.askThreads?.[row]?.length ?? null;
}

/** The `coverage` gate over a production seed: each list at every known figure of its units, each
 *  kind's thread at its figure in replies, the generated documents at the largest spec and
 *  decision documents' sections, each figure with its provenance (`figureProblems`); an anchored
 *  row of the spec and of the project document within `ANCHOR_REACH` sections of each end; and
 *  alice's read of her conversations with the session holding more than `AGENT_READ_WINDOW` roots,
 *  her older unread conversation outside the newest of them, so that neither a display fold nor a
 *  read capped at that many covers the seed whole. */
function coverageOf(seed: JudgedSeed): CoverageFailure[] {
  if (seed.size !== "production") return [];
  const failures: CoverageFailure[] = [];
  for (const [list, { size, target }] of Object.entries(seed.lists)) {
    for (const unit of Object.keys(target) as (keyof ListSize)[]) {
      failures.push(...figureCoverage(list, unit, target[unit], size[unit]));
    }
  }
  for (const kind of THREAD_FIGURE_KINDS) {
    const thread = seed.threads?.[kind];
    failures.push(
      ...figureCoverage(
        `threads.${kind}`,
        "replies",
        thread?.figure,
        thread === undefined ? null : recordedReplies(seed, kind, thread.row)
      )
    );
  }
  for (const kind of WIRE_FIGURE_KINDS) {
    const wire = seed.threads?.[kind]?.wire;
    failures.push(...figureCoverage(`threads.${kind}`, "wire", wire?.figure, wire?.size));
  }
  for (const document of ["spec", "decisions"] as const) {
    failures.push(
      ...figureCoverage(
        `documents.${document}`,
        "sections",
        seed.documents?.figures?.[document],
        seed.documents?.sections
      )
    );
  }
  const text = seed.documents?.text;
  for (const [list, figure, size] of [
    ["documents.spec", "specText", text?.spec],
    ["documents.decisions", "decisionsText", text?.decisions],
    ["documents.retiredDecisions", "decisionsText", text?.retiredDecisions],
  ] as const) {
    failures.push(...figureCoverage(list, "text", seed.documents?.figures?.[figure], size));
  }
  const sections = seed.documents?.sections;
  for (const document of ["spec", "projectDocument"] as const) {
    const list = `anchors.${document}`;
    const anchored = seed.anchors?.[document];
    if (anchored === undefined || typeof sections !== "number") {
      failures.push({ list, problem: "the seed recorded no anchored sections", unit: "sections" });
      continue;
    }
    const at = Object.values(anchored).sort((left, right) => left - right);
    const where = `anchored at sections ${at.join(", ")} of ${sections}`;
    if (!at.some((section) => section < ANCHOR_REACH)) {
      failures.push({
        list,
        problem: `no anchored row in its first ${ANCHOR_REACH} sections (${where})`,
        unit: "sections",
      });
    }
    if (!at.some((section) => section >= sections - ANCHOR_REACH)) {
      failures.push({
        list,
        problem: `no anchored row in its last ${ANCHOR_REACH} sections (${where})`,
        unit: "sections",
      });
    }
  }
  const roots: unknown = seed.lists.agents.size.roots;
  if (typeof roots !== "number" || !(roots > AGENT_READ_WINDOW)) {
    failures.push({
      list: "agents",
      problem: `the read holds ${typeof roots === "number" ? roots : "an unknown number of"} roots, no more than the newest ${AGENT_READ_WINDOW} it keeps whatever their read state, so a read capped there covers it whole`,
      unit: "roots",
    });
  }
  const window = seed.agentWindow;
  if (window === undefined) {
    failures.push({
      list: "agents",
      problem: "the seed recorded no shape of the agent read",
      unit: "roots",
    });
  } else if (window.olderOutsideNewest !== true) {
    failures.push({
      list: "agents",
      problem: `alice's older unread conversation stands inside the newest ${AGENT_READ_WINDOW} of the read, ${window.newerRoots === null ? "or not in the read at all" : `after ${window.newerRoots} roots`}`,
      unit: "roots",
    });
  }
  return failures;
}

/** The gates of `c-open` over a stored run, for each case the run names or holds presses of. */
export function judgeRun({ presses, rum, run, seed }: RunInput): Judgement {
  const taken = new Set<number>();
  const probed = run.probe === "insertion";
  const base = run.placement?.side === "base";
  const cannotComplete = (kind: PressKind) => (base ? BASE_CANNOT_COMPLETE[kind] : undefined);
  const judged = presses.map((press) =>
    judgePress(press, seed, rum, taken, probed, base, cannotComplete(press.kind))
  );
  const cases = new Set(
    run.layouts.flatMap((layout) => run.kinds.map((kind) => `${layout}/${kind}`))
  );
  for (const press of presses) cases.add(`${press.layout}/${press.kind}`);
  const sequences: SequenceJudgement[] = [];
  const failures: GateFailure[] = [];
  for (const layout of LAYOUT_NAMES) {
    for (const kind of PRESS_KINDS) {
      if (!cases.has(`${layout}/${kind}`)) continue;
      for (const sequence of SEQUENCES) {
        const result = judgeSequence(
          layout,
          kind,
          sequence,
          judged.filter(
            (press) => press.layout === layout && press.kind === kind && press.sequence === sequence
          ),
          seed.size,
          run.mode ?? "gate",
          probed,
          cannotComplete(kind),
          presses
            .filter(
              (press) =>
                press.layout === layout && press.kind === kind && press.sequence === sequence
            )
            .map((press) => press.input)
        );
        sequences.push(result.judgement);
        failures.push(...result.failures);
      }
    }
  }
  const undecided = sequences.some((entry) => entry.gates.p90 === "not decided");
  const coverage = coverageOf(seed);
  const [verdict, exitCode]: [Decision, Judgement["exitCode"]] =
    failures.length > 0 || coverage.length > 0
      ? ["fail", 1]
      : undecided
        ? ["not decided", 3]
        : ["pass", 0];
  return {
    byLowerBound: judged.filter((press) => press.byLowerBound).length,
    coverage,
    exitCode,
    failures,
    presses: judged,
    sequences,
    verdict,
  };
}

// --- where the run ran -------------------------------------------------------------------------

/** A pressure file the run read: the node's, which every pod on the node adds to, or the run's own
 *  container's. */
type PressureSource = "node io" | "node cpu" | "cgroup io" | "cgroup cpu";

/** One line of one pressure file over the timed presses: the stall it counted between the reading
 *  before the first press and the one after the last, in microseconds and as a share of the time
 *  between them, and its 10 s and 60 s averages, in percent, at each end. */
interface PressureSpan {
  readonly source: PressureSource;
  readonly line: "some" | "full";
  readonly stallUs: number;
  readonly share: number;
  readonly start: { readonly avg10: number; readonly avg60: number };
  readonly end: { readonly avg10: number; readonly avg60: number };
}

/** The node and pod the run ran on and the pressure over its timed presses, so a stall another
 *  tenant of the node caused shows in the run's own record. `spans` is null for a run recorded
 *  before the spec read the pressure. */
export interface TimedPhasePressure {
  readonly node: string | null;
  readonly pod: string | null;
  readonly from: string | null;
  readonly to: string | null;
  readonly spans: readonly PressureSpan[] | null;
}

export function timedPhasePressure(head: RunHead, run: RunShape): TimedPhasePressure {
  const where = { node: head.node ?? null, pod: head.pod ?? null };
  if (run.pressure === undefined) return { ...where, from: null, spans: null, to: null };
  const { start, end } = run.pressure;
  const microseconds = (Date.parse(end.at) - Date.parse(start.at)) * 1000;
  const files: [PressureSource, PressureFile | null, PressureFile | null][] = [
    ["node io", start.node.io, end.node.io],
    ["node cpu", start.node.cpu, end.node.cpu],
    ["cgroup io", start.cgroup.io, end.cgroup.io],
    ["cgroup cpu", start.cgroup.cpu, end.cgroup.cpu],
  ];
  const spans = files.flatMap(([source, first, last]) =>
    (["some", "full"] as const).flatMap((line): PressureSpan[] => {
      const before: PressureLine | null = first?.[line] ?? null;
      const after: PressureLine | null = last?.[line] ?? null;
      if (before === null || after === null) return [];
      const stallUs = after.total - before.total;
      return [
        {
          end: { avg10: after.avg10, avg60: after.avg60 },
          line,
          share: microseconds > 0 ? stallUs / microseconds : 0,
          source,
          stallUs,
          start: { avg10: before.avg10, avg60: before.avg60 },
        },
      ];
    })
  );
  return { ...where, from: start.at, spans, to: end.at };
}

/** The report's verdict, with the node the run ran on and the pressure over its timed presses
 *  beside it. */
export function verdictLines(judgement: Judgement, pressure: TimedPhasePressure): string[] {
  const named = (value: string | null) => (value === null ? "not recorded" : `\`${value}\``);
  const spans =
    pressure.spans === null
      ? ["Pressure over the timed presses: not recorded."]
      : [
          `Pressure over the timed presses, ${pressure.from} to ${pressure.to} (stall, its share of that time, avg10 and avg60 at the start and the end):`,
          ...(pressure.spans.length === 0
            ? ["- no pressure file was readable."]
            : pressure.spans.map(
                ({ source, line, stallUs, share, start, end }) =>
                  `- ${source} ${line}: ${stallUs} µs (${(share * 100).toFixed(1)}%), avg10 ${start.avg10} → ${end.avg10}, avg60 ${start.avg60} → ${end.avg60}`
              )),
        ];
  return [
    `Verdict: **${judgement.verdict}** (exit ${judgement.exitCode}).`,
    "",
    `Node ${named(pressure.node)}, pod ${named(pressure.pod)}.`,
    ...spans,
  ];
}

// --- the stored run ----------------------------------------------------------------------------

interface StoredRun {
  readonly head: RunHead;
  readonly run: RunShape & SideOf;
  readonly seed: JudgedSeed;
  readonly rum: readonly RumActionEvent[];
  readonly presses: readonly PressRecord[];
}

function readJson<T>(path: string): T {
  return JSON.parse(readFileSync(path, "utf8")) as T;
}

const PRESS_FILE = /^(first|repeated)-(\d+)\.json$/;

function readRun(out: string): StoredRun {
  const presses: PressRecord[] = [];
  for (const layout of LAYOUT_NAMES) {
    for (const kind of PRESS_KINDS) {
      const directory = join(out, layout, kind);
      if (!existsSync(directory)) continue;
      const files = readdirSync(directory).filter((file) => PRESS_FILE.test(file));
      const records = files.map((file) => {
        const path = join(directory, file);
        const record = readJson<PressRecord>(path);
        checkPressReads(record, path);
        return record;
      });
      records.sort(
        (left, right) =>
          SEQUENCES.indexOf(left.sequence) - SEQUENCES.indexOf(right.sequence) ||
          left.index - right.index
      );
      presses.push(...records);
    }
  }
  return {
    head: readJson(join(out, "head.json")),
    presses,
    rum: readJson(join(out, "rum.json")),
    run: readJson(join(out, "run.json")),
    seed: readJson(join(out, "seed.json")),
  };
}

// --- the access log ----------------------------------------------------------------------------

interface PressUsage {
  readonly layout: Layout;
  readonly kind: PressKind;
  readonly sequence: Sequence;
  readonly index: number;
  readonly requests: number;
  readonly encodedBytes: number;
  readonly decodedBytes: number;
  /** The handler time of the requests joined to an access line, `joined` of `requests`; null
   *  where a joined line gives none. */
  readonly handlerMs: number | null;
  readonly joined: number;
}

/** The requests `resources` of `press` came to: their count, their wire (encoded) and decoded body
 *  bytes, and the handler time of those the access log joins (`lines`). */
function usageOf(
  press: PressRecord,
  resources: readonly ResourceEntry[],
  lines: ReadonlyMap<ResourceEntry, AccessLine>
): PressUsage {
  const sum = (values: readonly number[]) => values.reduce((total, value) => total + value, 0);
  const joined = resources.flatMap((resource) => lines.get(resource) ?? []);
  const handlerTimes = joined.flatMap((line) => (line.elapsedMs === null ? [] : [line.elapsedMs]));
  return {
    decodedBytes: sum(resources.map((resource) => resource.decodedBodySize)),
    encodedBytes: sum(resources.map((resource) => resource.encodedBodySize)),
    handlerMs: handlerTimes.length < joined.length ? null : sum(handlerTimes),
    index: press.index,
    joined: joined.length,
    kind: press.kind,
    layout: press.layout,
    requests: resources.length,
    sequence: press.sequence,
  };
}

// --- attribution: source maps ------------------------------------------------------------------

interface ProfileNode {
  readonly id: number;
  readonly callFrame: {
    functionName: string;
    url: string;
    lineNumber: number;
    columnNumber: number;
  };
}

type TraceMapping = {
  TraceMap: new (map: string) => unknown;
  originalPositionFor: (
    map: unknown,
    position: { line: number; column: number }
  ) => { source: string | null; line: number | null; name: string | null };
};

/** The source-map reader Vite installs, found in Bun's store, since `@legion/dispatch` does not
 *  declare it and an isolated install links only declared packages (as
 *  `scripts/e2e/dispatch-browser-timing/placement-profile.mjs` finds it). */
async function traceMapping(): Promise<TraceMapping> {
  const store = join(process.cwd(), "../../node_modules/.bun");
  const found = readdirSync(store)
    .filter((name) => name.startsWith("@jridgewell+trace-mapping@"))
    .sort()
    .at(-1);
  if (found === undefined) throw new Error(`no @jridgewell/trace-mapping under ${store}`);
  return (await import(
    join(store, found, "node_modules/@jridgewell/trace-mapping/dist/trace-mapping.mjs")
  )) as TraceMapping;
}

type PlaceOf = (frame: ProfileNode["callFrame"]) => { module: string; fn: string };

/** A frame's place in the source: its module (a package, or a file of this repository) and its
 *  function, through the build's source map. */
function sourcePlaces(mapping: TraceMapping, dist: string): PlaceOf {
  const maps = new Map<string, unknown>();
  const mapFor = (url: string): unknown => {
    const file = basename(new URL(url, "http://x").pathname);
    if (!maps.has(file)) {
      const path = join(dist, "source-maps", `${file}.map`);
      maps.set(file, existsSync(path) ? new mapping.TraceMap(readFileSync(path, "utf8")) : null);
    }
    return maps.get(file);
  };
  return (frame) => {
    if (frame.url === "") {
      return { fn: frame.functionName || "(anonymous)", module: frame.functionName || "(native)" };
    }
    const map = mapFor(frame.url);
    if (map === null || map === undefined) {
      return { fn: frame.functionName || "(anonymous)", module: basename(frame.url) };
    }
    const position = mapping.originalPositionFor(map, {
      column: frame.columnNumber,
      line: frame.lineNumber + 1,
    });
    const source = position.source ?? basename(frame.url);
    const packageMatch = /node_modules\/(?:\.bun\/[^/]+\/node_modules\/)?((?:@[^/]+\/)?[^/]+)/.exec(
      source
    );
    const module = packageMatch?.[1] ?? source.replace(/^.*?packages\//, "packages/");
    return {
      fn: `${frame.functionName || position.name || "(anonymous)"} ${module}:${position.line ?? "?"}`,
      module,
    };
  };
}

// --- attribution: the trace --------------------------------------------------------------------

interface TraceEvent {
  readonly name: string;
  readonly ph: string;
  readonly ts: number;
  readonly dur?: number;
  readonly pid: number;
  readonly tid: number;
  readonly cat: string;
  readonly args?: { data?: { type?: string }; name?: string };
}

interface Trace {
  /** The renderer main thread's events. */
  readonly onMain: TraceEvent[];
  /** The trace's time (microseconds) of the press's input event, where found. */
  readonly inputTs: number | undefined;
}

/** The trace of a press, whose input is its `pointerdown` or the last of its `keydown`s. */
function loadTrace(path: string, input: PressRecord["input"]["kind"]): Trace {
  const parsed = JSON.parse(readFileSync(path, "utf8")) as
    | { traceEvents: TraceEvent[] }
    | TraceEvent[];
  const events = Array.isArray(parsed) ? parsed : parsed.traceEvents;
  const main = events.find(
    (event) => event.name === "thread_name" && event.args?.name === "CrRendererMain"
  );
  const onMain = events.filter(
    (event) => main !== undefined && event.pid === main.pid && event.tid === main.tid
  );
  const dispatched = onMain.filter(
    (event) =>
      event.name === "EventDispatch" &&
      event.args?.data?.type === (input === "pointer" ? "pointerdown" : "keydown")
  );
  return { inputTs: (input === "pointer" ? dispatched[0] : dispatched.at(-1))?.ts, onMain };
}

/** The main thread's self time by trace event name in [from, to] (trace microseconds), in ms. */
function selfByName(trace: Trace, from: number, to: number): Record<string, number> {
  const selfMs = tally();
  const spans = trace.onMain
    .filter((event) => event.ph === "X" && event.dur !== undefined)
    .filter((event) => event.ts + (event.dur ?? 0) > from && event.ts < to)
    .sort((left, right) => left.ts - right.ts || (right.dur ?? 0) - (left.dur ?? 0));
  const stack: { end: number; name: string; childUs: number; ownUs: number }[] = [];
  const close = (until: number) => {
    while (stack.length > 0 && (stack.at(-1)?.end ?? 0) <= until) {
      const done = stack.pop();
      if (done === undefined) break;
      selfMs[done.name] = (selfMs[done.name] ?? 0) + Math.max(0, done.ownUs - done.childUs) / 1000;
      const parent = stack.at(-1);
      if (parent !== undefined) parent.childUs += done.ownUs;
    }
  };
  for (const span of spans) {
    close(span.ts);
    const end = span.ts + (span.dur ?? 0);
    stack.push({
      childUs: 0,
      end,
      name: span.name,
      ownUs: Math.min(end, to) - Math.max(span.ts, from),
    });
  }
  close(Number.POSITIVE_INFINITY);
  return selfMs;
}

/** The time in [from, to] (trace microseconds) the main thread ran a task, in ms. */
function busyMs(trace: Trace, from: number, to: number): number {
  let total = 0;
  let reached = Number.NEGATIVE_INFINITY;
  const tasks = trace.onMain
    .filter(
      (event) =>
        event.ph === "X" &&
        (event.name === "ThreadControllerImpl::RunTask" || event.name === "RunTask")
    )
    .sort((left, right) => left.ts - right.ts);
  for (const task of tasks) {
    const end = task.ts + (task.dur ?? 0);
    const start = Math.max(task.ts, reached, from);
    if (Math.min(end, to) > start) total += Math.min(end, to) - start;
    reached = Math.max(reached, end);
  }
  return total / 1000;
}

// --- attribution: the profile ------------------------------------------------------------------

interface CpuProfile {
  readonly nodes: (ProfileNode & { children?: number[] })[];
  readonly startTime: number;
  readonly samples: number[];
  readonly timeDeltas: number[];
}

interface Profile {
  readonly samples: { at: number; weightMs: number; id: number }[];
  readonly nodes: Map<number, ProfileNode>;
  readonly parents: Map<number, number>;
}

function loadProfile(path: string): Profile {
  const profile = readJson<CpuProfile>(path);
  const parents = new Map<number, number>();
  for (const node of profile.nodes) {
    for (const child of node.children ?? []) parents.set(child, node.id);
  }
  let at = profile.startTime;
  const samples = profile.samples.map((id, index) => {
    at += profile.timeDeltas[index] ?? 0;
    return { at, id, weightMs: (profile.timeDeltas[index + 1] ?? 0) / 1000 };
  });
  return { nodes: new Map(profile.nodes.map((node) => [node.id, node])), parents, samples };
}

/** The CPU profile's time in [from, to] (trace microseconds, the profile's own clock), by the
 *  function a sample was in (`byFunction`) and by the innermost function of this repository on
 *  its stack (`byOwn`), which names the component, hook or module the time was spent under. */
function attribute(
  profile: Profile,
  placeOf: PlaceOf,
  from: number,
  to: number
): { byFunction: Record<string, number>; byOwn: Record<string, number> } {
  const byFunction = tally();
  const byOwn = tally();
  for (const sample of profile.samples) {
    if (sample.at < from || sample.at > to) continue;
    const node = profile.nodes.get(sample.id);
    if (node === undefined) continue;
    const self = placeOf(node.callFrame);
    byFunction[self.fn] = (byFunction[self.fn] ?? 0) + sample.weightMs;
    let own = "(no frame of this repository)";
    for (let id: number | undefined = sample.id; id !== undefined; id = profile.parents.get(id)) {
      const frame = profile.nodes.get(id)?.callFrame;
      if (frame === undefined || frame.url === "") continue;
      const place = placeOf(frame);
      if (place.module.startsWith("packages/")) {
        own = place.fn;
        break;
      }
    }
    if (self.module.startsWith("(")) own = self.module;
    byOwn[own] = (byOwn[own] ?? 0) + sample.weightMs;
  }
  return { byFunction, byOwn };
}

// --- attribution: one press --------------------------------------------------------------------

/** The read each kind's result is drawn from: the owner's whole list, or the thread's own read. A
 *  kind with none is drawn from the Inbox row. */
const OWN_READS: Record<PressKind, RegExp | undefined> = {
  agent: /\/api\/v1\/agents\/[^/]+\/messages(\?|$)/,
  "answered-ask": /\/api\/v1\/asks\/[^/?]+(\?|$)/,
  approval: undefined,
  decision: undefined,
  "decision-reply": /\/api\/v1\/asks\/[^/?]+(\?|$)/,
  "document-comment": /\/api\/v1\/(artifacts\/[^/]+\/comments|comments\/[^/?]+)(\?|$)/,
  "issue-comment": /\/api\/v1\/(issues\/[^/]+\/comments|comments\/[^/?]+)(\?|$)/,
  "issue-message": /\/api\/v1\/issues\/[^/]+\/messages(\/[^/?]+)?(\?|$)/,
  "open-ask": undefined,
  "retired-decision": undefined,
  "spec-comment": /\/api\/v1\/(issues\/[^/]+\/comments|comments\/[^/?]+)(\?|$)/,
  "unanchored-document-comment": /\/api\/v1\/(artifacts\/[^/]+\/comments|comments\/[^/?]+)(\?|$)/,
};

/** One part of a press, from its input to its draw: `start` from the input to the first read the
 *  press sent (to the result, where it sent none), `reads` from there to the end of the last read
 *  the result waited on, `build` from there to the frame its result was found visible in, and
 *  `paint` from there to the draw. */
interface Phase {
  readonly label: "start" | "reads" | "build" | "paint";
  readonly ms: number;
  readonly busyMs: number;
  readonly traceSelfMs: Record<string, number>;
  readonly byFunction: Record<string, number>;
  readonly byOwn: Record<string, number>;
}

/** A thread's read-mark write, which no press waits on. */
const isMarkWrite = (path: string) =>
  /\/api\/v1\/me\/(threads|agents)\/[^/]+\/(read|state)$/.test(path);

interface PressParts {
  readonly layout: Layout;
  readonly kind: PressKind;
  readonly sequence: Sequence;
  readonly index: number;
  /** From the input to the probe's draw. */
  readonly pressMs: number | null;
  /** From the input to the result's first element paint, where Element Timing reported one. */
  readonly nativeMs: number | null;
  readonly ownRead: string | null;
  readonly beforeRequestMs: number | null;
  readonly requestMs: number | null;
  readonly serverMs: number | null;
  readonly dbMs: number | null;
  readonly dbCalls: number | null;
  readonly networkMs: number | null;
  readonly transferMs: number | null;
  readonly bodyReadMs: number | null;
  readonly parseMs: number | null;
  readonly drawMs: number | null;
  readonly answeredBytes: number | null;
  readonly reads: {
    path: string;
    startMs: number;
    endMs: number;
    bytes: number;
    serverMs: number | null;
  }[];
  readonly phases: Phase[];
}

function pressParts(
  press: PressRecord & {
    readonly inputAt: number;
    readonly probe: NonNullable<PressRecord["probe"]>;
  },
  base: string,
  lines: Map<ResourceEntry, AccessLine>,
  placeOf: PlaceOf
): PressParts {
  const { inputAt: input, probe } = press;
  const found = probe.found ?? undefined;
  const painted = probe.painted ?? undefined;
  const pressMs = painted === undefined ? null : painted - input;
  const until = found ?? input + BOUND_MS;
  const waited = press.resources.filter(
    (resource) =>
      resource.startTime >= input - 1 &&
      resource.responseEnd <= until &&
      !isMarkWrite(new URL(resource.name).pathname)
  );
  const pattern = OWN_READS[press.kind];
  const own =
    pattern === undefined ? undefined : waited.find((resource) => pattern.test(resource.name));
  const ownPath = own === undefined ? null : new URL(own.name).pathname;
  // The client reads a body through a Response of its own, whose URL is empty: its parse is the
  // one that starts after the read's first byte with as many characters as the read's bytes.
  const json =
    own === undefined
      ? undefined
      : probe.jsonReads.find(
          (entry) =>
            (entry.url === own.name || entry.url === "") &&
            entry.start >= own.responseStart - 1 &&
            Math.abs(entry.chars - own.decodedBodySize) <= Math.max(64, own.decodedBodySize * 0.02)
        );
  const line = own === undefined ? undefined : lines.get(own);
  const requestMs = own === undefined ? null : own.responseStart - own.startTime;
  const trace = loadTrace(`${base}.trace.json`, press.input.kind);
  const profile = loadProfile(`${base}.cpuprofile`);
  const firstRead =
    waited.length === 0 ? until : Math.min(...waited.map((entry) => entry.startTime));
  const lastRead =
    waited.length === 0 ? until : Math.max(...waited.map((entry) => entry.responseEnd));
  const bounds: [Phase["label"], number, number][] = [
    ["start", input, firstRead],
    ["reads", firstRead, lastRead],
    ["build", lastRead, until],
    ["paint", until, painted ?? until],
  ];
  const offset = trace.inputTs === undefined ? undefined : trace.inputTs - input * 1_000;
  const phases = bounds.map(([label, from, to]): Phase => {
    if (offset === undefined) {
      return { busyMs: 0, byFunction: {}, byOwn: {}, label, ms: to - from, traceSelfMs: {} };
    }
    const fromUs = from * 1_000 + offset;
    const toUs = Math.max(from, to) * 1_000 + offset;
    return {
      busyMs: busyMs(trace, fromUs, toUs),
      label,
      ms: Math.max(0, to - from),
      traceSelfMs: selfByName(trace, fromUs, toUs),
      ...attribute(profile, placeOf, fromUs, toUs),
    };
  });
  return {
    answeredBytes: own?.decodedBodySize ?? null,
    beforeRequestMs: own === undefined ? pressMs : own.startTime - input,
    bodyReadMs: json === undefined ? null : json.read - json.start,
    dbCalls: line?.dbCalls ?? null,
    dbMs: line?.dbMs ?? null,
    drawMs:
      painted === undefined
        ? null
        : json !== undefined
          ? painted - json.parsed
          : own !== undefined
            ? painted - own.responseEnd
            : null,
    index: press.index,
    kind: press.kind,
    layout: press.layout,
    nativeMs: probe.native === null ? null : probe.native - input,
    networkMs:
      requestMs === null || line === undefined || line.elapsedMs === null
        ? null
        : requestMs - line.elapsedMs,
    ownRead: ownPath,
    parseMs: json === undefined ? null : json.parsed - json.read,
    phases,
    pressMs,
    reads: waited.map((resource) => {
      const url = new URL(resource.name);
      return {
        bytes: resource.decodedBodySize,
        endMs: resource.responseEnd - input,
        path: url.pathname + url.search,
        serverMs: lines.get(resource)?.elapsedMs ?? null,
        startMs: resource.startTime - input,
      };
    }),
    requestMs,
    sequence: press.sequence,
    serverMs: line?.elapsedMs ?? null,
    transferMs: own === undefined ? null : own.responseEnd - own.responseStart,
  };
}

/** The attribution of each press that kept its profile, its trace and its probe. Trace mapping
 *  loads only when one did. */
async function attributePresses(
  out: string,
  dist: string,
  presses: readonly PressRecord[],
  lines: ReadonlyMap<PressRecord, Map<ResourceEntry, AccessLine>>
): Promise<PressParts[]> {
  const profiled = presses.flatMap((press) => {
    const base = join(out, press.layout, press.kind, `${press.sequence}-${press.index}`);
    const { inputAt, probe } = press;
    return inputAt !== null &&
      probe !== null &&
      existsSync(`${base}.cpuprofile`) &&
      existsSync(`${base}.trace.json`)
      ? [{ base, joined: lines.get(press) ?? new Map(), press: { ...press, inputAt, probe } }]
      : [];
  });
  if (profiled.length === 0) return [];
  const placeOf = sourcePlaces(await traceMapping(), dist);
  return profiled.map(({ base, joined, press }) => pressParts(press, base, joined, placeOf));
}

// --- the report --------------------------------------------------------------------------------

function median(values: readonly (number | null)[]): number | null {
  return quantile(
    values.filter((value): value is number => value !== null),
    0.5
  );
}
/** Totals keyed by a name a profile gives, such as a function's, which can be `constructor` or
 *  `toString`: an object with no prototype, so no such name reads an inherited member. */
function tally(): Record<string, number> {
  return Object.create(null) as Record<string, number>;
}
function top(totals: Record<string, number>, count: number): string {
  return Object.entries(totals)
    .sort((left, right) => right[1] - left[1])
    .slice(0, count)
    .map(([key, ms]) => `${key} ${ms.toFixed(0)} ms`)
    .join("; ");
}
function sumInto(into: Record<string, number>, from: Record<string, number>, share: number): void {
  for (const [key, value] of Object.entries(from)) into[key] = (into[key] ?? 0) + value * share;
}

const sameCase =
  (layout: Layout, kind: PressKind, sequence: Sequence) =>
  (entry: { layout: Layout; kind: PressKind; sequence: Sequence }) =>
    entry.layout === layout && entry.kind === kind && entry.sequence === sequence;

function headLines({ head, run, seed }: StoredRun): string[] {
  const viewports = Object.entries(run.viewports)
    .map(([layout, size]) => `${layout} ${size?.width ?? "?"}×${size?.height ?? "?"}`)
    .join(", ");
  return [
    `- Commit \`${head.commit}\`; runner class ${head.runnerClass ?? "not recorded"}, ${head.gvisor ? "under gVisor" : "not under gVisor"}, ${head.cpus} CPUs; image ${head.image === null ? "not recorded" : `\`${head.image}\``}.`,
    `- Chromium ${run.chromium}; Element Timing ${run.elementTiming ? "supported" : "not supported"}; viewports ${viewports}.`,
    `- Seed ${seed.size}, its sizes beside production's figures under "Sizing".`,
    `- Mode ${run.mode}; insertion probe ${run.probe === "insertion" ? "on" : "off"}; samples ${run.samples}; server processes ${run.processes}; Playwright workers ${run.workers}; from ${run.startedAt} to ${run.endedAt}.`,
  ];
}

/** The units of a list, in the order the report prints them. */
const LIST_UNITS: readonly (keyof ListSize)[] = ["wire", "decoded", "plain", "items", "roots"];

/** A figure as the report prints it beside a size: its value and its label, or, for an unknown
 *  one, its reason and what is then not proved (`unproved`), never a value. */
function figureText(figure: SizingFigure | undefined, unproved: string): string {
  if (figure === undefined) return "no figure";
  if (figure.label === "unknown") return `unknown (${figure.reason ?? "no reason"}): ${unproved}`;
  return `${figure.value ?? "no value"} ${figure.label ?? "no label"}`;
}

/** A table cell of `value`, a dash where there is none. */
function cell(value: unknown): string {
  return value === undefined || value === null || value === ""
    ? "—"
    : String(value).replaceAll("|", "\\|");
}

/** The seed's sizes beside production's figures: each list in each unit, each kind's longest
 *  thread, the generated documents, where the anchored rows stand and the shape of alice's read
 *  of her conversations, then each figure with its provenance. An unknown figure prints as
 *  unknown, with its reason and what it leaves unproved. */
export function sizingLines(seed: JudgedSeed): string[] {
  const shown = (value: unknown) => (typeof value === "number" ? String(value) : "unknown");
  const lists = Object.entries(seed.lists).map(([list, { size, target }]) => {
    const units = LIST_UNITS.filter((unit) => unit in size || unit in target).map((unit) => {
      const figure = target[unit];
      const measured = `${unit} ${shown(size[unit])}`;
      return figure === undefined
        ? `${measured}, no figure`
        : `${measured} against ${figureText(figure, `this list's largest ${unit} is not proved`)}`;
    });
    return `- ${list}: ${units.join("; ")}`;
  });
  const threads = THREAD_FIGURE_KINDS.map((kind) => {
    const thread = seed.threads?.[kind];
    if (thread === undefined) return `- ${kind}: no figure`;
    const replies = recordedReplies(seed, kind, thread.row);
    return `- ${kind} (row \`${thread.row}\`): ${replies === null ? "replies unknown" : `${replies} replies`}, against ${figureText(thread.figure, "this case's largest count is not proved")}`;
  });
  const sectionsUnproved = "the largest document's sections are not proved";
  const anchored = (["spec", "projectDocument"] as const).map((document) => {
    const at = Object.values(seed.anchors?.[document] ?? {}).sort((left, right) => left - right);
    return `${document === "spec" ? "spec" : "project document"} at sections ${at.join(", ") || "none"}`;
  });
  const window = seed.agentWindow;
  const figures: [string, SizingUnit, SizingFigure | undefined][] = [
    ...Object.entries(seed.lists).flatMap(([list, { target }]) =>
      LIST_UNITS.filter((unit) => target[unit] !== undefined).map(
        (unit): [string, SizingUnit, SizingFigure | undefined] => [list, unit, target[unit]]
      )
    ),
    ...THREAD_FIGURE_KINDS.map((kind): [string, SizingUnit, SizingFigure | undefined] => [
      `threads.${kind}`,
      "replies",
      seed.threads?.[kind]?.figure,
    ]),
    ...WIRE_FIGURE_KINDS.map((kind): [string, SizingUnit, SizingFigure | undefined] => [
      `threads.${kind}`,
      "wire",
      seed.threads?.[kind]?.wire?.figure,
    ]),
    ...(["spec", "decisions"] as const).map(
      (document): [string, SizingUnit, SizingFigure | undefined] => [
        `documents.${document}`,
        "sections",
        seed.documents?.figures?.[document],
      ]
    ),
    ...(["specText", "decisionsText"] as const).map(
      (document): [string, SizingUnit, SizingFigure | undefined] => [
        `documents.${document}`,
        "text",
        seed.documents?.figures?.[document],
      ]
    ),
  ];
  return [
    "Each list as the seed grew it, each unit against production's figure (wire: gzip with display trees; decoded: that body decompressed; plain: neither):",
    ...lists,
    "",
    "Each kind's longest thread as seeded, its second row, against production's figure:",
    ...threads,
    "",
    `- Documents: ${shown(seed.documents?.sections)} sections; the largest spec ${figureText(seed.documents?.figures?.spec, sectionsUnproved)}; the largest decision document ${figureText(seed.documents?.figures?.decisions, sectionsUnproved)}.`,
    `- Document text: the spec ${shown(seed.documents?.text?.spec)} B against ${figureText(seed.documents?.figures?.specText, "the largest spec's text is not proved")}; the decisions document ${shown(seed.documents?.text?.decisions)} B and the retired decisions document ${shown(seed.documents?.text?.retiredDecisions)} B against ${figureText(seed.documents?.figures?.decisionsText, "the largest decision document's text is not proved")}.`,
    `- Threads on the wire: ${WIRE_FIGURE_KINDS.map((kind) => `${kind} ${shown(seed.threads?.[kind]?.wire?.size)} B against ${figureText(seed.threads?.[kind]?.wire?.figure, "its largest is not proved")}`).join("; ")}.`,
    `- Anchored rows: ${seed.anchors === undefined ? "not recorded" : `${anchored.join("; ")}, of ${shown(seed.documents?.sections)} sections each`}.`,
    `- Alice's read of her conversations with the session: ${shown(seed.lists.agents.size.roots)} roots; ${window === undefined ? "its shape not recorded" : `${window.newerRoots ?? "none"} of them before her older unread conversation, which stands ${window.olderOutsideNewest ? "outside" : "inside"} the newest ${AGENT_READ_WINDOW}`}.`,
    "",
    "| Figure | Unit | Value | Label | Read | Request | Credential | Unit read | Ended | Record | Time | Encoding | Scope | Limits | Reason |",
    "| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |",
    ...figures.map(([name, unit, figure]) => {
      const value =
        figure?.value === undefined
          ? figure?.label === "unknown"
            ? "unknown"
            : "—"
          : figure.value;
      const source = figure?.source;
      return `| ${name} | ${unit} | ${value} | ${cell(figure?.label)} | ${cell(source?.read)} | ${cell(source?.request)} | ${cell(source?.credential)} | ${cell(source?.unit)} | ${cell(source?.ended)} | ${cell(figure?.record)} | ${cell(figure?.time)} | ${cell(figure?.encoding)} | ${cell(figure?.scope)} | ${cell(figure?.limits)} | ${cell(figure?.reason)} |`;
    }),
  ];
}

function gateLines(judgement: Judgement): string[] {
  const lines = [
    "| Layout | Kind | Sequence | n | p50 | p90 | p90, unknown as 0 / as over the bound | max | p90 gate | marks | native | whole | bound | membership | driver | scroll | resize | ambiguous | no element paint | whole unchecked | late content | missing paint | unknown bound | undelivered | no mark | failed | abandoned | driver errors | by lower bound | reader scroll | reader resize | ambiguous scroll | no figure |",
    "| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |",
  ];
  for (const entry of judgement.sequences) {
    const { counts, gates } = entry;
    const range =
      entry.p90Range === null ? "—" : `${shown(entry.p90Range[0])} / ${shown(entry.p90Range[1])}`;
    lines.push(
      `| ${entry.layout} | ${entry.kind} | ${entry.sequence} | ${entry.n} | ${shown(entry.p50)} | ${shown(entry.p90)} | ${range} | ${shown(entry.max)} | ${gates.p90}${entry.p90Note === null ? "" : ` (${entry.p90Note})`} | ${gates.marks} | ${gates.native} | ${gates.whole} | ${gates.bound} | ${gates.membership} | ${gates.driver} | ${gates.scroll} | ${gates.resize} | ${gates.ambiguous} | ${counts.noElementPaint} | ${counts.wholeUnchecked} | ${counts.lateContent} | ${counts.missingPaint} | ${counts.unknownBound} | ${counts.undelivered} | ${counts.noMark} | ${counts.failed} | ${counts.abandoned} | ${counts.driverErrors} | ${counts.byLowerBound} | ${counts.readerScroll} | ${counts.readerResize} | ${counts.ambiguousScroll} | ${counts.noFigure} |`
    );
  }
  return lines;
}

function attemptLines(
  stored: StoredRun,
  judgement: Judgement,
  usage: readonly PressUsage[]
): string[] {
  const lines: string[] = [];
  for (const entry of judgement.sequences) {
    const inCase = sameCase(entry.layout, entry.kind, entry.sequence);
    const presses = judgement.presses.filter(inCase);
    if (presses.length === 0) continue;
    lines.push(
      `### ${entry.layout}, ${entry.kind}, ${entry.sequence}`,
      "",
      "| Press | Input | Outcome | Mark | Time ms | Content at the mark | Requests | Encoded B | Decoded B | Handler ms (joined) |",
      "| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |"
    );
    for (const press of presses) {
      const record = stored.presses.find((each) => inCase(each) && each.index === press.index);
      const used = usage.find((each) => inCase(each) && each.index === press.index);
      const outcome =
        press.outcome === "bound"
          ? `bound, ${press.boundClass ?? "no figure"}`
          : press.outcome === "driver error"
            ? `driver error, landed on ${press.landed ?? "no row"}`
            : press.attemptEvidence === null
              ? press.outcome
              : `${press.outcome}, ${press.attemptEvidence}`;
      const input =
        record?.input.kind === "keys"
          ? `keys ${record.input.keys.join(" ")}`
          : (record?.input.kind ?? "—");
      const mark =
        press.markClass === null
          ? press.mark
          : press.probe !== null && press.markClass === "estimate"
            ? `${press.mark}, frame estimate, not compared`
            : `${press.mark}, ${press.markClass}`;
      const content = [
        press.native ?? "—",
        ...(press.endedOn?.holder === null
          ? [`ended on ${press.endedOn.tag} ${JSON.stringify(press.endedOn.words)}`]
          : []),
        ...(press.thread === null
          ? []
          : [
              `${press.thread.read} read, ${press.thread.drawn} drawn, ${press.thread.folded} folded`,
            ]),
        ...press.completeness,
        ...(press.probe === null
          ? press.noFigure === null
            ? []
            : [press.noFigure]
          : [
              `decision at ${shown(press.probe.decisionMs)} ms`,
              ...(press.probe.cause === null ? [] : [press.probe.cause]),
            ]),
        ...(press.boundCause === null ? [] : [press.boundCause]),
        ...(press.missedCheck === null ? [] : [`the page's watch stopped at ${press.missedCheck}`]),
        ...(press.byLowerBound ? ["counted above the target by its lower bound"] : []),
        ...(press.credit === null
          ? []
          : [
              press.credit.verdict === "borne out"
                ? "a credited end the press's record bears out"
                : press.credit.verdict === "unchecked"
                  ? `a credited end the press's record cannot check, so its time is unknown: ${press.credit.why}`
                  : `a credited end the press's record refutes: ${press.credit.why}`,
            ]),
        ...(press.whole === null
          ? []
          : [
              press.whole.verdict === "whole"
                ? "its data whole at the mark"
                : press.whole.verdict === "unchecked"
                  ? `data at the mark the press's record cannot check, so its time is unknown: ${press.whole.why.join("; ")}`
                  : `data at the mark short of the seed's: ${press.whole.why.join("; ")}`,
            ]),
        ...(press.readerScroll === null
          ? []
          : [
              `the reader scrolled ${press.readerScroll.at} ms after the press${paintNote(press.readerScroll)}`,
            ]),
        ...(press.readerResize === null
          ? []
          : [
              `the reader resized the window ${press.readerResize.at} ms after the press${paintNote(press.readerResize)}`,
            ]),
        ...(press.ambiguousScroll === null
          ? []
          : [
              `a scroll ${press.ambiguousScroll.at} ms after the press${press.ambiguousScroll.beforePaint ? `${BEFORE_PAINT},` : ""} could not be told from the page's own (${press.ambiguousScroll.limit})`,
            ]),
        ...press.passed.map(({ outcome, startMs }) =>
          startMs === null
            ? `another row's open, ${outcome}: the receiver took no copy of its mark`
            : `another row's open from ${shown(startMs)} ms after the press's first input, ${outcome}`
        ),
      ].join("; ");
      lines.push(
        `| ${press.sequence}-${press.index} | ${input} | ${outcome} | ${mark} | ${shown(press.ms)} | ${content} | ${used?.requests ?? "—"} | ${used?.encodedBytes ?? "—"} | ${used?.decodedBytes ?? "—"} | ${used === undefined ? "—" : `${used.handlerMs === null ? "unknown" : used.handlerMs.toFixed(0)} (${used.joined} of ${used.requests})`} |`
      );
    }
    lines.push("");
  }
  return lines;
}

/** What the insertion probe tagged in each case of a probe run, by each holder kind of the shared
 *  list, so an entry that tagged nothing in a case shows. */
function probeLines(stored: StoredRun, judgement: Judgement): string[] {
  if (stored.run.probe !== "insertion") return [];
  const parts = INBOX_OPEN_HOLDER_KINDS.map(({ part }) => part);
  const lines = [
    "## Insertion probe",
    "",
    "Each time is the probe's end through the shared end rule, over the elements in view at the page's mark that carry the open's application identifier or the probe's. The page's own mark gives only that moment; a frame estimate there is not compared. A build that records no holds, as the base, gives a missing observation no evidenced lower bound: its bound is one-sided and its time unknown. On the base, no press of a kind the base cannot complete has a figure. Otherwise only a repeated press with nothing in view at its mark put in for its open, as a result the base keeps mounted, has no figure; every other press with no valid entry in view, one with nothing demanded in view included, is a missing observation of unknown time. A press in which the probe tagged nothing decides nothing by that alone: on the base, it says an entry of the shared list misses `main`'s markup.",
    "",
    `| Layout | Kind | Sequence | ${parts.join(" | ")} | no figure | probe tagged nothing |`,
    `| --- | --- | --- | ${parts.map(() => "---").join(" | ")} | --- | --- |`,
  ];
  for (const entry of judgement.sequences) {
    const inCase = sameCase(entry.layout, entry.kind, entry.sequence);
    const tagged = (part: string) =>
      stored.presses
        .filter(inCase)
        .reduce((sum, press) => sum + (press.insertionProbe?.tagged[part] ?? 0), 0);
    lines.push(
      `| ${entry.layout} | ${entry.kind} | ${entry.sequence} | ${parts.map(tagged).join(" | ")} | ${entry.counts.noFigure} | ${entry.counts.taggedNothing} |`
    );
  }
  return [...lines, ""];
}

/** How far apart the eligibility control's probe ends and the candidate gates' application ends
 *  may be at a cell's 90th percentile before the base-against-candidate figures are not like for
 *  like. */
const LIKE_FOR_LIKE_MS = 5;

/** One cell's figures: its presses, and the median and the 90th percentile of its times. */
interface CellFigures {
  readonly n: number;
  readonly p50: number | null;
  readonly p90: number | null;
}

export interface LikeForLikeCell {
  readonly layout: Layout;
  readonly kind: PressKind;
  readonly sequence: Sequence;
  /** The eligibility control's insertion-probe ends. */
  readonly probe: CellFigures;
  /** The candidate gates' application ends. */
  readonly application: CellFigures;
  /** Whether the 90th percentiles differ by more than `LIKE_FOR_LIKE_MS`; null where the control
   *  holds fewer presses than the candidate, or either holds no time. */
  readonly differs: boolean | null;
}

/** The eligibility control's probe ends (`control`, a probe run) beside the candidate gates'
 *  application ends (`candidate`), for each cell both judged. */
export function likeForLike(control: Judgement, candidate: Judgement): LikeForLikeCell[] {
  return candidate.sequences.flatMap(({ layout, kind, sequence }) => {
    const inCase = sameCase(layout, kind, sequence);
    if (!control.sequences.some(inCase)) return [];
    const figures = (judgement: Judgement): CellFigures => {
      const presses = judgement.presses.filter(inCase);
      const times = presses.flatMap((press) => (press.ms === null ? [] : [press.ms]));
      return { n: presses.length, p50: quantile(times, 0.5), p90: quantile(times, 0.9) };
    };
    const probe = figures(control);
    const application = figures(candidate);
    const differs =
      probe.n < application.n || probe.p90 === null || application.p90 === null
        ? null
        : probe.p90 !== application.p90 && Math.abs(probe.p90 - application.p90) > LIKE_FOR_LIKE_MS;
    return [{ application, differs, kind, layout, probe, sequence }];
  });
}

export function likeForLikeLines(cells: readonly LikeForLikeCell[]): string[] {
  const compared = cells.filter((cell) => cell.differs !== null);
  const unlike = compared.filter((cell) => cell.differs === true);
  return [
    "# The eligibility control beside the candidate gates",
    "",
    `The control's insertion-probe ends beside the candidate gates' application ends, in ms, cell by cell; 90th percentiles more than ${LIKE_FOR_LIKE_MS} ms apart are a diagnostic, never a gate.`,
    "",
    unlike.length === 0
      ? `Base-against-candidate figures like for like in all ${compared.length} cells compared.`
      : `Base-against-candidate figures not like for like in ${unlike.length} of ${compared.length} cells compared.`,
    "",
    "| Layout | Kind | Sequence | probe n | probe p50 | probe p90 | application n | application p50 | application p90 | figures |",
    "| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |",
    ...cells.map(({ application, differs, kind, layout, probe, sequence }) => {
      const figures =
        differs === true
          ? "base-against-candidate figures not like for like"
          : differs === false
            ? "like for like"
            : probe.n < application.n
              ? `not compared: ${probe.n} presses of ${application.n}`
              : "not compared: no time";
      return `| ${layout} | ${kind} | ${sequence} | ${probe.n} | ${shown(probe.p50)} | ${shown(probe.p90)} | ${application.n} | ${shown(application.p50)} | ${shown(application.p90)} | ${figures} |`;
    }),
  ];
}

/** Every `/api/` read each press's page made before its input, since the press before it (or the
 *  page's start): their count, wire (encoded) and decoded body bytes and handler time, then each
 *  read's own, joined to the access log `log` as the press's own reads are (`pressLines`), so an
 *  owner-wide preload shows; `membership` holds the comments such a read answered to the thread. */
export function prePressLines(presses: readonly PressRecord[], log: string): string[] {
  const access = accessLinesOf(log);
  const used = new Set<AccessLine>();
  return presses.flatMap((press) => {
    const lines = pressLines(press, access, used);
    if (press.prePress.length === 0) return [];
    const { decodedBytes, encodedBytes, handlerMs, joined, requests } = usageOf(
      press,
      press.prePress,
      lines
    );
    const reads = press.prePress.map((read) => {
      const url = new URL(read.name);
      const line = lines.get(read);
      return `\`${url.pathname}${url.search}\` wire ${read.encodedBodySize} B, decoded ${read.decodedBodySize} B, handler ${line === undefined ? "not joined" : line.elapsedMs === null ? "unknown" : `${line.elapsedMs.toFixed(0)} ms`}`;
    });
    return [
      `- ${press.layout}/${press.kind}/${press.sequence}-${press.index}: ${requests} ${requests === 1 ? "read" : "reads"}, wire ${encodedBytes} B, decoded ${decodedBytes} B, handler ${handlerMs === null ? "unknown" : `${handlerMs.toFixed(0)} ms`} (${joined} of ${requests} joined): ${reads.join("; ")}`,
    ];
  });
}

function attributionLines(parts: readonly PressParts[], judgement: Judgement): string[] {
  if (parts.length === 0) return [];
  const lines = [
    "## Attribution (profile mode)",
    "",
    "Each row gives the median over its profiled presses of each part, in milliseconds, from the input to the probe's draw.",
    "",
    "| Layout | Kind | Sequence | n | press p50 | native p50 (n) | own read | before | request | server | db (calls) | network | transfer | body read | parse | draw | bytes |",
    "| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |",
  ];
  const detail: string[] = [];
  for (const { layout, kind, sequence } of judgement.sequences) {
    const presses = parts.filter(sameCase(layout, kind, sequence));
    if (presses.length === 0) continue;
    const pick = (key: keyof PressParts) =>
      median(presses.map((entry) => entry[key] as number | null));
    const ownRead = presses[0]?.ownRead;
    lines.push(
      `| ${layout} | ${kind} | ${sequence} | ${presses.length} | ${shown(pick("pressMs"))} | ${shown(pick("nativeMs"))} (${presses.filter((entry) => entry.nativeMs !== null).length}) | ${ownRead === null || ownRead === undefined ? "none" : `\`${ownRead}\``} | ${shown(pick("beforeRequestMs"))} | ${shown(pick("requestMs"))} | ${shown(pick("serverMs"))} | ${shown(pick("dbMs"))} (${shown(pick("dbCalls"))}) | ${shown(pick("networkMs"))} | ${shown(pick("transferMs"))} | ${shown(pick("bodyReadMs"))} | ${shown(pick("parseMs"))} | ${shown(pick("drawMs"))} | ${shown(pick("answeredBytes"))} |`
    );
    detail.push(`### ${layout}, ${kind}, ${sequence}`, "");
    for (const label of ["start", "reads", "build", "paint"] as const) {
      const phases = presses.flatMap((entry) =>
        entry.phases.filter((phase) => phase.label === label)
      );
      const traceTotals = tally();
      const ownTotals = tally();
      const functionTotals = tally();
      for (const phase of phases) {
        sumInto(traceTotals, phase.traceSelfMs, 1 / phases.length);
        sumInto(ownTotals, phase.byOwn, 1 / phases.length);
        sumInto(functionTotals, phase.byFunction, 1 / phases.length);
      }
      detail.push(
        `- **${label}**: median ${shown(median(phases.map((phase) => phase.ms)))} ms, main thread busy ${shown(median(phases.map((phase) => phase.busyMs)))} ms.`,
        `  - Trace self time, mean: ${top(traceTotals, 10) || "none"}`,
        `  - CPU time under this repository's functions, mean: ${top(ownTotals, 12) || "none"}`,
        `  - CPU self time by function, mean: ${top(functionTotals, 10) || "none"}`
      );
    }
    const reads = presses
      .slice(0, 2)
      .flatMap((entry) => entry.reads)
      .map(
        (read) =>
          `\`${read.path}\` ${read.startMs.toFixed(0)}→${read.endMs.toFixed(0)} ms, ${read.bytes} B, server ${shown(read.serverMs)} ms`
      );
    detail.push(
      `- Reads the result waited on (first two presses): ${reads.join("; ") || "none"}`,
      ""
    );
  }
  return [...lines, "", ...detail];
}

function renderReport(
  stored: StoredRun,
  judgement: Judgement,
  usage: readonly PressUsage[],
  parts: readonly PressParts[],
  prePress: readonly string[]
): string {
  const failed = [
    ...judgement.coverage.map(({ list, unit, size, target, problem }) =>
      problem !== undefined
        ? `- \`coverage\` ${list} ${unit}: ${problem}`
        : size === null || size === undefined
          ? `- \`coverage\` ${list}: ${unit} unknown, which never meets its figure of ${target}`
          : `- \`coverage\` ${list}: ${unit} ${size}, under its figure of ${target}`
    ),
    ...judgement.failures.map(
      (failure) =>
        `- \`${failure.gate}\` ${failure.layout}/${failure.kind}, ${failure.sequence}: ${failure.detail}`
    ),
  ];
  const undecided = judgement.sequences.flatMap((entry) =>
    entry.gates.p90 === "not decided"
      ? [`- \`p90\` ${entry.layout}/${entry.kind}, ${entry.sequence}: ${entry.p90Note ?? ""}`]
      : []
  );
  const membership = judgement.presses.flatMap((press) =>
    press.membership.map(
      ({ url, foreign }) =>
        `- ${press.layout}/${press.kind}/${press.sequence}-${press.index}: \`${url}\` held ${foreign} comments of other threads.`
    )
  );
  return [
    "# Inbox open press",
    "",
    ...verdictLines(judgement, timedPhasePressure(stored.head, stored.run)),
    "",
    `Opens counted above the ${GATE_P90_MS} ms target by their lower bound: ${judgement.byLowerBound}.`,
    "",
    "## Run",
    "",
    ...headLines(stored),
    "",
    "## Sizing",
    "",
    ...sizingLines(stored.seed),
    "",
    "## Failed gates",
    "",
    ...(failed.length === 0 ? ["None."] : failed),
    "",
    "## Percentile gates not decided",
    "",
    ...(undecided.length === 0 ? ["None."] : undecided),
    "",
    "## Gates by case and sequence",
    "",
    stored.run.probe === "insertion"
      ? `Times in milliseconds from the insertion probe's end through the shared end rule; the application's own frame estimates are not compared. The 90th percentile is a figure here, never a gate.`
      : `Times in milliseconds from the application's own mark. The 90th percentile gate is ${GATE_P90_MS} ms over ${REQUIRED_PRESSES} presses of a production seed.`,
    "",
    ...gateLines(judgement),
    "",
    ...(stored.run.placement?.side === "base"
      ? [...new Set(judgement.sequences.map(({ kind }) => kind))].flatMap((kind) => {
          const why = BASE_CANNOT_COMPLETE[kind];
          return why === undefined
            ? []
            : [`On the base, no press of ${kind} has a figure: ${why}.`, ""];
        })
      : []),
    ...probeLines(stored, judgement),
    "## Membership",
    "",
    ...(membership.length === 0
      ? ["No comment read held another thread's comments beside the selected one."]
      : membership),
    "",
    "## Reads before each press",
    "",
    ...(prePress.length === 0 ? ["None."] : prePress),
    "",
    "## Attempts",
    "",
    ...attemptLines(stored, judgement, usage),
    ...attributionLines(parts, judgement),
  ].join("\n");
}

export function compareJudgements(before: Judgement, after: Judgement): string[] {
  return (["verdict", "exitCode", "failures", "coverage", "sequences", "presses"] as const).filter(
    (key) =>
      JSON.stringify(before[key], (_key, value) =>
        value === Number.POSITIVE_INFINITY ? "over the bound" : value
      ) !==
      JSON.stringify(after[key], (_key, value) =>
        value === Number.POSITIVE_INFINITY ? "over the bound" : value
      )
  );
}

if (import.meta.main) {
  const args = process.argv.slice(2);
  if (args[0] === "--eligibility") {
    const [controlOut, candidateOut] = args.slice(1);
    if (controlOut === undefined || candidateOut === undefined) {
      throw new Error(
        "usage: inbox-open-press-report.ts --eligibility <control out> <candidate out>"
      );
    }
    const control = readRun(controlOut);
    const candidate = readRun(candidateOut);
    if (control.run.probe !== "insertion") {
      throw new Error(`${controlOut} ran without the insertion probe, which the control runs`);
    }
    if (candidate.run.probe === "insertion") {
      throw new Error(
        `${candidateOut} ran the insertion probe, which the candidate gates run without`
      );
    }
    console.log(likeForLikeLines(likeForLike(judgeRun(control), judgeRun(candidate))).join("\n"));
    process.exit(0);
  }
  const compare = args[0] === "--compare-stored";
  const [out, dist] = compare ? args.slice(1) : args;
  if (out === undefined) {
    throw new Error(
      "usage: inbox-open-press-report.ts [--compare-stored] <out> [<dist>] | --eligibility <control out> <candidate out>"
    );
  }
  const stored = readRun(out);
  const judgement = judgeRun(stored);
  if (compare) {
    const before = readJson<Judgement>(join(out, "report.json"));
    const changed = compareJudgements(before, judgement);
    console.log(
      JSON.stringify(
        {
          changed,
          head: stored.head,
          run: stored.run,
          source: out,
          final: judgement,
          original: before,
          unchanged: changed.length === 0,
        },
        (_key, value) => (value === Number.POSITIVE_INFINITY ? "over the bound" : value),
        1
      )
    );
    process.exit(changed.length === 0 ? 0 : 1);
  }
  const log = serverLog(out);
  const access = accessLinesOf(log);
  const used = new Set<AccessLine>();
  const lines = new Map(stored.presses.map((press) => [press, pressLines(press, access, used)]));
  const usageAt = (press: PressRecord, resources: readonly ResourceEntry[]) =>
    usageOf(press, resources, lines.get(press) ?? new Map());
  const usage = stored.presses.map((press) => usageAt(press, press.resources));
  const parts = dist === undefined ? [] : await attributePresses(out, dist, stored.presses, lines);
  writeFileSync(
    join(out, "report.json"),
    JSON.stringify(
      {
        ...judgement,
        attribution: parts,
        prePressUsage: stored.presses.map((press) => usageAt(press, press.prePress)),
        pressure: timedPhasePressure(stored.head, stored.run),
        usage,
      },
      (_key, value) => (value === Number.POSITIVE_INFINITY ? "over the bound" : value),
      1
    )
  );
  console.log(renderReport(stored, judgement, usage, parts, prePressLines(stored.presses, log)));
  for (const failure of judgement.failures) {
    console.error(
      `${failure.gate} failed: ${failure.layout}/${failure.kind} ${failure.sequence}: ${failure.detail}`
    );
  }
  process.exitCode = judgement.exitCode;
}
