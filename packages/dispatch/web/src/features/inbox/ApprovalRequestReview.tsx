import {
  hashKey,
  type QueryClient,
  type QueryKey,
  useQueries,
  useQueryClient,
} from "@tanstack/react-query";
import { type ReactNode, useEffect, useRef } from "react";
import { Link } from "react-router-dom";
import { versionTextQuery } from "../../api/artifact-version";
import { ApiError, answerAskRequest, isSpecFormRefusal, type WriteMethod } from "../../api/client";
import { type PageRead, usePageReads, useReadStates } from "../../api/page-error";
import { artifactQueryOptions } from "../../api/queries";
import type { Artifact, Ask, AskApprovalDocument, InboxRow } from "../../api/types";
import { useDrawnThroughOwnAnswer } from "../../components/list-pane/own-send-landing";
import { approvalPillClassName } from "../../components/Pill";
import { QueryError } from "../../components/QueryError";
import { RefusableButton } from "../../components/RefusableButton";
import { readOut } from "../../components/read-button";
import { StripMeasure } from "../../components/strip-measure";
import { successText, textMutedOnCanvas } from "../../theme/classes";
import {
  dangerText,
  linkHoverText,
  linkText,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { sharedDraftKey } from "../conversation/MentionField";
import { resetTextareaHistory } from "../conversation/textarea-history";
import { approvalLabel } from "../doc/ApprovalChip";
import { approvalDocuments } from "../doc/approval-documents";
import {
  type FormRefusalPress,
  keptOfVersions,
  pressOfKeptRetry,
  pressOn,
  refusedForOlderVersion,
  requestRefusalKey,
  setFormRefusal,
  settlePress,
  showFormRefusal,
  showKeptRefusal,
  useFormRefusal,
  useRefusalSurface,
} from "../doc/form-refusals";
import { reviewReadKeys } from "../doc/review-reads";
import { type ReviewScope, useDrawnReview, useRetryRefusal } from "../doc/review-write";
import type { VersionTextState } from "../doc/VersionView";
import { buildReferencePath, documentRoute } from "../refs/routes";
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
import { DocumentName } from "./ApprovalDocumentPicks";
import { answerAskInput, keptAnswerText, versionItNamed } from "./answer-ask";
import { dropAnswerDraft } from "./answer-drafts";
import { answerFormOf } from "./answer-form-element";
import type { AskPress } from "./ask-writes";
import { drawnVersions } from "./held-press-words";
import { AskAnswerWritesContext, useOutstandingAnswerWrite } from "./outstanding-answers";
import { ownerReadKeys } from "./owner-reads";
import {
  APPROVAL_REQUEST_WORDS,
  approvalSubject,
  requestApprovalWrite,
} from "./request-approval-write";
import { readAfterRefusal, useAskSubmitGuard } from "./second-press";
import { formRefusalVersionsOf } from "./useAskAnswerForm";
import type { RequestHold } from "./version-hold";

export type RequestDocument = {
  readonly document: AskApprovalDocument;
  readonly read: PageRead;
  readonly textRefused: boolean;
} & (
  | { readonly artifact?: undefined; readonly state: "pending" | "failed" }
  | { readonly artifact: Artifact; readonly state: "approved" | "awaiting" }
);

export function useRequestDocuments(
  ask: Pick<Ask, "approval" | "id">,
  enabled: boolean
): readonly RequestDocument[] {
  const documents = approvalDocuments(ask.approval);
  const queries = documents.map((document) => ({
    ...artifactQueryOptions(document.artifact_id),
    enabled,
  }));
  const results = useQueries({ queries });
  const reads = usePageReads(
    queries.map(({ queryKey }) => queryKey),
    results
  );
  const named = documents.map(({ artifact_id, version }) => ({
    ...versionTextQuery(artifact_id, version),
    enabled: false,
  }));
  useQueries({ queries: named });
  const texts = useReadStates(named.map(({ queryKey }) => queryKey));
  const drawn = documents.map((document, index): RequestDocument => {
    const read = reads[index] as PageRead;
    const asked = { document, read, textRefused: texts[index]?.kind === "refused" };
    const artifact = results[index]?.data;
    if (read.replaced) return { ...asked, state: "failed" };
    if (artifact === undefined) return { ...asked, state: "pending" };
    const { approval } = artifact;
    const approved = approval?.state === "approved" && approval.version === document.version;
    return { ...asked, artifact, state: approved ? "approved" : "awaiting" };
  });
  return useDrawnThroughOwnAnswer(ask.id, drawn);
}

export function useReadOfNewer(asked: RequestDocument | undefined): void {
  const queryClient = useQueryClient();
  const last = useRef("");
  const artifactId = asked?.document.artifact_id ?? "";
  const missing =
    asked?.artifact !== undefined &&
    asked.read.kind === "current" &&
    !readOut(asked.read) &&
    (asked.artifact.versions ?? []).every(({ number }) => number < asked.document.version)
      ? `${artifactId} ${asked.document.version}`
      : undefined;
  useEffect(() => {
    if (missing === undefined || missing === last.current) return;
    last.current = missing;
    void queryClient.refetchQueries({ exact: true, ...artifactQueryOptions(artifactId) });
  }, [artifactId, missing, queryClient]);
}

export interface RequestShown {
  readonly artifactId: string;
  readonly text: VersionTextState;
}

export function requestHold(
  documents: readonly RequestDocument[],
  { artifactId, text }: RequestShown
): RequestHold | null {
  const shown = documents.find(({ document }) => document.artifact_id === artifactId);
  if (shown?.read.kind === "refused") {
    return { quiet: false, words: APPROVAL_REQUEST_WORDS.unreadable };
  }
  if (documents.some(({ read }) => read.kind === "refused")) {
    return { quiet: false, words: APPROVAL_REQUEST_WORDS.unreadable_other };
  }
  if (shown?.textRefused) {
    return { quiet: false, words: APPROVAL_REQUEST_WORDS.unreadable, yieldsToVersion: true };
  }
  if (documents.some(({ textRefused }) => textRefused)) {
    return { quiet: false, words: APPROVAL_REQUEST_WORDS.unreadable_other, yieldsToVersion: true };
  }
  if (text === "drawn") return null;
  return {
    quiet: true,
    words: APPROVAL_REQUEST_WORDS[text === "failed" ? "text_failed" : "text_loading"],
    yieldsToVersion: true,
  };
}

export function requestAwaitsDecision(documents: readonly RequestDocument[]): boolean {
  return documents.some(({ state }) => state !== "approved");
}

interface ApprovePress extends AskPress {
  readonly at: FormRefusalPress;
  readonly covers: ReviewScope;
  readonly names: string;
  readonly note: string;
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

function askEdited(error: Error): boolean {
  return error instanceof ApiError && error.code === "ASK_EDITED";
}

function readRequestAgain(queryClient: QueryClient, ask: Ask, sent: string | null): void {
  for (const { artifact_id } of approvalDocuments(ask.approval)) {
    void queryClient.invalidateQueries({ queryKey: ["artifact", artifact_id] });
  }
  readAfterRefusal(queryClient, ask.id, sent);
}

function dropSentNote(askId: string, sent: string | undefined): void {
  if (sent !== undefined && dropAnswerDraft(askId, sent)) {
    resetTextareaHistory(sharedDraftKey({ askId, store: "answer" }), "");
  }
}

function invalidateRequestReviewReads(
  queryClient: QueryClient,
  ask: Ask,
  lead: Artifact | undefined
): void {
  const keys = ownerReadKeys(ask);
  const owner = lead ?? { issue_key: ask.issue_key, project: ask.approval_artifact?.project ?? "" };
  for (const { artifact_id: id } of approvalDocuments(ask.approval)) {
    const document =
      queryClient.getQueryData<Artifact>(["artifact", id]) ??
      (id === lead?.id ? lead : { id, issue_key: owner.issue_key, project: owner.project });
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
  if (firstWaiting === undefined) {
    return (
      <span
        aria-hidden="true"
        className={`${approvalPillClassName("awaiting", "compact")} invisible`}
      />
    );
  }
  const only = waitingCount === 1;
  const label = only
    ? `${documentWord(firstWaiting.name)} v${firstWaiting.version}`
    : `${waitingCount} ${APPROVAL_REQUEST_WORDS.await_you}`;
  return (
    <span
      className={`${approvalPillClassName("awaiting", "compact")} min-w-0 truncate`}
      data-request-awaits=""
      title={only ? `${label} ${APPROVAL_REQUEST_WORDS.awaits_you}` : label}
    >
      {label}
      {only ? <span className="sr-only">{` ${APPROVAL_REQUEST_WORDS.awaits_you}`}</span> : null}
    </span>
  );
}

const DOCUMENT_NAME =
  "flex min-w-0 items-center font-medium touch-floor:min-h-11 touch-floor:min-w-11";
const WIDEST_STATE_WORDS = [APPROVAL_REQUEST_WORDS.awaiting, "Changes requested"] as const;

export function RequestDocumentList({
  documents,
}: {
  documents: readonly RequestDocument[];
}): ReactNode {
  return (
    <ul
      aria-label={APPROVAL_REQUEST_WORDS.documents}
      className="flex min-w-0 max-w-full flex-wrap items-center gap-x-3 gap-y-1 text-xs"
    >
      {documents.map(({ artifact, state, document }) => (
        <li
          className="flex min-w-0 max-w-full items-baseline"
          data-request-document={document.artifact_id}
          key={document.artifact_id}
        >
          {artifact === undefined ? (
            <span className={`${DOCUMENT_NAME} ${textSecondaryOnCanvas}`}>
              <DocumentName name={document.name} />
            </span>
          ) : (
            <Link
              className={`${DOCUMENT_NAME} underline ${linkText} ${linkHoverText}`}
              to={buildReferencePath(documentRoute(artifact, document.version))}
            >
              <DocumentName name={document.name} />
            </Link>
          )}
          <span className={`shrink-0 whitespace-pre ${textMutedOnCanvas}`}>
            {` v${document.version}`}
          </span>
          {documents.length < 2 ? null : (
            <span className="inline-grid shrink-0 whitespace-pre *:col-start-1 *:row-start-1">
              {WIDEST_STATE_WORDS.map((words) => (
                <StripMeasure className="" key={words} text={` · ${words}`} />
              ))}
              {state === "pending" || state === "failed" ? null : (
                <span className={state === "approved" ? successText : textMutedOnCanvas}>
                  {` · ${
                    artifact?.approval?.state === "changes_requested"
                      ? approvalLabel(artifact.approval)
                      : APPROVAL_REQUEST_WORDS[state]
                  }`}
                </span>
              )}
            </span>
          )}
        </li>
      ))}
    </ul>
  );
}

export function ApprovalRequestReview({
  artifact,
  ask,
  documents,
  held = false,
  hold = null,
  note,
  noteRefusal = null,
  onAnswered,
  onRefusedPress,
  refusalShownBy,
  textRead,
  versionHeld = false,
}: {
  artifact: Artifact | undefined;
  ask: InboxRow;
  documents: readonly RequestDocument[];
  held?: boolean;
  hold?: string | null;
  note?: () => string;
  noteRefusal?: string | null;
  onAnswered: (askId: string) => void;
  onRefusedPress?: () => void;
  refusalShownBy?: string | undefined;
  textRead?: QueryKey | undefined;
  versionHeld?: boolean;
}): ReactNode {
  const queryClient = useQueryClient();
  const reading = documents.some(({ state }) => state === "pending");
  const submitGuard = useAskSubmitGuard(
    ask.id,
    held || reading || hold !== null,
    versionHeld ? undefined : ask.edited_at,
    drawnVersions(ask.approval)
  );
  const writes = useWrites();
  const refusalSurface = useRefusalSurface();
  const formRefusalKey = requestRefusalKey(ask.id);
  const versions = formRefusalVersionsOf(ask);
  const approveButton = useRef<HTMLButtonElement>(null);
  const keptNotice = useRef<HTMLDivElement>(null);
  const leadId = ask.approval?.artifact_id ?? artifact?.id ?? "";
  const lead = documents.find(({ document }) => document.artifact_id === leadId);
  const others = documents
    .filter((document) => document !== lead)
    .map(({ document }) => artifactQueryOptions(document.artifact_id).queryKey);
  const read = artifactQueryOptions(leadId).queryKey;
  const covers: ReviewScope =
    textRead === undefined
      ? { others, read, requested: null }
      : {
          others: [...others, textRead],
          read,
          requested:
            lead === undefined ? null : { artifactId: leadId, version: lead.document.version },
        };
  useDrawnReview(approvalSubject(ask.id), covers, requestApprovalWrite);
  const formRefusal = useFormRefusal(formRefusalKey, versions);
  const approve = useOutstandingAnswerWrite<Ask, ApprovePress>(AskAnswerWritesContext, ask.id, {
    covers: (press) => press.covers,
    drawnFor: approvalSubject(ask.id),
    label: (press) => `Approval of ${press.names}`,
    made: APPROVAL_REQUEST_WORDS.made,
    request: (press) =>
      answerAskRequest(press.ask.id, answerAskInput(press.ask, ["Approve"], press.note)),
    about: (press) => press.at.versions,
    versions,
    replacesRefused: () => true,
    scope: APPROVAL_SCOPE,
    subject: (press) => approvalSubject(press.ask.id),
    onError: (error, { ask: pressed, at }) => {
      const shown = { key: formRefusalKey, versions };
      if (showFormRefusal(queryClient, requestRefusalKey(pressed.id), error, at, shown)) return;
      if (!askEdited(error)) return;
      settlePress(at);
      readRequestAgain(queryClient, pressed, pressed.edited_at);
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
        readRequestAgain(queryClient, ask, versionItNamed(writes.requestOf(row)?.body, ask));
      }
    },
    onKeptSuccess: (answered, write, { body }) => {
      dropSentNote(
        ask.id,
        answered === null ? keptAnswerText(body) : (answered.answer?.text ?? "")
      );
      settlePress(pressOfKeptRetry(queryClient, write.id, refusalSurface, write.about));
      setFormRefusal(formRefusalKey, undefined);
      onAnswered(ask.id);
      invalidateRequestReviewReads(queryClient, ask, artifact);
    },
    onSettled: () => submitGuard.release(),
    onSuccess: (_answered, press) => {
      dropSentNote(press.ask.id, press.note);
      setFormRefusal(requestRefusalKey(press.ask.id), undefined);
      settlePress(press.at);
      onAnswered(press.ask.id);
      invalidateRequestReviewReads(queryClient, press.ask, artifact);
    },
  });
  const ownRefusal =
    approve.error !== null &&
    approve.variables?.ask.id === ask.id &&
    (!isSpecFormRefusal(approve.error) || refusedForOlderVersion(approve.error))
      ? approve.error
      : undefined;
  const failure =
    ownRefusal === undefined
      ? undefined
      : approvalFailure({
          error: ownRefusal,
          method: approve.method,
        });
  const pending = approve.isPending || approve.keptPending;
  const keptRetryRefusal = useRetryRefusal(approve.kept?.id);
  const kept =
    approve.kept?.refusal === formRefusal ? undefined : keptOfVersions(approve.kept, versions);
  const retryKept = kept?.retry;
  return (
    <>
      {requestAwaitsDecision(documents) ? (
        <RefusableButton
          busy={pending ? APPROVAL_REQUEST_WORDS.approving : undefined}
          held={held || reading}
          look="card"
          onPress={() =>
            submitGuard.guard("approve", () => {
              setFormRefusal(formRefusalKey, undefined);
              const button = approveButton.current;
              approve.mutate({
                ask,
                at: pressOn(
                  refusalSurface,
                  versions,
                  (node) => button?.contains(node) === true,
                  undefined,
                  answerFormOf(button)
                ),
                covers,
                names: documents.map(({ document }) => document.name).join(" and "),
                note: note?.().trim() ?? "",
              });
            })
          }
          onRefusedPress={onRefusedPress}
          ref={approveButton}
          refusal={noteRefusal ?? hold}
          refusalShownBy={refusalShownBy}
          wordsMark={{ "data-approval-request-approve": "" }}
        >
          {APPROVAL_REQUEST_WORDS.approve}
        </RefusableButton>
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
            onRetry={() => submitGuard.retryLast("approve", approve)}
            refusal={hold}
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
              if (writes.retryRefusal(kept.id) !== null) return;
              const button = approveButton.current;
              const notice = keptNotice.current;
              submitGuard.press("approve", () => {
                pressOn(
                  refusalSurface,
                  versions,
                  (node) => button?.contains(node) === true || notice?.contains(node) === true,
                  { id: kept.id, queryClient },
                  answerFormOf(notice)
                );
                retryKept();
              });
            })
          }
          ref={keptNotice}
          refusal={retryKept && (hold ?? keptRetryRefusal)}
        />
      )}
    </>
  );
}
