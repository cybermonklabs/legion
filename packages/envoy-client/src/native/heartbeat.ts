import { SESSION_HEARTBEAT_MS } from "@legion/contracts";
import type { SessionNotice } from "./host";

const AGAIN_FIRST_MS = 2_000;
const AGAIN_MAX_MS = 30_000;
const ANSWER_MAX_MS = 10_000;
const END_AGAIN_MS = 250;
const SILENT_MS = 2 * 60_000;

export type HeartbeatEvent =
  | { readonly kind: "up" | "down" | "no-rights" | "time" }
  | { readonly kind: "end" }
  | { readonly kind: "answer"; readonly beat: number; readonly answer: HeartbeatAnswer };

export type HeartbeatAnswer =
  | { readonly result: "stands" | "ended" }
  | { readonly result: "unavailable"; readonly retry_after_ms: number }
  | { readonly result: "refused"; readonly code: string }
  | { readonly result: "unfit"; readonly field: string };

export interface Heartbeat {
  readonly up: boolean;
  readonly ending: "no" | "yes" | "done";
  readonly beats: number;
  readonly open: { readonly beat: number; readonly at: number } | undefined;
  /** The presence that had no answer when the end began. The service can write it after an `end`. */
  readonly last: { readonly beat: number; readonly at: number } | undefined;
  readonly nextAt: number;
  readonly againAt: number | undefined;
  readonly notBefore: number;
  readonly tries: number;
  readonly since: number | undefined;
  readonly silent: boolean;
  readonly refused: boolean;
  readonly unfit: string | undefined;
}

export interface HeartbeatStep {
  readonly heartbeat: Heartbeat;
  readonly send?: { readonly beat: number; readonly end: boolean };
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
    last: undefined,
    nextAt: 0,
    againAt: undefined,
    notBefore: 0,
    tries: 0,
    since: undefined,
    silent: false,
    refused: false,
    unfit: undefined,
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
  const lastBy = state.last === undefined ? undefined : state.last.at + ANSWER_MAX_MS;
  if (lastBy !== undefined && now >= lastBy) state = endAgain(state, now);
  const isEnd = state.ending !== "no";
  const regularAt = Math.max(state.nextAt, state.notBefore);
  const isRegular = !isEnd && now >= regularAt;
  const again = state.againAt !== undefined && now >= state.againAt;
  let send: HeartbeatStep["send"];
  if (state.up && state.ending !== "done" && (isRegular || again)) {
    const tries = state.tries + 1;
    const beat = state.beats + 1;
    send = { beat, end: isEnd };
    state = {
      ...state,
      beats: beat,
      open: { beat, at: now },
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
    ...(state.up && !isEnd ? [Math.max(state.nextAt, state.notBefore)] : []),
    ...(state.up && state.ending !== "done" && state.againAt !== undefined ? [state.againAt] : []),
    ...(silentAt !== undefined && !state.silent ? [silentAt] : []),
    ...(state.last === undefined ? [] : [state.last.at + ANSWER_MAX_MS]),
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
      return { ...state, up: true, open: undefined, againAt: now, notBefore: 0 };
    case "down":
      return { ...state, up: false, open: undefined, since: state.since ?? now };
    case "no-rights":
      return { ...state, up: false, open: undefined, since: undefined };
    case "end":
      return state.ending === "no"
        ? { ...state, ending: "yes", open: undefined, last: state.open, againAt: now }
        : state;
    case "answer": {
      const { open, last } = state;
      if (event.beat === last?.beat) return endAgain(state, now);
      if (event.beat !== open?.beat) return state;
      const { answer } = event;
      if (answer.result === "unavailable") {
        if (state.ending !== "no" || now >= open.at + ANSWER_MAX_MS) return state;
        const named = Math.min(answer.retry_after_ms, AGAIN_MAX_MS);
        const pause = Math.max(wait(state.tries, random), named);
        return { ...state, open: undefined, againAt: now + pause, notBefore: now + named };
      }
      const quiet = {
        ...state,
        open: undefined,
        againAt: undefined,
        tries: 0,
        since: undefined,
        unfit: undefined,
      };
      if (state.ending !== "no") {
        return answer.result === "ended" && last !== undefined
          ? quiet
          : { ...quiet, ending: "done", last: undefined };
      }
      if (answer.result === "unfit") {
        const { field } = answer;
        if (field !== state.unfit) tell.push({ kind: "presence-unfit", field });
        return { ...quiet, since: state.since, unfit: field };
      }
      if (answer.result === "refused") {
        if (!state.refused) tell.push({ kind: "presence-refused", code: answer.code });
        return { ...quiet, since: state.since, refused: true };
      }
      if (state.silent) tell.push({ kind: "presence-answers" });
      return { ...quiet, silent: false, refused: false };
    }
  }
}

function endAgain(state: Heartbeat, now: number): Heartbeat {
  return { ...state, open: undefined, last: undefined, againAt: now };
}

function wait(tries: number, random: () => number): number {
  const most = Math.min(AGAIN_FIRST_MS * 2 ** (tries - 1), AGAIN_MAX_MS);
  return Math.floor((most / 2) * (1 + random()));
}
