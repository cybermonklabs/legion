import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { Button, CardHeader, Dialog, DialogPopup, DialogTitle, Tooltip } from "@legion/design";
import { RefusableButton } from "@legion/design/components/RefusableButton";
import { useTooltips } from "@legion/design/components/surface";
import { useLeavingWatch } from "@legion/design/hooks/useFocusHandOff";
import { focusIsLoose } from "@legion/design/shell/roving";
import { growingField } from "@legion/design/theme/classes";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type MouseEvent,
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useId,
  useRef,
  useState,
} from "react";
import {
  api,
  apiErrorMessage,
  type ApiError,
  type CreateArtifactReviewInput,
  createArtifactReviewRequest,
  isCapExceeded,
  isSpecFormRefusal,
} from "../../api/client";
import type { Artifact, ArtifactApproval, ArtifactReview } from "../../api/types";
import { approvalPillClassName } from "../../components/approval-pill";
import { QueryError } from "../../components/QueryError";
import { usePageWords } from "../../components/tooltips";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { MentionField } from "../conversation/MentionField";
import { useAgentPerson } from "../refs/AgentName";
import { MarkdownBody } from "../refs/MarkdownBody";
import { relativeTimeLabel } from "../refs/relative-time";
import { useRelativeTimeTick } from "../refs/Timestamp";
import { textSourceOf } from "../refs/text-references";
import { KeptWriteNotice } from "../writes/KeptWriteNotice";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { LateStatus } from "../writes/LateStatus";
import { keptNote, type KeyedWriteResult, type LateWrite, stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";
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

/** Each review keeps its reviewer, action, version and instant in the shared header places. */
function ReviewHeading({ review }: { review: ArtifactReview }): ReactNode {
  const author = useAgentPerson(review.actor);
  useRelativeTimeTick();
  const at = new Date(review.created_at);
  return (
    <CardHeader
      who={{
        author,
        avatar: false,
      }}
      time={{
        relative: relativeTimeLabel(at, Date.now()) ?? review.created_at,
        full: at.toLocaleString(),
        dateTime: review.created_at,
      }}
      status={{
        record: {
          word: `${review.state === "approved" ? "approved" : "requested changes on"} v${review.version} ·`,
          tone: "muted",
        },
      }}
    />
  );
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
  const reviews = useQuery({
    queryFn: () => api.listArtifactReviews(artifactId),
    queryKey: ["artifact-reviews", artifactId],
  });

  return (
    <Dialog
      open
      onOpenChange={(next) => {
        if (!next) onClose();
      }}
    >
      <DialogPopup aria-label="Reviews" className="w-full max-w-md">
        <div className="flex items-center justify-between gap-3">
          <DialogTitle>Reviews</DialogTitle>
          <Button onPress={onClose} variant="ghost">
            Close
          </Button>
        </div>
        {reviews.isPending ? (
          <p className="type-body text-text-muted">Loading reviews…</p>
        ) : reviews.isError ? (
          <p className="type-body text-danger">Could not load reviews.</p>
        ) : reviews.data.length === 0 ? (
          <p className="type-body text-text-muted">No reviews yet.</p>
        ) : (
          <ul className="space-y-3">
            {reviews.data.map((review) => (
              <li key={review.id}>
                <ReviewHeading review={review} />
                {review.reason === null ? null : (
                  <div className="mt-1 type-body text-text-muted">
                    <MarkdownBody
                      markdown={review.reason}
                      source={textSourceOf("artifact", artifactId, issueKey)}
                      surface="approval-review-reason"
                      tree={review.reason_tree}
                    />
                  </div>
                )}
              </li>
            ))}
          </ul>
        )}
      </DialogPopup>
    </Dialog>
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
  popupRef,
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
  /** The popup belongs to the chip's sent-review focus watch, even though it is portalled. */
  popupRef: RefObject<HTMLDivElement | null>;
  /** The document's project, whose components the picker offers. */
  project: string;
  saving: boolean;
}): ReactNode {
  const [reason, setReason] = useState(initialReason);
  // The dialog moves the focus into the box it opens over, which the field hands back as its
  // own element (`MentionFieldHandle`).
  const textareaRef = useRef<HTMLTextAreaElement>(null);
  const page = usePageWords();
  const trimmed = reason.trim();
  const refusalId = useId();
  // An empty reason refuses the submit; the save already out is its `busy`, and nothing else
  // holds it.
  const refusal = trimmed === "" ? "Say what needs to change." : null;

  return (
    <Dialog
      open
      onOpenChange={(next) => {
        if (!next) onClose();
      }}
    >
      <DialogPopup
        aria-label="Request changes"
        className="w-full max-w-sm"
        initialFocus={textareaRef}
        ref={popupRef}
      >
        <DialogTitle>Request changes</DialogTitle>
        {/* While the write is out the submit is held on both surfaces (`RefusableButton`'s
              `busy`): `aria-disabled`, a press of it doing nothing, so it keeps the focus that
              `disabled` would drop to the body, and Tab stays in the dialog. The text box is held
              then too (`heldField`): read-only, never `disabled`, on both surfaces. It grows with
              its text up to half the window (`growingField`), so the reason that Dispatch wrote
              after a form refusal shows whole, not in two lines. */}
        <MentionField
          className={`type-body ${growingField}`}
          body={reason}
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
            tone="text-text-muted"
          />
        )}
        {error === null ? null : (
          <p className="type-body text-danger" role="alert">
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
          <p className="type-meta text-text-muted" id={refusalId}>
            {refusal}
          </p>
        )}
        <div className="flex items-center justify-end gap-2">
          <Button
            // Inside `NoTooltips`, while the write is out, this button reads Close and closes the
            // dialog as Escape and the backdrop do: `onClose` leaves the write going, and the
            // dialog gives the focus back to the button that opened it. Once the write has ended
            // it is Cancel again. Outside it is held while the write is out (`heldPress`), a
            // press of it doing nothing, as Escape and the backdrop still close the dialog.
            held={page === null && saving}
            onPress={onClose}
          >
            {page !== null && saving ? page.CONTROL_LABELS.close : "Cancel"}
          </Button>
          <RefusableButton
            busy={saving ? "Submitting…" : undefined}
            onPress={() => onSubmit(trimmed)}
            refusal={refusal}
            refusalShownBy={refusalId}
          >
            Request changes
          </RefusableButton>
        </div>
      </DialogPopup>
    </Dialog>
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
export function useApprovalChip({
  actionsDocument,
  approve = true,
  artifact,
  onReviewFailed,
  onReviewSent,
  onReviewed,
  size = "default",
  variant = "list",
  showActions = variant === "header",
}: ApprovalChipProps): ApprovalController | null {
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
  const chipButton = useRef<HTMLButtonElement>(null);
  const chipRoot = useCallback(
    () => chipRef.current ?? chipButton.current?.closest<HTMLDivElement>("[data-row-fragment]") ?? null,
    []
  );
  const changePopup = useRef<HTMLDivElement>(null);
  const queryClient = useQueryClient();
  const submitGuard = useSubmitGuard();
  const page = usePageWords();
  const tooltips = useTooltips();
  const factsId = useId();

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
      // An Approve that landed owes no focus, so its press's watch has nothing to tell.
      settlePress(at);
      // Outside `NoTooltips` the dialog closes as the write lands and the reads the write makes
      // stale go on after it, as on `main`. Inside, `onSuccess` returns those reads, which
      // TanStack Query awaits before the write stops pending: Approve, Request changes and the
      // dialog's submit stay refused, and keep the focus, until the new approval is read, and
      // only then does a dialog the reader has not closed (`onClose`) close and give the focus
      // back to the button that opened it. The reads are the reviewed document's, from the
      // press.
      if (page === null) setRequestChangesOpen(false);
      onReviewed?.();
      const rereads = reviewReadKeys(reviewed).map((queryKey) =>
        queryClient.invalidateQueries({ queryKey })
      );
      if (page === null) return;
      return Promise.all(rereads).then(() => setRequestChangesOpen(false));
    },
  });
  // Holds the chip's actions while its own press or any kept review of this document is out
  // (`keptPending`), so a press then never sends a second review under a new key.
  const pending = review.isPending || review.keptPending;

  // Inside `NoTooltips` the review sent, by a press of Approve or by the Request changes dialog's
  // submit, is remembered until its write stops pending, which is once the new approval is read
  // (`onSuccess` returns its reads, and closes a change request's dialog before the write stops
  // pending). Approve and Request changes are never `disabled`, so while they are drawn they
  // keep the focus, and the dialog gives it back to Request changes as it closes: once the read is
  // drawn, or at once when the reader closes it with Escape, the backdrop or its Close while the
  // write is out, which goes on (`onClose`). Once the write stops pending with the dialog closed
  // and the read has taken the sent review's own button off the page, Approve for an approval and
  // Request changes for a change request, a focus that fell with it to the document, or that
  // stands on an element holding the chip, where Safari's pointer press of the button put it
  // (`focusIsLoose`), goes to the chip, while the reader has not moved the focus out of the chip
  // since the send (`sentWatch`, `useLeavingWatch`); a focus anywhere else is left where it is.
  // The Request changes popup belongs to the chip's watch through `changePopup`, so its round
  // trip keeps the watch, and so does its give-back of the focus to the body once the read took
  // away Request changes, which opened it: a focus the page puts on the body is no move of the reader's. A
  // pointer press on the body is one, and ends the watch. A change request refused while its
  // dialog is open keeps the dialog open with its error, and the focus in it. One refused after
  // the reader closed its dialog moves no focus: its refusal is in the shell's write indicator,
  // and the dialog opened next shows its error, as it shows any refusal of a review left over,
  // until a submit or a close clears it. The review is forgotten, and its watch ended, whenever
  // the write stops pending, landed or not. It is state, not a ref, so the render the press makes
  // reads the write pending, and a write that ends before its own pending render is drawn still
  // ends it.
  const [sentReview, setSentReview] = useState<CreateArtifactReviewInput["state"] | null>(null);
  const sentWatch = useLeavingWatch();
  /** Remembers `state` as the review sent, and starts its watch. */
  const sendWatched = (state: CreateArtifactReviewInput["state"]) => {
    setSentReview(state);
    sentWatch.start(
      true,
      (node, by) =>
        (by === "focus" && node === document.body) ||
        chipRoot()?.contains(node) === true ||
        changePopup.current?.contains(node) === true
    );
  };
  const approveButton = useRef<HTMLButtonElement>(null);
  const requestChangesButton = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    if (sentReview === null || pending) return;
    setSentReview(null);
    const owed = sentWatch.take() !== undefined;
    if (requestChangesOpen || !owed) return;
    const sentButton = sentReview === "approved" ? approveButton : requestChangesButton;
    if (sentButton.current === null && focusIsLoose(chipRoot())) chipButton.current?.focus();
  }, [sentReview, pending, requestChangesOpen, sentWatch, chipRoot]);

  // The press a refusal answers keeps the focus on Approve while it is out (`heldPress` below),
  // and a header that its host drew again while the press was out takes the focus it owes,
  // unless the reader has moved the focus elsewhere since the press: a focus on the body after
  // that may be a live update's doing (`takeFormRefusalFocus`). Another header of the same
  // document shows the refusal and takes no focus.
  useEffect(() => {
    if (formRefusal === undefined) return;
    if (takeFormRefusalFocus(formRefusalKey, refusalSurface, chipRoot())) {
      approveButton.current?.focus();
    }
  }, [formRefusal, formRefusalKey, refusalSurface, chipRoot]);
  if (approval === undefined || approval.state === "draft") {
    return null;
  }

  const approveLabel =
    approval.state === "stale" ? `Approve v${approval.latest_version}` : "Approve";
  const requestChangesLabel = "Request changes";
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
  const tooltip = approval.state === "stale"
    ? `Approved at version ${approval.version}; the latest version is ${approval.latest_version}`
    : undefined;

  return {
    artifact,
    approval,
    chipRef,
    chipButton,
    approveButton,
    requestChangesButton,
    changePopup,
    pending,
    drawsActions,
    showApprove: drawsActions && approve && approval.state !== "approved",
    approveLabel,
    actionNames,
    size,
    artifactMark: page === null ? undefined : artifact.id,
    review,
    reviewsOpen,
    requestChangesOpen,
    formRefusal,
    keptRefusal,
    tooltip,
    factsId: !tooltips && tooltip !== undefined ? factsId : undefined,
    label: approvalLabel(approval, page?.CONTROL_LABELS.approval_latest),
    openReviews(event: MouseEvent<HTMLButtonElement>) {
      // Safari does not focus a pointer-pressed button; the dialog must retain this opener.
      event.currentTarget.focus();
      setReviewsOpen(true);
    },
    closeReviews: () => setReviewsOpen(false),
    openChanges(event: MouseEvent<HTMLButtonElement>) {
      if (event.detail > 0 && !pending) event.currentTarget.focus();
      setRequestChangesOpen(true);
    },
    closeChanges() {
      // A closed tooltip-free dialog must not release a review still being sent.
      if (page === null || !pending) review.reset();
      setRequestChangesOpen(false);
    },
    approve() {
      submitGuard.guard(() => {
        setKeptRefusal(null);
        setFormRefusal(formRefusalKey, undefined);
        if (page !== null) sendWatched("approved");
        onReviewSent?.();
        const chip = chipRoot();
        review.mutate({
          artifact,
          at: pressOn(refusalSurface, formRefusalVersions, (node) => chip?.contains(node) === true),
          input: { state: "approved" },
          refusalKey: formRefusalKey,
        });
      });
    },
    submitChanges(reason: string) {
      submitGuard.guard(() => {
        setKeptRefusal(null);
        if (page !== null) sendWatched("changes_requested");
        onReviewSent?.();
        review.mutate({ artifact, input: { reason, state: "changes_requested" }, refusalKey: formRefusalKey });
      });
    },
    retry: () => submitGuard.retryLast(review),
    retryKept() {
      const kept = review.kept;
      if (kept === undefined) return;
      const chip = chipRoot();
      pressOn(refusalSurface, formRefusalVersions, (node) => chip?.contains(node) === true, {
        id: kept.id,
        queryClient,
      });
      kept.retry();
    },
  };
}

export interface ApprovalController {
  readonly artifact: Artifact;
  readonly approval: ArtifactApproval;
  readonly chipRef: RefObject<HTMLDivElement | null>;
  readonly chipButton: RefObject<HTMLButtonElement | null>;
  readonly approveButton: RefObject<HTMLButtonElement | null>;
  readonly requestChangesButton: RefObject<HTMLButtonElement | null>;
  readonly changePopup: RefObject<HTMLDivElement | null>;
  readonly pending: boolean;
  readonly drawsActions: boolean;
  readonly showApprove: boolean;
  readonly approveLabel: string;
  readonly actionNames: { readonly approve: string; readonly requestChanges: string } | undefined;
  readonly size: "compact" | "default";
  readonly artifactMark: string | undefined;
  readonly review: Pick<KeyedWriteResult<unknown, DocumentReview, unknown>,
    "variables" | "late" | "kept" | "isError" | "error" | "stop" | "method">;
  readonly reviewsOpen: boolean;
  readonly requestChangesOpen: boolean;
  readonly formRefusal: ApiError | undefined;
  readonly keptRefusal: { readonly artifactId: string; readonly error: Error } | null;
  readonly tooltip: string | undefined;
  readonly factsId: string | undefined;
  readonly label: string;
  readonly openReviews: (event: MouseEvent<HTMLButtonElement>) => void;
  readonly closeReviews: () => void;
  readonly openChanges: (event: MouseEvent<HTMLButtonElement>) => void;
  readonly closeChanges: () => void;
  readonly approve: () => void;
  readonly submitChanges: (reason: string) => void;
  readonly retry: () => void;
  readonly retryKept: () => void;
}

export function ApprovalFeedback({ controller }: { controller: ApprovalController }): ReactNode {
  const { artifact, drawsActions, review, requestChangesOpen, reviewsOpen, pending, formRefusal, keptRefusal } = controller;
  const reviewNotice = (): ReactNode => {
    if (formRefusal !== undefined) {
      return (
        <p
          className="basis-full min-w-0 type-body whitespace-pre-line [overflow-wrap:anywhere] text-danger"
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
          <QueryError message={stopped} onRetry={controller.retry} retrying={pending} />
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
          onRetry={controller.retryKept}
        />
      );
    }
    if (keptRefusal === null || keptRefusal.artifactId !== artifact.id) return null;
    return (
      <p
        className="basis-full min-w-0 type-body whitespace-pre-line [overflow-wrap:anywhere] text-danger"
        role="alert"
      >
        {isCapExceeded(keptRefusal.error)
          ? keptRefusal.error.message
          : apiErrorMessage(keptRefusal.error, REVIEW_WORDS.failed)}
      </p>
    );
  };

  return (
    <>
      {controller.factsId === undefined ? null : (
        <p
          className="basis-full min-w-0 type-body whitespace-pre-line [overflow-wrap:anywhere] text-text-muted"
          data-approval-facts={artifact.id}
          id={controller.factsId}
        >
          {controller.tooltip}
        </p>
      )}
      {drawsActions && !requestChangesOpen && review.late !== undefined ? (
        <LateStatus
          className="basis-full"
          live={review.late.live}
          onStop={review.stop}
          stopping={review.late.stopping}
          text={REVIEW_WORDS.late}
          tone="text-text-muted"
        />
      ) : null}
      {drawsActions ? reviewNotice() : null}
      {reviewsOpen ? (
        <ReviewsDialog
          artifactId={artifact.id}
          issueKey={artifact.issue_key}
          onClose={controller.closeReviews}
        />
      ) : null}
      {requestChangesOpen ? (
        <RequestChangesDialog
          // Only a failed request for changes is the dialog's to report: a refused Approve, the
          // other press this write makes, is reported under the actions or by the shell.
          error={
            review.isError && review.variables?.input.state === "changes_requested"
              ? review.error
              : null
          }
          initialReason={formRefusal?.changesReason}
          issueKey={artifact.issue_key ?? undefined}
          late={review.late}
          onClose={controller.closeChanges}
          onStop={review.stop}
          onSubmit={controller.submitChanges}
          popupRef={controller.changePopup}
          project={artifact.project}
          saving={pending}
        />
      ) : null}
    </>
  );
}

export function ApprovalChip(props: ApprovalChipProps): ReactNode {
  const controller = useApprovalChip(props);
  if (controller === null) return null;
  return (
    <div
      className={props.layout === "contents" ? "contents" : "inline-flex flex-wrap items-center gap-2"}
      ref={controller.chipRef}
    >
      <Tooltip keepTrigger content={controller.tooltip}>
        <Button
          aria-describedby={controller.factsId}
          aria-haspopup="dialog"
          className={approvalPillClassName(controller.approval.state, controller.size)}
          data-approval-artifact={controller.artifactMark}
          onClick={controller.openReviews}
          ref={controller.chipButton}
          variant="ghost"
        >
          {controller.label}
        </Button>
      </Tooltip>
      {controller.drawsActions ? (
        <ActionsGroup together={props.keepActionsTogether ?? false}>
          {controller.showApprove ? (
            <Button
              aria-label={controller.actionNames?.approve}
              className={controller.size === "compact" ? "shrink-0 type-meta font-normal" : undefined}
              held={controller.pending}
              variant="primary"
              onPress={controller.approve}
              ref={controller.approveButton}
              type="button"
            >
              {controller.approveLabel}
            </Button>
          ) : null}
          <Button
            aria-label={controller.actionNames?.requestChanges}
            className={controller.size === "compact" ? "shrink-0 type-meta font-normal" : undefined}
            held={controller.pending}
            onClick={controller.openChanges}
            ref={controller.requestChangesButton}
            type="button"
          >
            Request changes
          </Button>
        </ActionsGroup>
      ) : null}
      <ApprovalFeedback controller={controller} />
    </div>
  );
}
