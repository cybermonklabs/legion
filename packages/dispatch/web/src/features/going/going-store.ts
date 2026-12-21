import { useEffect, useSyncExternalStore } from "react";

import { apiErrorMessage, REQUEST_DEADLINE_MS, type WriteBounds } from "../../api/client";
import { newSendKey } from "../../lib/send-key";
import {
  createGoingRun,
  type GoingContextInput,
  type GoingLevel,
  type GoingLine,
  type GoingRun,
  stopGoingRun,
  streamGoingRunEvents,
} from "./going-run";
import { type PanelEvent, type PanelKeys, type PanelPlace, panelNext } from "./panel-states";
import { type RunFrames, STARTED_RUN, stateOfRecord, withRunFrame } from "./run-frames";
import {
  endWords,
  type RunState,
  reasonCode,
  runEnded,
  type Withdrawal,
  withdrawalOf,
} from "./run-states";

/** The bounds of one request of the bar: a key of its own, the asker's login, and the page's
 *  silence deadline, as the one keyed path takes every write of the page. */
export function goingBounds(login: string | undefined): WriteBounds {
  return {
    deadlineMs: REQUEST_DEADLINE_MS,
    key: newSendKey(),
    ...(login === undefined ? {} : { login }),
  };
}

export interface RunEntry {
  readonly id: string;
  readonly record: GoingRun;
  readonly frames: RunFrames;
  readonly cursor: string;
  readonly startedHere: boolean;
  readonly seen: boolean;
  readonly unreadable: string | undefined;
  readonly reconnecting: boolean;
  readonly since: number;
  readonly settledAt: number | undefined;
  readonly endedAt: number | undefined;
  readonly blocksAt: readonly number[];
}

interface StartingRun {
  readonly words: string;
  readonly at: number;
  readonly follows: string | undefined;
}

interface QueuedWords {
  readonly run: string;
  readonly words: string;
}

interface RunStart {
  readonly level?: GoingLevel;
  readonly line?: GoingLine;
}

export interface GoingState {
  readonly place: PanelPlace;
  readonly wide: boolean;
  readonly panelFocus: boolean;
  /** IDs of the open conversation's saved turns, oldest first. */
  readonly conversation: readonly string[] | undefined;
  readonly runs: ReadonlyMap<string, RunEntry>;
  readonly level: GoingLevel;
  readonly starting: StartingRun | undefined;
  readonly queued: QueuedWords | undefined;
  readonly refusal: string | undefined;
  readonly clicked: { readonly context: GoingContextInput; readonly path: string } | undefined;
}

const INITIAL: GoingState = {
  clicked: undefined,
  conversation: undefined,
  level: "standard",
  panelFocus: false,
  place: "closed",
  queued: undefined,
  refusal: undefined,
  runs: new Map(),
  starting: undefined,
  wide: false,
};

let state = INITIAL;
const listeners = new Set<() => void>();
const following = new Map<string, AbortController>();
// S5 admits twenty readers per person. This page queues work above its share; readers in
// another tab can still use the server's allowance.
const PAGE_RUN_READERS = 20;
const pendingReaders = new Set<string>();
const pendingStarts = new Set<StartingRun>();
let storeOwner = 0;

function set(next: GoingState): void {
  let runs: Map<string, RunEntry> | undefined;
  const open = next.conversation;
  if (next.place !== "closed" && open !== undefined) {
    for (const id of open) {
      const run = next.runs.get(id);
      if (run === undefined || run.seen || !runEnded(shownState(run))) continue;
      runs ??= new Map(next.runs);
      runs.set(id, { ...run, seen: true });
    }
  }
  if (next.conversation !== state.conversation) {
    const kept = new Set<string>();
    for (const starting of pendingStarts) {
      const predecessor =
        starting.follows === undefined ? undefined : next.runs.get(starting.follows);
      if (predecessor !== undefined) kept.add(predecessor.record.conversation);
    }
    for (const run of (runs ?? next.runs).values()) {
      if (
        open?.includes(run.id) ||
        !run.seen ||
        following.has(run.id) ||
        !runEnded(shownState(run))
      ) {
        kept.add(run.record.conversation);
      }
    }
    for (const run of (runs ?? next.runs).values()) {
      if (kept.has(run.record.conversation)) continue;
      runs ??= new Map(next.runs);
      runs.delete(run.id);
    }
  }
  state = runs === undefined ? next : { ...next, runs };
  for (const listener of listeners) listener();
}

function withRun(id: string, change: (run: RunEntry) => RunEntry): void {
  const run = state.runs.get(id);
  if (run === undefined) return;
  const changed = change(run);
  if (changed !== run) set({ ...state, runs: new Map(state.runs).set(id, changed) });
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

export function goingState(): GoingState {
  return state;
}

export function useGoing(): GoingState {
  return useSyncExternalStore(subscribe, goingState, goingState);
}

/** Select a stored value, not a new object. */
export function useGoingValue<T>(select: (of: GoingState) => T): T {
  const read = () => select(state);
  return useSyncExternalStore(subscribe, read, read);
}

export function runWithdrawal(run: RunEntry): Withdrawal | undefined {
  return withdrawalOf(run.record.stop_reason ?? "") ?? withdrawalOf(run.frames.end?.reason ?? "");
}

export function shownState(run: RunEntry): RunState {
  if (
    runWithdrawal(run) !== undefined ||
    (run.record.state === "stopped" && reasonCode(run.record.stop_reason ?? "") === "STOPPED")
  ) {
    return "stopped_person";
  }
  return run.cursor === "0"
    ? stateOfRecord(run.record.state, run.record.stop_reason)
    : run.frames.state;
}

export function endReason(run: RunEntry): string {
  const recorded = run.record.stop_reason ?? "";
  return withdrawalOf(recorded) === undefined ? (run.frames.end?.reason ?? recorded) : recorded;
}

export function offersContinue(run: RunEntry): boolean {
  return endWords(shownState(run), endReason(run), run.record.level, "")?.action === "continue";
}

export function offersRetry(run: RunEntry): boolean {
  return endWords(shownState(run), endReason(run), run.record.level, "")?.action === "retry";
}

export function newestRun(of: GoingState = state): RunEntry | undefined {
  const id = of.conversation?.at(-1);
  return id === undefined ? undefined : of.runs.get(id);
}

export function conversationWorking(of: GoingState = state): boolean {
  const run = newestRun(of);
  return run !== undefined && shownState(run) === "working";
}

export function conversationTitle(of: GoingState = state): string {
  const first = of.conversation?.[0];
  const words =
    of.starting !== undefined && of.starting.follows === undefined
      ? of.starting.words
      : ((first === undefined ? undefined : of.runs.get(first)?.record.words) ?? "");
  const [letter = ""] = words;
  return letter.toLocaleUpperCase() + words.slice(letter.length);
}

export function asksPerson(of: GoingState = state): boolean {
  const run = newestRun(of);
  return (
    run?.frames.state === "done" && run.frames.waitsForPerson && runWithdrawal(run) === undefined
  );
}

/** Closing or moving the panel does not cancel the server's run or its reader. */
function follow(id: string): void {
  if (following.has(id)) return;
  pendingReaders.add(id);
  drainReaders();
}

function drainReaders(): void {
  for (const id of pendingReaders) {
    if (following.size >= PAGE_RUN_READERS) return;
    pendingReaders.delete(id);
    const held = state.runs.get(id);
    if (held !== undefined && held.endedAt === undefined) readRun(held);
  }
}

function readRun(held: RunEntry): void {
  const { id } = held;
  const controller = new AbortController();
  following.set(id, controller);
  void streamGoingRunEvents(
    id,
    controller.signal,
    held.cursor,
    (name, data, cursor) => {
      let terminal = false;
      withRun(id, (run) => {
        const frames = withRunFrame(run.frames, name, data);
        terminal = name === "end" && frames.end !== run.frames.end && runEnded(frames.state);
        const at = Date.now();
        return {
          ...run,
          blocksAt:
            frames.blocks.length > run.blocksAt.length ? [...run.blocksAt, at] : run.blocksAt,
          cursor,
          endedAt: run.endedAt ?? (terminal ? at : undefined),
          frames,
          reconnecting: false,
          settledAt: run.settledAt ?? (frames.state !== "working" ? at : undefined),
          unreadable: undefined,
        };
      });
      return terminal;
    },
    (reconnecting) => {
      withRun(id, (run) => (run.reconnecting === reconnecting ? run : { ...run, reconnecting }));
    }
  )
    .catch((error: unknown) => {
      if (controller.signal.aborted) return;
      withRun(id, (run) => ({
        ...run,
        reconnecting: false,
        unreadable: apiErrorMessage(error, "The run's steps could not be read."),
      }));
    })
    .finally(() => {
      if (following.get(id) !== controller) return;
      following.delete(id);
      drainReaders();
    });
}

function conversationOf(run: RunEntry): string[] {
  return [...state.runs.values()]
    .filter((entry) => entry.record.conversation === run.record.conversation)
    .map((entry) => entry.id);
}

export function setPlace(place: PanelPlace): void {
  if (state.place === place) return;
  if (state.place !== "closed" || place !== "over") {
    set({ ...state, panelFocus: false, place, wide: false });
    return;
  }
  const open = newestRun();
  if (
    state.starting !== undefined ||
    state.queued !== undefined ||
    (open !== undefined && !runEnded(shownState(open)))
  ) {
    set({ ...state, place });
    return;
  }
  let other: RunEntry | undefined;
  for (const run of state.runs.values()) {
    if (run.startedHere && !runEnded(shownState(run))) other = run;
  }
  set({
    ...state,
    conversation: other === undefined ? undefined : conversationOf(other),
    place,
    refusal: undefined,
  });
}

export function movePanel(event: PanelEvent, login: string | undefined, keys?: PanelKeys): void {
  const transition = panelNext(state.place, event, keys);
  setPlace(transition.place);
  const run = newestRun();
  if (transition.stopRun === true && run !== undefined) stopRun(run.id, login);
}

export function setWide(wide: boolean): void {
  if (state.place === "side" && state.wide !== wide) set({ ...state, wide });
}

export function handOffToPanel(): void {
  set({ ...state, panelFocus: true, place: "side", wide: false });
}

export function clearPanelFocus(): void {
  if (state.panelFocus) set({ ...state, panelFocus: false });
}

export function setLevel(level: GoingLevel): void {
  if (state.level !== level) set({ ...state, level });
}

/** Keep the clicked page item as context for the next run. This sends no request. */
export function setClicked(context: GoingContextInput, path: string): void {
  const old = state.clicked;
  if (
    old?.path === path &&
    old.context.path === context.path &&
    old.context.project === context.project &&
    old.context.issue === context.issue &&
    old.context.block === context.block
  ) {
    return;
  }
  set({ ...state, clicked: { context, path } });
}

/** Leave the shown conversation without relabeling an outstanding start or an active run. */
export function newConversation(): void {
  set({
    ...state,
    conversation: undefined,
    queued: undefined,
    refusal: undefined,
    starting: undefined,
  });
}

function entryOf(
  record: GoingRun,
  startedHere: boolean,
  since = Date.parse(record.created_at)
): RunEntry {
  return {
    blocksAt: [],
    cursor: "0",
    endedAt: undefined,
    frames: STARTED_RUN,
    id: record.id,
    reconnecting: false,
    record,
    seen: !startedHere,
    settledAt: undefined,
    since,
    startedHere,
    unreadable: undefined,
  };
}

/** An accepted start creates its own saved turn. Keep a late response in its own conversation
 *  even if the person opens another one before that response arrives. */
export async function startRun(
  words: string,
  context: GoingContextInput,
  login: string | undefined,
  { level, line }: RunStart = {}
): Promise<boolean> {
  if (state.starting !== undefined || words.trim() === "") return false;
  const newest = newestRun();
  const shown = newest === undefined ? undefined : shownState(newest);
  if (shown === "waiting") return false;
  if (newest !== undefined && shown === "working") {
    const added = state.queued?.run === newest.id ? `${state.queued.words}\n${words}` : words;
    set({ ...state, queued: { run: newest.id, words: added } });
    return false;
  }
  const follows = shown !== undefined && runEnded(shown) ? newest?.id : undefined;
  const starting: StartingRun = { at: Date.now(), follows, words };
  const owner = storeOwner;
  pendingStarts.add(starting);
  set({ ...state, refusal: undefined, starting });
  try {
    const run = await createGoingRun(
      {
        context,
        level: level ?? state.level,
        words,
        ...(follows === undefined ? {} : { continues: follows }),
        ...(line === undefined ? {} : { line }),
      },
      goingBounds(login)
    );
    if (owner !== storeOwner) return false;
    const runs = new Map(state.runs).set(run.id, entryOf(run, true, starting.at));
    if (state.starting !== starting) {
      set({ ...state, runs });
    } else {
      set({
        ...state,
        conversation: follows === undefined ? [run.id] : [...(state.conversation ?? []), run.id],
        runs,
        starting: undefined,
      });
    }
    follow(run.id);
    return true;
  } catch (error) {
    if (state.starting === starting) {
      set({
        ...state,
        refusal: apiErrorMessage(error, "The run did not start."),
        starting: undefined,
      });
    }
    return false;
  } finally {
    pendingStarts.delete(starting);
  }
}

export function stopRun(id: string, login: string | undefined): void {
  const run = state.runs.get(id);
  if (run === undefined || runEnded(shownState(run))) return;
  const owner = storeOwner;
  void stopGoingRun(id, goingBounds(login)).then(
    (stopped) => {
      if (owner === storeOwner) withRun(id, (entry) => ({ ...entry, record: stopped }));
    },
    (error: unknown) => {
      if (owner === storeOwner && state.conversation?.includes(id)) {
        set({ ...state, refusal: apiErrorMessage(error, "The run did not stop.") });
      }
    }
  );
}

/** Continue can only follow the latest turn of the conversation on screen. */
export function continueRun(
  id: string,
  context: GoingContextInput,
  login: string | undefined,
  level?: GoingLevel
): Promise<boolean> {
  const run = newestRun();
  if (run?.id !== id || !offersContinue(run)) return Promise.resolve(false);
  return startRun("Continue", context, login, { level: level ?? run.record.level });
}

export function queuedReady(of: GoingState = state): QueuedWords | undefined {
  const run = newestRun(of);
  return of.queued !== undefined && run?.id === of.queued.run && runEnded(shownState(run))
    ? of.queued
    : undefined;
}

export function dropQueued(held: QueuedWords | undefined = state.queued): void {
  if (held !== undefined && state.queued === held) set({ ...state, queued: undefined });
}

export function useSendQueued(enter: (words: string) => boolean): void {
  const queued = useGoingValue(queuedReady);
  useEffect(() => {
    if (queued !== undefined && goingState().queued === queued && enter(queued.words)) {
      dropQueued(queued);
    }
  }, [queued, enter]);
}

/** Open saved turns in their conversation order; reattach readers without replaying folded events. */
export function openConversation(records: readonly GoingRun[]): void {
  const runs = new Map(state.runs);
  for (const record of records) {
    const known = runs.get(record.id);
    runs.set(record.id, known === undefined ? entryOf(record, false) : { ...known, record });
  }
  const conversation = records.map((run) => run.id);
  showConversation(conversation, runs);
  for (const id of conversation) {
    if (runs.get(id)?.endedAt === undefined) follow(id);
  }
}

function showConversation(conversation: string[], runs = state.runs): void {
  const follows = state.starting?.follows;
  set({
    ...state,
    conversation,
    place: state.place === "closed" ? "over" : state.place,
    queued:
      state.queued !== undefined && conversation.includes(state.queued.run)
        ? state.queued
        : undefined,
    refusal: undefined,
    runs,
    starting: follows !== undefined && conversation.includes(follows) ? state.starting : undefined,
  });
}

export function openRun(id: string): void {
  const run = state.runs.get(id);
  if (run !== undefined) showConversation(conversationOf(run));
}

/** Drop this identity's UI state and readers when it leaves the page. The server keeps the runs. */
export function resetGoingStore(): void {
  storeOwner += 1;
  for (const controller of following.values()) controller.abort();
  following.clear();
  pendingReaders.clear();
  pendingStarts.clear();
  set(INITIAL);
}
