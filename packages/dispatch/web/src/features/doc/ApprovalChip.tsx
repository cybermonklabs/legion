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

const REVIEW_WORDS = Object.freeze({
  failed: "Could not record your review.",
  late: stillSendingText("review", "made"),
  made: "made",
  request_changes_anew: "Request changes sends a new review.",
  what: "your review",
} as const);

function reviewSubject(artifactId: string): string {
  return `review:${artifactId}`;
}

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

export function approvalVersion(approval: ArtifactApproval): number {
  return approval.version ?? approval.latest_version;
}

export const APPROVAL_NOT_REQUESTED_LABEL = "Not requested";

export function approvalLabel(
  approval: ArtifactApproval,
  latest?: string,
  showScope = true
): string {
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
      return approval.state;
  }
}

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
  error: Error | null;
  initialReason?: string;
  issueKey?: string;
  late?: LateWrite;
  onClose: () => void;
  onStop?: () => void;
  onSubmit: (reason: string) => void;
  project: string;
  saving: boolean;
}): ReactNode {
  const [reason, setReason] = useState(initialReason);
  const textareaRef = useRef<HTMLTextAreaElement>(null);
  const dialog = useDialog<HTMLDivElement>({ initialFocusRef: textareaRef, onClose, open: true });
  const page = usePageWords();
  const trimmed = reason.trim();
  const refusalId = useId();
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
          {}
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
              {}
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
  actionsDocument?: string;
  approve?: boolean;
  artifact: Artifact;
  variant?: "header" | "list";
  showActions?: boolean;
  layout?: "contents" | "inline";
  keepActionsTogether?: boolean;
  size?: "compact" | "default";
  onReviewed?(): void;
  onReviewSent?(): void;
  onReviewFailed?(): void;
}

interface DocumentReview {
  readonly artifact: Artifact;
  readonly input: CreateArtifactReviewInput;
  readonly refusalKey: string;
  readonly at?: FormRefusalPress;
}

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
    inline: ({ input }, refusal) => input.state === "approved" && isSpecFormRefusal(refusal),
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
  const requestChangesPress = heldPress(pending, () => {
    settledAction.current = null;
    sentWatch.take();
    if (page === null) clearChangeRequestRefusal();
    setRequestChangesOpen(true);
  });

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
        data-approval-artifact={page === null ? undefined : artifact.id}
        onClick={(event) => {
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
            <button
              aria-label={actionNames?.approve}
              className={
                size === "compact"
                  ? `inline-flex min-h-6 shrink-0 items-center rounded-[7px] border px-2.5 text-xs leading-5 font-medium refused:cursor-not-allowed refused:opacity-50 md:min-h-0 md:py-px ${pageInkBorder} ${pageInkFill} ${focusVisibleRing}`
                  : `min-h-11 rounded-lg px-3 py-2 text-sm font-medium md:min-h-8 md:py-1 ${page === null ? `${primaryButtonBg} ${primaryButtonEnabledHoverBg} ${primaryButtonDisabled}` : ON_PAGE.filled}`
              }
              {...heldPress(pending, () =>
                submitGuard.guard(() => {
                  settledAction.current = null;
                  setKeptRefusal(null);
                  setFormRefusal(formRefusalKey, undefined);
                  if (page !== null) sendWatched("approved");
                  onReviewSent?.();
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
            aria-label={submittingChanges ? requestChangesLabel : actionNames?.requestChanges}
            className={
              size === "compact"
                ? pageHeaderControl
                : `${page === null ? secondaryButton : `min-h-11 rounded-lg border px-3 py-2 text-sm font-medium ${ON_PAGE.action}`} md:min-h-8 md:py-1`
            }
            aria-disabled={requestChangesPress["aria-disabled"]}
            onClick={(event) => {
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
      {}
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
