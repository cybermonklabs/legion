import type {
  CanonicalScope,
  SessionListBase,
  SessionListChange,
  SessionListResult,
} from "@legion/contracts/envoy-native";
import { type ChangeQueue, readyChanges } from "./session-changes";
import { type Pace, sent } from "./session-waits";

const BRAKE_MS = 10 * 60_000;

/** The context and the rights of the connection under which the session's calls go out. */
export interface SessionUnder {
  readonly context_id: string;
  readonly rights: CanonicalScope;
}

/**
 * Under which rights the library sends, and under which the list stands that it holds.
 * `needsSignIn`: the list came from elsewhere with other rights, and no token has been asked for since.
 * `stored`: when the last list of ours that carried nothing but rights and was stored went out, for each two contexts.
 * `retry`: a list of ours over `context_id` heard `changed`, and none was stored since.
 */
export interface ListRights {
  readonly own?: SessionUnder;
  readonly list?: {
    readonly at: SessionListBase;
    readonly context_id: string;
    readonly needsSignIn: boolean;
  };
  readonly signingIn?: { readonly at: SessionListBase; readonly since: number };
  readonly stored: ReadonlyMap<string, number>;
  readonly retry?: { readonly context_id: string; readonly pace: Pace };
}

/** When a list of ours went out, and the context of the list that it went out over. */
export interface ListSending {
  readonly sentAt: number;
  readonly over?: string;
}

interface OwedList extends ChangeQueue {
  readonly under: ListRights;
  readonly due?: string;
}

type OtherList = Extract<SessionListResult, { readonly status: "changed" }>;

const isSame = (one: SessionListBase, other: SessionListBase): boolean =>
  one.log_id === other.log_id && one.list_seq === other.list_seq;

const pair = (own: string, other: string): string => [own, other].sort().join("/");

export function isForeign({ own, list }: ListRights): boolean {
  return own !== undefined && list !== undefined && list.context_id !== own.context_id;
}

/** Takes in the list of a `changed` that answers a call over a list with the rights `over`. */
export function takeOtherList(
  state: ListRights,
  { list: { log_id, list_seq }, context_id }: OtherList,
  over: string | undefined,
  now: number,
  random: () => number
): ListRights {
  const at = { log_id, list_seq };
  if (state.list !== undefined && isSame(state.list.at, at)) return state;
  const { retry, ...known } = state;
  const own = state.own?.context_id;
  const next = { ...known, list: { at, context_id, needsSignIn: context_id !== own } };
  if (context_id === own) return next;
  if (over === undefined || over === own) return retry === undefined ? next : { ...next, retry };
  const pace = sent(retry?.pace ?? {}, 0, now, random);
  return { ...next, retry: { context_id: over, pace } };
}

export function takeOwnList(
  { retry, ...state }: ListRights,
  at: SessionListBase,
  { sentAt, over, start, saved }: ListSending & Pick<SessionListChange, "start" | "saved">
): ListRights {
  if (state.own === undefined) return state;
  const { context_id } = state.own;
  const stored = new Map([...state.stored].filter(([, since]) => since + BRAKE_MS > sentAt));
  if (over !== undefined && over !== context_id && !start && saved.length === 0)
    stored.set(pair(context_id, over), sentAt);
  return { ...state, stored, list: { at, context_id, needsSignIn: false } };
}

function isPassive(state: OwedList, now: number): boolean {
  return (
    isForeign(state.under) &&
    state.due === undefined &&
    state.saved.size === 0 &&
    readyChanges(state, now).length === 0
  );
}

/** A passive list that goes again keeps its token while the other rights stay the same. */
export function needsSignIn(state: OwedList, now: number): boolean {
  const { list, retry } = state.under;
  return (
    isForeign(state.under) &&
    list?.needsSignIn === true &&
    (retry?.context_id !== list.context_id || !isPassive(state, now))
  );
}

export function askSignIn(state: ListRights, now: number): ListRights {
  return state.list === undefined
    ? state
    : { ...state, signingIn: { at: state.list.at, since: now } };
}

export function signedIn({ signingIn, ...state }: ListRights): ListRights {
  if (signingIn === undefined || state.list === undefined || !isSame(state.list.at, signingIn.at))
    return state;
  return { ...state, list: { ...state.list, needsSignIn: false } };
}

/** From when on a passive list may go out: after its pause for these two rights, and after the one of its last `changed`. */
export function listBrakeAt(state: OwedList, now: number): number {
  const { own, list, stored, retry } = state.under;
  if (own === undefined || list === undefined || !isPassive(state, now)) return -Infinity;
  const since = stored.get(pair(own.context_id, list.context_id)) ?? -Infinity;
  return Math.max(since + BRAKE_MS, retry?.pace.wait?.until ?? -Infinity);
}
