import { SESSION_HEARTBEAT_MS } from "@legion/contracts";
import type { HeartbeatMail } from "@legion/contracts/envoy-native";
import type { SessionNotice } from "./host";
import { NAMED_MIN_MS } from "./wait";

const AGAIN_FIRST_MS = 2_000;
const AGAIN_MAX_MS = 30_000;
const ANSWER_MAX_MS = 10_000;
const END_AGAIN_MS = 250;
const SILENT_MS = 2 * 60_000;

const STANDS = { silent: false, refused: false, unfit: undefined } as const;

export type HeartbeatEvent =
  | { readonly kind: "up" | "down" | "no-rights" | "time" }
  | { readonly kind: "end"; readonly hurriesUntil?: number | undefined }
  | { readonly kind: "beat-by"; readonly at: number }
  | { readonly kind: "answer"; readonly beat: number; readonly answer: HeartbeatAnswer };

export type HeartbeatAnswer =
  | { readonly result: "stands" | "ended"; readonly mail?: HeartbeatMail }
  | { readonly result: "unavailable"; readonly retry_after_ms: number }
  | { readonly result: "refused"; readonly code: string }
  | { readonly result: "unfit"; readonly field: string };

interface Sent {
  readonly beat: number;
  readonly at: number;
}

export interface Heartbeat {
  readonly up: boolean;
  readonly ending: "no" | "yes" | "done";
  readonly beats: number;
  readonly open: Sent | undefined;
  readonly presences: readonly Sent[];
  readonly endsFrom: number;
  readonly hurriesUntil: number;
  readonly nextAt: number;
  readonly againAt: number | undefined;
  readonly mailAt?: number | undefined;
  readonly notBefore: number;
  readonly tries: number;
  readonly since: number | undefined;
  readonly silent: boolean;
  readonly unpushedReadAt: number;
  readonly refused: boolean;
  readonly unfit: string | undefined;
  readonly refusedBeat: number;
}

export interface HeartbeatStep {
  readonly heartbeat: Heartbeat;
  readonly send?: { readonly beat: number; readonly end: boolean };
  readonly regular: boolean;
  readonly readRoleMail: boolean;
  readonly tell: readonly SessionNotice[];
  readonly at?: number;
}

export function newHeartbeat(): Heartbeat {
  return {
    up: false,
    ending: "no",
    beats: 0,
    open: undefined,
    presences: [],
    endsFrom: 0,
    hurriesUntil: 0,
    nextAt: 0,
    againAt: undefined,
    notBefore: 0,
    tries: 0,
    since: undefined,
    silent: false,
    unpushedReadAt: 0,
    refused: false,
    unfit: undefined,
    refusedBeat: 0,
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
  state = settled(
    state,
    state.presences.filter(({ at }) => now < at + ANSWER_MAX_MS),
    now
  );
  const isEnd = state.ending !== "no";
  const hurries = isEnd && now < state.hurriesUntil;
  const again = state.againAt !== undefined && now >= state.againAt;
  const regularAt = Math.max(state.nextAt, state.notBefore) - (again ? AGAIN_FIRST_MS : 0);
  const isRegular = !isEnd && now >= regularAt;
  const mailDue =
    !isEnd && state.mailAt !== undefined && now >= Math.max(state.mailAt, state.notBefore);
  let send: HeartbeatStep["send"];
  if (state.up && state.ending !== "done" && (isRegular || again || mailDue)) {
    const tries = hurries ? 0 : state.tries + 1;
    const beat = state.beats + 1;
    send = { beat, end: isEnd };
    state = {
      ...state,
      beats: beat,
      open: { beat, at: now },
      presences: isEnd ? state.presences : [...state.presences, { beat, at: now }],
      tries,
      againAt: hurries ? now + END_AGAIN_MS : Math.max(now + wait(tries, random), state.notBefore),
      mailAt: undefined,
      since: state.since ?? now,
      nextAt: isRegular ? now + SESSION_HEARTBEAT_MS : state.nextAt,
    };
  }
  const silentAt = isEnd || state.since === undefined ? undefined : state.since + SILENT_MS;
  if (silentAt !== undefined && now >= silentAt && !state.silent) {
    tell.push({ kind: "presence-silent", since: silentAt - SILENT_MS });
    state = { ...state, silent: true };
  }
  const isUnpushed = state.up && standsNone(state);
  const readRoleMail = isUnpushed && now >= state.unpushedReadAt;
  if (readRoleMail) state = { ...state, unpushedReadAt: now + SESSION_HEARTBEAT_MS };
  const due = [
    ...(state.up && !isEnd ? [Math.max(state.nextAt, state.notBefore)] : []),
    ...(state.up && state.ending !== "done" && state.againAt !== undefined ? [state.againAt] : []),
    ...(state.up && !isEnd && state.mailAt !== undefined
      ? [Math.max(state.mailAt, state.notBefore)]
      : []),
    ...(silentAt !== undefined && !state.silent ? [silentAt] : []),
    ...(isUnpushed ? [state.unpushedReadAt] : []),
    ...(isEnd ? state.presences.map(({ at }) => at + ANSWER_MAX_MS) : []),
  ];
  return {
    heartbeat: state,
    ...(send === undefined ? {} : { send }),
    regular: send !== undefined && isRegular,
    readRoleMail,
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
    case "beat-by":
      return state.ending === "no" ? { ...state, mailAt: event.at } : state;
    case "up":
      return { ...state, up: true, open: undefined, againAt: now };
    case "down":
      return { ...state, up: false, open: undefined, since: state.since ?? now };
    case "no-rights":
      return { ...state, up: false, open: undefined, since: undefined };
    case "end": {
      const { hurriesUntil = Infinity } = event;
      return state.ending === "yes"
        ? { ...state, hurriesUntil }
        : {
            ...state,
            ending: "yes",
            hurriesUntil,
            open: undefined,
            endsFrom: state.beats + 1,
            againAt: now,
          };
    }
    case "answer": {
      const { answer, beat } = event;
      const presences = state.presences.filter((sent) => sent.beat !== beat);
      if (state.ending !== "no") {
        if (beat < state.endsFrom) return settled(state, presences, now);
        if (answer.result === "unavailable") return state;
        const isLastWord = answer.result !== "ended" || presences.length === 0;
        return { ...state, againAt: undefined, ending: isLastWord ? "done" : state.ending };
      }
      const { open, since } = state;
      const isRefused = answer.result === "refused" || answer.result === "unfit";
      const refusedBeat = Math.max(state.refusedBeat, isRefused ? beat : 0);
      if (beat !== open?.beat) {
        const sent = state.presences.find((one) => one.beat === beat);
        const isInTime = sent !== undefined && now < sent.at + ANSWER_MAX_MS;
        if (isInTime && answer.result === "unavailable")
          return { ...named(state, answer.retry_after_ms, now), presences };
        const isNewest = since !== undefined && beat > refusedBeat;
        const stands = isInTime && isNewest && answer.result === "stands";
        if (!stands) return { ...state, presences, refusedBeat };
        if (state.silent) tell.push({ kind: "presence-answers" });
        return { ...state, presences, since: open?.at, ...STANDS };
      }
      if (answer.result === "unavailable") {
        if (now >= open.at + ANSWER_MAX_MS) return state;
        const againAt = now + wait(state.tries, random);
        const next = named({ ...state, againAt }, answer.retry_after_ms, now);
        return { ...next, open: undefined, presences };
      }
      const quiet = {
        ...state,
        open: undefined,
        presences,
        againAt: undefined,
        tries: 0,
        since: undefined,
        unfit: undefined,
        refusedBeat,
      };
      if (answer.result === "unfit") {
        const { field } = answer;
        if (field !== state.unfit) tell.push({ kind: "presence-unfit", field });
        return { ...quiet, unfit: field };
      }
      if (answer.result === "refused") {
        if (!state.refused) tell.push({ kind: "presence-refused", code: answer.code });
        return { ...quiet, refused: true };
      }
      if (state.silent) tell.push({ kind: "presence-answers" });
      return { ...quiet, ...STANDS };
    }
  }
}

function standsNone({ silent, refused, unfit }: Heartbeat): boolean {
  return silent || refused || unfit !== undefined;
}

function settled(state: Heartbeat, presences: readonly Sent[], now: number): Heartbeat {
  const isEndDue = state.ending === "yes" && presences.length < state.presences.length;
  const againAt = Math.max(now, (state.open?.at ?? -Infinity) + END_AGAIN_MS);
  return {
    ...state,
    presences,
    ...(isEndDue ? { endsFrom: state.beats + 1, againAt } : {}),
  };
}

export function isAwaited(state: Heartbeat, beat: number): boolean {
  if (state.ending === "done") return false;
  if (state.ending === "yes" && beat >= state.endsFrom) return true;
  return beat === state.open?.beat || state.presences.some((sent) => sent.beat === beat);
}

function named(state: Heartbeat, ms: number, now: number): Heartbeat {
  const until = now + Math.min(Math.max(ms, NAMED_MIN_MS), AGAIN_MAX_MS);
  const notBefore = Math.max(state.notBefore, until);
  const { againAt } = state;
  return {
    ...state,
    notBefore,
    ...(againAt === undefined ? {} : { againAt: Math.max(againAt, notBefore) }),
  };
}

function wait(tries: number, random: () => number): number {
  const most = Math.min(AGAIN_FIRST_MS * 2 ** (tries - 1), AGAIN_MAX_MS);
  return Math.floor((most / 2) * (1 + random()));
}
