import { useQueries, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { ApiError, api } from "../../api/client";
import type { Ask, AskApproval, AskApprovalDocument, InboxRow } from "../../api/types";
import { approvalPillClassName } from "../../components/Pill";
import {
  dangerText,
  primaryButtonBg,
  primaryButtonDisabled,
  primaryButtonEnabledHoverBg,
  successText,
  textMutedOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/classes";
import { answerAskInput } from "./answer-ask";
import { type AskPress, useOutstandingAnswerWrite } from "./outstanding-answers";
import { artifactQueryOptions } from "./PaneDocument";

/** The words of the request's documents and of its Approve. */
export const APPROVAL_REQUEST_WORDS = Object.freeze({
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

/** One document an approval request covers, at the version the request names, and whether it
 *  stands approved at that version: undefined while its read is out. */
export interface RequestDocument {
  readonly approved: boolean | undefined;
  readonly document: AskApprovalDocument;
}

/** Every document an approval request covers, each at the version it names: its own list, or
 *  the one document a Dispatch older than the list names on the request itself. */
function documentsOf(approval: AskApproval): readonly AskApprovalDocument[] {
  return (
    approval.documents ?? [
      {
        artifact_id: approval.artifact_id,
        name: approval.name,
        requested_version: approval.requested_version,
        version: approval.version,
      },
    ]
  );
}

/**
 * The documents an approval request covers, each with whether it stands approved at the version
 * the request names, read under the document page's own key (`artifactQueryOptions`), which the
 * column's read of the request's first document shares. `enabled` holds every read until the
 * column has settled on the request, as its own read of that document does.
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
    const read = reads[index]?.data;
    return {
      approved:
        read === undefined
          ? undefined
          : read.approval?.state === "approved" && read.approval.version === document.version,
      document,
    };
  });
}

/** Whether any document of the request waits on the reader's review. */
export function awaitsReview(documents: readonly RequestDocument[]): boolean {
  return documents.some(({ approved }) => approved === false);
}

/** A document's name as a phone's strip says it: without its extension, its first letter
 *  capital, so "verification.md" reads "Verification". */
function stripName(name: string): string {
  const bare = name.replace(/\.[a-z0-9]+$/i, "");
  return `${bare.charAt(0).toUpperCase()}${bare.slice(1)}`;
}

/**
 * The request's state on a phone's reading strip (`PaneHead`'s `mark`) while a document of it
 * waits on the reader: which one, at the version the request names, in the awaiting pill's
 * colour, or how many. The strip drew the request's first document's chip alone, so a request
 * whose spec stays approved while its Verification document waits read "Approved v1" there, the
 * fault this column fixes (dispatch://INFRA-6757/spec#b-r-approve). One line, as wide as that
 * chip: at 390 px the strip holds the item's key beside about 110 px of mark, and "Verification
 * v2 awaits you" whole, 172 px, pushed the key under it and More off the screen. So "awaits you"
 * is read out and shown as the mark's title, and the pill shows the document and its version.
 */
export function RequestAwaits({ documents }: { documents: readonly RequestDocument[] }): ReactNode {
  const waiting = documents.filter(({ approved }) => approved === false);
  const only = waiting.length === 1 ? waiting[0] : undefined;
  // Several waiting documents fit as a count; one is named, its "awaits you" read out alone.
  const shown =
    only === undefined
      ? `${waiting.length} ${APPROVAL_REQUEST_WORDS.await_you}`
      : `${stripName(only.document.name)} v${only.document.version}`;
  return (
    <span
      className={`${approvalPillClassName("awaiting", "compact")} whitespace-nowrap`}
      data-request-awaits=""
      title={only === undefined ? shown : `${shown} ${APPROVAL_REQUEST_WORDS.awaits_you}`}
    >
      {shown}
      {only === undefined ? null : (
        <span className="sr-only">{` ${APPROVAL_REQUEST_WORDS.awaits_you}`}</span>
      )}
    </span>
  );
}

/** The press of Approve: the request it answers, at the revision the column drew, and its
 *  documents' names for the shell's pending-writes indicator. */
interface ApprovePress extends AskPress {
  readonly ask: Ask;
  readonly names: string;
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
 * The answer is the reader's own, as a card's is (`useOutstandingAnswerWrite`): the row leaves
 * the Inbox as it goes and comes back if Dispatch refuses it, and the ask is held under the
 * column while the answer is out or refused, so the column shows the refusal.
 */
export function ApprovalRequestReview({
  ask,
  documents,
  onAnswered,
}: {
  ask: InboxRow;
  documents: readonly RequestDocument[];
  /** The reader's approval landed; the list selects the next row. */
  onAnswered: (askId: string) => void;
}): ReactNode {
  const queryClient = useQueryClient();
  const approve = useOutstandingAnswerWrite<Ask, ApprovePress>({
    label: (press) => `Approval of ${press.names}`,
    method: "POST",
    write: (press, bounds) =>
      api.answerAsk(press.ask.id, answerAskInput(press.ask, ["Approve"], ""), bounds),
    onError: (error, press) => {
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
    onSuccess: (_answered, press) => {
      onAnswered(press.ask.id);
      for (const document of press.ask.approval === undefined
        ? []
        : documentsOf(press.ask.approval)) {
        void queryClient.invalidateQueries({ queryKey: ["artifact", document.artifact_id] });
        void queryClient.invalidateQueries({
          queryKey: ["artifact-reviews", document.artifact_id],
        });
      }
      if (press.ask.issue_key !== null) {
        void queryClient.invalidateQueries({ queryKey: ["issue", press.ask.issue_key] });
        void queryClient.invalidateQueries({ queryKey: ["artifacts", press.ask.issue_key] });
        void queryClient.invalidateQueries({ queryKey: ["asks", press.ask.issue_key] });
      }
    },
  });
  const refusal = approve.isError ? approve.error : null;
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
            approve.mutate({
              ask,
              names: documents.map(({ document }) => document.name).join(" and "),
            });
          }}
          type="button"
        >
          {approve.isPending ? APPROVAL_REQUEST_WORDS.approving : APPROVAL_REQUEST_WORDS.approve}
        </button>
      ) : null}
      {refusal === null ? null : (
        <p className={`basis-full text-sm whitespace-pre-line ${dangerText}`} role="alert">
          {refusal instanceof ApiError && refusal.code === "ASK_EDITED"
            ? APPROVAL_REQUEST_WORDS.edited
            : refusal instanceof ApiError
              ? refusal.message
              : APPROVAL_REQUEST_WORDS.failed}
        </p>
      )}
    </>
  );
}
