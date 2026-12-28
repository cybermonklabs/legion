import { SESSION_HEARTBEAT_MS } from "@legion/contracts";
import type { SessionNotice } from "./host";

const AGAIN_FIRST_MS = 2_000;
const AGAIN_MAX_MS = 30_000;
/** Shorter, since the end of a program has a bound. */
const END_AGAIN_MS = 250;
const SILENT_MS = 2 * 60_000;

export type HeartbeatEvent =
  | { readonly kind: "up" | "down" | "time" }
  /** The process ends: from now on only its end is said. */
  | { readonly kind: "end" }
  | { readonly kind: "answer"; readonly beat: number; readonly answer: HeartbeatAnswer };

/** `stands` and `ended` confirm. `unavailable` confirms nothing, and a longer time that it names is
 *  not kept: a session that waits looks gone. Every other refusal says that the request is wrong. */
export type HeartbeatAnswer =
  | { readonly result: "stands" | "ended" | "unavailable" }
  | { readonly result: "refused"; readonly code: string };

/** Whether the session counts as present. No role call waits for it, and it ends no role. */
export interface Heartbeat {
  readonly up: boolean;
  readonly ending: "no" | "yes" | "done";
  readonly beats: number;
  /** The beat that has no answer yet. */
  readonly open: number | undefined;
  /** When the next regular one goes. */
  readonly nextAt: number;
  /** When the one without a confirmation goes again. */
  readonly againAt: number | undefined;
  readonly tries: number;
  /** Since when none is confirmed. */
  readonly since: number | undefined;
  readonly silent: boolean;
  readonly refused: boolean;
}

export interface HeartbeatStep {
  readonly heartbeat: Heartbeat;
  readonly send?: { readonly beat: number; readonly end: boolean };
  /** A regular one went out, at which each role looks for its lease. */
  readonly regular: boolean;
  readonly tell: readonly SessionNotice[];
  readonly at?: number;
}

export function newHeartbeat(): Heartbeat {
  return {
    up: false,
    ending: "no",
    beats: 0,
    open: undefined,
    nextAt: 0,
    againAt: undefined,
    tries: 0,
    since: undefined,
    silent: false,
    refused: false,
  };
}

export function heartbeatStep(
  before: Heartbeat,
  event: HeartbeatEvent,
  now: number,
  random: () => number
): HeartbeatStep {
  const tell: SessionNotice[] = [];
  let state = taken(before, event, now, random, tell);
  const isEnd = state.ending !== "no";
  const isRegular = !isEnd && now >= state.nextAt;
  const again = state.againAt !== undefined && now >= state.againAt;
  let send: HeartbeatStep["send"];
  if (state.up && state.ending !== "done" && (isRegular || again)) {
    const tries = state.tries + 1;
    const beat = state.beats + 1;
    send = { beat, end: isEnd };
    state = {
      ...state,
      beats: beat,
      open: beat,
      tries,
      againAt: now + (isEnd ? END_AGAIN_MS : wait(tries, random)),
      since: state.since ?? now,
      nextAt: isRegular ? now + SESSION_HEARTBEAT_MS : state.nextAt,
    };
  }
  const silentAt = isEnd || state.since === undefined ? undefined : state.since + SILENT_MS;
  if (silentAt !== undefined && now >= silentAt && !state.silent) {
    tell.push({ kind: "presence-silent", since: silentAt - SILENT_MS });
    state = { ...state, silent: true };
  }
  const due = [
    ...(state.up && !isEnd ? [state.nextAt] : []),
    ...(state.up && state.ending !== "done" && state.againAt !== undefined ? [state.againAt] : []),
    ...(silentAt !== undefined && !state.silent ? [silentAt] : []),
  ];
  return {
    heartbeat: state,
    ...(send === undefined ? {} : { send }),
    regular: send !== undefined && isRegular,
    tell,
    ...(due.length === 0 ? {} : { at: Math.min(...due) }),
  };
}

function taken(
  state: Heartbeat,
  event: HeartbeatEvent,
  now: number,
  random: () => number,
  tell: SessionNotice[]
): Heartbeat {
  switch (event.kind) {
    case "time":
      return state;
    case "up":
      return { ...state, up: true, open: undefined, againAt: now };
    case "down":
      return { ...state, up: false, open: undefined };
    case "end":
      return state.ending === "no"
        ? { ...state, ending: "yes", open: undefined, againAt: now }
        : state;
    case "answer": {
      if (event.beat !== state.open) return state;
      const { answer } = event;
      if (answer.result === "unavailable") {
        return { ...state, open: undefined, againAt: now + wait(state.tries, random) };
      }
      const quiet = { ...state, open: undefined, againAt: undefined, tries: 0, since: undefined };
      if (state.ending !== "no") return { ...quiet, ending: "done" };
      if (answer.result === "refused") {
        if (!state.refused) tell.push({ kind: "presence-refused", code: answer.code });
        return { ...quiet, since: state.since, refused: true };
      }
      if (state.silent) tell.push({ kind: "presence-answers" });
      return { ...quiet, silent: false, refused: false };
    }
  }
}

/** From 1 to 30 seconds, growing, and drawn so that sessions which failed together do not come back
 *  together. */
function wait(tries: number, random: () => number): number {
  const most = Math.min(AGAIN_FIRST_MS * 2 ** (tries - 1), AGAIN_MAX_MS);
  return Math.floor((most / 2) * (1 + random()));
}
