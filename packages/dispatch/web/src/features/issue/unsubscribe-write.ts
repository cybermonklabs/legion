import { isSubscriberNotFound } from "../../api/client";
import type { KeptWrite } from "../writes/write-storage";
import { defineWriteKind } from "../writes/write-store";
import {
  UNSUBSCRIBE_NOT_TAKEN,
  UNSUBSCRIBE_RETRY_WORDS,
  unsubscribeNameOfEarlierWrite,
} from "./unsubscribe-words";

const EARLIER_PATH = /^\/api\/v1(\/(?:artifacts|issues)\/[^/]+\/subscribers\/[^/]+)$/u;

function adoptEarlierWrite(kept: KeptWrite): KeptWrite | undefined {
  if (kept.request?.method !== "DELETE") return undefined;
  const subscriber = EARLIER_PATH.exec(kept.request.path)?.[1];
  if (subscriber === undefined) return undefined;
  return {
    ...kept,
    carried: null,
    keyed: true,
    kind: "unsubscribe",
    label: unsubscribeNameOfEarlierWrite(kept.label),
    request: { method: "DELETE", path: `/api/v2${subscriber}`, underKey: true },
    ...(kept.sent ? { unseen: "elsewhere" } : {}),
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
    refusalNote: UNSUBSCRIBE_NOT_TAKEN,
    retryWords: UNSUBSCRIBE_RETRY_WORDS,
  }),
  target: () => undefined,
} as const;
