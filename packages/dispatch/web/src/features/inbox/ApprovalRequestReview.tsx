import { hashKey, type QueryClient, useQueries, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useRef, useState } from "react";

import { ApiError, answerAskRequest, isSpecFormRefusal, type WriteMethod } from "../../api/client";
import type { Artifact, Ask, AskApproval, AskApprovalDocument, InboxRow } from "../../api/types";
import { heldPress } from "../../components/held-press";
import { approvalPillClassName } from "../../components/Pill";
import { QueryError } from "../../components/QueryError";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { primaryButtonDisabled, successText, textMutedOnCanvas } from "../../theme/classes";
import {
  dangerText,
  primaryButtonBg,
  primaryButtonEnabledHoverBg,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import {
  approvalDocuments,
  approvalRefusalRead,
  type FormRefusalPress,
  keptOfVersions,
  pressOfKeptRetry,
  pressOn,
  requestRefusalKey,
  setFormRefusal,
  settlePress,
  showFormRefusal,
  showKeptRefusal,
  useFormRefusal,
  useRefusalSurface,
} from "../doc/form-refusals";
import { reviewReadKeys } from "../doc/review-reads";
import { KeptWriteNotice } from "../writes/KeptWriteNotice";
import {
  endedWithoutVerdict,
  retryCanHelp,
  type WriteFailure,
  writeFailure,
} from "../writes/keyed-write";
import { LateStatus } from "../writes/LateStatus";
import { type KeptEnding, keptNote } from "../writes/useKeyedWrite";
import { useWrites } from "../writes/write-store";
import { stillSendingText } from "../writes/write-words";
import { answerAskInput } from "./answer-ask";
import type { AskPress } from "./ask-writes";
import { AskAnswerWritesContext, useOutstandingAnswerWrite } from "./outstanding-answers";
import { ownerReadKeys } from "./owner-reads";
import { artifactQueryOptions } from "./PaneDocument";
import { formRefusalVersionsOf } from "./useAskAnswerForm";

const APPROVAL_REQUEST_WORDS = Object.freeze({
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
  made: "recorded",
  what: "your approval",
} as const);

interface RequestDocument {
  readonly document: AskApprovalDocument;
  readonly state: "pending" | "failed" | "approved" | "awaiting";
}

export function useRequestDocuments(
  approval: AskApproval | undefined,
  enabled: boolean
): readonly RequestDocument[] {
  const documents = approvalDocuments(approval);
  const reads = useQueries({
    queries: documents.map((document) => ({
      ...artifactQueryOptions(document.artifact_id),
      enabled,
    })),
  });
  return documents.map((document, index): RequestDocument => {
    const read = reads[index];
    if (read?.isError) return { document, state: "failed" };
    if (read?.data === undefined) return { document, state: "pending" };
    const approval = read.data.approval;
    return {
      document,
      state:
        approval?.state === "approved" && approval.version === document.version
          ? "approved"
          : "awaiting",
    };
  });
}

function awaitsReview(documents: readonly RequestDocument[]): boolean {
  return documents.some(({ state }) => state === "awaiting" || state === "failed");
}

export function requestDocumentsApproved(documents: readonly RequestDocument[]): boolean {
  return documents.length > 0 && documents.every(({ state }) => state === "approved");
}

function documentWord(name: string): string {
  const bare = name.replace(/\.[a-z0-9]+$/i, "");
  return `${bare.charAt(0).toUpperCase()}${bare.slice(1)}`;
}

export function RequestAwaits({ documents }: { documents: readonly RequestDocument[] }): ReactNode {
  let firstWaiting: AskApprovalDocument | undefined;
  let waitingCount = 0;
  for (const { document, state } of documents) {
    if (state !== "awaiting") continue;
    firstWaiting ??= document;
    waitingCount++;
  }
  if (firstWaiting === undefined) return null;
  const only = waitingCount === 1;
  const label = only
    ? `${documentWord(firstWaiting.name)} v${firstWaiting.version}`
    : `${waitingCount} ${APPROVAL_REQUEST_WORDS.await_you}`;
  return (
    <span
      className={approvalPillClassName("awaiting", "compact")}
      data-request-awaits=""
      title={only ? `${label} ${APPROVAL_REQUEST_WORDS.awaits_you}` : label}
    >
      {label}
      {only ? <span className="sr-only">{` ${APPROVAL_REQUEST_WORDS.awaits_you}`}</span> : null}
    </span>
  );
}

interface ApprovePress extends AskPress {
  readonly at: FormRefusalPress;
  readonly names: string;
}

function approvalFailureReason(error: Error): string {
  if (!(error instanceof ApiError)) return APPROVAL_REQUEST_WORDS.failed;
  if (error.code !== "ASK_EDITED") return error.message;
  return endedWithoutVerdict(error)
    ? APPROVAL_REQUEST_WORDS.edited_next
    : APPROVAL_REQUEST_WORDS.edited;
}

export function approvalFailure(write: {
  readonly error: Error;
  readonly method: WriteMethod | undefined;
}): WriteFailure {
  const { made, what } = APPROVAL_REQUEST_WORDS;
  const reason = approvalFailureReason(write.error);
  return writeFailure(write, what, made, reason, retryCanHelp(write.error) ? undefined : reason);
}

export const APPROVAL_SCOPE = "request-approval";

export function keptApprovalNote(kept: KeptEnding): string {
  const { method, refusal } = kept;
  return refusal instanceof ApiError && refusal.code === "ASK_EDITED"
    ? approvalFailure({ error: refusal, method }).message
    : keptNote(kept, APPROVAL_REQUEST_WORDS.what, APPROVAL_REQUEST_WORDS.made);
}

export function approvalSubject(askId: string): string {
  return `approval:${askId}`;
}

function askEdited(error: Error): boolean {
  return error instanceof ApiError && error.code === "ASK_EDITED";
}

function invalidateRequestDocuments(
  queryClient: QueryClient,
  approval: AskApproval | undefined
): void {
  for (const { artifact_id } of approvalDocuments(approval)) {
    void queryClient.invalidateQueries({ queryKey: ["artifact", artifact_id] });
  }
}

function invalidateRequestReviewReads(queryClient: QueryClient, ask: Ask, lead: Artifact): void {
  const keys = ownerReadKeys(ask);
  for (const { artifact_id: id } of approvalDocuments(ask.approval)) {
    const document =
      queryClient.getQueryData<Artifact>(["artifact", id]) ??
      (id === lead.id ? lead : { id, issue_key: lead.issue_key, project: lead.project });
    keys.push(...reviewReadKeys(document));
  }

  const seen = new Set<string>();
  for (const queryKey of keys) {
    const key = hashKey(queryKey);
    if (seen.has(key)) continue;
    seen.add(key);
    void queryClient.invalidateQueries({ queryKey });
  }
}

export function ApprovalRequestReview({
  artifact,
  ask,
  documents,
  onAnswered,
}: {
  artifact: Artifact;
  ask: InboxRow;
  documents: readonly RequestDocument[];
  onAnswered: (askId: string) => void;
}): ReactNode {
  const queryClient = useQueryClient();
  const submitGuard = useSubmitGuard();
  const writes = useWrites();
  const refusalSurface = useRefusalSurface();
  const formRefusalKey = requestRefusalKey(ask.id);
  const versions = formRefusalVersionsOf(ask);
  const formRefusal = useFormRefusal(formRefusalKey, versions);
  const [olderRefusal, setOlderRefusal] = useState<Error | null>(null);
  const approveButton = useRef<HTMLButtonElement>(null);
  const keptNotice = useRef<HTMLDivElement>(null);
  const chipRead = approvalRefusalRead(artifact);
  const chipShowsFormRefusal = chipRead.key === formRefusalKey && chipRead.versions === versions;
  const approve = useOutstandingAnswerWrite<Ask, ApprovePress>(AskAnswerWritesContext, ask.id, {
    drawnFor: approvalSubject(ask.id),
    label: (press) => `Approval of ${press.names}`,
    made: APPROVAL_REQUEST_WORDS.made,
    request: (press) => answerAskRequest(press.ask.id, answerAskInput(press.ask, ["Approve"], "")),
    about: (press) => press.at.versions,
    versions,
    replacesRefused: () => true,
    scope: APPROVAL_SCOPE,
    subject: (press) => approvalSubject(press.ask.id),
    onError: (error, { ask: pressed, at }) => {
      const shown = { key: formRefusalKey, versions };
      if (showFormRefusal(queryClient, requestRefusalKey(pressed.id), error, at, shown)) return;
      if (isSpecFormRefusal(error)) setOlderRefusal(error);
      if (!askEdited(error)) return;
      settlePress(at);
      invalidateRequestDocuments(queryClient, pressed.approval);
    },
    onKeptRefusal: (error, row) => {
      showKeptRefusal({
        client: queryClient,
        error,
        key: formRefusalKey,
        row,
        surface: refusalSurface,
        versions,
      });
      if (askEdited(error) && writes.once(row, "for its refusal")) {
        invalidateRequestDocuments(queryClient, ask.approval);
      }
    },
    onKeptSuccess: (_result, write) => {
      settlePress(pressOfKeptRetry(queryClient, write.id, refusalSurface, write.about));
      setFormRefusal(formRefusalKey, undefined);
      onAnswered(ask.id);
      invalidateRequestReviewReads(queryClient, ask, artifact);
    },
    onSettled: () => submitGuard.release(),
    onSuccess: (_answered, press) => {
      setFormRefusal(requestRefusalKey(press.ask.id), undefined);
      settlePress(press.at);
      onAnswered(press.ask.id);
      invalidateRequestReviewReads(queryClient, press.ask, artifact);
    },
  });
  const ownRefusal =
    approve.error !== null &&
    approve.variables?.ask.id === ask.id &&
    (!isSpecFormRefusal(approve.error) || approve.error === olderRefusal)
      ? approve.error
      : undefined;
  const refusal = ownRefusal ?? (chipShowsFormRefusal ? undefined : formRefusal);
  const failure =
    refusal === undefined
      ? undefined
      : approvalFailure({
          error: refusal,
          method: refusal === ownRefusal ? approve.method : undefined,
        });
  const pending = approve.isPending || approve.keptPending;
  const kept =
    approve.kept?.refusal === formRefusal ? undefined : keptOfVersions(approve.kept, versions);
  const retryKept = kept?.retry;
  return (
    <>
      <ul
        aria-label={APPROVAL_REQUEST_WORDS.documents}
        className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs"
      >
        {documents.map(({ state, document }) => (
          <li data-request-document={document.artifact_id} key={document.artifact_id}>
            <span className={`font-medium ${textSecondaryOnCanvas}`}>{document.name}</span>{" "}
            <span className={textMutedOnCanvas}>v{document.version}</span>
            {state === "pending" || state === "failed" ? null : (
              <span className={state === "approved" ? successText : textMutedOnCanvas}>
                {` · ${APPROVAL_REQUEST_WORDS[state]}`}
              </span>
            )}
          </li>
        ))}
      </ul>
      {awaitsReview(documents) ? (
        <button
          className={`min-h-11 rounded-lg px-3 py-2 text-sm font-medium md:min-h-8 md:py-1 ${primaryButtonBg} ${primaryButtonEnabledHoverBg} ${primaryButtonDisabled}`}
          data-approval-request-approve=""
          ref={approveButton}
          {...heldPress(pending, () =>
            submitGuard.guard(() => {
              setFormRefusal(formRefusalKey, undefined);
              const button = approveButton.current;
              approve.mutate({
                ask,
                at: pressOn(refusalSurface, versions, (node) => button?.contains(node) === true),
                names: documents.map(({ document }) => document.name).join(" and "),
              });
            })
          )}
          type="button"
        >
          {pending ? APPROVAL_REQUEST_WORDS.approving : APPROVAL_REQUEST_WORDS.approve}
        </button>
      ) : null}
      {approve.late === undefined ? null : (
        <LateStatus
          className="basis-full"
          live={approve.late.live}
          onStop={approve.stop}
          stopping={approve.late.stopping}
          text={APPROVAL_REQUEST_WORDS.late}
          tone={textSecondaryOnCanvas}
        />
      )}
      {failure?.retryable === true ? (
        <div className="basis-full min-w-0">
          <QueryError
            message={failure.message}
            onRetry={() => submitGuard.retryLast(approve)}
            retrying={pending}
          />
        </div>
      ) : failure !== undefined ? (
        <p className={`basis-full text-sm whitespace-pre-line ${dangerText}`} role="alert">
          {failure.message}
        </p>
      ) : kept === undefined ? null : (
        <KeptWriteNotice
          alert={kept.alert}
          className="basis-full min-w-0"
          message={keptApprovalNote(kept)}
          onDiscard={kept.discard}
          onRetry={
            retryKept &&
            (() => {
              const button = approveButton.current;
              const notice = keptNotice.current;
              pressOn(
                refusalSurface,
                versions,
                (node) => button?.contains(node) === true || notice?.contains(node) === true,
                { id: kept.id, queryClient }
              );
              retryKept();
            })
          }
          ref={keptNotice}
        />
      )}
    </>
  );
}
