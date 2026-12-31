import {
  hashKey,
  type QueryClient,
  type QueryKey,
  useQueries,
  useQueryClient,
} from "@tanstack/react-query";
import { type ReactNode, useEffect, useId, useRef, useState } from "react";

import { ApiError, answerAskRequest, isSpecFormRefusal } from "../../api/client";
import {
  knownReadRefusal,
  type PageRead,
  readState,
  usePageReads,
  useRefusedReads,
} from "../../api/page-error";
import type { Artifact, Ask, AskApproval, AskApprovalDocument, InboxRow } from "../../api/types";
import { heldPress } from "../../components/held-press";
import { approvalPillClassName } from "../../components/Pill";
import { QueryError } from "../../components/QueryError";
import { readOut } from "../../components/read-button";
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
import { type ReviewScope, useDrawnReview, useRetryRefusal } from "../doc/review-write";
import type { VersionTextState } from "../doc/VersionView";
import { KeptWriteNotice } from "../writes/KeptWriteNotice";
import { LateStatus } from "../writes/LateStatus";
import { keptNote, stoppedNote } from "../writes/useKeyedWrite";
import { useWrites } from "../writes/write-store";
import { answerAskInput } from "./answer-ask";
import type { AskPress } from "./ask-writes";
import { askDocumentReadKeys } from "./list-row";
import { AskAnswerWritesContext, useOutstandingAnswerWrite } from "./outstanding-answers";
import { ownerReadKeys } from "./owner-reads";
import { artifactQueryOptions } from "./PaneDocument";
import {
  APPROVAL_REQUEST_WORDS,
  approvalSubject,
  requestApprovalWrite,
} from "./request-approval-write";
import { formRefusalVersionsOf } from "./useAskAnswerForm";

interface RequestDocument {
  readonly document: AskApprovalDocument;
  readonly read: PageRead;
  readonly state: "pending" | "failed" | "approved" | "awaiting";
}

export function useRequestDocuments(ask: InboxRow, enabled: boolean): readonly RequestDocument[] {
  const queryClient = useQueryClient();
  const refused = useRefusedReads();
  const documents = approvalDocuments(ask.kind === "approval" ? ask.approval : undefined);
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
    const keys = askDocumentReadKeys(ask, document.artifact_id);
    const read = reads[index] as PageRead;
    const result = results[index];
    const stateNow = () => {
      const refusedKey = keys.find((key) => knownReadRefusal(queryClient, key));
      return refusedKey === undefined ? read.stateNow() : readState(queryClient, refusedKey);
    };
    if (refused(keys)) {
      const { ended, fetchStatus, hash, refetch } = read;
      return {
        document,
        read: { ...stateNow(), ended, fetchStatus, hash, refetch, stateNow },
        state: "failed",
      };
    }
    if (read.replaced) return { document, read, state: "failed" };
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

function leadOf(
  artifact: Artifact,
  documents: readonly RequestDocument[]
): RequestDocument | undefined {
  return documents.find(({ document }) => document.artifact_id === artifact.id);
}

function asksNewer(artifact: Artifact, documents: readonly RequestDocument[]): boolean {
  const lead = leadOf(artifact, documents);
  const drawn = versionsNewestFirst(artifact.versions)[0]?.number;
  return lead !== undefined && drawn !== undefined && lead.document.version > drawn;
}

function useReadOfNewer(newer: boolean, lead: RequestDocument | undefined): void {
  const queryClient = useQueryClient();
  const asked = useRef("");
  const missing =
    newer && lead !== undefined && lead.read.kind === "current" && !readOut(lead.read)
      ? `${lead.document.artifact_id} ${lead.document.version}`
      : undefined;
  const artifactId = lead?.document.artifact_id ?? "";
  useEffect(() => {
    if (missing === undefined || missing === asked.current) return;
    asked.current = missing;
    void queryClient.refetchQueries({ exact: true, ...artifactQueryOptions(artifactId) });
  }, [artifactId, missing, queryClient]);
}

type HeldApproval =
  | "newer"
  | "newer_loading"
  | "text_failed"
  | "text_loading"
  | "unreadable"
  | "unreadable_other";

const PANE_SAYS: ReadonlySet<HeldApproval> = new Set(["text_failed", "text_loading"]);

function heldBecause(
  documents: readonly RequestDocument[],
  lead: RequestDocument | undefined,
  text: VersionTextState,
  newer: boolean
): HeldApproval | null {
  if (lead?.read.kind === "refused") return "unreadable";
  if (documents.some(({ read }) => read.kind === "refused")) return "unreadable_other";
  if (text !== "drawn") return text === "failed" ? "text_failed" : "text_loading";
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
  readonly covers: ReviewScope;
  readonly names: string;
}

function approvalFailureMessage(error: Error): string {
  if (error instanceof ApiError) {
    return error.code === "ASK_EDITED" ? APPROVAL_REQUEST_WORDS.edited : error.message;
  }
  return APPROVAL_REQUEST_WORDS.failed;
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
  text,
  textRead,
}: {
  artifact: Artifact;
  ask: InboxRow;
  documents: readonly RequestDocument[];
  onAnswered: (askId: string) => void;
  text: VersionTextState;
  textRead?: QueryKey;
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
  const lead = leadOf(artifact, documents);
  const others = documents
    .filter((document) => document !== lead)
    .map(({ document }) => artifactQueryOptions(document.artifact_id).queryKey);
  const read = artifactQueryOptions(artifact.id).queryKey;
  const covers: ReviewScope = {
    others: [...others, ...(textRead === undefined ? [] : [textRead])],
    read,
    requested:
      lead === undefined ? null : { artifactId: artifact.id, version: lead.document.version },
  };
  useDrawnReview(
    approvalSubject(ask.id),
    text === "drawn" ? covers : { others, read, requested: null },
    requestApprovalWrite
  );
  const chipRead = approvalRefusalRead(artifact);
  const chipShowsFormRefusal = chipRead.key === formRefusalKey && chipRead.versions === versions;
  const approve = useOutstandingAnswerWrite<Ask, ApprovePress>(AskAnswerWritesContext, ask.id, {
    covers: (press) => press.covers,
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
  const newer = asksNewer(artifact, documents);
  useReadOfNewer(newer, lead);
  const held = heldBecause(documents, lead, text, newer);
  const readRefusal = held === null ? null : APPROVAL_REQUEST_WORDS[held];
  const writes = useWrites();
  const keptRetryRefusal = useRetryRefusal(approve.kept?.id);
  const refusalId = useId();
  return (
    <>
      <ul
        aria-label={APPROVAL_REQUEST_WORDS.documents}
        className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs"
      >
        {documents
          .filter(({ read }) => read.kind !== "refused")
          .map(({ state, document }) => (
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
                covers,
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
            if (kept === undefined || writes.retryRefusal(kept.id) !== null) return;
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
          refusal={readRefusal ?? keptRetryRefusal}
          ref={keptNotice}
        />
      )}
    </>
  );
}
