import { hashKey, type QueryClient, useQueries, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useEffect, useId, useRef, useState } from "react";

import { NoTextError, useVersionText, type VersionTextRead } from "../../api/artifact-version";
import { ApiError, answerAskRequest, isSpecFormRefusal } from "../../api/client";
import { type PageRead, usePageReads } from "../../api/page-error";
import { readOut } from "../../components/read-button";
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
import { versionsNewestFirst } from "../artifacts/ArtifactHeader";
import {
  approvalDocuments,
  approvalRefusalRead,
  type FormRefusalPress,
  pressOfKeptRetry,
  pressOn,
  requestRefusalKey,
  setFormRefusal,
  settlePress,
  useFormRefusal,
  useRefusalSurface,
} from "../doc/form-refusals";
import { reviewReadKeys } from "../doc/review-reads";
import { KeptWriteNotice } from "../writes/KeptWriteNotice";
import { LateStatus } from "../writes/LateStatus";
import { keptNote, stoppedNote } from "../writes/useKeyedWrite";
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
  failed: "Could not send your approval.",
  late: stillSendingText("approval", "recorded"),
  made: "recorded",
  newer:
    "This request is for a newer version than the text shown here, which could not be refreshed. You can approve it once the text refreshes.",
  newer_loading:
    "This request is for a newer version than the text shown here. That version is loading now, and you can approve it once it is shown here.",
  text_failed:
    "The text of this request could not be loaded. You can approve it once it is shown here.",
  text_loading:
    "The text of this request is still loading. You can approve it once it is shown here.",
  unreadable: "This document can no longer be read. You can approve it once it can be read again.",
  unreadable_other:
    "A document of this request can no longer be read. You can approve the request once it can be read again.",
  what: "your approval",
} as const);

interface RequestDocument {
  readonly document: AskApprovalDocument;
  readonly read: PageRead;
  readonly state: "pending" | "failed" | "approved" | "awaiting";
}

export function useRequestDocuments(
  approval: AskApproval | undefined,
  enabled: boolean
): readonly RequestDocument[] {
  const documents = approvalDocuments(approval);
  const queries = documents.map((document) => ({
    ...artifactQueryOptions(document.artifact_id),
    enabled,
  }));
  const results = useQueries({ queries });
  const reads = usePageReads(
    queries.map(({ queryKey }) => queryKey),
    results
  );
  return documents.map((document, index): RequestDocument => {
    const read = reads[index] as PageRead;
    const result = results[index];
    if (result?.isError) return { document, read, state: "failed" };
    if (result?.data === undefined) return { document, read, state: "pending" };
    const approval = result.data.approval;
    return {
      document,
      read,
      state:
        approval?.state === "approved" && approval.version === document.version
          ? "approved"
          : "awaiting",
    };
  });
}

/**
 * Whether the request names a newer version than `drawn`, the one that the pane draws. The request
 * comes with the Inbox's list, which can be read again without its document, so the document is then
 * asked for once.
 */
function useNewerThan(drawn: number | undefined, lead: RequestDocument | undefined): boolean {
  const queryClient = useQueryClient();
  const asked = useRef("");
  const newer = lead !== undefined && drawn !== undefined && lead.document.version > drawn;
  const missing =
    newer && lead.read.kind === "current" && !readOut(lead.read)
      ? `${lead.document.artifact_id} ${lead.document.version}`
      : undefined;
  const artifactId = lead?.document.artifact_id ?? "";
  useEffect(() => {
    if (missing === undefined || missing === asked.current) return;
    asked.current = missing;
    void queryClient.refetchQueries({ exact: true, ...artifactQueryOptions(artifactId) });
  }, [artifactId, missing, queryClient]);
  return newer;
}

type HeldApproval =
  | "newer"
  | "newer_loading"
  | "text_failed"
  | "text_loading"
  | "unreadable"
  | "unreadable_other";

/** The pane says these itself where the text would stand, so beside Approve they are for a screen reader. */
const PANE_SAYS: ReadonlySet<HeldApproval> = new Set(["text_failed", "text_loading"]);

/** Why Approve sends nothing now: what it approves can no longer be read, or is not on the screen. */
function heldBecause(
  documents: readonly RequestDocument[],
  lead: RequestDocument | undefined,
  text: VersionTextRead | undefined,
  newer: boolean
): HeldApproval | null {
  if (lead?.read.kind === "refused") return "unreadable";
  if (documents.some(({ read }) => read.kind === "refused")) return "unreadable_other";
  if (text !== undefined && !(text.error instanceof NoTextError)) {
    if (text.replaced) return "text_failed";
    if (text.data === undefined) return "text_loading";
  }
  if (!newer) return null;
  return lead?.read.kind === "old" ? "newer" : "newer_loading";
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

function approvalFailureMessage(error: Error): string {
  if (error instanceof ApiError) {
    return error.code === "ASK_EDITED" ? APPROVAL_REQUEST_WORDS.edited : error.message;
  }
  return APPROVAL_REQUEST_WORDS.failed;
}

function approvalSubject(askId: string): string {
  return `approval:${askId}`;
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
  const refusalSurface = useRefusalSurface();
  const formRefusalKey = requestRefusalKey(ask.id);
  const versions = formRefusalVersionsOf(ask);
  const formRefusal = useFormRefusal(formRefusalKey, versions);
  const approveButton = useRef<HTMLButtonElement>(null);
  const keptNotice = useRef<HTMLDivElement>(null);
  const [keptRefusal, setKeptRefusal] = useState<{
    readonly askId: string;
    readonly error: Error;
  } | null>(null);
  const chipRead = approvalRefusalRead(artifact);
  const chipShowsFormRefusal = chipRead.key === formRefusalKey && chipRead.versions === versions;
  const approve = useOutstandingAnswerWrite<Ask, ApprovePress>(AskAnswerWritesContext, ask.id, {
    drawnFor: approvalSubject(ask.id),
    label: (press) => `Approval of ${press.names}`,
    made: APPROVAL_REQUEST_WORDS.made,
    request: (press) => answerAskRequest(press.ask.id, answerAskInput(press.ask, ["Approve"], "")),
    scope: "request-approval",
    subject: (press) => approvalSubject(press.ask.id),
    onError: (error, press) => {
      if (isSpecFormRefusal(error)) {
        setFormRefusal(requestRefusalKey(press.ask.id), { error, press: press.at });
      }
      if (error instanceof ApiError && error.code === "ASK_EDITED") {
        settlePress(press.at);
        invalidateRequestDocuments(queryClient, press.ask.approval);
      }
    },
    onKeptError: (error, write) => {
      const at = pressOfKeptRetry(queryClient, write.id, refusalSurface, versions);
      if (isSpecFormRefusal(error)) {
        setFormRefusal(formRefusalKey, { error, press: at });
        return true;
      }
      settlePress(at);
      if (error instanceof ApiError && error.code === "ASK_EDITED") {
        invalidateRequestDocuments(queryClient, ask.approval);
      }
      setKeptRefusal({ askId: ask.id, error });
      return false;
    },
    onKeptSuccess: (_result, write) => {
      settlePress(pressOfKeptRetry(queryClient, write.id, refusalSurface, versions));
      setKeptRefusal(null);
      setFormRefusal(formRefusalKey, undefined);
      onAnswered(ask.id);
      invalidateRequestReviewReads(queryClient, ask, artifact);
    },
    onSettled: () => submitGuard.release(),
    onSuccess: (_answered, press) => {
      setKeptRefusal(null);
      setFormRefusal(requestRefusalKey(press.ask.id), undefined);
      settlePress(press.at);
      onAnswered(press.ask.id);
      invalidateRequestReviewReads(queryClient, press.ask, artifact);
    },
  });
  const ownRefusal =
    approve.error !== null &&
    approve.variables?.ask.id === ask.id &&
    !isSpecFormRefusal(approve.error)
      ? approve.error
      : undefined;
  const keptError =
    keptRefusal !== null && keptRefusal.askId === ask.id ? keptRefusal.error : undefined;
  const refusal = ownRefusal ?? (chipShowsFormRefusal ? undefined : formRefusal) ?? keptError;
  const ownStop =
    ownRefusal === undefined
      ? undefined
      : stoppedNote(approve, APPROVAL_REQUEST_WORDS.what, APPROVAL_REQUEST_WORDS.made);
  const pending = approve.isPending || approve.keptPending;
  const lead = documents.find(({ document }) => document.artifact_id === artifact.id);
  const drawnVersion = versionsNewestFirst(artifact.versions)[0]?.number;
  const text = useVersionText(artifact.id, drawnVersion, { enabled: false });
  const newer = useNewerThan(drawnVersion, lead);
  const held = heldBecause(documents, lead, drawnVersion === undefined ? undefined : text, newer);
  const readRefusal = held === null ? null : APPROVAL_REQUEST_WORDS[held];
  const refusalId = useId();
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
          aria-describedby={readRefusal === null ? undefined : refusalId}
          {...heldPress(pending || readRefusal !== null, () =>
            submitGuard.guard(() => {
              setKeptRefusal(null);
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
      {readRefusal !== null && awaitsReview(documents) ? (
        <p
          className={
            held !== null && PANE_SAYS.has(held)
              ? "sr-only"
              : `basis-full min-w-0 text-xs ${textSecondaryOnCanvas}`
          }
          id={refusalId}
        >
          {readRefusal}
        </p>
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
      {ownStop !== undefined ? (
        <div className="basis-full min-w-0">
          <QueryError
            message={ownStop}
            onRetry={() => submitGuard.retryLast(approve)}
            refusal={readRefusal}
            retrying={pending}
          />
        </div>
      ) : refusal !== undefined ? (
        <p className={`basis-full text-sm whitespace-pre-line ${dangerText}`} role="alert">
          {approvalFailureMessage(refusal)}
        </p>
      ) : approve.kept === undefined ? null : (
        <KeptWriteNotice
          alert={approve.kept.alert}
          className="basis-full min-w-0"
          message={keptNote(approve.kept, APPROVAL_REQUEST_WORDS.what, APPROVAL_REQUEST_WORDS.made)}
          onDiscard={approve.kept.discard}
          onRetry={() => {
            const kept = approve.kept;
            if (kept === undefined) return;
            const button = approveButton.current;
            const notice = keptNotice.current;
            pressOn(
              refusalSurface,
              versions,
              (node) => button?.contains(node) === true || notice?.contains(node) === true,
              { id: kept.id, queryClient }
            );
            kept.retry();
          }}
          refusal={readRefusal}
          ref={keptNotice}
        />
      )}
    </>
  );
}
