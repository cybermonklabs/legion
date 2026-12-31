import type { KeptWrite } from "../writes/write-storage";
import { defineWriteKind } from "../writes/write-store";
import {
  UNSUBSCRIBE_NOT_TAKEN,
  UNSUBSCRIBE_RETRY_WORDS,
  unsubscribeNameOfEarlierWrite,
} from "./unsubscribe-words";

const EARLIER_PATH = /^\/api\/v1(\/(?:artifacts|issues)\/([^/]+)\/subscribers\/[^/]+)$/u;

export function subscribersOf(id: string): string {
  return `subscribers:${id}`;
}

function adoptEarlierWrite(kept: KeptWrite): KeptWrite | undefined {
  if (kept.request?.method !== "DELETE") return undefined;
  const [, subscriber, owner] = EARLIER_PATH.exec(kept.request.path) ?? [];
  if (subscriber === undefined || owner === undefined) return undefined;
  return {
    ...kept,
    carried: null,
    keyed: true,
    kind: "unsubscribe",
    label: unsubscribeNameOfEarlierWrite(kept.label),
    request: { method: "DELETE", path: `/api/v2${subscriber}` },
    subject: subscribersOf(decodeURIComponent(owner)),
    ...(kept.sent ? { unseen: "elsewhere" } : {}),
  };
}

export const unsubscribeWrite = {
  detail: () => null,
  kind: defineWriteKind<null>({
    adopts: adoptEarlierWrite,
    alreadyDone: () => false,
    kept: (value): value is null => value === null,
    name: "unsubscribe",
    refusalNote: UNSUBSCRIBE_NOT_TAKEN,
    retryWords: UNSUBSCRIBE_RETRY_WORDS,
  }),
} as const;
