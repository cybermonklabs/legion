import { useQueries } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { artifactQueryOptions } from "../../api/queries";
import type { Artifact, AskApproval, AskApprovalDocument } from "../../api/types";
import { approvalPillClassName } from "../../components/Pill";
import { usePageWords, useTooltips } from "../../components/tooltips";
import { pageStateText, successText, textMutedOnCanvas } from "../../theme/classes";
import { pageMutedText, pageQuietText, textSecondaryOnCanvas } from "../../theme/shell-classes";
import { ApprovalChip } from "../doc/ApprovalChip";
import { approvalDocuments } from "../doc/form-refusals";

/** The words of the request's documents. */
export const APPROVAL_REQUEST_WORDS = Object.freeze({
  approved: "Approved",
  awaiting: "Awaiting approval",
  /** After a count on a phone's reading strip: "2 await you". */
  await_you: "await you",
  /** After one document's name and version on a phone's reading strip, read out and in its
   *  title: "Verification v2 awaits you". */
  awaits_you: "awaits you",
  documents: "Documents of this request",
  /** A read of a document of the request, or of one of its versions, that failed: the panel
   *  keeps what it drew and says this over it, with Retry (the plan's states with timing). */
  read_failed: "Could not open that version of the document.",
} as const);

/** Each colour the request's state draws inside `NoTooltips`, the new issue page's: a
 *  document's name in the page's muted ink, its version and what it awaits in the quiet grey,
 *  and an approved document in the page's passed colour. They stand in a table, as the card's
 *  other parts' do, because `theme/text-on-background.test.ts` pairs each text class with the
 *  nearest ground of the same file across both branches of a ternary. */
const ON_PAGE = {
  approved: pageStateText.passed,
  name: pageMutedText,
  quiet: pageQuietText,
} as const;

/** One document the request covers, with its approval at that version once the read answers. */
export interface RequestDocument {
  readonly approved: boolean | undefined;
  readonly failed: boolean;
  readonly document: AskApprovalDocument;
}

/** What the request's state reads of the row it is drawn for: the Inbox's row, or the issue's
 *  asks read, which a card on the issue page is seeded from (`issue-page/AskRowCard.tsx`). */
export interface ApprovalStateAsk {
  readonly approval?: AskApproval;
  readonly kind: string;
  /** Whether the request is still open: a settled one has no answer of the card's to make, so
   *  the chip carries its own Approve and Request changes (the design's 9.5). */
  readonly state?: string;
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
  const documents = approvalDocuments(approval);
  const reads = useQueries({
    queries: documents.map((document) => ({
      ...artifactQueryOptions(document.artifact_id),
      enabled,
    })),
  });
  return documents.map((document, index) => {
    const result = reads[index];
    const read = result?.data;
    return {
      approved:
        read === undefined
          ? undefined
          : read.approval?.state === "approved" && read.approval.version === document.version,
      failed: result?.isError === true,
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
    // The pill gives way before the issue the strip names does: its words are cut after their
    // first letters where the strip is short of room, and the whole of them stays its title
    // and its accessible name (the triage's item 3).
    <span
      className={`${approvalPillClassName("awaiting", "compact")} min-w-0 truncate`}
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

/**
 * An approval request's state in the card (dispatch://INFRA-6758; the design's Part 2, 9.6 row
 * 2): the document's own chip - "Awaiting approval of spec.md v2 and verification.md v1",
 * "Approved v1", "Approved by plan review v1", "Changes requested", "Approved v1 · changed
 * since" - and each document the request covers at the version it names, with whether it stands
 * approved.
 *
 * The chip carries its own Approve and Request changes only once no document of the request
 * waits on the reader: while one does, the card's own Approve and request for changes answer
 * the request, under the thread (`ask-body/AskBody.tsx`), and two pairs of the same controls
 * would stand on the one card. A stale approval has no open request, so the chip's "Approve
 * v2" is the one way to approve the version written since (design 9.5).
 */
export function ApprovalState({
  artifact,
  ask,
  onReviewFailed,
  onReviewed,
  onReviewSent,
}: {
  /** The request's first document, once the column has read it. */
  artifact: Artifact | undefined;
  ask: ApprovalStateAsk;
  /** The chip's request for changes was refused, so the row the press named as leaving stays
   *  (`ReadingPaneHead`'s `HeadReviews`). */
  onReviewFailed?: () => void;
  /** Dispatch has recorded the reader's review, so the host that selected this request moves on
   *  to the next question, as it does for an answer (`ReadingPane`'s `onAnswered`). */
  onReviewed?: () => void;
  /** The chip's request for changes was sent, which takes the ask's row out of the reader's
   *  list: the Inbox hears it from the press (`HeadReviews`). */
  onReviewSent?: () => void;
}): ReactNode {
  const approval = ask.kind === "approval" ? ask.approval : undefined;
  const documents = useRequestDocuments(approval, artifact !== undefined);
  // Inside `NoTooltips` the state draws in the page's colours, as the rest of the card does
  // (`AskCard`'s palette, dispatch://INFRA-3940 R13): the document's name in the muted ink, its
  // version and what it awaits quiet, and an approved document in the page's passed colour.
  const tooltips = useTooltips();
  const page = usePageWords();
  if (approval === undefined) {
    return null;
  }
  // A later version does not remove the existing request's approval controls.
  // The two colours a document's version and state draw in, on `main`'s surface and the page's.
  const quiet = tooltips ? textMutedOnCanvas : ON_PAGE.quiet;
  // The chip carries the two actions only on an open request whose every document has been
  // read: while a read is out no document is known to wait, and a chip that drew them then had
  // the reader's Approve beside the question for a moment and under the thread after it
  // (row 26). A settled request draws neither: its record stands in place of the controls (the
  // design's 9.2 row 12 and 9.6 rows 2 and 5), where an answered approval drew "Awaiting
  // approval" with a live Approve and Request changes under a head reading "Answered" (the
  // triage's item 17).
  const readWhole = documents.every(({ approved }) => approved !== undefined);
  // A request whose document changed after its approval keeps its one act, "Approve v2": the
  // chip says "Approved v1 · changed since", and approving the new version is what a reader of
  // that line comes for (the design's Part 2, 11.1 row 4 and 9.6 row 2). That document waits
  // on no review of this request - the request is answered - so the chip carries the act
  // itself rather than the card's foot. Item 17's rule holds everywhere else: a settled
  // request draws no live answer.
  const stale = artifact?.approval?.state === "stale";
  const waiting = awaitsReview(documents);
  const showChip = documents.length <= 1 || (readWhole && !waiting);
  const showActions = stale || (ask.state === "open" && readWhole && !waiting);
  // One overall state: a partial request names what waits, an unknown request claims no
  // approval, and only a fully approved request borrows the lead document's chip.
  // The document list keeps each known fact, including an approved Spec while Verification waits.
  const chipState = showChip ? artifact?.approval?.state : undefined;
  return (
    <div className="flex flex-wrap items-center gap-x-3 gap-y-1" data-approval-state="">
      <div className="contents" data-request-state="">
        {artifact === undefined ? null : !showChip ? (
          waiting ? (
            <RequestAwaits documents={documents} />
          ) : null
        ) : (
          // The one approval control draws its own words, not the page's, so it is marked as a
          // hosted control, as the Dashboard's stale approval marks it
          // (`dashboard/WaitingList.tsx`'s `StaleItem`, R21); `contents` keeps the chip this
          // line's item. It says the state alone: the line under it names every document the
          // request covers and its version, so a pill that named them too said them twice and,
          // at 390 px, wrapped its words past its one control height (step 9's review, fix 21).
          <div className="contents" {...page?.authorText}>
            <ApprovalChip
              artifact={artifact}
              onReviewed={onReviewed}
              onReviewFailed={onReviewFailed}
              onReviewSent={onReviewSent}
              scope={false}
              showActions={showActions}
              variant="header"
            />
          </div>
        )}
      </div>
      <ul
        hidden={artifact === undefined}
        aria-label={APPROVAL_REQUEST_WORDS.documents}
        className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs"
      >
        {documents.map(({ approved, document }) => {
          const sameAsChip = approved
            ? chipState === "approved" || chipState === "stale"
            : chipState === "awaiting";
          return (
            // Inside `NoTooltips` the document's name and its version are values of the request
            // and what it awaits is the page's own word (R21).
            <li data-request-document={document.artifact_id} key={document.artifact_id}>
              <span
                className={`font-medium ${tooltips ? textSecondaryOnCanvas : ON_PAGE.name}`}
                {...page?.authorText}
              >
                {document.name}
              </span>{" "}
              <span className={quiet} {...page?.authorText}>
                v{document.version}
              </span>
              {approved === undefined || sameAsChip ? null : (
                <span
                  className={approved ? (tooltips ? successText : ON_PAGE.approved) : quiet}
                  {...page?.pageChrome}
                >
                  {` · ${approved ? APPROVAL_REQUEST_WORDS.approved : APPROVAL_REQUEST_WORDS.awaiting}`}
                </span>
              )}
            </li>
          );
        })}
      </ul>
    </div>
  );
}
