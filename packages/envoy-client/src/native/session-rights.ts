import type { CanonicalScope, SessionListBase } from "@legion/contracts/envoy-native";
import type { Follows } from "./follows";
import { readyChanges } from "./session-changes";

const BRAKE_MS = 10 * 60_000;

/** The context and the rights of the connection under which the session's calls go out. */
export interface SessionUnder {
  readonly context_id: string;
  readonly rights: CanonicalScope;
}

/**
 * Under which rights the library sends, and under which the list stands that it holds.
 * `needsSignIn`: the list came from elsewhere with other rights, and no token has been asked for since.
 * `isStated`: a list of ours over this one is out, so its repeats wait for nothing.
 * `sent`: when the last list went out for each two contexts.
 */
export interface ListRights {
  readonly own?: SessionUnder;
  readonly list?: {
    readonly at: SessionListBase;
    readonly context_id: string;
    readonly needsSignIn: boolean;
    readonly isStated: boolean;
  };
  readonly signingIn?: { readonly at: SessionListBase; readonly since: number };
  readonly sent: ReadonlyMap<string, number>;
}

const isSame = (one: SessionListBase, other: SessionListBase): boolean =>
  one.log_id === other.log_id && one.list_seq === other.list_seq;

const pair = (own: string, other: string): string => [own, other].sort().join("/");

export function isForeign({ own, list }: ListRights): boolean {
  return own !== undefined && list !== undefined && list.context_id !== own.context_id;
}

export function takeOtherList(
  state: ListRights,
  at: SessionListBase,
  context_id: string
): ListRights {
  if (state.list !== undefined && isSame(state.list.at, at)) return state;
  const needsSignIn = context_id !== state.own?.context_id;
  return { ...state, list: { at, context_id, needsSignIn, isStated: false } };
}

export function takeOwnList(state: ListRights, at: SessionListBase): ListRights {
  if (state.own === undefined) return state;
  const { context_id } = state.own;
  return { ...state, list: { at, context_id, needsSignIn: false, isStated: false } };
}

export function needsSignIn(state: ListRights): boolean {
  return isForeign(state) && state.list?.needsSignIn === true;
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

/** When a list that carries nothing may go out over one with other rights, if it has to wait. */
export function listBrakeAt(state: Follows, now: number): number | undefined {
  const { own, list, sent } = state.under;
  if (
    own === undefined ||
    list === undefined ||
    list.context_id === own.context_id ||
    list.isStated ||
    state.due !== undefined ||
    state.saved.size > 0 ||
    readyChanges(state, now).length > 0
  )
    return undefined;
  const at = sent.get(pair(own.context_id, list.context_id));
  return at === undefined ? undefined : at + BRAKE_MS;
}

export function stateList(state: ListRights, now: number): ListRights {
  const { own, list } = state;
  if (own === undefined || list === undefined || !isForeign(state)) return state;
  const sent = new Map([...state.sent].filter(([, at]) => at + BRAKE_MS > now));
  sent.set(pair(own.context_id, list.context_id), now);
  return { ...state, sent, list: { ...list, isStated: true } };
}
