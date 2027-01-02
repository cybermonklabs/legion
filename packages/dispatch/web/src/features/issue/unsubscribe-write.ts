import { defineWriteKind, plainWrite } from "../writes/write-kind";
import type { KeptWrite } from "../writes/write-storage";
import {
  UNSUBSCRIBE_NOT_TAKEN,
  UNSUBSCRIBE_RETRY_WORDS,
  unsubscribeNameOfEarlierWrite,
} from "./unsubscribe-words";

const PATH = /^\/api\/v2\/(?:artifacts|issues)\/([^/]+)\/subscribers\/[^/]+$/u;

export function subscribersOf(id: string): string {
  return `subscribers:${id}`;
}

function adoptEarlierWrite(kept: KeptWrite): KeptWrite | undefined {
  if (kept.kind !== plainWrite.name || kept.request?.method !== "DELETE") return undefined;
  const [, owner] = PATH.exec(kept.request.path) ?? [];
  if (owner === undefined) return undefined;
  return {
    ...kept,
    kind: "unsubscribe",
    label: unsubscribeNameOfEarlierWrite(kept.label),
    subject: subscribersOf(decodeURIComponent(owner)),
  };
}

export const unsubscribeWrite = {
  detail: () => null,
  kind: defineWriteKind<null>({
    adopts: adoptEarlierWrite,
    kept: (value): value is null => value === null,
    name: "unsubscribe",
    refusalNote: UNSUBSCRIBE_NOT_TAKEN,
    retryWords: UNSUBSCRIBE_RETRY_WORDS,
  }),
} as const;
