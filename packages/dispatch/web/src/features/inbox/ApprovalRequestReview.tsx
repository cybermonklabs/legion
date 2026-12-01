import { hashKey, type QueryClient, useQueries, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { ApiError, api, isSpecFormRefusal } from "../../api/client";
import { inboxQuery } from "../../api/queries";
import type { Artifact, Ask, AskApproval, AskApprovalDocument, InboxRow } from "../../api/types";
import { approvalPillClassName } from "../../components/Pill";
import {
  formatVersionedLabel,
  StripVersionedText,
  type VersionedLabel,
} from "../../components/strip-text";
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
import {
  approvalDocuments,
  approvalRefusalRead,
  type FormRefusalPress,
  pressOn,
  requestRefusalKey,
  setFormRefusal,
  useFormRefusal,
  useRefusalSurface,
} from "../doc/form-refusals";
import { reviewReadKeys } from "../doc/review-reads";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { answerAskInput } from "./answer-ask";
import { type AskPress, useOutstandingAnswerWrite } from "./outstanding-answers";
import { askArtifactId, invalidateOwnerReads } from "./owner-reads";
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

/** One requested document and its approval state at the named version. */
interface RequestDocument {
  readonly document: AskApprovalDocument;
  readonly state: "pending" | "failed" | "approved" | "awaiting";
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

/** Draw Approve for a known waiting document or a failed read. The server decides the answer. */
function awaitsReview(documents: readonly RequestDocument[]): boolean {
  return documents.some(({ state }) => state === "awaiting" || state === "failed");
}

/** Whether each document was read and stands approved at the requested version. */
export function requestDocumentsApproved(documents: readonly RequestDocument[]): boolean {
  return documents.length > 0 && documents.every(({ state }) => state === "approved");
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
 * nothing. The name ends in an ellipsis or moves to a clipped line, but the version stays whole.
 * The title and screen reader text keep the full label, including "awaits you" after the version.
 */
export function RequestAwaits({ documents }: { documents: readonly RequestDocument[] }): ReactNode {
  const waiting = documents.filter(({ state }) => state === "awaiting");
  if (waiting.length === 0) return null;
  const only = waiting.length === 1 ? waiting[0] : undefined;
  const parts: VersionedLabel =
    only === undefined
      ? { before: `${waiting.length} ${APPROVAL_REQUEST_WORDS.await_you}` }
      : { before: stripName(only.document.name), version: only.document.version };
  const label = formatVersionedLabel(parts);
  return (
    <span
      className={approvalPillClassName("awaiting", "strip")}
      data-request-awaits=""
      title={only === undefined ? label : `${label} ${APPROVAL_REQUEST_WORDS.awaits_you}`}
    >
      <StripVersionedText {...parts} />
      {only === undefined ? null : (
        <span className="sr-only">{` ${APPROVAL_REQUEST_WORDS.awaits_you}`}</span>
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

/** Refresh the reads that the request's stored reviews make stale, each once: the ask's owner's
 *  (`invalidateOwnerReads`, which also reads the Inbox again) and each document's
 *  (`reviewReadKeys`). A document whose read the client does not hold takes its owner from the
 *  request's lead document, `lead`, which shares it. */
function invalidateRequestReviewReads(queryClient: QueryClient, ask: Ask, lead: Artifact): void {
  invalidateOwnerReads(queryClient, ask);
  const seen = new Set([hashKey(inboxQuery().queryKey)]);
  if (ask.issue_key === null) {
    seen.add(hashKey(["artifact", askArtifactId(ask)]));
  } else {
    seen.add(hashKey(["issue", ask.issue_key]));
    seen.add(hashKey(["asks", ask.issue_key]));
  }

  for (const { artifact_id: id } of approvalDocuments(ask.approval)) {
    const document = queryClient.getQueryData<Artifact>(["artifact", id]) ?? {
      id,
      issue_key: lead.issue_key,
      project: lead.project,
      slug: id === lead.id ? lead.slug : undefined,
    };
    for (const queryKey of reviewReadKeys(document)) {
      const key = hashKey(queryKey);
      if (seen.has(key)) continue;
      seen.add(key);
      void queryClient.invalidateQueries({ queryKey });
    }
  }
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
  const chipRead = approvalRefusalRead(artifact);
  const chipShowsFormRefusal = chipRead.key === formRefusalKey && chipRead.versions === versions;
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
        for (const { artifact_id } of approvalDocuments(press.ask.approval)) {
          void queryClient.invalidateQueries({ queryKey: ["artifact", artifact_id] });
        }
      }
    },
    onSettled: () => submitGuard.release(),
    onSuccess: (_answered, press) => {
      setFormRefusal(requestRefusalKey(press.ask.id), undefined);
      onAnswered(press.ask.id);
      invalidateRequestReviewReads(queryClient, press.ask, artifact);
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
