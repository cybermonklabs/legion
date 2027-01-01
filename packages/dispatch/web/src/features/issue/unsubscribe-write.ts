import { unsubscribeArtifactRequest, unsubscribeIssueRequest } from "../../api/client";
import type { KeptWrite } from "../writes/write-storage";
import { defineWriteKind } from "../writes/write-store";
import {
  UNSUBSCRIBE_NOT_TAKEN,
  UNSUBSCRIBE_RETRY_WORDS,
  unsubscribeNameOfEarlierWrite,
} from "./unsubscribe-words";

const EARLIER_PATH = /^\/api\/v1\/(artifacts|issues)\/([^/]+)\/subscribers\/([^/]+)$/u;

export function subscribersOf(id: string): string {
  return `subscribers:${id}`;
}

function adoptEarlierWrite(kept: KeptWrite): KeptWrite | undefined {
  if (kept.request?.method !== "DELETE") return undefined;
  const [, owners, ...sent] = EARLIER_PATH.exec(kept.request.path) ?? [];
  const [owner, session] = sent.map(decodeURIComponent);
  if (owner === undefined || session === undefined) return undefined;
  const requestOf = owners === "issues" ? unsubscribeIssueRequest : unsubscribeArtifactRequest;
  return {
    ...kept,
    carried: null,
    keyed: true,
    kind: "unsubscribe",
    label: unsubscribeNameOfEarlierWrite(kept.label),
    request: requestOf(owner, session),
    subject: subscribersOf(owner),
    ...(kept.sent ? { unseen: "elsewhere" } : {}),
  };
}

export const unsubscribeKind = defineWriteKind<null>({
  adopts: adoptEarlierWrite,
  kept: (value): value is null => value === null,
  name: "unsubscribe",
  refusalNote: UNSUBSCRIBE_NOT_TAKEN,
  retryWords: UNSUBSCRIBE_RETRY_WORDS,
});

export const unsubscribeWrite = {
  detail: () => null,
  kind: unsubscribeKind,
} as const;
