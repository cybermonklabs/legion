import type { InboxRow } from "@legion/contracts";
import type { QueryClient, QueryKey } from "@tanstack/react-query";
import { readState } from "../../api/page-error";
import { inboxKey } from "../../api/queries";
import { ASK_APPROVAL_WORDS } from "../ask-body/ask-body-words";
import { approvalDocuments } from "../doc/approval-documents";
import {
  isVersionText,
  keptScope,
  namesNewer,
  newestTextRefused,
  type ReviewScope,
  scopeDrawn,
  storedAsPlain,
} from "../doc/review-write";
import { defineWriteKind, plainWrite } from "../writes/write-kind";
import { stillSendingText } from "../writes/write-words";

export const APPROVAL_REQUEST_WORDS = Object.freeze({
  approve: "Approve",
  approved: "Approved",
  approving: "Approving…",
  awaiting: "Awaiting approval",
  await_you: "await you",
  awaits_you: "awaits you",
  documents: "Documents of this request",
  edited:
    "Nothing was approved: a document of this request changed after it was drawn here. Read the versions it names now, then approve again.",
  edited_next:
    "A document of this request changed after it was drawn here. Read the versions it names now, then approve again.",
  failed: "Could not send your approval.",
  late: stillSendingText("approval", "recorded"),
  made: ASK_APPROVAL_WORDS.approval_done,
  newer:
    "This request is for a newer version than the text shown here, which could not be refreshed. You can approve it once the text refreshes.",
  newer_loading:
    "This request is for a newer version than the text shown here. That version is loading now, and you can approve it once it is shown here.",
  newer_unshown:
    "This request is for a newer version than the text you approved. Open the request in your Inbox to read that version.",
  text_failed:
    "The text of this request could not be loaded. You can approve it once it is shown here.",
  text_loading:
    "The text of this request is still loading. You can approve it once it is shown here.",
  unreadable: "This document can no longer be read. You can approve it once it can be read again.",
  unreadable_other:
    "A document of this request can no longer be read. You can approve the request once it can be read again.",
  what: ASK_APPROVAL_WORDS.approval,
} as const);

const APPROVAL_SUBJECT = "approval:";

export function approvalSubject(askId: string): string {
  return `${APPROVAL_SUBJECT}${askId}`;
}

function asRequestedNow(client: QueryClient, subject: string, kept: ReviewScope): ReviewScope {
  const askId = subject.slice(APPROVAL_SUBJECT.length);
  const newestFirst = client
    .getQueryCache()
    .findAll({ queryKey: inboxKey })
    .sort((left, right) => right.state.dataUpdatedAt - left.state.dataUpdatedAt);
  const rows = newestFirst.flatMap(
    ({ queryKey }) => client.getQueryData<InboxRow[]>(queryKey) ?? []
  );
  const documents = approvalDocuments(rows.find(({ id }) => id === askId)?.approval);
  const lead = documents.find(({ artifact_id }) => artifact_id === kept.requested?.artifactId);
  if (lead === undefined) return kept;
  return {
    ...kept,
    others: [
      ...kept.others,
      ...documents
        .filter((document) => document !== lead)
        .map(({ artifact_id }) => ["artifact", artifact_id]),
    ],
    requested: { artifactId: lead.artifact_id, version: lead.version },
  };
}

function namesNewerThanShown(
  { others, requested: approved }: ReviewScope,
  requested: NonNullable<ReviewScope["requested"]>
): boolean {
  const text = others.find(
    (queryKey) => isVersionText(queryKey) && queryKey[1] === requested.artifactId
  );
  const shown = text === undefined ? approved?.version : Number(text[3]);
  return shown !== undefined && requested.version > shown;
}

function retryHeldBecause(
  client: QueryClient,
  kept: ReviewScope,
  subject: string,
  stopped: boolean
): keyof typeof APPROVAL_REQUEST_WORDS | null {
  const { others, read, requested } = asRequestedNow(client, subject, kept);
  const drawn = scopeDrawn(client, subject);
  const kindOf = (queryKey: QueryKey) => readState(client, queryKey).kind;
  const texts = others.filter(isVersionText);
  if (
    [read, ...texts].some((queryKey) => kindOf(queryKey) === "refused") ||
    newestTextRefused(client, String(read[1]))
  ) {
    return "unreadable";
  }
  if (
    others.some(
      (queryKey) => kindOf(queryKey) === "refused" || newestTextRefused(client, String(queryKey[1]))
    )
  ) {
    return "unreadable_other";
  }
  if (requested !== null && namesNewerThanShown(kept, requested)) {
    if (!drawn || !namesNewer(client, requested)) return "newer_unshown";
    return kindOf(read) === "old" ? "newer" : "newer_loading";
  }
  if (!stopped || !drawn) return null;
  const missing = texts.filter((queryKey) => client.getQueryData(queryKey) === undefined);
  if (missing.length === 0) return null;
  return missing.some((queryKey) => kindOf(queryKey) === "failed") ? "text_failed" : "text_loading";
}

export const requestApprovalWrite = defineWriteKind<ReviewScope>({
  adopts: (kept) => {
    const { detail, kind, reviewScope, subject } = kept;
    return kind === plainWrite.name &&
      detail === null &&
      subject?.startsWith(APPROVAL_SUBJECT) === true &&
      keptScope(reviewScope)
      ? { ...kept, detail: reviewScope, kind: "request-approval" }
      : undefined;
  },
  kept: keptScope,
  name: "request-approval",
  retryRefusal: (client, { detail, status, subject = "" }) => {
    const held = retryHeldBecause(client, detail, subject, status === "refused");
    return held === null ? null : APPROVAL_REQUEST_WORDS[held];
  },
  storedAs: storedAsPlain,
});
