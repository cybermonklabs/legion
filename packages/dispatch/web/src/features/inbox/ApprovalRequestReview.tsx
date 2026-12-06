import { useQueries } from "@tanstack/react-query";
import type { ReactNode } from "react";

import type { Artifact, AskApproval, AskApprovalDocument } from "../../api/types";
import { approvalPillClassName } from "../../components/Pill";
import { usePageWords, useTooltips } from "../../components/tooltips";
import { pageStateText, successText, textMutedOnCanvas } from "../../theme/classes";
import { pageMutedText, pageQuietText, textSecondaryOnCanvas } from "../../theme/shell-classes";
import { versionsNewestFirst } from "../artifacts/ArtifactHeader";
import { ASK_APPROVAL_WORDS } from "../ask-body/ask-body-words";
import { ApprovalChip } from "../doc/ApprovalChip";
import { approvalDocuments } from "../doc/form-refusals";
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
  /** Dispatch's `ASK_EDITED`: a document of the request has a version the reader was not shown.
   *  The card says the same words where the answer is refused (`ask-body/ask-body-words.ts`). */
  edited: ASK_APPROVAL_WORDS.edited,
  failed: "Could not send your approval.",
  /** A read of a document of the request, or of one of its versions, that failed: the panel
   *  keeps what it drew and says this over it, with Retry (the plan's states with timing). */
  read_failed: "Could not open that version of the document.",
  /** A request a newer version moved back to the agent (the design's Part 2, 9.6 row 5): the
   *  chip, the versions it last asked for, and what the version written since means for the
   *  reader. */
  moved: Object.freeze({
    chip: "Back with the agent",
    /** Before the documents and versions the request last asked for. */
    last_requested: "Last requested:",
    /** Before the document and version written since: "Latest: verification.md v18, …". */
    latest: "Latest:",
    nothing_waits: "Nothing waits on you until it asks again.",
    written_after: ", written after this request, awaits a new request from the agent.",
  } as const),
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

/** One document an approval request covers, at the version the request names, whether it
 *  stands approved at that version, and the latest version it has: each undefined while its
 *  read is out. */
export interface RequestDocument {
  readonly approved: boolean | undefined;
  readonly document: AskApprovalDocument;
  /** The document's latest version, which is past the one requested once the agent has written
   *  another since the request (the design's Part 2, 9.6 row 5). */
  readonly latest: number | undefined;
}

/** What the request's state reads of the row it is drawn for: the Inbox's row, or the issue's
 *  asks read, which a card on the issue page is seeded from (`issue-page/AskRowCard.tsx`). */
export interface ApprovalStateAsk {
  readonly approval?: AskApproval;
  readonly kind: string;
  /** Whether the request is still open: a settled one has no answer of the card's to make, so
   *  the chip carries its own Approve and Request changes (the design's 9.5). */
  readonly state?: string;
  readonly waiting_on?: string | null;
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
    const read = reads[index]?.data;
    return {
      approved:
        read === undefined
          ? undefined
          : read.approval?.state === "approved" && read.approval.version === document.version,
      document,
      latest: read === undefined ? undefined : versionsNewestFirst(read.versions)[0]?.number,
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
  // A request a version written since moved back to the agent: it waits on nobody here, so the
  // state says which versions it last asked for and which version came after them, in place of
  // the chip that would read "Awaiting approval" (the design's Part 2, 9.6 row 5).
  const since = documents.filter(
    ({ document, latest }) => latest !== undefined && latest > document.version
  );
  const moved = ask.waiting_on === "agent" && since.length > 0;
  const named = (document: AskApprovalDocument, version: number) => `${document.name} v${version}`;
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
  const showActions = stale || (ask.state === "open" && readWhole && !awaitsReview(documents));
  // The state stands once (the design's Part 2, 9.6 row 2; step 9's review, fix 21, the
  // architect's ruling of 2026-12-03): the chip says the request's own state, and the line
  // beneath names each document and the version the request covers, with a state of its own
  // only where that state is not the chip's - "spec.md v2" alone under "Awaiting approval",
  // "verification.md v1 · Approved" beside it. The chip speaks for the request's first
  // document, which is the one the state it draws is read from.
  const chipState = moved ? "moved" : artifact?.approval?.state;
  return (
    <div className="flex flex-wrap items-center gap-x-3 gap-y-1" data-approval-state="">
      {moved ? (
        <span className={`${approvalPillClassName("awaiting", "compact")} whitespace-nowrap`}>
          {APPROVAL_REQUEST_WORDS.moved.chip}
        </span>
      ) : artifact === undefined ? null : (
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
      {moved ? (
        <p
          className={`basis-full text-xs ${tooltips ? textMutedOnCanvas : ON_PAGE.quiet}`}
          data-approval-moved=""
        >
          {`${APPROVAL_REQUEST_WORDS.moved.last_requested} ${documents
            .map(({ document }) => named(document, document.version))
            .join(" and ")}`}
          <br />
          {`${APPROVAL_REQUEST_WORDS.moved.latest} ${since
            .map(({ document, latest }) => named(document, latest ?? document.version))
            .join(" and ")}${APPROVAL_REQUEST_WORDS.moved.written_after} ${
            APPROVAL_REQUEST_WORDS.moved.nothing_waits
          }`}
        </p>
      ) : null}
      <ul
        aria-label={APPROVAL_REQUEST_WORDS.documents}
        className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs"
      >
        {documents.map(({ approved, document }) => (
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
            {approved === undefined ||
            (approved
              ? chipState === "approved" || chipState === "stale"
              : chipState === "awaiting") ? null : (
              <span
                className={approved ? (tooltips ? successText : ON_PAGE.approved) : quiet}
                {...page?.pageChrome}
              >
                {` · ${approved ? APPROVAL_REQUEST_WORDS.approved : APPROVAL_REQUEST_WORDS.awaiting}`}
              </span>
            )}
          </li>
        ))}
      </ul>
    </div>
  );
}
