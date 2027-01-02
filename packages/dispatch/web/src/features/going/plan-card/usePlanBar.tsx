import { useQuery } from "@tanstack/react-query";
import {
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

import { ApiError, refusedOutright } from "../../../api/client";
import { approvalModeQuery } from "../../../api/queries";
import { inputMethodKey } from "../../../hooks/inputMethodKey";
import { newSendKey } from "../../../lib/send-key";
import type { OfferRow } from "../../search/offer";
import type { FirstLine } from "../../search/useFirstLine";
import { STOPPING_LABEL } from "../../writes/write-words";
import { CONVERSATION_GONE, HISTORY_TITLE } from "../history/history-route";
import {
  forgetOpenAsk,
  type OpenPlace,
  openAskedAsNew,
  openRunAsked,
  subscribeOpenAsk,
} from "../open-ask";
import { type ApprovalMode, modeNow, type RunControlsModel } from "../RunControls";
import type { RunLevel } from "../run-states";
import {
  type EndAction,
  errorWords,
  PLAN_MOVED_NEXT,
  PLAN_MOVED_WORDS,
  reasonCode,
  signInEnded,
} from "../run-states";
import { valueName } from "./call-values";
import type { NewReplyModel } from "./NewReply";
import { closeOpenMarks } from "./open-marks";
import type { KeptRun, RunModel, RunViewProps } from "./PlanCard";
import { rowEditors } from "./plan-edits";
import {
  approveHeld,
  type Choices,
  type NotKept,
  PLAN_TICK_ATTRIBUTE,
  rowsAnew,
} from "./plan-review";
import { partsText, planCount, rowView } from "./plan-rows";
import { type Asked, heardOf, NO_FACTS, runOf, type TurnFacts } from "./plan-turns";
import type { QueuedFollowUp } from "./QueuedWords";
import {
  APPROVAL_KEPT,
  hiddenUndoneWords,
  notMadeSentence,
  READING_AGAIN,
  resultWords,
  undoneWords,
} from "./result-words";
import {
  type ChangePlan,
  type ChangeRun,
  NO_PLACE,
  type RunPlace,
  runEnded,
  runGone,
  runNotLatest,
  startChangeRun,
  type UndoAnswer,
} from "./run-api";
import {
  forgetRun,
  keepBarDraft,
  keepChoices,
  keepDraft,
  keepRun,
  keptChoices,
  keptRun,
  keptRuns,
  markGone,
  markReplaced,
  runIsGone,
  runReplaced,
  type KeptRun as StoredRun,
  seeEnd,
  stopChangeRun,
  stopOwed,
  subscribeKeptRuns,
  takeBarDraft,
} from "./run-store";
import { loadRunView, runViewLoaded, useRunView } from "./run-view-store";
import {
  BOUND_CODES,
  failureKept,
  phaseOf,
  RECONNECTING_WORDS,
  type Run,
  type RunLocal,
  type RunPhase,
  STOPPED,
  STOPPED_BEFORE_CHANGES,
  useRun,
  useRunRead,
} from "./useRun";

export const DO_OPTION_ID = "search-option-do";
export const ASK_OPTION_ID = "search-option-ask";

export type RunLine = "ask" | "do";

type LineOf = RunLine | undefined;

export interface StepRow extends OfferRow {
  readonly line: RunLine;
  readonly words: string;
}

const BOX_WORDS = {
  answer: "Answer",
  change: "Say what to change",
  follow: "Ask a follow-up",
} as const;

const PLAN_GONE = "The plan you were reading is gone: Continue asks for it again.";

const ASKS_BACK = /\?[*_)]*(?:\s|$)/u;

function asksBack(reply: string): boolean {
  const last =
    reply
      .trim()
      .split(/\n\s*\n/u)
      .at(-1) ?? "";
  return ASKS_BACK.test(last);
}

const WORDS_WAIT_WHILE_LANDING =
  "Dispatch is making the changes. Your words wait in the box until it is done.";

const WORDS_WAIT_WHILE_KEPT =
  "Your approval is kept. Your words wait in the box until Dispatch has made the changes.";

const WORDS_WAIT_WHILE_BUSY = "Dispatch is still answering. Your words wait in the box.";

export interface PlanBarInput {
  readonly asks: boolean;
  readonly canChange: boolean;
  readonly dropChip?: () => void;
  readonly followsPage?: boolean;
  readonly inputRef: RefObject<HTMLTextAreaElement | null>;
  readonly keepAsk?: (ask: BarAsk) => void;
  readonly keyOrTitle: boolean;
  readonly line: FirstLine;
  readonly login: string | undefined;
  readonly onReturn: (typed: string) => void;
  readonly opens: OpenPlace;
  readonly place: RunPlace;
  readonly typed: string;
  readonly words: string;
}

export interface BarHint {
  readonly enter: boolean;
  readonly words: string;
}

export interface BarAsk {
  readonly again?: boolean;
  readonly continues?: string | undefined;
  readonly earlier?: readonly string[];
  readonly key: string;
  readonly level: RunLevel;
  readonly line: RunLine | undefined;
  readonly mode: ApprovalMode | undefined;
  readonly place: RunPlace;
  readonly stop?: boolean;
  readonly words: string;
}

export interface PlanBar {
  readonly ask: (asked: BarAsk) => void;
  readonly asking: string | undefined;
  readonly askStopped: boolean;
  readonly head: { readonly title: string } | undefined;
  readonly box:
    | {
        readonly hint: BarHint;
        readonly label: string;
        readonly onChange: (value: string) => void;
        readonly placeholder: string;
        readonly value: string;
      }
    | undefined;
  readonly askBelow: StepRow | undefined;
  readonly foot: StepRow | undefined;
  readonly fresh: (() => void) | undefined;
  readonly newReply: NewReplyModel | undefined;
  readonly queued: QueuedFollowUp | undefined;
  readonly handOff: (() => StoredRun | undefined) | undefined;
  readonly kept: KeptRun | undefined;
  readonly lead: StepRow | undefined;
  readonly controls: RunControlsModel | undefined;
  readonly marked: boolean;
  readonly onKeyDown: (event: KeyboardEvent<HTMLTextAreaElement>) => boolean;
  readonly place: RunPlace | undefined;
  readonly stop: (() => void) | undefined;
  readonly turns: PlanTurns | undefined;
  readonly view: RunViewProps | undefined;
}

export interface PlanTurns {
  readonly earlier: readonly string[];
  readonly id: string;
}

interface Card {
  facts: TurnFacts;
}

function outputMark(
  shown: Shown | undefined,
  local: RunLocal,
  plan: ChangePlan | undefined
): string {
  if (shown === undefined) return "";
  return [
    shown.earlier.length,
    shown.id ?? shown.ticket.key,
    local.answer?.length ?? 0,
    local.reply?.length ?? 0,
    local.writing?.length ?? 0,
    local.blocks.length,
    plan?.rows?.length ?? 0,
    plan?.state ?? "",
    local.undo === undefined ? 0 : 1,
  ].join(" ");
}

interface Ticket {
  readonly again?: boolean;
  readonly back: string | undefined;
  cancelled: boolean;
  ending?: Promise<string | undefined>;
  held: boolean;
  left?: boolean;
  moved: boolean;
  sent?: { readonly id: string | undefined };
  readonly at: number;
  readonly card: Card;
  readonly continues: string | undefined;
  readonly key: string;
  readonly level: RunLevel;
  readonly line: LineOf;
  readonly mode: ApprovalMode | undefined;
  readonly said: readonly string[];
  stopAnswered?: boolean;
  stopLost?: boolean;
  readonly typed: string;
  readonly waits: Ticket | undefined;
  readonly words: string;
  waiting?: string;
}

interface WaitingLine {
  readonly place: RunPlace;
  readonly words: string;
}

interface Queued {
  readonly lines: readonly WaitingLine[];
  readonly ticket: Ticket;
}

function queuedWords(queued: Queued): string {
  return queued.lines.map((line) => line.words).join("\n");
}

function withLine(lines: readonly WaitingLine[], line: WaitingLine): readonly WaitingLine[] {
  const last = lines.at(-1);
  if (last === undefined || last.place.context.path !== line.place.context.path) {
    return [...lines, line];
  }
  return [...lines.slice(0, -1), { place: line.place, words: `${last.words}\n${line.words}` }];
}

interface Shown {
  readonly atEnd: boolean;
  readonly choices: Choices | undefined;
  readonly earlier: readonly string[];
  readonly error: string | undefined;
  readonly id: string | undefined;
  readonly opened: boolean;
  readonly lostPlan: boolean;
  readonly place: RunPlace;
  readonly retryKey: string | undefined;
  readonly stopped: boolean;
  readonly ticket: Ticket;
  readonly unseen?: string;
}

function unseenChip(error: unknown, place: RunPlace): string | undefined {
  if (!(error instanceof ApiError) || error.status !== 404) return undefined;
  const key =
    error.code === "PROJECT_NOT_FOUND"
      ? place.context.project
      : error.code === "ISSUE_NOT_FOUND"
        ? place.context.issue
        : "";
  return key === "" ? undefined : key;
}

function wordsBack(shown: Shown): string {
  const { ticket } = shown;
  return ticket.waiting ?? (shown.id === undefined ? (ticket.back ?? ticket.typed) : ticket.typed);
}

function endedUnnamed(shown: Shown): boolean {
  return shown.id === undefined && (shown.stopped || shown.error !== undefined);
}

interface Start {
  readonly again?: boolean;
  readonly back?: string;
  readonly carries?: boolean;
  readonly choices?: Choices;
  readonly continues: string | undefined;
  readonly earlier: readonly string[];
  readonly after?: Promise<string | undefined>;
  readonly from?: Ticket;
  readonly key?: string;
  readonly level?: RunLevel;
  readonly lostPlan?: boolean;
  readonly line: LineOf;
  readonly mode?: ApprovalMode;
  readonly place?: RunPlace;
  readonly said?: readonly string[];
  readonly typed: string;
  readonly words: string;
}

let sentCount = 0;

function sentBy(ticket: Ticket): string | undefined {
  return ticket.sent === undefined ? ticket.continues : ticket.sent.id;
}

function askedOf(ticket: Ticket): Asked {
  return { at: ticket.at, continues: sentBy(ticket), said: ticket.said };
}

function runLineOr(run: ChangeRun | undefined, line: LineOf): LineOf {
  return run?.line === "ask" || run?.line === "do" ? run.line : line;
}

function freshFacts(): TurnFacts {
  return { ...NO_FACTS, since: sentCount + 1 };
}

const ACTION_LABELS: Readonly<Record<NonNullable<EndAction>, string>> = {
  continue: "Continue",
  new: "Start over",
  retry: "Try again",
};

const NO_RUNS: readonly StoredRun[] = [];

const NO_ITEMS: readonly string[] = [];

const PLAN_GONE_WITH_THE_STOP =
  "Stopped · nothing was changed. The plan you were reading is gone: Continue asks for it again.";

const STOP_NOT_CONFIRMED =
  "Dispatch did not confirm the stop. If the run goes on to a plan, nothing changes until you approve it.";

const STOP_NOT_CONFIRMED_AUTO =
  "Dispatch did not confirm the stop. If the run goes on, Auto-review makes the changes that pass review without asking you.";

const CARRIED_ON_ALREADY =
  "A newer run already carries this conversation on. Open it from History.";

const QUOTED_AT_MOST = 60;

const CLOSED_BEFORE_SENT = "The bar closed before the request was sent.";

function quoted(words: string): string {
  const first = words.split("\n", 1)[0] ?? "";
  if (first === words && first.length <= QUOTED_AT_MOST) return `“${words}”`;
  return `“${first.slice(0, QUOTED_AT_MOST).trimEnd()}…”`;
}

function earlierWords(lost: number, above: number): string[] {
  if (lost === 0) return [];
  if (lost < above) return [lost === 1 ? "the first turn above" : `the first ${lost} turns above`];
  return [lost === 1 ? "the turn above" : "the turns above"];
}

function notCarriedWords(
  words: readonly string[],
  lost: number,
  above: number
): string | undefined {
  const said = [...earlierWords(lost, above), ...words.map(quoted)];
  if (said.length === 0) return undefined;
  const list =
    said.length === 1 ? said.join("") : `${said.slice(0, -1).join(", ")} and ${said.at(-1)}`;
  const one = said.length === 1 && lost < 2;
  return `Not carried: ${list}. This request does not include ${one ? "it" : "them"}.`;
}

interface Status {
  readonly failure?: string | undefined;
  readonly moved?: boolean;
  readonly notKept?: string | undefined;
  readonly reply: string | undefined;
  readonly signIn?: boolean;
  readonly undo: UndoAnswer | undefined;
  readonly waits: boolean;
}

function statusOf(
  phase: RunPhase,
  plan: ChangePlan | undefined,
  local: RunLocal,
  { failure, moved = false, notKept, reply, signIn = false, undo, waits }: Status
): string {
  if (local.note !== undefined) return local.note;
  switch (phase) {
    case "working":
      return "Working";
    case "review":
      return [
        moved ? `${PLAN_MOVED_WORDS}. ${PLAN_MOVED_NEXT}` : "",
        `Plan: ${planCount(plan?.rows ?? [])}`,
        notKept,
      ]
        .filter(Boolean)
        .join(". ");
    case "landing":
      if (waits) return APPROVAL_KEPT;
      return plan === undefined
        ? "Making the changes"
        : ["Making the changes", notMadeSentence(plan.rows ?? [], plan)].filter(Boolean).join(". ");
    case "result":
      if (plan === undefined) return undo === undefined ? "" : hiddenUndoneWords(undo);
      if (signIn && undo === undefined && failure !== undefined) return failure;
      return undo === undefined
        ? [resultWords(plan), notMadeSentence(plan.rows ?? [], plan)].filter(Boolean).join(". ")
        : undoneWords(plan.rows ?? [], plan, undo);
    case "rejected":
      return "Nothing changed";
    case "question":
      return reply ?? local.answer ?? "";
    case "failure":
      return failure ?? "";
  }
}

function choiceName({ on, row }: NotKept): string {
  const title = (row.after as Readonly<Record<string, unknown>> | null)?.title;
  return row.class === "create_plain"
    ? `the new issue “${typeof title === "string" ? title : ""}”`
    : `“${partsText(rowView(row, on, {}).sentence)
        .replaceAll("“", "‘")
        .replaceAll("”", "’")}”`;
}

function editedWords(one: NotKept, name: string): string {
  const fields = Object.keys(one.edit ?? {});
  const title = one.edit?.title;
  if (one.row.class === "create_plain" && fields.length === 1 && title !== undefined) {
    return `you had changed the title of ${name} to “${title}”`;
  }
  const labels = rowEditors(one.row, undefined)
    .filter((editor) => fields.includes(editor.field))
    .map((editor) => (editor.field === "body" ? "words" : editor.label.toLowerCase()));
  return labels.length === 0
    ? `you had changed ${name}`
    : `you had changed the ${labels.join(" and the ")} of ${name}`;
}

function notKeptWords(notKept: readonly NotKept[]): string | undefined {
  if (notKept.length === 0) return undefined;
  const said = notKept.map((one) => {
    const name = choiceName(one);
    if (one.untick) return `you had unticked ${name}`;
    if (one.values !== undefined) {
      return `you had changed ${Object.keys(one.values).map(valueName).join(", ")} in ${name}`;
    }
    return editedWords(one, name);
  });
  return `Not kept: ${said.join("; ")}.`;
}

function newestOffset(view: HTMLElement): number | undefined {
  const turn = view.querySelector<HTMLElement>("[data-plan-turn]");
  if (turn === null) return undefined;
  return turn.getBoundingClientRect().top - view.getBoundingClientRect().top;
}

function viewSize(view: HTMLElement): string {
  const { height, width } = view.getBoundingClientRect();
  return `${width}x${height}`;
}

function showNewest(view: HTMLElement): void {
  view.scrollTop += newestOffset(view) ?? 0;
}

function browserAnchors(view: HTMLElement, anchors: boolean): void {
  view.style.overflowAnchor = anchors ? "" : "none";
}

const PILL_ROOM_PX = 48;

function footCover(view: HTMLElement): number {
  const bottom = view.getBoundingClientRect().bottom;
  let cover = 0;
  for (const foot of view.querySelectorAll<HTMLElement>("[data-plan-foot]")) {
    const shown = foot.getBoundingClientRect();
    if (shown.top < bottom && shown.bottom > bottom - PILL_ROOM_PX) {
      cover = Math.max(cover, bottom - shown.top);
    }
  }
  return cover;
}

function pillLift(view: HTMLElement): number | undefined {
  if (view.scrollHeight - view.scrollTop - view.clientHeight <= 1) return undefined;
  return footCover(view);
}

function focusElsewhere(box: HTMLElement | null, view: HTMLElement | null): boolean {
  const active = document.activeElement;
  return (
    active !== null && active !== document.body && active !== box && view?.contains(active) !== true
  );
}

function typingElsewhere(box: HTMLElement | null, view: HTMLElement | null): boolean {
  return (
    focusElsewhere(box, view) &&
    document.activeElement?.matches("input, textarea, [contenteditable='true']") === true
  );
}

function followGrowth(view: HTMLElement, follow: () => void): () => void {
  if (typeof ResizeObserver === "undefined") return () => undefined;
  const sizes = new ResizeObserver(() => follow());
  const watch = () => {
    sizes.disconnect();
    for (const part of view.children) sizes.observe(part);
  };
  watch();
  const parts = new MutationObserver(watch);
  parts.observe(view, { childList: true });
  return () => {
    sizes.disconnect();
    parts.disconnect();
  };
}

type Read = "none" | "some" | "all";

const READ_ON: Readonly<Record<Exclude<Read, "all">, string>> = {
  none: "to see the plan",
  some: "to see the rest of the plan",
};

const SEND_HINT: BarHint = { enter: true, words: "to send" };

const QUIET: BarHint = { enter: false, words: "" };

type PlanAct = "approve" | "none" | "read" | "see" | "wait";

interface PlanState {
  readonly busy: boolean;
  readonly drawn: boolean;
  readonly gone: boolean;
  readonly held: string | undefined;
  readonly lost: boolean;
  readonly read: Read;
  readonly readable: boolean;
  readonly reading: boolean;
}

interface PlanEnter {
  readonly act: PlanAct;
  readonly hint: BarHint;
}

function planReady(state: PlanState): boolean {
  return !state.gone && !state.busy && !state.lost && !state.reading && state.drawn;
}

function planEnter(state: PlanState): PlanEnter {
  if (state.lost && !state.gone && !state.busy) {
    return { act: "read", hint: { enter: true, words: "to read the plan again" } };
  }
  if (state.reading && !state.gone && !state.busy) {
    return { act: "none", hint: { enter: false, words: state.held ?? READING_AGAIN } };
  }
  if (!planReady(state)) return { act: "none", hint: QUIET };
  if (state.read !== "all")
    return { act: "see", hint: { enter: true, words: READ_ON[state.read] } };
  if (state.held !== undefined) return { act: "none", hint: { enter: false, words: state.held } };
  return state.readable
    ? { act: "approve", hint: { enter: true, words: "to approve" } }
    : { act: "wait", hint: QUIET };
}

type Focus = "approve" | "box" | "other" | "reject" | "tick" | "title";

function focusOf(target: EventTarget | null, view: HTMLElement | null, box: Element | null): Focus {
  if (!(target instanceof HTMLElement) || target === box || target === document.body) return "box";
  if (view === null || !view.contains(target)) return "other";
  if (target.hasAttribute(PLAN_TICK_ATTRIBUTE)) return "tick";
  if (target.hasAttribute("data-plan-approve")) return "approve";
  if (target.hasAttribute("data-plan-reject")) return "reject";
  return target instanceof HTMLInputElement ? "title" : "other";
}

const BACK_TO_WORDS: BarHint = { enter: true, words: "to go back to your words" };

const FINISH_TITLE: BarHint = { enter: true, words: "to finish the title" };

const CONTINUE_IN_DEEP = "Continue in Deep";

const RETRY = "Retry";

const REJECT_HINT: BarHint = { enter: true, words: "to discard" };

function focusHint(
  focus: Focus,
  words: boolean,
  plan: PlanEnter | undefined,
  rejects: boolean
): BarHint {
  switch (focus) {
    case "box":
      return words || plan === undefined ? SEND_HINT : plan.hint;
    case "approve":
    case "tick":
      if (plan === undefined) return QUIET;
      return words ? BACK_TO_WORDS : plan.hint;
    case "title":
      return words ? BACK_TO_WORDS : FINISH_TITLE;
    case "reject":
      return rejects ? REJECT_HINT : QUIET;
    case "other":
      return QUIET;
  }
}

interface Span {
  readonly from: number;
  readonly to: number;
}

type Marks = readonly Span[];

interface Reading {
  marks: Map<number, Marks>;
  plan: ChangePlan | undefined;
  run: string | undefined;
}

interface PlanView {
  readonly bottom: number;
  readonly key: string | undefined;
  readonly rows: readonly HTMLElement[];
  readonly start: number;
  readonly top: number;
}

const LINE_PX = 20;

function planView(view: HTMLElement): PlanView | undefined {
  const plan = view.querySelector<HTMLElement>("[data-plan-now]");
  if (plan === null) return undefined;
  const shown = view.getBoundingClientRect();
  const foot = plan.querySelector<HTMLElement>("[data-plan-foot]")?.getBoundingClientRect();
  const bottom = Math.min(shown.bottom, window.innerHeight);
  return {
    bottom: foot === undefined ? bottom : Math.min(bottom, foot.top),
    key: plan.getAttribute("data-plan-now") ?? undefined,
    rows: [...plan.querySelectorAll<HTMLElement>("[data-plan-row]")],
    start: plan.getBoundingClientRect().top,
    top: Math.max(shown.top, 0),
  };
}

function scrollOn(view: HTMLElement, by: number): void {
  if (view.getBoundingClientRect().bottom > window.innerHeight + 1) window.scrollBy(0, by);
  else view.scrollTop += by;
}

function rowOf(element: HTMLElement): number {
  return Number(element.getAttribute("data-plan-row"));
}

function seen(marks: Marks | undefined, height: number): boolean {
  return marks?.some((span) => span.from <= 1 && span.to >= height - 1) === true;
}

const WHOLE: Marks = [{ from: Number.NEGATIVE_INFINITY, to: Number.POSITIVE_INFINITY }];

const NONE: Marks = [];

function withSpan(marks: Marks, from: number, to: number): Marks {
  if (to <= from) return marks;
  const apart = marks.filter((span) => span.to < from - 1 || span.from > to + 1);
  const joined = marks.filter((span) => !apart.includes(span));
  return [
    ...apart,
    {
      from: Math.min(from, ...joined.map((span) => span.from)),
      to: Math.max(to, ...joined.map((span) => span.to)),
    },
  ];
}

function fitsIn(place: PlanView, at: DOMRect): boolean {
  return at.bottom - at.top <= place.bottom - place.top + 1;
}

interface Looked {
  readonly drawn: string | undefined;
  readonly fresh: boolean;
  readonly read: Read;
}

function markRows(view: HTMLElement, marks: Map<number, Marks>): Looked {
  const place = planView(view);
  if (place === undefined) return { drawn: undefined, fresh: false, read: "none" };
  const shows = (y: number) => y >= place.top - 1 && y <= place.bottom + 1;
  let count = 0;
  let fresh = false;
  for (const element of place.rows) {
    const at = element.getBoundingClientRect();
    const height = at.bottom - at.top;
    const was = marks.get(rowOf(element)) ?? NONE;
    const now = fitsIn(place, at)
      ? seen(was, height) || (shows(at.top) && shows(at.bottom))
        ? WHOLE
        : was
      : withSpan(
          was,
          Math.max(place.top, at.top) - at.top,
          Math.min(place.bottom, at.bottom) - at.top
        );
    marks.set(rowOf(element), now);
    if (seen(now, height)) count += 1;
    if (seen(now, height) && !seen(was, height)) fresh = true;
  }
  const read = count === place.rows.length ? "all" : count === 0 ? "none" : "some";
  return { drawn: place.key, fresh, read };
}

function lineOf(element: HTMLElement): number {
  const line = Number.parseFloat(getComputedStyle(element).lineHeight);
  return Number.isFinite(line) && line > 0 ? line : LINE_PX;
}

function readOn(view: HTMLElement, marks: Map<number, Marks>): boolean {
  const { read } = markRows(view, marks);
  const place = planView(view);
  const unseen = place?.rows.find((element) => {
    const at = element.getBoundingClientRect();
    return !seen(marks.get(rowOf(element)), at.bottom - at.top);
  });
  if (place === undefined || unseen === undefined || read === "all") return false;
  const cut = place.rows.find((element) => {
    const at = element.getBoundingClientRect();
    return (
      fitsIn(place, at) &&
      at.top >= place.top - 1 &&
      at.top < place.bottom - 1 &&
      at.bottom > place.bottom + 1
    );
  });
  const next =
    cut !== undefined && place.rows.indexOf(cut) < place.rows.indexOf(unseen) ? cut : unseen;
  const at = next.getBoundingClientRect();
  const line = lineOf(view);
  const room = place.bottom - place.top;
  const head = marks.get(rowOf(next))?.find((span) => span.from <= 1);
  if (fitsIn(place, at) || head === undefined) {
    const fromStart = read === "none" && place.start > place.top && place.start < at.top;
    const kept = Math.max(0, Math.min(line, room - (at.bottom - at.top)));
    scrollOn(view, fromStart ? place.start - place.top : at.top - place.top - kept);
    return true;
  }
  const kept = Math.max(0, Math.min(line, room - line));
  const step = at.top + head.to - place.top - kept;
  scrollOn(view, step > 0 ? Math.min(step, Math.max(at.bottom - place.bottom, 0)) : step);
  return true;
}

interface PlanGate {
  readonly approve: () => void;
  readonly enter: () => void;
  readonly onPlan: PlanEnter | undefined;
  readonly readable: boolean;
}

export function usePlanGate(
  live: Run,
  id: string | undefined,
  viewRef: RefObject<HTMLDivElement | null>,
  shown: boolean
): PlanGate {
  const { gone, local, phase, plan } = live;
  const [read, setRead] = useState<Read>("all");
  const [drawn, setDrawn] = useState<string | undefined>(undefined);
  const reading = useRef<Reading>({ marks: new Map(), plan: undefined, run: undefined });
  const marksNow = () => {
    const was = reading.current;
    if (
      was.run !== id ||
      was.plan === undefined ||
      plan === undefined ||
      was.plan.plan !== plan.plan
    ) {
      reading.current = { marks: new Map(), plan, run: id };
    } else if (was.plan !== plan) {
      for (const row of rowsAnew(was.plan, plan)) was.marks.delete(row);
      was.plan = plan;
    }
    return reading.current.marks;
  };
  const reviewing = shown && phase === "review";
  useLayoutEffect(() => {
    const view = viewRef.current;
    if (view === null || !reviewing) return;
    const look = (moved: boolean) => {
      const now = markRows(view, marksNow());
      setRead(now.read);
      setDrawn(now.drawn);
      if (moved && now.fresh) live.holdRead();
    };
    const moved = () => look(true);
    look(false);
    document.addEventListener("scroll", moved, { capture: true, passive: true });
    window.addEventListener("resize", moved);
    return () => {
      document.removeEventListener("scroll", moved, { capture: true });
      window.removeEventListener("resize", moved);
    };
  });
  const shownKey = plan === undefined ? undefined : `${plan.plan}:${plan.version}`;
  const stateOf = (now: Read, drawnKey: string | undefined): PlanState => ({
    busy: local.busy !== undefined,
    drawn: shownKey !== undefined && drawnKey === shownKey,
    gone,
    held: approveHeld(plan?.rows ?? [], live.ticks, live.edits, live.values),
    lost: live.lost !== undefined,
    read: now,
    readable: live.readable,
    reading: live.reading,
  });
  return {
    approve: () => {
      const view = viewRef.current;
      const drawnKey = view === null ? undefined : planView(view)?.key;
      if (planReady(stateOf("all", drawnKey))) live.approve();
    },
    enter: () => {
      const view = viewRef.current;
      if (view === null) return;
      const now = markRows(view, marksNow());
      const { act } = planEnter(stateOf(now.read, now.drawn));
      if (act === "read") live.reread();
      else if (act === "see" && readOn(view, marksNow())) live.holdRead();
      else if (act === "approve" || act === "wait") live.approve();
    },
    onPlan: phase === "review" ? planEnter(stateOf(read, drawn)) : undefined,
    readable: live.readable && planReady({ ...stateOf("all", drawn), busy: false }),
  };
}

function undoOpenOf(live: Run): boolean {
  return live.phase === "result" && live.run?.undoable === true;
}

function replacedRun(run: ChangeRun | undefined): boolean {
  if (run?.state !== "stopped" || run.undoable === true) return false;
  return runReplaced(run.id) || reasonCode(run.stop_reason ?? "") === "SUPERSEDED";
}

function lostLine(live: Run): string | undefined {
  return live.lost ?? (live.local.reconnecting ? RECONNECTING_WORDS : undefined);
}

function footOf(run: ChangeRun | undefined, phase: RunPhase, answered = false): string | undefined {
  if (run?.state !== "done" || (phase !== "question" && phase !== "result")) return undefined;
  return !answered && phase === "question" && asksBack(run.reply ?? "")
    ? "Waits for your answer"
    : "Done";
}

function stoppedAtBound(run: ChangeRun | undefined): true | undefined {
  return BOUND_CODES[reasonCode(run?.stop_reason ?? "")] === true ? true : undefined;
}

function endedAtOf(run: ChangeRun | undefined): number | undefined {
  const at = run?.finished_at == null ? Number.NaN : Date.parse(run.finished_at);
  return Number.isNaN(at) ? undefined : at;
}

export function restingModel(
  live: Run,
  login: string | undefined,
  toBox: () => void,
  turns: readonly string[],
  answered = false
): RunModel {
  const { local, plan, run } = live;
  const restingStatus: Status = {
    failure: live.failure?.text,
    reply: live.reply,
    signIn: signInEnded(run?.stop_reason ?? ""),
    undo: live.undo,
    waits: live.waitsForChanges,
  };
  return {
    approve: live.approve,
    asker: login,
    busy: local.busy,
    carried: undefined,
    changed: live.changed,
    corrections: turns.slice(1),
    edit: live.edit,
    editValue: live.editValue,
    edits: live.edits,
    ended: live.ended,
    endedAt: endedAtOf(run),
    enter: live.approve,
    enterApproves:
      live.readable &&
      local.busy === undefined &&
      approveHeld(plan?.rows ?? [], live.ticks, live.edits, live.values) === undefined,
    failure:
      live.failure === undefined
        ? undefined
        : { action: undefined, bound: stoppedAtBound(run), own: live.own, text: live.failure.text },
    foot: footOf(run, live.phase, answered),
    hint: undefined,
    items: run?.issues ?? NO_ITEMS,
    noteAction: undefined,
    noUndo: run?.no_undo,
    lost: lostLine(live),
    note: local.note,
    phase: live.phase,
    plan,
    pressedEarly: live.pressedEarly,
    readable: live.readable,
    reading: live.reading,
    reject: live.reject,
    answer: local.answer,
    blocks: local.blocks,
    reply: live.reply,
    spoken: local.undo === undefined ? "" : statusOf(live.phase, plan, local, restingStatus),
    status: statusOf(live.phase, plan, local, restingStatus),
    replaced: local.undo === undefined && replacedRun(run),
    running: local.running,
    steps: local.steps,
    ticks: live.ticks,
    toBox,
    toggle: live.toggle,
    undo: live.undo,
    undoRun: live.undoRun,
    values: live.values,
    undoable: run?.undoable === true,
    waitsForChanges: live.waitsForChanges,
    words: turns[0] ?? run?.words ?? "",
    worked: run?.used.working_ms,
    writing: local.writing === undefined ? undefined : closeOpenMarks(local.writing),
  };
}

function EarlierTurn({
  id,
  login,
  onDrawn,
  onGone,
  onUndo,
  said,
  toBox,
}: {
  readonly id: string;
  readonly login: string | undefined;
  readonly onDrawn: () => void;
  readonly onGone: (id: string) => void;
  readonly onUndo: () => void;
  readonly said: readonly string[];
  readonly toBox: () => void;
}): ReactNode {
  const live = useRun(id, login);
  const view = useRunView();
  const drawn = live.run !== undefined && view !== undefined;
  useLayoutEffect(() => {
    if (drawn) onDrawn();
  });
  const undoOpen = undoOpenOf(live);
  const pressed = useRef(false);
  const undone = live.local.undo !== undefined;
  useEffect(() => {
    if (live.gone) {
      markGone(id);
      onGone(id);
    } else if (live.ended && !undoOpen) forgetRun(id);
  }, [id, live.ended, live.gone, onGone, undoOpen]);
  useEffect(() => {
    if (!undone || !pressed.current) return;
    pressed.current = false;
    document.querySelector<HTMLElement>(`[data-plan-earlier="${id}"]`)?.focus();
  }, [id, undone]);
  if (live.gone || live.run === undefined || view === undefined) return null;
  const undoRun = () => {
    pressed.current = true;
    onUndo();
    live.undoRun();
  };
  return (
    <view.TurnView model={{ ...restingModel(live, login, toBox, said, true), undoRun }} turn={id} />
  );
}

function EarlierTurns({
  earlier,
  facts,
  goneNow,
  login,
  onDrawn,
  onRunGone,
  onUndo,
  toBox,
}: {
  readonly earlier: readonly string[];
  readonly facts: TurnFacts;
  readonly goneNow: number;
  readonly login: string | undefined;
  readonly onDrawn: () => void;
  readonly onRunGone: () => void;
  readonly onUndo: () => void;
  readonly toBox: () => void;
}): ReactNode {
  const view = useRunView();
  const [seenGone, setSeenGone] = useState<ReadonlySet<string>>(() => new Set());
  const onGone = useCallback(
    (id: string) => {
      setSeenGone((was) => (was.has(id) ? was : new Set([...was, id])));
      onRunGone();
    },
    [onRunGone]
  );
  if (view === undefined) return null;
  const drawn: ReactNode[] = [];
  let gone: string[] = [];
  const lineFor = (now: number) => {
    if (gone.length + now > 0) {
      drawn.push(<view.GoneLine key={`gone-${gone[0] ?? "now"}`} now={now > 0} />);
    }
    gone = [];
  };
  earlier.forEach((one, at) => {
    if (seenGone.has(one) || runIsGone(one)) {
      gone.push(one);
      return;
    }
    lineFor(0);
    drawn.push(
      <EarlierTurn
        id={one}
        key={one}
        login={login}
        onDrawn={onDrawn}
        onGone={onGone}
        onUndo={onUndo}
        said={
          heardOf(
            facts,
            { asked: facts.runs.get(one) ?? { at: 0, continues: undefined, said: [] }, id: one },
            earlier.slice(0, at).filter((before) => !runReplaced(before))
          ).said
        }
        toBox={toBox}
      />
    );
  });
  lineFor(goneNow);
  return drawn;
}

export function usePlanBar(input: PlanBarInput): PlanBar {
  const viewRef = useRef<HTMLDivElement>(null);
  const [draft, setDraft] = useState("");
  const draftNow = useRef(draft);
  draftNow.current = draft;
  const [waitShown, setWaitShown] = useState(false);
  const [queued, setQueued] = useState<Queued | undefined>(undefined);
  const queuedNow = useRef(queued);
  queuedNow.current = queued;
  const carryQueue = (from: Ticket, to: Ticket) =>
    setQueued((now) => (now?.ticket === from ? { ...now, ticket: to } : now));
  const firstShown = useRef<string | undefined>(undefined);
  const [shown, setShown] = useState<Shown | undefined>(undefined);
  const [level, setLevel] = useState<RunLevel>("standard");
  const [levelOf, setLevelOf] = useState<string | undefined>(undefined);
  const [chosenMode, setChosenMode] = useState<ApprovalMode | undefined>(undefined);
  const [conversationOpen, setConversationOpen] = useState(false);
  if (conversationOpen !== (shown !== undefined)) {
    setConversationOpen(shown !== undefined);
    if (shown === undefined) setChosenMode(undefined);
  }
  const shownNow = useRef(shown);
  shownNow.current = shown;
  const [facts, setFacts] = useState<TurnFacts>(NO_FACTS);
  const cardNow = useRef<Card>({ facts });
  const mounted = useRef(true);
  const stored = useSyncExternalStore(subscribeKeptRuns, keptRuns);
  const mine =
    input.login === undefined ? NO_RUNS : stored.filter((run) => run.login === input.login);
  const id = shown?.id;
  const [, setRunsGone] = useState(0);
  const runGoneNow = useCallback(() => setRunsGone((count) => count + 1), []);
  const firstTurn = shown?.earlier.find((one) => !runIsGone(one));
  const firstRun = useRunRead(firstTurn).run;
  const turnKey = shown?.ticket.key;
  const following = useRef(false);
  const placedAt = useRef<number | undefined>(undefined);
  const placedTop = useRef(0);
  const placedSize = useRef("");
  const landsAtEnd = useRef(false);
  const outputNow = useRef("");
  const outputSeen = useRef("");
  const endTurn = shown?.atEnd === true;
  const followNewest = useCallback(() => {
    const view = viewRef.current;
    if (view === null || !following.current) return;
    browserAnchors(view, false);
    if (landsAtEnd.current) view.scrollTop = view.scrollHeight;
    else showNewest(view);
    placedAt.current = newestOffset(view);
    placedTop.current = view.scrollTop;
    placedSize.current = viewSize(view);
  }, []);
  const onViewScroll = useCallback(() => {
    const view = viewRef.current;
    if (view === null || placedAt.current === undefined) return;
    if (viewSize(view) !== placedSize.current) {
      if (following.current) {
        followNewest();
        return;
      }
      placedSize.current = viewSize(view);
    }
    const now = newestOffset(view);
    const top = view.scrollTop;
    if (now !== undefined && Math.abs(now - placedAt.current) <= 1) placedTop.current = top;
    else if (now !== undefined && Math.abs(top - placedTop.current) <= 1) placedAt.current = now;
    else {
      following.current = false;
      outputSeen.current = outputNow.current;
      browserAnchors(view, true);
    }
    if (following.current) return;
    if (view.scrollHeight > view.clientHeight && pillLift(view) === undefined) {
      following.current = true;
      landsAtEnd.current = true;
      setBehind(undefined);
      followNewest();
      return;
    }
    setBehind((lift) => (lift === undefined ? undefined : pillLift(view)));
  }, [followNewest]);
  useLayoutEffect(() => {
    if (turnKey === undefined) return;
    landsAtEnd.current = endTurn;
    following.current = true;
    placedAt.current = undefined;
    setBehind(undefined);
    followNewest();
  }, [followNewest, endTurn, turnKey]);
  const watched = useRef<{ readonly stop: () => void; readonly view: HTMLElement } | undefined>(
    undefined
  );
  const [behind, setBehind] = useState<number | undefined>(undefined);
  const grew = useCallback(() => {
    const view = viewRef.current;
    if (following.current) followNewest();
    else if (view !== null && outputNow.current !== outputSeen.current) setBehind(pillLift(view));
  }, [followNewest]);
  const catchUp = useCallback(() => {
    following.current = true;
    landsAtEnd.current = shownNow.current?.atEnd === true;
    placedAt.current = undefined;
    setBehind(undefined);
    followNewest();
  }, [followNewest]);
  useEffect(() => {
    const view = viewRef.current;
    if (watched.current?.view === view) return;
    watched.current?.stop();
    watched.current = view === null ? undefined : { stop: followGrowth(view, grew), view };
  });
  useEffect(() => () => watched.current?.stop(), []);
  const live = useRun(id, input.login);
  const { ended, failure, gone, local, phase, plan, reject, run, undoRun } = live;
  outputNow.current = outputMark(shown, local, plan);
  if (run !== undefined && run.id !== levelOf) {
    setLevelOf(run.id);
    setLevel(run.level);
  }
  const savedMode = useQuery(approvalModeQuery(input.canChange ? input.login : undefined));
  const keptSend =
    shown?.error !== undefined && shown.retryKey !== undefined && draft.trim() === ""
      ? shown.ticket
      : undefined;
  const mode = modeNow(
    keptSend === undefined ? (chosenMode ?? run?.mode ?? shown?.ticket.mode) : keptSend.mode,
    savedMode
  );
  const controls: RunControlsModel = {
    level: keptSend?.level ?? level,
    locked: keptSend !== undefined,
    mode,
    setLevel,
    setMode: setChosenMode,
  };
  const undoOpen = undoOpenOf(live);
  const settled = run !== undefined && runEnded(run.state);
  const endedId = settled ? run.id : undefined;
  useEffect(() => {
    if (endedId !== undefined) seeEnd(endedId);
  }, [endedId]);
  const toBox = () => input.inputRef.current?.focus();
  const note = (card: Card, change: (now: TurnFacts) => TurnFacts) => {
    card.facts = change(card.facts);
    if (cardNow.current === card) setFacts(card.facts);
  };
  const begin = (now: TurnFacts) => {
    cardNow.current = { facts: now };
    setFacts(now);
  };
  const mayGo = (ticket: Ticket) => mounted.current && !ticket.cancelled && !ticket.held;
  const letGo = (now: Shown, typed: string): string => {
    const { ticket } = now;
    const held = queuedNow.current;
    const lines = held?.ticket === ticket ? queuedWords(held) : "";
    if (held?.ticket === ticket) {
      queuedNow.current = undefined;
      if (mounted.current) setQueued(undefined);
    }
    const waiting = ticket.moved ? (ticket.waiting ?? "") : "";
    if (ticket.moved) {
      ticket.cancelled = true;
      ticket.waiting = undefined;
    }
    const before = [waiting, lines].filter((part) => part.trim() !== "");
    if (before.length === 0) return typed;
    return [...before, ...(typed.trim() === "" ? [] : [typed])].join("\n");
  };
  const keepWaiting = (now: Shown | undefined) => {
    if (now === undefined) return;
    now.ticket.left = true;
    if (now.id === undefined) return;
    const typed = draftNow.current;
    const words = letGo(now, typed);
    if (words !== typed) keepDraft(now.id, words);
  };
  const keepWaitingNow = useRef(keepWaiting);
  keepWaitingNow.current = keepWaiting;
  const loginNow = useRef(input.login);
  loginNow.current = input.login;
  const drawWaits = useRef(false);
  const whenDrawn = (go: () => void) => {
    if (runViewLoaded()) {
      go();
      return;
    }
    if (drawWaits.current) return;
    drawWaits.current = true;
    loadRunView().then(
      () => {
        drawWaits.current = false;
        if (mounted.current) go();
      },
      () => {
        drawWaits.current = false;
      }
    );
  };

  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
      const now = shownNow.current;
      if (now === undefined) return;
      if (now.ticket.sent === undefined) now.ticket.cancelled = true;
      if (!endedUnnamed(now)) {
        keepWaitingNow.current(now);
        return;
      }
      const typed = draftNow.current;
      keepBarDraft(loginNow.current, typed.trim() === "" ? wordsBack(now) : typed);
    };
  }, []);
  useEffect(() => {
    if (input.opens === "panel") return;
    const words = takeBarDraft(input.login);
    if (words !== undefined) input.onReturn(words);
  }, [input.login, input.onReturn, input.opens]);
  const failedKept = failureKept(run) === "kept";
  useEffect(() => {
    if (id === undefined) return;
    if (gone) markGone(id);
    else if (settled && !undoOpen && phase !== "question" && !failedKept) forgetRun(id);
  }, [failedKept, gone, id, phase, settled, undoOpen]);
  useEffect(() => {
    if (shown === undefined || phase !== "question") return;
    if (!focusElsewhere(input.inputRef.current, viewRef.current)) input.inputRef.current?.focus();
  }, [input.inputRef, phase, shown]);
  useEffect(() => {
    if (shown === undefined) return;
    const active = document.activeElement;
    if (active === null || active === document.body) input.inputRef.current?.focus();
  });
  useEffect(() => {
    if (id !== undefined) keepDraft(id, draft);
  }, [draft, id]);
  const [focus, setFocus] = useState<Focus>("box");
  const runShown = shown !== undefined;
  useEffect(() => {
    if (!runShown) return;
    const look = (target: EventTarget | null) =>
      setFocus(focusOf(target, viewRef.current, input.inputRef.current));
    const into = (event: FocusEvent) => look(event.target);
    const away = (event: FocusEvent) => {
      if (event.relatedTarget === null) look(null);
    };
    look(document.activeElement);
    document.addEventListener("focusin", into);
    document.addEventListener("focusout", away);
    return () => {
      document.removeEventListener("focusin", into);
      document.removeEventListener("focusout", away);
    };
  }, [input.inputRef, runShown]);
  const planKey =
    id === undefined || plan === undefined ? undefined : `${id}:${plan.plan}:${plan.version}`;
  useLayoutEffect(() => {
    if (phase !== "review" || planKey === undefined || firstShown.current === planKey) return;
    firstShown.current = planKey;
    if (viewRef.current !== null) showNewest(viewRef.current);
  }, [phase, planKey]);
  const lastPhase = useRef(phase);
  useEffect(() => {
    const was = lastPhase.current;
    lastPhase.current = phase;
    if (was !== "review" || phase === "review") return;
    if (!focusElsewhere(input.inputRef.current, viewRef.current)) input.inputRef.current?.focus();
  }, [input.inputRef, phase]);
  const waits = waitShown && (phase === "landing" || local.busy !== undefined);
  if (waitShown && !waits) setWaitShown(false);
  const gate = usePlanGate(live, id, viewRef, shown !== undefined);
  const enterOnPlan = () => {
    if (draftNow.current.trim() !== "") {
      toBox();
      return;
    }
    gate.enter();
  };

  const carryable = (): Choices | undefined => {
    if (gone) return undefined;
    if (shown?.id === undefined) return shown?.choices;
    return plan !== undefined && plan.state !== "waiting" ? undefined : live.choices;
  };

  const start = ({
    after,
    again,
    back,
    carries = false,
    choices,
    continues,
    earlier,
    from,
    key = newSendKey(),
    level: levelAsked,
    line,
    lostPlan = false,
    mode: modeAsked,
    place = input.place,
    said,
    typed,
    words,
  }: Start) => {
    const named = () => (from === undefined ? continues : sentBy(from));
    const direct = after === undefined ? named() : continues;
    const card = cardNow.current;
    sentCount += 1;
    const ticket: Ticket = {
      again,
      at: sentCount,
      back,
      cancelled: false,
      card,
      continues,
      held: false,
      key,
      level: levelAsked ?? level,
      line,
      mode: from?.key === key ? from.mode : (modeAsked ?? mode.sent),
      moved: false,
      said: said ?? [words],
      typed,
      waits: after === undefined ? undefined : from,
      words,
    };
    setShown({
      atEnd: false,
      choices,
      earlier,
      error: undefined,
      id: undefined,
      lostPlan,
      opened: false,
      place,
      retryKey: undefined,
      stopped: false,
      ticket,
    });
    const send = (id: string | undefined) => {
      if (again === true && id !== undefined) {
        input.keepAsk?.({
          again,
          continues: id,
          earlier,
          key,
          level: ticket.level,
          line,
          mode: ticket.mode,
          place,
          words,
        });
      }
      const go = () => {
        if (!mayGo(ticket)) return Promise.reject(new Error(CLOSED_BEFORE_SENT));
        const continued = id === undefined || runIsGone(id) ? undefined : id;
        if (continued !== id) {
          ticket.sent = { id: continued };
          setShown((current) => (current?.ticket === ticket ? { ...current } : current));
        }
        return startChangeRun(
          {
            context: place.context,
            continues: continued,
            key,
            level: ticket.level,
            line,
            mode: ticket.mode,
            words,
          },
          input.login
        );
      };
      const owed = [...card.facts.runs.keys()].filter((run) => stopOwed(run));
      if (owed.length === 0) return go();
      const paid =
        owed.length === 1
          ? stopChangeRun(owed[0] ?? "", input.login)
          : Promise.all(owed.map((run) => stopChangeRun(run, input.login)));
      return paid.then(go);
    };
    if (after === undefined) ticket.sent = { id: direct };
    const asked =
      after === undefined
        ? send(direct)
        : after.then(() => {
            const base = named();
            const stopped = from === undefined ? undefined : runOf(card.facts, from.at);
            ticket.sent = { id: base === undefined && !carries ? undefined : (stopped ?? base) };
            setShown((current) => (current?.ticket === ticket ? { ...current } : current));
            return send(ticket.sent.id);
          });
    asked.then(
      (made) =>
        note(card, (now) => ({
          ...now,
          runs: new Map(now.runs).set(made.id, askedOf(ticket)),
        })),
      () => note(card, (now) => ({ ...now, lost: [...now.lost, askedOf(ticket)] }))
    );
    const stopLost = () => {
      ticket.stopLost = true;
      if (mounted.current) {
        setShown((current) => (current?.ticket === ticket ? { ...current } : current));
      }
    };
    ticket.ending = asked.then(
      async (made) => {
        if (!ticket.cancelled) return undefined;
        const ended = await stopChangeRun(made.id, input.login).then(
          (run) => ({ run }),
          () => undefined
        );
        if (ended === undefined) {
          if (input.login !== undefined) {
            keepRun({ earlier, facts: card.facts, id: made.id, login: input.login, place, typed });
          }
          stopLost();
          return made.id;
        }
        const now = shownNow.current;
        const changed =
          ended.run !== undefined &&
          (phaseOf(ended.run).phase === "result" ||
            (ended.run.plan?.rows ?? []).some(
              (row) => row.state === "approved" || row.state === "unknown"
            ));
        if (changed && mounted.current && now?.ticket === ticket && now.stopped) {
          ticket.cancelled = false;
          if (input.login !== undefined) {
            keepRun({ earlier, facts: card.facts, id: made.id, login: input.login, place, typed });
          }
          setShown((current) =>
            current?.ticket === ticket ? { ...current, id: made.id, stopped: false } : current
          );
        }
        return made.id;
      },
      (error: unknown) => {
        if (ticket.cancelled && !refusedOutright(error)) stopLost();
        return undefined;
      }
    );
    void ticket.ending;
    asked.then(
      (made) => {
        if (ticket.cancelled) return;
        if (choices !== undefined) keepChoices(made.id, choices);
        if (input.login !== undefined) {
          keepRun({
            draft: draftNow.current,
            earlier,
            facts: card.facts,
            id: made.id,
            login: input.login,
            place,
            typed,
          });
        }
        setShown((current) => (current?.ticket === ticket ? { ...current, id: made.id } : current));
      },
      (error: unknown) => {
        if (ticket.cancelled) return;
        const unseen = unseenChip(error, place);
        const vanished = unseen === undefined && runGone(error);
        const followed = ticket.sent?.id;
        if (vanished && followed !== undefined) markGone(followed);
        if (ticket.left === true) {
          const back = ticket.back ?? words;
          if (followed === undefined || vanished) keepBarDraft(input.login, back);
          else if (input.login !== undefined) {
            const kept = keptRun(followed);
            const draft = kept?.draft?.trim() ? `${back}\n${kept.draft}` : back;
            keepRun({
              ...(kept ?? { id: followed, login: input.login, place, typed }),
              draft,
              earlier: earlier.at(-1) === followed ? earlier.slice(0, -1) : earlier,
              facts: card.facts,
            });
          }
          return;
        }
        const carriedOn = ticket.again === true && runNotLatest(error);
        if ((runNotLatest(error) || vanished) && followed !== undefined && !carriedOn) {
          carryQueue(
            ticket,
            start({
              back: ticket.back,
              choices: vanished ? undefined : choices,
              continues: undefined,
              earlier,
              line,
              lostPlan,
              place,
              said: ticket.said,
              typed,
              words,
            })
          );
          return;
        }
        const failed =
          unseen !== undefined
            ? `You can no longer see ${unseen}, so this request cannot use it.`
            : carriedOn
              ? CARRIED_ON_ALREADY
              : errorWords(error, "Dispatch could not start the change.");
        const retryKey = refusedOutright(error) ? undefined : key;
        setShown((current) =>
          current?.ticket === ticket ? { ...current, error: failed, retryKey, unseen } : current
        );
      }
    );
    return ticket;
  };

  const once = (ticket: Ticket, go: () => void) => {
    if (ticket.moved) return;
    ticket.moved = true;
    go();
  };

  const next = (
    request: Omit<Start, "earlier" | "typed">,
    onRefused: () => void = () => undefined
  ) => {
    if (shown === undefined || shown.ticket.moved) return;
    const ending = shown.id;
    const was = phase;
    const { earlier, ticket } = shown;
    ticket.moved = true;
    ticket.waiting = request.back;
    void live.endBeforeNext().then((ended) => {
      ticket.waiting = undefined;
      if (ended === undefined || !mayGo(ticket)) {
        if (!mounted.current || ticket.cancelled) return;
        ticket.held = false;
        ticket.moved = false;
        onRefused();
        return;
      }
      const replaced = ending !== undefined && ended.replaced;
      if (replaced) markReplaced(ending);
      const keep =
        ended.undoable || replaced || was === "result" || was === "question" || was === "rejected";
      const choices =
        request.choices === undefined || ending === undefined
          ? request.choices
          : (keptChoices(ending) ?? request.choices);
      if (ending !== undefined && !ended.undoable) forgetRun(ending);
      const made = start({
        ...request,
        choices,
        earlier: keep && ending !== undefined ? [...earlier, ending] : earlier,
        lostPlan: was === "review",
        typed: ticket.typed,
      });
      carryQueue(ticket, made);
    });
  };

  const followUp = (words: string, waited?: { readonly place: RunPlace }) => {
    const atWork = waited !== undefined;
    if (shown === undefined || shown.ticket.moved) return;
    if (phase === "landing" || local.busy !== undefined) {
      setWaitShown(true);
      return;
    }
    const place = waited?.place ?? (input.followsPage === true ? input.place : shown.place);
    if (shown.id === undefined) {
      if (shown.error === undefined && !shown.stopped) return;
      setDraft("");
      shown.ticket.moved = true;
      carryQueue(
        shown.ticket,
        start({
          after: shown.stopped ? shown.ticket.ending : undefined,
          back: words,
          carries: shown.stopped,
          choices: shown.choices,
          place,
          continues: shown.ticket.continues,
          earlier: shown.earlier,
          from: shown.ticket,
          line: shown.ticket.line === "do" ? "do" : undefined,
          typed: shown.ticket.typed,
          words,
        })
      );
      return;
    }
    const { ticket } = shown;
    if (!atWork) setDraft("");
    if (phase === "working" && !gone && !stopOwed(shown.id) && !runIsGone(shown.id)) {
      setQueued((now) => ({
        lines: withLine(now?.ticket === ticket ? now.lines : [], { place, words }),
        ticket,
      }));
      return;
    }
    const wentAsDo = (run?.line ?? shown.ticket.line) === "do";
    const plans =
      phase === "review" || (wentAsDo && (atWork || phase === "working" || phase === "question"));
    next(
      {
        back: words,
        choices: carryable(),
        place,
        continues: gone ? undefined : shown.id,
        line: plans ? "do" : undefined,
        words,
      },
      () => {
        const held = queuedNow.current;
        const all = held?.ticket === ticket ? `${words}\n${queuedWords(held)}` : words;
        if (held?.ticket === ticket) setQueued(undefined);
        setDraft((current) => (current.trim() === "" ? all : `${all}\n${current}`));
      }
    );
  };

  const queuedHere = queued !== undefined && queued.ticket === shown?.ticket ? queued : undefined;
  const sendQueued = useRef(followUp);
  sendQueued.current = followUp;
  useEffect(() => {
    if (queuedHere === undefined || queuedHere.ticket.moved) return;
    if (phase === "working" || phase === "landing" || local.busy !== undefined) return;
    const [first, ...rest] = queuedHere.lines;
    if (first === undefined) return;
    setQueued(rest.length === 0 ? undefined : { lines: rest, ticket: queuedHere.ticket });
    sendQueued.current(first.words, { place: first.place });
  }, [queuedHere, phase, local.busy]);
  const cancelQueued = () => {
    if (queuedHere === undefined) return;
    const words = queuedWords(queuedHere);
    setQueued(undefined);
    setDraft((current) => (current.trim() === "" ? words : `${words}\n${current}`));
    input.inputRef.current?.focus();
  };

  const leave = (keep = false) => {
    if (shown === undefined) return;
    const { ticket } = shown;
    ticket.cancelled = true;
    if (shown.id !== undefined) {
      const line = keep ? undefined : keptRun(shown.id);
      if (line !== undefined) forgetRun(line.id);
      void stopChangeRun(shown.id, input.login).catch(() => {
        if (line !== undefined) keepRun(line);
      });
    }
    setShown(undefined);
    setDraft("");
    input.onReturn(wordsBack(shown));
  };

  const stopTicket = (ticket: Ticket) => {
    ticket.cancelled = true;
    setShown((current) => (current?.ticket === ticket ? { ...current, stopped: true } : current));
    void ticket.ending?.then(() => {
      ticket.stopAnswered = true;
      if (mounted.current) {
        setShown((current) => (current?.ticket === ticket ? { ...current } : current));
      }
    });
  };

  const stopWorking = () => {
    if (shown === undefined) return;
    const { ticket } = shown;
    if (shown.id !== undefined) {
      if (ticket.moved) ticket.held = true;
      live.stop();
      return;
    }
    stopTicket(ticket);
  };

  const openKept = (kept: StoredRun, asNew = false) => {
    if (shownNow.current?.id !== kept.id) {
      keepWaiting(shownNow.current);
      setChosenMode(undefined);
    }
    const known = kept.facts ?? freshFacts();
    begin(known);
    setShown({
      atEnd: !asNew,
      choices: undefined,
      earlier: kept.earlier ?? [],
      error: undefined,
      id: kept.id,
      lostPlan: false,
      opened: true,
      place: kept.place ?? input.place,
      retryKey: undefined,
      stopped: false,
      ticket: {
        at: known.runs.get(kept.id)?.at ?? Number.POSITIVE_INFINITY,
        back: undefined,
        cancelled: false,
        card: cardNow.current,
        continues: undefined,
        held: false,
        key: newSendKey(),
        level,
        line: "do",
        mode: undefined,
        moved: false,
        said: [],
        typed: kept.typed,
        waits: undefined,
        words: "",
      },
    });
    setDraft(kept.draft ?? "");
    if (!typingElsewhere(input.inputRef.current, viewRef.current)) toBox();
  };

  const open = (kept: StoredRun, asNew = false) => whenDrawn(() => openKept(kept, asNew));

  const askedOpen = useSyncExternalStore(subscribeOpenAsk, () => openRunAsked(input.opens));
  const toOpen = askedOpen === undefined ? undefined : mine.find((kept) => kept.id === askedOpen);
  const openWanted = useRef<StoredRun | undefined>(undefined);
  openWanted.current = toOpen !== undefined && toOpen.id !== id ? toOpen : undefined;
  const openNow = useRef(open);
  openNow.current = open;
  const wantedOpen = openWanted.current?.id;
  useEffect(() => {
    const wanted = openWanted.current;
    if (wantedOpen === undefined || wanted === undefined) return;
    const asNew = openAskedAsNew();
    forgetOpenAsk();
    openNow.current(wanted, asNew);
  }, [wantedOpen]);

  const askFromOutside = ({
    again,
    continues,
    earlier: above,
    key,
    level: asked,
    line,
    mode: chosen,
    place,
    stop,
    words: said,
  }: BarAsk) => {
    keepWaiting(shownNow.current);
    begin(freshFacts());
    const made = start({
      again,
      continues,
      key,
      earlier: above ?? [],
      level: asked,
      line,
      mode: chosen,
      place,
      typed: said,
      words: said,
    });
    if (stop === true) stopTicket(made);
  };
  const words = input.words;
  const step = (line: RunLine): StepRow | undefined =>
    input.canChange && shown === undefined && words.length >= 2
      ? {
          id: line === "ask" ? ASK_OPTION_ID : DO_OPTION_ID,
          kind: "offer",
          label: `${line === "ask" ? "Ask" : "Do"}: ${words}`,
          line,
          select: () =>
            whenDrawn(() => {
              setDraft("");
              begin(freshFacts());
              start({ continues: undefined, earlier: [], line, typed: input.typed, words });
            }),
          step: { verb: line === "ask" ? "Ask" : "Do", words },
          words,
        }
      : undefined;
  const row = step("do");
  const chosen = input.line;
  const doLeads = row !== undefined && chosen === "do";
  const askRow = !input.asks || input.keyOrTitle ? undefined : step("ask");
  const ask = doLeads ? undefined : askRow;
  const onTop = doLeads ? row : (ask ?? (chosen === "ask" ? undefined : row));
  const unread = shown?.opened === true && shown.id !== undefined && run === undefined;
  const working =
    shown !== undefined &&
    !gone &&
    !ended &&
    !shown.stopped &&
    (phase === "working" || phase === "landing");

  const onKeyDown = (event: KeyboardEvent<HTMLTextAreaElement>): boolean => {
    if (inputMethodKey(event)) return shown !== undefined;
    if (shown === undefined) return false;
    if (event.key === "Enter" && event.shiftKey) return true;
    if (event.key === "Enter") {
      event.preventDefault();
      if (event.repeat) return true;
      const said = draft.trim();
      if (said !== "") followUp(said);
      else if (phase === "review" && !event.altKey && !event.ctrlKey && !event.metaKey) {
        enterOnPlan();
      }
    } else if (event.key === "Escape" && draft === "" && queuedHere !== undefined) {
      event.preventDefault();
      event.stopPropagation();
      cancelQueued();
      stopWorking();
    } else if (
      event.key === "Escape" &&
      (phase === "working" || phase === "landing") &&
      draft === "" &&
      !unread &&
      !endedUnnamed(shown)
    ) {
      event.preventDefault();
      event.stopPropagation();
      leave(phase === "landing");
    } else if (event.key === "Escape" && draft === "" && shown.ticket.waiting !== undefined) {
      event.preventDefault();
      event.stopPropagation();
      leave();
    } else if ((event.key === "ArrowDown" || event.key === "ArrowUp") && draft === "") {
      const ticks =
        viewRef.current?.querySelectorAll<HTMLElement>(`[${PLAN_TICK_ATTRIBUTE}]`) ?? [];
      const target = event.key === "ArrowDown" ? ticks[0] : ticks[ticks.length - 1];
      if (target !== undefined) {
        event.preventDefault();
        target.focus();
      }
    }
    return event.key !== "Escape";
  };

  if (shown === undefined) {
    return {
      ask: askFromOutside,
      asking: undefined,
      askStopped: false,
      askBelow: doLeads ? askRow : undefined,
      box: undefined,
      foot: onTop === row ? undefined : row,
      fresh: undefined,
      handOff: undefined,
      head: undefined,
      kept:
        mine.length === 0
          ? undefined
          : {
              lines: mine.map((kept) => ({
                id: kept.id,
                onOpen: () => open(kept),
                typed: kept.typed,
              })),
            },
      controls: input.canChange ? controls : undefined,
      lead: onTop,
      marked: doLeads || (ask !== undefined && chosen === "ask"),
      newReply: undefined,
      queued: undefined,
      onKeyDown,
      place: undefined,
      stop: undefined,
      turns: undefined,
      view: undefined,
    };
  }

  const startFailed = shown.error;
  const { ticket } = shown;
  const asked = ticket.words === "" ? (run?.words ?? "") : ticket.words;
  const shownAsked =
    shown.id === undefined
      ? askedOf(ticket)
      : (facts.runs.get(shown.id) ?? {
          at: ticket.at,
          continues: run?.continues ?? undefined,
          said: run === undefined ? [] : [run.words],
        });
  const above = shown.earlier.filter((one) => !runIsGone(one));
  const heldAbove = shown.earlier.filter((one) => !runReplaced(one));
  const heard = heardOf(
    facts,
    {
      asked: shownAsked,
      id: shown.id,
      waits:
        ticket.sent === undefined && ticket.waits !== undefined ? askedOf(ticket.waits) : undefined,
    },
    heldAbove
  );
  const { said } = heard;
  const everyTurn = said.length > 1 ? said.join("\n") : (run?.words ?? ticket.words);
  const whole = said.length > 1 ? said : undefined;
  const resent = shownAsked.said.length === 0 ? undefined : shownAsked.said;
  const endAction =
    phase === "result" &&
    failure?.action === "retry" &&
    (plan?.rows ?? []).some((row) => row.state === "approved")
      ? "continue"
      : failure?.action;
  const shownFailure = shown.stopped
    ? {
        action: {
          label: ACTION_LABELS.continue,
          run: () =>
            once(ticket, () =>
              carryQueue(
                ticket,
                start({
                  after: ticket.ending,
                  again: true,
                  back: ticket.back,
                  choices: shown.choices,
                  place: shown.place,
                  continues: ticket.continues,
                  earlier: shown.earlier,
                  from: ticket,
                  line: ticket.line,
                  lostPlan: false,
                  said: ticket.said,
                  typed: ticket.typed,
                  words: ticket.words,
                })
              )
            ),
        },
        own: true,
        text:
          ticket.stopLost === true
            ? ticket.mode === "auto_review"
              ? STOP_NOT_CONFIRMED_AUTO
              : STOP_NOT_CONFIRMED
            : ticket.stopAnswered !== true
              ? shown.lostPlan
                ? `${STOPPING_LABEL} ${PLAN_GONE}`
                : STOPPING_LABEL
              : shown.lostPlan
                ? PLAN_GONE_WITH_THE_STOP
                : STOPPED_BEFORE_CHANGES,
      }
    : startFailed !== undefined
      ? {
          own: false,
          action:
            shown.retryKey !== undefined && keptSend === undefined
              ? undefined
              : {
                  label:
                    shown.unseen === undefined
                      ? ACTION_LABELS.retry
                      : `Ask without ${shown.unseen}`,
                  run: () =>
                    once(ticket, () => {
                      if (shown.unseen !== undefined) input.dropChip?.();
                      carryQueue(
                        ticket,
                        start({
                          again: ticket.again,
                          back: ticket.back,
                          choices: shown.choices,
                          place: shown.unseen === undefined ? shown.place : NO_PLACE,
                          continues: ticket.continues,
                          earlier: shown.earlier,
                          from: ticket,
                          key: shown.retryKey,
                          level: ticket.level,
                          line: ticket.line,
                          lostPlan: shown.lostPlan,
                          said: ticket.said,
                          typed: ticket.typed,
                          words: ticket.words,
                        })
                      );
                    }),
                },
          text: startFailed,
        }
      : gone
        ? { action: undefined, own: false, text: CONVERSATION_GONE }
        : failure === undefined
          ? undefined
          : {
              action:
                endAction === undefined || (phase === "result" && endAction !== "continue")
                  ? undefined
                  : {
                      label: ACTION_LABELS[endAction],
                      run: () =>
                        next({
                          again: endAction !== "new",
                          choices: carryable(),
                          place: shown.place,
                          continues: endAction === "new" ? undefined : id,
                          line: runLineOr(run, ticket.line),
                          said: endAction === "new" ? whole : resent,
                          words: endAction === "new" ? everyTurn : (run?.words ?? ticket.words),
                        }),
                    },
              bound: stoppedAtBound(run),
              deep:
                failure.continueInDeep && phase !== "result"
                  ? {
                      label: CONTINUE_IN_DEEP,
                      run: () =>
                        next({
                          again: true,
                          choices: carryable(),
                          place: shown.place,
                          continues: id,
                          level: "deep",
                          line: runLineOr(run, ticket.line),
                          said: resent,
                          words: run?.words ?? ticket.words,
                        }),
                    }
                  : undefined,
              own: live.own,
              text:
                shown.lostPlan &&
                (failure.text === STOPPED_BEFORE_CHANGES || failure.text === STOPPED)
                  ? `${failure.text}. ${PLAN_GONE}`
                  : failure.text,
            };
  const shownPhase: RunPhase =
    shown.stopped || startFailed !== undefined || gone ? "failure" : phase;
  const notKept = notKeptWords(live.notKept);
  const lostWords = notCarriedWords(heard.notCarried, heard.lostAbove, heldAbove.length);
  const carried =
    lostWords === undefined
      ? notKept
      : [lostWords, notKept].filter((one) => one !== undefined).join(" ");
  const kept = live.waitsForChanges;
  const typedWords = draft.trim() !== "";
  const onPlan = gate.onPlan;
  const hint = focusHint(
    focus,
    typedWords,
    onPlan,
    shownPhase === "review" && local.busy === undefined
  );
  const model: RunModel = {
    ...restingModel(live, input.login, toBox, said),
    approve: gate.approve,
    carried,
    ended,
    enter: enterOnPlan,
    enterApproves:
      !typedWords &&
      onPlan?.act === "approve" &&
      (focus === "box" || focus === "tick" || focus === "approve"),
    failure: shownFailure,
    foot: footOf(run, shownPhase),
    gone,
    hint: waits
      ? phase === "landing"
        ? kept
          ? WORDS_WAIT_WHILE_KEPT
          : WORDS_WAIT_WHILE_LANDING
        : WORDS_WAIT_WHILE_BUSY
      : undefined,
    noteAction:
      local.stuck === "new"
        ? {
            label: ACTION_LABELS.new,
            run: () =>
              next({
                choices: carryable(),
                place: shown.place,
                continues: undefined,
                line: runLineOr(run, ticket.line),
                said: whole,
                words: everyTurn,
              }),
          }
        : local.stuck === "leave"
          ? { label: "Leave this run", run: () => leave() }
          : undefined,
    phase: shownPhase,
    readable: gate.readable,
    reject,
    replaced: undefined,
    retry:
      shownPhase === "question" && run?.state === "done" && plan === undefined
        ? {
            label: RETRY,
            run: () =>
              next({
                again: true,
                choices: carryable(),
                place: shown.place,
                continues: id,
                line: runLineOr(run, ticket.line),
                said: resent,
                words: run?.words ?? ticket.words,
              }),
          }
        : undefined,
    spoken: undefined,
    status: statusOf(shownPhase, plan, local, {
      failure: shownFailure?.text,
      moved: live.changed.size > 0,
      notKept,
      reply: live.reply,
      signIn: signInEnded(run?.stop_reason ?? ""),
      undo: live.undo,
      waits: kept,
    }),
    undoRun,
    waitsForChanges: kept,
    words: said[0] ?? asked,
  };

  const asks = shownPhase === "question" && asksBack(model.status);
  const boxSays: keyof typeof BOX_WORDS = asks
    ? "answer"
    : shownPhase === "review"
      ? "change"
      : "follow";
  const earlier =
    shown.earlier.length === 0 && !gone ? undefined : (
      <EarlierTurns
        earlier={shown.earlier}
        facts={facts}
        login={input.login}
        goneNow={gone ? Math.max(1, said.length) : 0}
        onDrawn={followNewest}
        onRunGone={runGoneNow}
        onUndo={live.holdRead}
        toBox={toBox}
      />
    );
  return {
    ask: askFromOutside,
    asking:
      shown.id === undefined && shown.error === undefined && ticket.stopAnswered !== true
        ? ticket.key
        : undefined,
    askStopped: shown.stopped,
    askBelow: undefined,
    head: {
      title:
        (firstTurn === undefined
          ? undefined
          : (facts.runs.get(firstTurn)?.said[0] ?? firstRun?.words)) ??
        (gone || asked === "" ? HISTORY_TITLE : asked),
    },
    box: {
      hint,
      label: BOX_WORDS[boxSays],
      onChange: setDraft,
      placeholder: `${BOX_WORDS[boxSays]}…`,
      value: draft,
    },
    foot: undefined,
    fresh:
      shown.id === undefined || input.login === undefined
        ? undefined
        : () => {
            const id = shown.id as string;
            const login = input.login as string;
            keepRun({
              ...(keptRun(id) ?? { id, login, place: shown.place, typed: ticket.typed }),
              draft: letGo(shown, draft),
              earlier: above,
              facts: cardNow.current.facts,
            });
            setShown(undefined);
            setDraft("");
            input.onReturn("");
          },
    handOff:
      shown.id === undefined || input.login === undefined
        ? undefined
        : () => {
            const id = shown.id as string;
            const login = input.login as string;
            const given: StoredRun = keptRun(id) ?? {
              id,
              login,
              place: shown.place,
              typed: ticket.typed,
            };
            setShown(undefined);
            setDraft("");
            return {
              ...given,
              draft: letGo(shown, draft),
              earlier: above,
              facts: cardNow.current.facts,
            };
          },
    kept: undefined,
    controls,
    lead: undefined,
    marked: false,
    newReply: behind === undefined ? undefined : { bring: catchUp, lift: behind },
    queued:
      queuedHere === undefined
        ? undefined
        : { cancel: cancelQueued, words: queuedWords(queuedHere) },
    onKeyDown,
    place: shown.place,
    stop: working && startFailed === undefined ? stopWorking : undefined,
    turns: shown.id === undefined ? undefined : { earlier: above, id: shown.id },
    view: {
      children: earlier,
      model,
      onScroll: onViewScroll,
      viewRef,
    },
  };
}
