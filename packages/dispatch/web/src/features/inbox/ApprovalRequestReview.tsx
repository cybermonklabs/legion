import {
  hashKey,
  type QueryClient,
  type QueryKey,
  useQueries,
  useQueryClient,
} from "@tanstack/react-query";
import { type ReactNode, useEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { versionTextQuery } from "../../api/artifact-version";
import { ApiError, answerAskRequest, isSpecFormRefusal } from "../../api/client";
import { type PageRead, usePageReads, useReadStates } from "../../api/page-error";
import { artifactQueryOptions, inboxKey } from "../../api/queries";
import type { Artifact, Ask, AskApproval, AskApprovalDocument, InboxRow } from "../../api/types";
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
  pressOfKeptRetry,
  pressOn,
  requestRefusalKey,
  setFormRefusal,
  settlePress,
  useRefusalSurface,
} from "../doc/form-refusals";
import { reviewReadKeys } from "../doc/review-reads";
import { type ReviewScope, useDrawnReview, useRetryRefusal } from "../doc/review-write";
import type { VersionTextState } from "../doc/VersionView";
import { buildReferencePath, documentRoute } from "../refs/routes";
import { KeptWriteNotice } from "../writes/KeptWriteNotice";
import { LateStatus } from "../writes/LateStatus";
import { keptNote, stoppedNote } from "../writes/useKeyedWrite";
import { useWrites } from "../writes/write-store";
import { DocumentName } from "./ApprovalDocumentPicks";
import { answerAskInput, keptAnswerText } from "./answer-ask";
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
import { useAskSubmitGuard } from "./second-press";
import { formRefusalVersionsOf } from "./useAskAnswerForm";

export type RequestDocument = {
  readonly document: AskApprovalDocument;
  readonly read: PageRead;
  readonly textRefused: boolean;
} & (
  | { readonly artifact?: undefined; readonly state: "pending" | "failed" }
  | { readonly artifact: Artifact; readonly state: "approved" | "awaiting" }
);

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
  const named = documents.map(({ artifact_id, version }) => ({
    ...versionTextQuery(artifact_id, version),
    enabled: false,
  }));
  useQueries({ queries: named });
  const texts = useReadStates(named.map(({ queryKey }) => queryKey));
  return documents.map((document, index): RequestDocument => {
    const read = reads[index] as PageRead;
    const asked = { document, read, textRefused: texts[index]?.kind === "refused" };
    const artifact = results[index]?.data;
    if (read.replaced) return { ...asked, state: "failed" };
    if (artifact === undefined) return { ...asked, state: "pending" };
    const { approval } = artifact;
    const approved = approval?.state === "approved" && approval.version === document.version;
    return { ...asked, artifact, state: approved ? "approved" : "awaiting" };
  });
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
  readonly name: string;
  readonly text: VersionTextState;
  readonly version: number | undefined;
}

export interface RequestHold {
  readonly otherVersion?: true;
  readonly quiet: boolean;
  readonly words: string;
}

export function requestHold(
  documents: readonly RequestDocument[],
  { artifactId, name, text, version }: RequestShown
): RequestHold | null {
  const shown = documents.find(({ document }) => document.artifact_id === artifactId);
  if (shown?.read.kind === "refused") {
    return { quiet: false, words: APPROVAL_REQUEST_WORDS.unreadable };
  }
  if (documents.some(({ read }) => read.kind === "refused")) {
    return { quiet: false, words: APPROVAL_REQUEST_WORDS.unreadable_other };
  }
  const named = shown?.document.version;
  if (version !== undefined && named !== undefined && named !== version) {
    return {
      otherVersion: true,
      quiet: false,
      words: `You are reading version ${version} of ${name}. This request is for version ${named}.`,
    };
  }
  if (shown?.textRefused) return { quiet: false, words: APPROVAL_REQUEST_WORDS.unreadable };
  if (documents.some(({ textRefused }) => textRefused)) {
    return { quiet: false, words: APPROVAL_REQUEST_WORDS.unreadable_other };
  }
  if (text === "drawn") return null;
  return {
    quiet: true,
    words: APPROVAL_REQUEST_WORDS[text === "failed" ? "text_failed" : "text_loading"],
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

function approvalFailureMessage(error: Error): string {
  if (error instanceof ApiError) {
    return error.code === "ASK_EDITED" ? APPROVAL_REQUEST_WORDS.edited : error.message;
  }
  return APPROVAL_REQUEST_WORDS.failed;
}

function readRequestAgain(queryClient: QueryClient, approval: AskApproval | undefined): void {
  for (const { artifact_id } of approvalDocuments(approval)) {
    void queryClient.invalidateQueries({ queryKey: ["artifact", artifact_id] });
  }
  void queryClient.invalidateQueries({ queryKey: inboxKey });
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
  const refusalSurface = useRefusalSurface();
  const formRefusalKey = requestRefusalKey(ask.id);
  const versions = formRefusalVersionsOf(ask);
  const approveButton = useRef<HTMLButtonElement>(null);
  const keptNotice = useRef<HTMLDivElement>(null);
  const [keptRefusal, setKeptRefusal] = useState<{
    readonly askId: string;
    readonly error: Error;
  } | null>(null);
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
  const approve = useOutstandingAnswerWrite<Ask, ApprovePress>(AskAnswerWritesContext, ask.id, {
    covers: (press) => press.covers,
    drawnFor: approvalSubject(ask.id),
    label: (press) => `Approval of ${press.names}`,
    made: APPROVAL_REQUEST_WORDS.made,
    request: (press) =>
      answerAskRequest(press.ask.id, answerAskInput(press.ask, ["Approve"], press.note)),
    scope: "request-approval",
    subject: (press) => approvalSubject(press.ask.id),
    onError: (error, press) => {
      if (isSpecFormRefusal(error)) {
        setFormRefusal(requestRefusalKey(press.ask.id), { error, press: press.at });
      }
      if (error instanceof ApiError && error.code === "ASK_EDITED") {
        settlePress(press.at);
        readRequestAgain(queryClient, press.ask.approval);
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
        readRequestAgain(queryClient, ask.approval);
      }
      setKeptRefusal({ askId: ask.id, error });
      return false;
    },
    onKeptSuccess: (answered, write, body) => {
      dropSentNote(
        ask.id,
        answered === null ? keptAnswerText(body) : (answered.answer?.text ?? "")
      );
      settlePress(pressOfKeptRetry(queryClient, write.id, refusalSurface, versions));
      setKeptRefusal(null);
      setFormRefusal(formRefusalKey, undefined);
      onAnswered(ask.id);
      invalidateRequestReviewReads(queryClient, ask, artifact);
    },
    onSettled: () => submitGuard.release(),
    onSuccess: (_answered, press) => {
      setKeptRefusal(null);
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
    !isSpecFormRefusal(approve.error)
      ? approve.error
      : undefined;
  const keptError =
    keptRefusal !== null && keptRefusal.askId === ask.id ? keptRefusal.error : undefined;
  const refusal = ownRefusal ?? keptError;
  const ownStop =
    ownRefusal === undefined
      ? undefined
      : stoppedNote(approve, APPROVAL_REQUEST_WORDS.what, APPROVAL_REQUEST_WORDS.made);
  const pending = approve.isPending || approve.keptPending;
  const writes = useWrites();
  const keptRetryRefusal = useRetryRefusal(approve.kept?.id);
  return (
    <>
      {requestAwaitsDecision(documents) ? (
        <RefusableButton
          busy={pending ? APPROVAL_REQUEST_WORDS.approving : undefined}
          held={held || reading}
          look="card"
          onPress={() =>
            submitGuard.guard("approve", () => {
              setKeptRefusal(null);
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
      {ownStop !== undefined ? (
        <div className="basis-full min-w-0">
          <QueryError
            message={ownStop}
            onRetry={() => submitGuard.retryLast("approve", approve)}
            refusal={hold}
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
            submitGuard.press("approve", () => {
              pressOn(
                refusalSurface,
                versions,
                (node) => button?.contains(node) === true || notice?.contains(node) === true,
                { id: kept.id, queryClient },
                answerFormOf(notice)
              );
              kept.retry();
            });
          }}
          ref={keptNotice}
          refusal={hold ?? keptRetryRefusal}
        />
      )}
    </>
  );
}
