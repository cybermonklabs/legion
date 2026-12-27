import { isSubscriberNotFound } from "../../api/client";
import type { KeptState, KeptWrite } from "../writes/write-storage";
import { defineWriteKind } from "../writes/write-store";
import {
  UNSUBSCRIBE_AGAIN_NOTE,
  UNSUBSCRIBE_NOT_TAKEN,
  unsubscribeNameOfEarlierWrite,
} from "./unsubscribe-words";

const EARLIER_PATH = /^\/api\/v1(\/(?:artifacts|issues)\/[^/]+\/subscribers\/[^/]+)$/u;

function stateOfEarlierWrite(state: KeptState): KeptState {
  if (state.status !== "refused" || state.refusal.kind !== "api") return state;
  if (state.refusal.code !== "EARLIER_PAGE_REFUSED") return state;
  return { ...state, refusal: { ...state.refusal, message: UNSUBSCRIBE_NOT_TAKEN } };
}

function adoptEarlierWrite(kept: KeptWrite): KeptWrite | undefined {
  if (kept.request?.method !== "DELETE") return undefined;
  const subscriber = EARLIER_PATH.exec(kept.request.path)?.[1];
  if (subscriber === undefined) return undefined;
  return {
    ...kept,
    keyed: true,
    kind: "unsubscribe",
    label: unsubscribeNameOfEarlierWrite(kept.label),
    request: { method: "DELETE", path: `/api/v2${subscriber}`, underKey: true },
    state: stateOfEarlierWrite(kept.state),
  };
}

/** What each place that sends an unsubscribe gives `useKeyedWrite`, beside its own request. */
export const unsubscribeWrite = {
  detail: () => null,
  kind: defineWriteKind<null>({
    adopts: adoptEarlierWrite,
    kept: (value): value is null => value === null,
    mayHaveLanded: isSubscriberNotFound,
    name: "unsubscribe",
    retryAnewNote: UNSUBSCRIBE_AGAIN_NOTE,
  }),
  target: () => undefined,
} as const;
