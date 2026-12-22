import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useEffect, useId, useRef, useState } from "react";
import {
  api,
  apiErrorMessage,
  type CreateArtifactReviewInput,
  createArtifactReviewRequest,
  isCapExceeded,
  isSpecFormRefusal,
} from "../../api/client";
import { readWithinBound } from "../../api/read-bound";
import type { Artifact, ArtifactApproval } from "../../api/types";
import { pressOfWrite, useFocusLossOwner, type WritePress } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { approvalPillClassName } from "../../components/Pill";
import { QueryError } from "../../components/QueryError";
import { RefusableButton } from "../../components/RefusableButton";
import { usePageWords, useTooltips } from "../../components/tooltips";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { useLeavingWatch } from "../../hooks/useFocusHandOff";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import {
  backdrop40,
  focusBorder,
  growingField,
  pageFailedText,
  pageHairBorder,
  pageHeaderControl,
  pageInkBorder,
  pagePaperBg,
  primaryButtonDisabled,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  card,
  dangerText,
  focusVisibleRing,
  pageInkFill,
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
  primaryButtonBg,
  primaryButtonEnabledHoverBg,
  secondaryButton,
  secondaryButtonBorder,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { MentionField } from "../conversation/MentionField";
import { AgentName } from "../refs/AgentName";
import { MarkdownBody } from "../refs/MarkdownBody";
import { Timestamp } from "../refs/Timestamp";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import { focusIsLoose } from "../shell/roving";
import { useDialog } from "../shell/useDialog";
import { KeptWriteNotice } from "../writes/KeptWriteNotice";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { LateStatus } from "../writes/LateStatus";
import { keptNote, type LateWrite, stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";
import { pressStillReaders } from "../writes/write-store";
import { stillSendingText } from "../writes/write-words";
import {
  approvalRefusalRead,
  type FormRefusalPress,
  pressOfKeptRetry,
  pressOn,
  setFormRefusal,
  settlePress,
  takeFormRefusalFocus,
  useFormRefusal,
  useRefusalSurface,
} from "./form-refusals";
import { reviewReadKeys } from "./review-reads";

/** What a late, stopped or kept review says (`stillSendingText`, `stoppedWriteNote`). */
const REVIEW_WORDS = Object.freeze({
  failed: "Could not record your review.",
  late: stillSendingText("review", "made"),
  made: "made",
  request_changes_anew: "Request changes sends a new review.",
  what: "your review",
} as const);

/** The subject a review of the document `artifactId` is of (`WriteSpec.subject`), which the
 *  chip drawn with that document's actions takes a kept one up by. */
function reviewSubject(artifactId: string): string {
  return `review:${artifactId}`;
}

/**
 * Each colour the chip, its two actions and its two dialogs draw inside `NoTooltips`, the new
 * issue page's, by the role `main`'s colour has: a dialog is the page's paper inside its hairline
 * rule over the icon rail's dark, the one page colour dark in both schemes; its heading and a
 * review are the ink, the reviewer's reason the muted grey, Close, a pending read and
 * the reason the dialog's Request changes refuses the quiet grey, a refusal the failed red;
 * Approve is filled with the ink, as the header's one filled control is (the dialog's Request
 * changes is `RefusableButton`'s primary, filled the same), and
 * the other actions are the header's control. The reason box keeps `main`'s focus rule, the
 * application's one focus indicator.
 *
 * They stand in this table, not beside `main`'s classes, because `theme/text-on-background.test.ts`
 * pairs each text class with the nearest enclosing ground of the same file across both branches
 * of a ternary: a page colour written beside `main`'s would pair `main`'s words with the page's
 * paper and the page's words with `main`'s card. Each pair here is one `theme/classes.ts`
 * registers for the page.
 */
const ON_PAGE = {
  action: `${pageLineBorder} ${pagePaperBg} ${pageMutedText}`,
  backdrop: "bg-icon-rail/40",
  dialog: `${pageHairBorder} ${pagePaperBg}`,
  dismiss: pageQuietText,
  failure: pageFailedText,
  filled: `${pageInkFill} refused:cursor-not-allowed refused:bg-page-hair refused:text-page-muted`,
  heading: pageInkText,
  pending: pageQuietText,
  reason: pageMutedText,
  reasonBox: `${pageHairBorder} ${pagePaperBg} ${pageInkText} ${focusBorder}`,
  refusal: pageQuietText,
  review: pageInkText,
} as const;

/** The version an approval speaks for: `version` when the review named one, else the document's
 *  latest. */
export function approvalVersion(approval: ArtifactApproval): number {
  return approval.version ?? approval.latest_version;
}

export const APPROVAL_NOT_REQUESTED_LABEL = "Not requested";

/** The chip's words, also used by the Inbox. `latest` is the issue page's word for the latest
 *  version, given inside `NoTooltips` alone. A compact Inbox row leaves out the request's scope. */
export function approvalLabel(
  approval: ArtifactApproval,
  latest?: string,
  showScope = true
): string {
  // A plan is approved by its plan review, never by a person, and its chip says so.
  const approved = approval.kind === "plan_review" ? "Approved by plan review" : "Approved";
  const version = approvalVersion(approval);
  switch (approval.state) {
    case "draft":
      return "Draft";
    case "awaiting":
      return `Awaiting approval${showScope ? approvalScope(approval) : ""}`;
    case "approved":
      return `${approved} v${version}`;
    case "stale":
      return latest === undefined
        ? `${approved} v${version} · changed since`
        : `${approved} v${version} · ${latest} v${approval.latest_version}`;
    case "changes_requested":
      return "Changes requested";
    default:
      // The route table carries the state as a plain string. Dispatch writes one of the five
      // above; one this build does not know reads as itself, as an unknown capability does
      // (`capabilityLabel`), rather than leaving the chip blank.
      return approval.state;
  }
}

/** The documents an open request covers, when it covers more than the one being read. */
function approvalScope(approval: ArtifactApproval): string {
  const documents = approval.documents ?? [];
  if (documents.length < 2) {
    return "";
  }
  const named = documents.map((document) => `${document.name} v${document.version}`);
  return ` of ${named.slice(0, -1).join(", ")} and ${named[named.length - 1]}`;
}

function ReviewsDialog({
  artifactId,
  issueKey,
  onClose,
}: {
  artifactId: string;
  /** The issue the document is on, which each review's reason is a text of. */
  issueKey: string | null;
  onClose: () => void;
}): ReactNode {
  const dialog = useDialog<HTMLDivElement>({ onClose, open: true });
  const page = usePageWords();
  const reviews = useQuery({
    queryFn: () => api.listArtifactReviews(artifactId),
    queryKey: ["artifact-reviews", artifactId],
  });

  return (
    <>
      <div
        aria-hidden="true"
        className={`fixed inset-0 z-40 ${page === null ? backdrop40 : ON_PAGE.backdrop}`}
        onClick={onClose}
      />
      <div className="pointer-events-none fixed inset-0 z-40 flex items-start justify-center p-4 pt-20">
        <div
          aria-label="Reviews"
          aria-modal="true"
          className={`pointer-events-auto w-full max-w-md space-y-3 rounded-lg border p-4 shadow-xl ${page === null ? card : ON_PAGE.dialog}`}
          ref={dialog.containerRef}
          role="dialog"
        >
          <div className="flex items-center justify-between gap-3">
            <h2
              className={`text-sm font-semibold ${page === null ? textSecondaryOnSurface : ON_PAGE.heading}`}
            >
              Reviews
            </h2>
            <button
              className={`text-sm font-medium ${page === null ? textMutedOnSurface : ON_PAGE.dismiss}`}
              onClick={onClose}
              type="button"
            >
              Close
            </button>
          </div>
          {reviews.isPending ? (
            <p className={`text-sm ${page === null ? textMutedOnSurface : ON_PAGE.pending}`}>
              Loading reviews…
            </p>
          ) : reviews.isError ? (
            <p className={`text-sm ${page === null ? dangerText : ON_PAGE.failure}`}>
              Could not load reviews.
            </p>
          ) : reviews.data.length === 0 ? (
            <p className={`text-sm ${page === null ? textMutedOnSurface : ON_PAGE.pending}`}>
              No reviews yet.
            </p>
          ) : (
            <ul className="space-y-3">
              {reviews.data.map((review) => (
                <li key={review.id}>
                  <p
                    className={`text-sm font-medium ${page === null ? textPrimaryOnSurface : ON_PAGE.review}`}
                  >
                    <AgentName actor={review.actor} inline />{" "}
                    {review.state === "approved" ? "approved" : "requested changes on"} v
                    {review.version} · <Timestamp at={review.created_at} />
                  </p>
                  {review.reason === null ? null : (
                    <div
                      className={`mt-1 text-sm ${page === null ? textSecondaryOnSurface : ON_PAGE.reason}`}
                    >
                      <MarkdownBody
                        taskComments={WHOLE_TEXT}
                        markdown={review.reason}
                        source={textSourceOf("artifact", artifactId, issueKey)}
                        surface="approval-review-reason"
                        tree={review.reason_tree}
                        wholeText
                      />
                    </div>
                  )}
                </li>
              ))}
            </ul>
          )}
        </div>
      </div>
    </>
  );
}

function RequestChangesDialog({
  error,
  initialReason = "",
  issueKey,
  late,
  onClose,
  onStop,
  onSubmit,
  project,
  saving,
}: {
  /** What the server answered the last request for changes with, or null while none was
   *  refused. */
  error: Error | null;
  /** The reason the field opens with: what Dispatch wrote for the author when it refused the
   *  person's approval for the form of The Spec, else nothing. */
  initialReason?: string;
  /** The issue the document under review belongs to, where it has one: the picker offers that
   *  issue's people. */
  issueKey?: string;
  /** Set while the submitted change request is past `SEND_DEADLINE_MS` and still being tried. */
  late?: LateWrite;
  onClose: () => void;
  onStop?: () => void;
  onSubmit: (reason: string) => void;
  /** The document's project, whose components the picker offers. */
  project: string;
  saving: boolean;
}): ReactNode {
  const [reason, setReason] = useState(initialReason);
  // The dialog moves the focus into the box it opens over, which the field hands back as its
  // own element (`MentionFieldHandle`).
  const textareaRef = useRef<HTMLTextAreaElement>(null);
  const dialog = useDialog<HTMLDivElement>({ initialFocusRef: textareaRef, onClose, open: true });
  const page = usePageWords();
  const trimmed = reason.trim();
  const refusalId = useId();
  // An empty reason refuses the submit; the save already out is its `busy`, and nothing else
  // holds it.
  const refusal = trimmed === "" ? "Say what needs to change." : null;

  return (
    <>
      <div
        aria-hidden="true"
        className={`fixed inset-0 z-40 ${page === null ? backdrop40 : ON_PAGE.backdrop}`}
        onClick={onClose}
      />
      <div className="pointer-events-none fixed inset-0 z-40 flex items-start justify-center p-4 pt-20">
        <div
          aria-label="Request changes"
          aria-modal="true"
          className={`pointer-events-auto w-full max-w-sm space-y-3 rounded-lg border p-4 shadow-xl ${page === null ? card : ON_PAGE.dialog}`}
          ref={dialog.containerRef}
          role="dialog"
        >
          <h2
            className={`text-sm font-semibold ${page === null ? textSecondaryOnSurface : ON_PAGE.heading}`}
          >
            Request changes
          </h2>
          {/* While the write is out the submit is held on both surfaces (`RefusableButton`'s
              `busy`): `aria-disabled`, a press of it doing nothing, so it keeps the focus that
              `disabled` would drop to the body, and Tab stays in the dialog. The text box is held
              then too (`heldField`): read-only, never `disabled`, on both surfaces. It grows with
              its text up to half the window (`growingField`), so the reason that Dispatch wrote
              after a form refusal shows whole, not in two lines. */}
          <MentionField
            className={`text-sm ${growingField}`}
            body={reason}
            fieldClassName={page === null ? undefined : ON_PAGE.reasonBox}
            fieldRef={(handle) => {
              textareaRef.current = handle?.textarea() ?? null;
            }}
            held={saving}
            issueKey={issueKey}
            label="Reason"
            onChange={(change) => setReason(change.body)}
            onKeyDown={(event) =>
              submitOnModifiedEnter(event, {
                onFormlessSubmit: () => {
                  if (refusal === null && !saving) {
                    onSubmit(trimmed);
                  }
                },
              })
            }
            project={project}
            writing={dispatchWritingBox("approval-reason", "approval-reason")}
          />
          {late === undefined || onStop === undefined ? null : (
            <LateStatus
              live={late.live}
              onStop={onStop}
              stopping={late.stopping}
              text={REVIEW_WORDS.late}
              tone={page === null ? textSecondaryOnSurface : ON_PAGE.reason}
            />
          )}
          {error === null ? null : (
            <p className={`text-sm ${page === null ? dangerText : ON_PAGE.failure}`} role="alert">
              {/* A reason Dispatch refused for its length says so in its own words, which name
                  the block and the bound; a review the reader stopped may have been made, and
                  Request changes is a press of its own; any other failure is worth another try. */}
              {isCapExceeded(error)
                ? error.message
                : error instanceof SendStoppedError
                  ? stoppedWriteNote(REVIEW_WORDS.what, REVIEW_WORDS.made, {
                      anew: REVIEW_WORDS.request_changes_anew,
                      stopped: error,
                    })
                  : "Could not request changes. Try again."}
            </p>
          )}
          {refusal === null ? null : (
            <p
              className={`text-xs ${page === null ? textMutedOnSurface : ON_PAGE.refusal}`}
              id={refusalId}
            >
              {refusal}
            </p>
          )}
          <div className="flex items-center justify-end gap-2">
            <button
              // Inside `NoTooltips`, while the write is out, this button reads Close and closes the
              // dialog as Escape and the backdrop do: `onClose` leaves the write going, and the
              // dialog gives the focus back to the button that opened it. Once the write has ended
              // it is Cancel again. Outside it is held while the write is out (`heldPress`), a
              // press of it doing nothing, as Escape and the backdrop still close the dialog.
              className={`rounded-lg border px-3 py-1.5 text-sm font-medium ${page === null ? `${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}` : ON_PAGE.action}`}
              {...heldPress(page === null && saving, onClose)}
              type="button"
            >
              {page !== null && saving ? page.CONTROL_LABELS.close : "Cancel"}
            </button>
            <RefusableButton
              busy={saving ? "Submitting…" : undefined}
              onPress={() => onSubmit(trimmed)}
              refusal={refusal}
              refusalShownBy={refusalId}
            >
              Request changes
            </RefusableButton>
          </div>
        </div>
      </div>
    </>
  );
}

/** The chip's actions: `together`, in one box that does not wrap; otherwise with no box around
 *  them, each its parent's own item, as on `main` (`keepActionsTogether`). */
function ActionsGroup({
  children,
  together,
}: {
  children: ReactNode;
  together: boolean;
}): ReactNode {
  return together ? (
    <span className="inline-flex flex-nowrap items-center gap-2 whitespace-nowrap">{children}</span>
  ) : (
    children
  );
}

export interface ApprovalChipProps {
  /** The words naming the document Approve and Request changes review ("the spec"), for a host
   *  whose line carries more than one document's actions: `ApprovalSteps` passes it where
   *  `actionsOn` names two or more documents. Inside `NoTooltips` each action's name then begins
   *  with the action's own words and says its document, "Approve the spec", "Approve v5 of the
   *  spec" for a stale approval, "Request changes to the spec", so no two actions of the line
   *  share a name and a voice user says what they read (WCAG 2.5.3). Not given, the default, and
   *  everywhere outside `NoTooltips`, where no caller passes it today and the words to join them
   *  are not loaded, each action is named by its words alone, as on `main`. */
  actionsDocument?: string;
  /** Whether the actions hold Approve. The Inbox's reading column draws its approval request's
   *  own Approve beside the chip, which answers the request for every document it covers
   *  (`inbox/ApprovalRequestReview.tsx`), so its chip passes false and keeps Request changes
   *  alone. Every other host draws both, the default. */
  approve?: boolean;
  artifact: Artifact;
  /** `header`: shown on the document header, with an approval-state chip.
   * `list` (default): shown in a compact list row. */
  variant?: "header" | "list";
  /** The issue header exposes review actions only after an approval request exists. */
  showActions?: boolean;
  /** `contents` lets a parent flex group place the state chip and actions independently. */
  layout?: "contents" | "inline";
  /** Whether Approve and Request changes sit in one box that does not wrap, so in a parent's line
   *  that wraps the two stay together as one item beside the chip. `ApprovalSteps` passes it at
   *  `layout="contents"`, which the new issue page's header uses. Off, the default, each action is
   *  its own item, as on `main`. */
  keepActionsTogether?: boolean;
  /** `compact` draws the chip and its two actions at the size of the new issue page header's
   *  other pills and controls (the prototype's `.pill` and `.hbtn`): 12 px type, and 24 px tall at
   *  every width for the chip and for each action, since each is a target and a 24 px target
   *  holds at every width. `default` is every other host's. */
  size?: "compact" | "default";
  /** Called beside the chip's own refreshes once the server has recorded the reader's review, so
   *  a host that selected the approval request learns it was reviewed here. */
  onReviewed?(): void;
  /** Called at the reader's press that sends a review - Approve, or the change request dialog's
   *  submit - as its write goes out, so a host learns of the review before Dispatch decides it:
   *  the Inbox names the approval request's row as leaving from this press (`ReadingPaneHead`).
   *  A press the chip holds (`heldPress`, `useSubmitGuard`) sends nothing and calls nothing. */
  onReviewSent?(): void;
  /** Called once a review the reader sent ends without landing: Dispatch refused it, or the
   *  reader stopped it. The write's own callback, so it is called after the chip has gone too, as
   *  `onReviewed` is. */
  onReviewFailed?(): void;
}

/** A review the chip makes: the document it is of, what it says of that document, and, for an
 *  Approve, where and for which version it was pressed (`pressOn`), which a refusal of the form
 *  gives its focus back to. */
interface DocumentReview {
  readonly artifact: Artifact;
  readonly input: CreateArtifactReviewInput;
  readonly refusalKey: string;
  readonly at?: FormRefusalPress;
}

/**
 * The document approval indicator: a small badge summarizing `artifact.approval`, clickable to
 * open a popover of every human review (`ArtifactReview`). On the document header only, it also
 * carries the Approve / Request changes actions that write a new review.
 *
 * It holds the review it made and the change-request dialog, with the reason typed into it, so a
 * host that draws it for one document after another keys it by the document (`ArtifactHeader`).
 */
export function ApprovalChip({
  actionsDocument,
  approve = true,
  artifact,
  keepActionsTogether = false,
  layout = "inline",
  onReviewFailed,
  onReviewSent,
  onReviewed,
  size = "default",
  variant = "list",
  showActions = variant === "header",
}: ApprovalChipProps): ReactNode {
  const { approval } = artifact;
  const [reviewsOpen, setReviewsOpen] = useState(false);
  const [requestChangesOpen, setRequestChangesOpen] = useState(false);
  const [keptRefusal, setKeptRefusal] = useState<{
    readonly artifactId: string;
    readonly error: Error;
  } | null>(null);
  const drawsActions =
    approval !== undefined && approval.state !== "draft" && variant === "header" && showActions;
  // Dispatch's refusal of the reader's last Approve for the form of The Spec: its words show under
  // the actions, and the reason it wrote for the author is what Request changes opens with. While
  // the document's request awaits an answer it is kept for that request (`form-refusals.ts`, by
  // the request's ask), which each card of the request and the header of each document it names
  // read too, so a refusal in the header shows in those places and theirs shows here, for the
  // versions of the request's documents that Approve judged. With no request open it is kept for
  // the document alone (`approvalRefusalKey`). It holds the press (`DocumentReview.at`), so the
  // focus goes back to the place where the person pressed.
  const { key: formRefusalKey, versions: formRefusalVersions } = approvalRefusalRead(artifact);
  const formRefusal = useFormRefusal(formRefusalKey, formRefusalVersions);
  const refusalSurface = useRefusalSurface();
  const chipRef = useRef<HTMLDivElement>(null);
  const queryClient = useQueryClient();
  const submitGuard = useSubmitGuard();
  const tooltips = useTooltips();
  const page = usePageWords();

  const review = useKeyedWrite({
    drawnFor: drawsActions ? reviewSubject(artifact.id) : undefined,
    // A form refusal of Approve shows under the actions, and Dispatch refuses the same document
    // again until its text changes, so the shell's corner offers no Retry for it. Every other
    // refusal is the corner's, with Retry and Discard: a stopped Approve shows there too, while
    // the chip says Dispatch has not confirmed it, and both act on the one kept write.
    inline: ({ input }, refusal) => input.state === "approved" && isSpecFormRefusal(refusal),
    // The press carries the document it reviews: the indicator names it, the route takes its id,
    // and the reads made again are its own, from the press rather than from the render the write
    // runs under. A refusal of its form is kept for that document's request too.
    label: ({ artifact: reviewed, input }: DocumentReview) =>
      `${input.state === "approved" ? "Approval" : "Change request"} on ${reviewed.name}`,
    made: REVIEW_WORDS.made,
    onSettled: () => submitGuard.release(),
    request: ({ artifact: reviewed, input }: DocumentReview) =>
      createArtifactReviewRequest(reviewed.id, input),
    subject: ({ artifact: reviewed }: DocumentReview) => reviewSubject(reviewed.id),
    target: () => undefined,
    onError: (error, { at, input, refusalKey }) => {
      if (input.state === "approved" && isSpecFormRefusal(error) && at !== undefined) {
        setFormRefusal(refusalKey, {
          error,
          press: at,
        });
      }
      onReviewFailed?.();
    },
    // A kept Retry carries its captured press across remounts; the refusal creates no new grant.
    onKeptError: (error, write) => {
      const at = pressOfKeptRetry(queryClient, write.id, refusalSurface, formRefusalVersions);
      if (isSpecFormRefusal(error)) {
        setFormRefusal(formRefusalKey, { error, press: at });
        return;
      }
      settlePress(at);
      setKeptRefusal({ artifactId: artifact.id, error });
    },
    onKeptSuccess: (_result, write) => {
      settlePress(pressOfKeptRetry(queryClient, write.id, refusalSurface, formRefusalVersions));
      setKeptRefusal(null);
      setFormRefusal(formRefusalKey, undefined);
      onReviewed?.();
      for (const queryKey of reviewReadKeys(artifact)) {
        void queryClient.invalidateQueries({ queryKey });
      }
    },
    onSuccess: (_result, { artifact: reviewed, at, refusalKey }) => {
      setKeptRefusal(null);
      setFormRefusal(refusalKey, undefined);
      // An Approve that landed owes no refusal focus, so its press's watch has nothing to tell.
      settlePress(at);
      // Today's dialog closes as soon as the review is saved. Keep its opener and Approve
      // held until the reads can remove them. Inside `NoTooltips` the dialog closes after the
      // reviewed document's reads, from the press, before the write stops pending, and gives the
      // focus back to the button that opened it.
      if (page === null) setRequestChangesOpen(false);
      onReviewed?.();
      const rereads = reviewReadKeys(reviewed).map((queryKey) =>
        queryClient.invalidateQueries({ queryKey })
      );
      if (page === null) return readWithinBound(Promise.all(rereads));
      return Promise.all(rereads).then(() => setRequestChangesOpen(false));
    },
  });
  // Holds the chip's actions while its own press or any kept review of this document is out
  // (`keptPending`), so a press then never sends a second review under a new key.
  const pending = review.isPending || review.keptPending;

  // Inside `NoTooltips` remember both kinds of review until their write stops pending. Outside,
  // remember a change request only if the write, not the reader, closes its dialog. The dialog
  // can return focus to its opener before the read removes it. When the shared hand-off finds
  // the remembered action gone, it lets the chip take the focus instead of walking the region.
  // On both sides of `NoTooltips` Approve and Request changes are held while a review is
  // out (`aria-disabled`, never `disabled`), so while they are drawn they keep the focus, and the
  // dialog gives it back to Request changes as it closes: as the write lands, or at once when the
  // reader closes it with Escape or the backdrop, or its Close inside `NoTooltips`, while the write
  // is out, which goes on (`onClose`). Once the remembered write stops pending with the dialog
  // closed and the read has taken its own button off the page, a focus that fell to the document,
  // or stands on an element holding the chip, where Safari's pointer press of the button put it
  // (`focusIsLoose`), goes to the chip only while the reader has not moved out of it since the send
  // (`sentWatch`, `useLeavingWatch`); a focus anywhere else is left where it is. The Request changes
  // dialog is drawn inside the chip, so its round trip keeps the watch, and so does its give-back
  // to the body once the read took away its opener: that is no move of the reader's. A pointer
  // press on the body is one, and ends the watch. A change request refused while its dialog is open
  // keeps the dialog open with its error and the focus in it. One refused after the reader closed
  // its dialog moves no focus: its refusal is in the shell's write indicator, and inside
  // `NoTooltips` the dialog opened next shows its error, as it shows any refusal of a review left
  // over, until a submit or a close clears it. The review is forgotten whenever its write stops
  // pending, landed or not; its watch then ends unless the review still owes the loss of the
  // opener (`settledAction`): one that landed, or one that may have been made while its press is
  // still the reader's (`pressStillReaders`), whose landing a later read draws. The review is
  // state, not a ref, so the render the press makes reads the write pending, and a write that ends
  // before its own pending render is drawn still ends it.
  const [sentReview, setSentReview] = useState<CreateArtifactReviewInput["state"] | null>(null);
  const sentWatch = useLeavingWatch();
  /** The press the review sent was made under (`pressOfWrite`). */
  const sentPress = useRef<WritePress>(null);
  /** Remembers `state` as the review sent, and starts its watch. */
  const sendWatched = (state: CreateArtifactReviewInput["state"]) => {
    setSentReview(state);
    sentPress.current = pressOfWrite();
    sentWatch.start(
      true,
      (node, by) =>
        (by === "focus" && node === document.body) || chipRef.current?.contains(node) === true
    );
  };
  const approveButton = useRef<HTMLButtonElement>(null);
  const requestChangesButton = useRef<HTMLButtonElement>(null);
  const chipButton = useRef<HTMLButtonElement>(null);
  // The dialog can return to either review action before the new read is drawn (Shift+R can
  // open it from Approve). The watch can see that action go after the effect forgets the review.
  const settledAction = useRef<{
    from: HTMLButtonElement;
    sent: { readonly current: HTMLButtonElement | null };
  } | null>(null);
  const sentButton =
    sentReview === null ? null : sentReview === "approved" ? approveButton : requestChangesButton;
  const readSentReviewLoss = useCallback((): boolean => {
    if (requestChangesOpen || !focusIsLoose(chipRef.current) || sentWatch.held() === undefined) {
      return false;
    }
    if (sentButton === null) {
      const action = settledAction.current;
      if (action === null || action.from.isConnected || action.sent.current !== null) return false;
    } else if (sentButton.current !== null) {
      return false;
    }
    const target = chipButton.current;
    if (target === null) return false;
    // The read can remove the action before the write stops pending. Leave focus for the effect.
    if (pending) return true;
    settledAction.current = null;
    sentWatch.take();
    target.focus();
    return document.activeElement === target;
  }, [sentButton, requestChangesOpen, pending, sentWatch]);
  useFocusLossOwner(chipRef, readSentReviewLoss);

  useEffect(() => {
    if (sentButton === null || pending) return;
    const active = document.activeElement;
    settledAction.current =
      sentWatch.held() !== undefined &&
      (review.isSuccess || pressStillReaders(sentPress.current)) &&
      !requestChangesOpen &&
      active instanceof HTMLButtonElement &&
      (active === approveButton.current || active === requestChangesButton.current)
        ? { from: active, sent: sentButton }
        : null;
    readSentReviewLoss();
    setSentReview(null);
    if (settledAction.current === null) sentWatch.take();
  }, [sentButton, pending, review.isSuccess, requestChangesOpen, readSentReviewLoss, sentWatch]);

  // The press a refusal answers keeps the focus on Approve while it is out (`heldPress` below),
  // and a header that its host drew again while the press was out takes the focus it owes,
  // unless the reader has moved the focus elsewhere since the press: a focus on the body after
  // that may be a live update's doing (`takeFormRefusalFocus`). Another header of the same
  // document shows the refusal and takes no focus.
  useEffect(() => {
    if (formRefusal === undefined) return;
    if (takeFormRefusalFocus(formRefusalKey, refusalSurface, chipRef.current, { kind: "chip" })) {
      approveButton.current?.focus();
    }
  }, [formRefusal, formRefusalKey, refusalSurface]);
  if (approval === undefined || approval.state === "draft") {
    return null;
  }

  const approveLabel =
    approval.state === "stale" ? `Approve v${approval.latest_version}` : "Approve";
  const isChangeRequest = review.variables?.input.state === "changes_requested";
  const changeRequestRefused = isChangeRequest && review.isError;
  const clearChangeRequestRefusal = () => {
    if (changeRequestRefused && !submitGuard.held()) review.reset();
  };
  const submittingChanges = page === null && review.isPending && isChangeRequest;
  const requestChangesLabel = submittingChanges ? "Submitting…" : "Request changes";
  // Each name begins with the words its action draws (`actionsDocument` says why it is given).
  const actionNames =
    page === null || actionsDocument === undefined
      ? undefined
      : {
          approve:
            approval.state === "stale"
              ? `${approveLabel} ${page.CONTROL_LABELS.approval_version_of} ${actionsDocument}`
              : `${approveLabel} ${actionsDocument}`,
          requestChanges: `${requestChangesLabel} ${page.CONTROL_LABELS.approval_request_changes_to} ${actionsDocument}`,
        };
  // Held while the chip's own review or any kept review of this document is out (`pending`).
  const requestChangesPress = heldPress(pending, () => {
    settledAction.current = null;
    sentWatch.take();
    if (page === null) clearChangeRequestRefusal();
    setRequestChangesOpen(true);
  });

  /** What the chip says under its actions of the reader's reviews, the first that holds: a form
   *  refusal of Approve; an Approve of its own the reader stopped, with Retry of that press; an
   *  Approve a reload kept, with Retry and Discard; or Dispatch's refusal of that kept one's
   *  Retry. */
  const reviewNotice = (): ReactNode => {
    if (formRefusal !== undefined) {
      return (
        <p
          className={`basis-full min-w-0 text-sm whitespace-pre-line [overflow-wrap:anywhere] ${page === null ? dangerText : ON_PAGE.failure}`}
          role="alert"
        >
          {formRefusal.message}
        </p>
      );
    }
    const stopped =
      review.variables?.input.state === "approved"
        ? stoppedNote(review, REVIEW_WORDS.what, REVIEW_WORDS.made)
        : undefined;
    if (stopped !== undefined) {
      return (
        <div className="basis-full min-w-0">
          <QueryError
            message={stopped}
            onRetry={() => submitGuard.retryLast(review)}
            retrying={pending}
          />
        </div>
      );
    }
    const kept = review.kept;
    if (kept !== undefined) {
      return (
        <KeptWriteNotice
          alert={kept.alert}
          className="basis-full min-w-0"
          message={keptNote(kept, REVIEW_WORDS.what, REVIEW_WORDS.made)}
          onDiscard={kept.discard}
          onRetry={() => {
            const chip = chipRef.current;
            pressOn(refusalSurface, formRefusalVersions, (node) => chip?.contains(node) === true, {
              id: kept.id,
              queryClient,
            });
            kept.retry();
          }}
        />
      );
    }
    if (keptRefusal === null || keptRefusal.artifactId !== artifact.id) return null;
    return (
      <p
        className={`basis-full min-w-0 text-sm whitespace-pre-line [overflow-wrap:anywhere] ${page === null ? dangerText : ON_PAGE.failure}`}
        role="alert"
      >
        {isCapExceeded(keptRefusal.error)
          ? keptRefusal.error.message
          : apiErrorMessage(keptRefusal.error, REVIEW_WORDS.failed)}
      </p>
    );
  };

  return (
    <div
      className={layout === "contents" ? "contents" : "inline-flex flex-wrap items-center gap-2"}
      ref={chipRef}
    >
      <button
        aria-haspopup="dialog"
        className={approvalPillClassName(approval.state, size, page !== null)}
        // Inside `NoTooltips`, the document whose approval this is, which an approval request's
        // own address puts the focus on.
        data-approval-artifact={page === null ? undefined : artifact.id}
        onClick={(event) => {
          // The dialog gives the focus back to what held it as it opened, and Safari focuses no
          // button a pointer presses: so the chip takes the focus first, as `contents-frame.tsx`'s
          // Outline does.
          event.currentTarget.focus();
          setReviewsOpen(true);
        }}
        ref={chipButton}
        title={
          tooltips && approval.state === "stale"
            ? `Approved at version ${approval.version}; the latest version is ${approval.latest_version}`
            : undefined
        }
        type="button"
      >
        {approvalLabel(approval, page?.CONTROL_LABELS.approval_latest)}
      </button>
      {variant === "header" && showActions ? (
        <ActionsGroup together={keepActionsTogether}>
          {!approve || approval.state === "approved" ? null : (
            // One filled button per surface: approving is the action the header wants, and
            // two outline buttons made a reader choose before reading either. At the new issue
            // page header's size it is filled with that page's ink, not the application's blue.
            <button
              // While the write is out Approve is held (`heldPress`): `aria-disabled`, a press of
              // it doing nothing, so it keeps the focus, where a `disabled` button drops it to the
              // body in a browser, and the reader would meet a refusal of the form with the focus
              // on the page. Inside `NoTooltips` that is until the read after the write is drawn as
              // well. A kept review of this document that is out holds it the same way.
              aria-label={actionNames?.approve}
              className={
                size === "compact"
                  ? `inline-flex min-h-6 shrink-0 items-center rounded-[7px] border px-2.5 text-xs leading-5 font-medium refused:cursor-not-allowed refused:opacity-50 md:min-h-0 md:py-px ${pageInkBorder} ${pageInkFill} ${focusVisibleRing}`
                  : `min-h-11 rounded-lg px-3 py-2 text-sm font-medium md:min-h-8 md:py-1 ${page === null ? `${primaryButtonBg} ${primaryButtonEnabledHoverBg} ${primaryButtonDisabled}` : ON_PAGE.filled}`
              }
              {...heldPress(pending, () =>
                submitGuard.guard(() => {
                  // Each press is answered on its own: the refusal of the last one goes with it.
                  settledAction.current = null;
                  setKeptRefusal(null);
                  setFormRefusal(formRefusalKey, undefined);
                  if (page !== null) sendWatched("approved");
                  onReviewSent?.();
                  // The surface pressed is the chip with its actions and its dialogs.
                  const chip = chipRef.current;
                  review.mutate({
                    artifact,
                    at: pressOn(
                      refusalSurface,
                      formRefusalVersions,
                      (node) => chip?.contains(node) === true
                    ),
                    input: { state: "approved" },
                    refusalKey: formRefusalKey,
                  });
                })
              )}
              ref={approveButton}
              type="button"
            >
              {approveLabel}
            </button>
          )}
          <button
            // Held while the write is out (`heldPress`), a press of it doing nothing: the dialog
            // it opens gives the focus back to it once a change request lands and its new
            // approval is read, and a `disabled` button takes no focus, which then falls to the
            // body. Outside `NoTooltips` it draws in the header's second action's look
            // (`secondaryButton`).
            aria-label={submittingChanges ? requestChangesLabel : actionNames?.requestChanges}
            className={
              size === "compact"
                ? pageHeaderControl
                : `${page === null ? secondaryButton : `min-h-11 rounded-lg border px-3 py-2 text-sm font-medium ${ON_PAGE.action}`} md:min-h-8 md:py-1`
            }
            aria-disabled={requestChangesPress["aria-disabled"]}
            onClick={(event) => {
              // The dialog gives the focus back to what held it as it opened. A pointer's press
              // (`detail` counts its clicks) puts it here first, since Safari's focuses no button;
              // Shift+R on the chip presses with a click of no count and leaves it on the chip.
              if (event.detail > 0 && !pending) event.currentTarget.focus();
              requestChangesPress.onClick(event);
            }}
            ref={requestChangesButton}
            type="button"
          >
            {requestChangesLabel}
          </button>
        </ActionsGroup>
      ) : null}
      {/* Its own item of the chip's line, outside the actions' box, which does not wrap. */}
      {drawsActions && !requestChangesOpen && review.late !== undefined ? (
        <LateStatus
          className="basis-full"
          live={review.late.live}
          onStop={review.stop}
          stopping={review.late.stopping}
          text={REVIEW_WORDS.late}
          tone={page === null ? textSecondaryOnSurface : ON_PAGE.reason}
        />
      ) : null}
      {drawsActions ? reviewNotice() : null}
      {reviewsOpen ? (
        <ReviewsDialog
          artifactId={artifact.id}
          issueKey={artifact.issue_key}
          onClose={() => setReviewsOpen(false)}
        />
      ) : null}
      {requestChangesOpen ? (
        <RequestChangesDialog
          // Only a failed request for changes is the dialog's to report: a refused Approve, the
          // other press this write makes, is reported under the actions or by the shell.
          error={changeRequestRefused ? review.error : null}
          initialReason={formRefusal?.changesReason}
          issueKey={artifact.issue_key ?? undefined}
          late={review.late}
          onClose={() => {
            // Closing the dialog leaves a pending review attached, so its opener cannot
            // reopen while the write is out. A refusal that comes later appears in the shell's
            // write indicator. With no review pending, closing clears the dialog's refusal.
            clearChangeRequestRefusal();
            if (page === null) {
              setSentReview(null);
              settledAction.current = null;
              sentWatch.take();
            }
            setRequestChangesOpen(false);
          }}
          onStop={review.stop}
          onSubmit={(reason) =>
            submitGuard.guard(() => {
              setKeptRefusal(null);
              sendWatched("changes_requested");
              onReviewSent?.();
              review.mutate({
                artifact,
                input: { reason, state: "changes_requested" },
                refusalKey: formRefusalKey,
              });
            })
          }
          project={artifact.project}
          saving={pending}
        />
      ) : null}
    </div>
  );
}
