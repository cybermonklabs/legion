import { isSubscriberNotFound } from "../../api/client";
import { shape } from "../writes/tab-storage";
import type { KeptWrite } from "../writes/write-storage";
import { defineWriteKind } from "../writes/write-store";
import {
  UNSUBSCRIBE_AGAIN_NOTE,
  UNSUBSCRIBE_NOT_TAKEN,
  unsubscribeNameOfEarlierWrite,
} from "./unsubscribe-words";

const EARLIER_PATH = /^\/api\/v1(\/(?:artifacts|issues)\/[^/]+\/subscribers\/[^/]+)$/u;

/** A press that a page of an earlier build sent, on a route that takes no key: whatever Dispatch
 *  answers its repeats, that first send may have been saved. */
interface SentWithoutKey {
  readonly sentWithoutKey: true;
}

function adoptEarlierWrite(kept: KeptWrite): KeptWrite | undefined {
  if (kept.request?.method !== "DELETE") return undefined;
  const subscriber = EARLIER_PATH.exec(kept.request.path)?.[1];
  if (subscriber === undefined) return undefined;
  return {
    ...kept,
    carried: null,
    detail: kept.sent ? ({ sentWithoutKey: true } satisfies SentWithoutKey) : null,
    keyed: true,
    kind: "unsubscribe",
    label: unsubscribeNameOfEarlierWrite(kept.label),
    request: { method: "DELETE", path: `/api/v2${subscriber}`, underKey: true },
  };
}

/** What each place that sends an unsubscribe gives `useKeyedWrite`, beside its own request. */
export const unsubscribeWrite = {
  detail: () => null,
  kind: defineWriteKind<SentWithoutKey | null>({
    adopts: adoptEarlierWrite,
    kept: shape.nullable(shape.record({ sentWithoutKey: shape.oneOf(true) })),
    mayBeSavedAlready: (press) => press !== null,
    mayHaveLanded: isSubscriberNotFound,
    name: "unsubscribe",
    refusalNote: UNSUBSCRIBE_NOT_TAKEN,
    retryAnewNote: UNSUBSCRIBE_AGAIN_NOTE,
  }),
  target: () => undefined,
} as const;
