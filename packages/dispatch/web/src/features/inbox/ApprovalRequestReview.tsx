import { hashKey, type QueryClient, useQueries, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useRef, useState } from "react";

import { ApiError, answerAskRequest, isSpecFormRefusal } from "../../api/client";
import type { Artifact, Ask, AskApproval, AskApprovalDocument, InboxRow } from "../../api/types";
import { heldPress } from "../../components/held-press";
import { InboxOpenTextBox } from "../../components/InboxOpenTextBox";
import { approvalPillClassName } from "../../components/Pill";
import { QueryError } from "../../components/QueryError";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { useInboxOpenElementTiming } from "../../lib/inbox-open-paint";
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
  pressOfKeptRetry,
  pressOn,
  requestRefusalKey,
  setFormRefusal,
  settlePress,
  useFormRefusal,
  useRefusalSurface,
} from "../doc/form-refusals";
import { reviewReadKeys } from "../doc/review-reads";
import { WRAPPING_NAME_CLASS } from "../refs/byline-classes";
import { KeptWriteNotice } from "../writes/KeptWriteNotice";
import { LateStatus } from "../writes/LateStatus";
import { keptNote, stoppedNote } from "../writes/useKeyedWrite";
import { stillSendingText } from "../writes/write-words";
import { answerAskInput } from "./answer-ask";
import type { AskPress } from "./ask-writes";
import { startPressRead } from "./inbox-row-reads";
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
  what: "your approval",
} as const);

interface RequestDocument {
  readonly document: AskApprovalDocument;
  readonly state: "pending" | "failed" | "approved" | "awaiting";
}

export function useRequestDocuments(
  approval: AskApproval | undefined,
  enabled: boolean
): { readonly documents: readonly RequestDocument[]; readonly terminal: boolean } {
  const documents = approvalDocuments(approval);
  const reads = useQueries({
    queries: documents.map((document) => ({
      ...artifactQueryOptions(document.artifact_id),
      enabled,
    })),
  });
  return {
    documents: documents.map((document, index): RequestDocument => {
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
    }),
    terminal: reads.every(
      (read) => !read.isPending && (!read.isError || read.fetchStatus === "idle")
    ),
  };
}

export function startRequestDocumentReads(
  client: QueryClient,
  approval: AskApproval | undefined
): void {
  if (approval === undefined) return;
  const ids = new Set([
    approval.artifact_id,
    ...approvalDocuments(approval).map(({ artifact_id }) => artifact_id),
  ]);
  for (const id of ids) startPressRead(client, artifactQueryOptions(id));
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
  const identifier = useInboxOpenElementTiming();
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
  const attributes = {
    "data-request-awaits": "",
    title: only ? `${label} ${APPROVAL_REQUEST_WORDS.awaits_you}` : label,
  };
  const className = approvalPillClassName("awaiting", "compact");
  const words = (
    <>
      {label}
      {only ? <span className="sr-only">{` ${APPROVAL_REQUEST_WORDS.awaits_you}`}</span> : null}
    </>
  );
  return identifier === undefined ? (
    <span className={className} {...attributes}>
      {words}
    </span>
  ) : (
    <InboxOpenTextBox
      attributes={attributes}
      className={className}
      identifier={identifier}
      shows={[attributes.title]}
    >
      {words}
    </InboxOpenTextBox>
  );
}

function RequestDocumentItem({ document, state }: RequestDocument): ReactNode {
  const identifier = useInboxOpenElementTiming();
  const words =
    state === "pending" || state === "failed" ? null : ` · ${APPROVAL_REQUEST_WORDS[state]}`;
  const tone = state === "approved" ? successText : textMutedOnCanvas;
  return (
    <li data-request-document={document.artifact_id}>
      <span className={`font-medium ${textSecondaryOnCanvas}`}>{document.name}</span>{" "}
      <span className={textMutedOnCanvas}>v{document.version}</span>
      {words === null ? null : identifier === undefined ? (
        <span className={tone}>{words}</span>
      ) : (
        <InboxOpenTextBox
          className={`${WRAPPING_NAME_CLASS} ${tone}`}
          identifier={identifier}
          shows={[words]}
        >
          {words}
        </InboxOpenTextBox>
      )}
    </li>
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
  const approveWords = pending ? APPROVAL_REQUEST_WORDS.approving : APPROVAL_REQUEST_WORDS.approve;
  const identifier = useInboxOpenElementTiming();
  return (
    <>
      <ul
        aria-label={APPROVAL_REQUEST_WORDS.documents}
        className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs"
      >
        {documents.map((each) => (
          <RequestDocumentItem {...each} key={each.document.artifact_id} />
        ))}
      </ul>
      {awaitsReview(documents) ? (
        // biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged
        <button
          className={`min-h-11 rounded-lg px-3 py-2 text-sm font-medium md:min-h-8 md:py-1 ${primaryButtonBg} ${primaryButtonEnabledHoverBg} ${primaryButtonDisabled}`}
          data-approval-request-approve=""
          ref={approveButton}
          {...heldPress(pending, () =>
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
          {identifier === undefined ? (
            approveWords
          ) : (
            <InboxOpenTextBox className="block" identifier={identifier} shows={[approveWords]}>
              {approveWords}
            </InboxOpenTextBox>
          )}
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
      {ownStop !== undefined ? (
        <div className="basis-full min-w-0">
          <QueryError
            message={ownStop}
            onRetry={() => submitGuard.retryLast(approve)}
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
          ref={keptNotice}
        />
      )}
    </>
  );
}
