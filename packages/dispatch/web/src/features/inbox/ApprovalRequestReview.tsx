import { useQueries, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { ApiError, api, isSpecFormRefusal } from "../../api/client";
import type { Artifact, Ask, AskApproval, AskApprovalDocument, InboxRow } from "../../api/types";
import { approvalPillClassName } from "../../components/Pill";
import { TruncatedText } from "../../components/TruncatedText";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import {
  dangerText,
  primaryButtonBg,
  primaryButtonDisabled,
  primaryButtonEnabledHoverBg,
  successText,
  textMutedOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/classes";
import { approvalVersionsOf } from "../doc/ApprovalChip";
import {
  approvalRefusalKey,
  type FormRefusalPress,
  pressOn,
  requestRefusalKey,
  setFormRefusal,
  useFormRefusal,
  useRefusalSurface,
} from "../doc/form-refusals";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { answerAskInput } from "./answer-ask";
import { type AskPress, useOutstandingAnswerWrite } from "./outstanding-answers";
import { invalidateOwnerReads } from "./owner-reads";
import { artifactQueryOptions } from "./PaneDocument";
import { formRefusalVersionsOf } from "./useAskAnswerForm";

/** The words of the request's documents and of its Approve. */
const APPROVAL_REQUEST_WORDS = Object.freeze({
  approve: "Approve",
  approved: "Approved",
  approving: "Approving…",
  awaiting: "Awaiting approval",
  /** After a count on a phone's reading strip: "2 await you". */
  await_you: "await you",
  /** After one document's name and version on a phone's reading strip, read out and in its
   *  title: "Verification v2 awaits you". */
  awaits_you: "awaits you",
  documents: "Documents of this request",
  /** Dispatch's `ASK_EDITED`: a document of the request has a version the reader was not shown. */
  edited:
    "Nothing was approved: a document of this request changed after it was drawn here. Read the versions it names now, then approve again.",
  failed: "Could not send your approval.",
} as const);

/** One requested document and whether it stands approved at the named version.
 *  `approved` is undefined while its read is pending or failed. */
export interface RequestDocument {
  readonly approved: boolean | undefined;
  readonly document: AskApprovalDocument;
  /** The document read ended in an error. */
  readonly failed: boolean;
}

/** The documents an approval request covers, or its own document when it lists none. */
function documentsOf(approval: AskApproval): readonly AskApprovalDocument[] {
  const { documents } = approval;
  if (documents !== null && documents !== undefined && documents.length > 0) return documents;
  return [
    {
      artifact_id: approval.artifact_id,
      name: approval.name,
      requested_version: approval.requested_version,
      version: approval.version,
    },
  ];
}

/**
 * Each requested document's approval state and read failure. Reads use the document page's
 * own key (`artifactQueryOptions`), which the column's lead document shares. `enabled` holds
 * these reads until the column has read the lead document.
 *
 * A request's first document alone does not say whether the request still waits on the reader:
 * a request of a spec and its Verification document, whose spec was approved before the request
 * or carried since, leaves the spec approved while the Verification document waits.
 */
export function useRequestDocuments(
  approval: AskApproval | undefined,
  enabled: boolean
): readonly RequestDocument[] {
  const documents = approval === undefined ? [] : documentsOf(approval);
  const reads = useQueries({
    queries: documents.map((document) => ({
      ...artifactQueryOptions(document.artifact_id),
      enabled,
    })),
  });
  return documents.map((document, index) => {
    const read = reads[index];
    const artifact = read?.data;
    const failed = read?.isError ?? false;
    return {
      approved:
        failed || artifact === undefined
          ? undefined
          : artifact.approval?.state === "approved" &&
            artifact.approval.version === document.version,
      document,
      failed,
    };
  });
}

/** Draw Approve for a known waiting document or a failed read. The server decides the answer. */
function awaitsReview(documents: readonly RequestDocument[]): boolean {
  return documents.some(({ approved, failed }) => approved === false || failed);
}

/** Whether each document was read and stands approved at the requested version. */
export function requestDocumentsApproved(documents: readonly RequestDocument[]): boolean {
  return documents.length > 0 && documents.every(({ approved }) => approved === true);
}

/** A document's name as a phone's strip says it: without its extension, its first letter
 *  capital, so "verification.md" reads "Verification". It does not use the new page's
 *  `sentenceCase`: `page-words.ts` belongs to the new page, and no chunk of today's pages may
 *  hold it (`web/scripts/today-chunks.ts`, rule 1). */
function stripName(name: string): string {
  const bare = name.replace(/\.[a-z0-9]+$/i, "");
  return `${bare.charAt(0).toUpperCase()}${bare.slice(1)}`;
}

/**
 * The phone strip's mark for a request of multiple documents. It shows the name and version of
 * one document known to wait, or a count if several wait. Pending and failed reads contribute
 * nothing. The name or count can end in an ellipsis, but the version stays whole. The title
 * and screen reader text keep the full label, including "awaits you" after a document's version.
 */
export function RequestAwaits({ documents }: { documents: readonly RequestDocument[] }): ReactNode {
  const waiting = documents.filter(({ approved }) => approved === false);
  if (waiting.length === 0) return null;
  const only = waiting.length === 1 ? waiting[0] : undefined;
  const label =
    only === undefined
      ? `${waiting.length} ${APPROVAL_REQUEST_WORDS.await_you}`
      : stripName(only.document.name);
  const version = only === undefined ? "" : ` v${only.document.version}`;
  return (
    <span
      className={approvalPillClassName("awaiting", "compact")}
      data-request-awaits=""
      title={only === undefined ? label : `${label}${version} ${APPROVAL_REQUEST_WORDS.awaits_you}`}
    >
      <TruncatedText className="min-w-0">{label}</TruncatedText>
      {only === undefined ? null : (
        <>
          <span className="shrink-0 whitespace-pre">{version}</span>
          <span className="sr-only">{` ${APPROVAL_REQUEST_WORDS.awaits_you}`}</span>
        </>
      )}
    </span>
  );
}

/** The press of Approve: the request at the revision the column drew, the surface and document
 *  versions the form refusal answers, and the document names for the pending-writes indicator. */
interface ApprovePress extends AskPress {
  readonly at: FormRefusalPress;
  readonly names: string;
}

function approvalFailureMessage(error: Error): string {
  if (error instanceof SendStoppedError) {
    return stoppedWriteNote("your approval", "recorded", {
      anew: "Pressing Approve again sends a new approval.",
    });
  }
  if (error instanceof ApiError) {
    return error.code === "ASK_EDITED" ? APPROVAL_REQUEST_WORDS.edited : error.message;
  }
  return APPROVAL_REQUEST_WORDS.failed;
}

/**
 * An approval request in the Inbox's reading column (dispatch://INFRA-6757/spec#b-r-approve):
 * each document it covers, with the version the request names and its own state, and Approve
 * while any of them waits on the reader's review.
 *
 * Approve answers the request as Dashboard's card answers it, `POST /api/v1/asks/{id}/answer`
 * with `expected_edited_at` at the revision of the request the column drew (`answerAskInput`).
 * Dispatch then reviews every document the request names, each at the version it names, in one
 * write, under its own rules of who may approve. A new version of any of them moves the request
 * and its revision, so an answer to the revision drawn is refused `ASK_EDITED` and stores no
 * review: the column says so, reads the Inbox again, and offers the request at its new versions.
 * Any other refusal is shown in Dispatch's own words, and nothing more is written.
 *
 * A form refusal (`SPEC_FORM`) is kept for the request and the versions judged. If the lead
 * document's header chip reads that key at those versions, it shows the refusal and opens
 * Request changes with Dispatch's reason. Otherwise the request's own alert shows the refusal.
 *
 * The answer is the reader's own, as a card's is (`useOutstandingAnswerWrite`): the row leaves
 * the Inbox as it goes and comes back if Dispatch refuses it, and the ask is held under the
 * column while the answer is out or refused, so the column shows the refusal.
 */
export function ApprovalRequestReview({
  artifact,
  ask,
  documents,
  onAnswered,
}: {
  artifact: Artifact;
  ask: InboxRow;
  documents: readonly RequestDocument[];
  /** The reader's approval landed; the list selects the next row. */
  onAnswered: (askId: string) => void;
}): ReactNode {
  const queryClient = useQueryClient();
  const submitGuard = useSubmitGuard();
  const refusalSurface = useRefusalSurface();
  const formRefusalKey = requestRefusalKey(ask.id);
  const versions = formRefusalVersionsOf(ask);
  const formRefusal = useFormRefusal(formRefusalKey, versions);
  const chipShowsFormRefusal =
    approvalRefusalKey(artifact.approval, artifact.id) === formRefusalKey &&
    approvalVersionsOf(artifact) === versions;
  const approve = useOutstandingAnswerWrite<Ask, ApprovePress>({
    label: (press) => `Approval of ${press.names}`,
    method: "POST",
    write: (press, bounds) =>
      api.answerAsk(press.ask.id, answerAskInput(press.ask, ["Approve"], ""), bounds),
    onError: (error, press) => {
      if (isSpecFormRefusal(error)) {
        setFormRefusal(requestRefusalKey(press.ask.id), { error, press: press.at });
      }
      if (error instanceof ApiError && error.code === "ASK_EDITED") {
        // The Inbox read holds the request at its new revision and versions, and each document
        // its new state; the useOutstandingAnswerWrite above has read the Inbox again already.
        for (const document of press.ask.approval === undefined
          ? []
          : documentsOf(press.ask.approval)) {
          void queryClient.invalidateQueries({ queryKey: ["artifact", document.artifact_id] });
        }
      }
    },
    onSettled: () => submitGuard.release(),
    onSuccess: (_answered, press) => {
      setFormRefusal(requestRefusalKey(press.ask.id), undefined);
      onAnswered(press.ask.id);
      invalidateOwnerReads(queryClient, press.ask);
      for (const document of press.ask.approval === undefined
        ? []
        : documentsOf(press.ask.approval)) {
        void queryClient.invalidateQueries({ queryKey: ["artifact", document.artifact_id] });
        void queryClient.invalidateQueries({
          queryKey: ["artifact-reviews", document.artifact_id],
        });
      }
      if (press.ask.issue_key !== null) {
        void queryClient.invalidateQueries({ queryKey: ["artifacts", press.ask.issue_key] });
      }
    },
  });
  const refusal =
    approve.isError && !isSpecFormRefusal(approve.error)
      ? approve.error
      : chipShowsFormRefusal
        ? undefined
        : formRefusal;
  return (
    <>
      <ul
        aria-label={APPROVAL_REQUEST_WORDS.documents}
        className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs"
      >
        {documents.map(({ approved, document }) => (
          <li data-request-document={document.artifact_id} key={document.artifact_id}>
            <span className={`font-medium ${textSecondaryOnCanvas}`}>{document.name}</span>{" "}
            <span className={textMutedOnCanvas}>v{document.version}</span>
            {approved === undefined ? null : (
              <span className={approved ? successText : textMutedOnCanvas}>
                {` · ${approved ? APPROVAL_REQUEST_WORDS.approved : APPROVAL_REQUEST_WORDS.awaiting}`}
              </span>
            )}
          </li>
        ))}
      </ul>
      {awaitsReview(documents) ? (
        <button
          // While the answer is out a press does nothing, and the button keeps the focus: a
          // `disabled` button drops it to the page.
          aria-disabled={approve.isPending || undefined}
          className={`min-h-11 rounded-lg px-3 py-2 text-sm font-medium md:min-h-8 md:py-1 ${primaryButtonBg} ${primaryButtonEnabledHoverBg} ${primaryButtonDisabled}`}
          data-approval-request-approve=""
          onClick={() => {
            if (approve.isPending) return;
            submitGuard.guard(() => {
              setFormRefusal(formRefusalKey, undefined);
              approve.mutate({
                ask,
                at: pressOn(refusalSurface, versions),
                names: documents.map(({ document }) => document.name).join(" and "),
              });
            });
          }}
          type="button"
        >
          {approve.isPending ? APPROVAL_REQUEST_WORDS.approving : APPROVAL_REQUEST_WORDS.approve}
        </button>
      ) : null}
      {refusal === undefined ? null : (
        <p className={`basis-full text-sm whitespace-pre-line ${dangerText}`} role="alert">
          {approvalFailureMessage(refusal)}
        </p>
      )}
    </>
  );
}
