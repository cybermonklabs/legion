import type {
  CanonicalScope,
  SessionListBase,
  SessionListChange,
  SessionListResult,
} from "@legion/contracts/envoy-native";
import { repeatPause } from "./wait";

const BRAKE_MS = 10 * 60_000;

export interface SessionUnder {
  readonly context_id: string;
  readonly rights: CanonicalScope;
}

type OtherList = Omit<Extract<SessionListResult, { readonly status: "changed" }>, "status">;

export interface HeardList extends OtherList {
  readonly heardAt: number;
  readonly own?: SessionUnder;
}

export interface ListRights {
  readonly own?: SessionUnder;
  readonly list?: {
    readonly at: SessionListBase;
    readonly context_id: string;
    readonly needsSignIn: boolean;
  };
  readonly signingIn?: { readonly at: SessionListBase; readonly since: number };
  readonly stored: ReadonlyMap<string, number>;
  readonly lapsed?: string;
  readonly retry?: { readonly context_id: string; readonly tries: number; readonly until: number };
}

export interface ListSending {
  readonly sentAt: number;
  readonly over?: string;
}

const isSame = (one: SessionListBase, other: SessionListBase): boolean =>
  one.log_id === other.log_id && one.list_seq === other.list_seq;

const pair = (own: string, other: string): string => [own, other].sort().join("/");

export function isForeign({ own, list }: ListRights): boolean {
  return own !== undefined && list !== undefined && list.context_id !== own.context_id;
}

export function holdOtherList(
  state: ListRights,
  { list: { log_id, list_seq }, context_id, own }: HeardList
): ListRights {
  const needsSignIn = context_id !== own?.context_id;
  return { ...state, list: { at: { log_id, list_seq }, context_id, needsSignIn } };
}

export function lapse(state: ListRights): ListRights {
  return state.list === undefined ? state : { ...state, lapsed: state.list.context_id };
}

export function heardChanged(
  before: ListRights,
  over: string | undefined,
  context_id: string,
  now: number,
  random: () => number
): ListRights {
  const { retry, lapsed, ...state } = before;
  const own = state.own?.context_id;
  if (context_id === own) return state;
  if (over === undefined || over === own) return before;
  const tries = (retry?.tries ?? 0) + 1;
  return { ...before, retry: { context_id: over, tries, until: now + repeatPause(tries, random) } };
}

export function holdOwnList(
  { retry, lapsed, ...state }: ListRights,
  { log_id, list_seq }: SessionListBase,
  { sentAt, over, start, saved }: ListSending & Pick<SessionListChange, "start" | "saved">
): ListRights {
  if (state.own === undefined) return state;
  const { context_id } = state.own;
  const stored = new Map([...state.stored].filter(([, since]) => since + BRAKE_MS > sentAt));
  if (over !== undefined && over !== context_id && !start && saved.length === 0)
    stored.set(pair(context_id, over), sentAt);
  return { ...state, stored, list: { at: { log_id, list_seq }, context_id, needsSignIn: false } };
}

export function needsSignIn(state: ListRights, isPassive: boolean): boolean {
  const { list, retry } = state;
  return (
    isForeign(state) &&
    list?.needsSignIn === true &&
    !(isPassive && retry?.context_id === list.context_id)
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

export function pausedUntil({ own, list, stored, lapsed, retry }: ListRights): number {
  if (own === undefined || list === undefined) return -Infinity;
  const last = stored.get(pair(own.context_id, list.context_id)) ?? -Infinity;
  const since = lapsed === list.context_id ? -Infinity : last;
  return Math.max(since + BRAKE_MS, retry?.until ?? -Infinity);
}
