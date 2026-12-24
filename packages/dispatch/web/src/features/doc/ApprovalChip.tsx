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
import {
  movePageFocus,
  pressOfWrite,
  useFocusLossOwner,
  type WritePress,
} from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { InboxOpenTextBox } from "../../components/InboxOpenTextBox";
import { approvalPillClassName } from "../../components/Pill";
import { QueryError } from "../../components/QueryError";
import { RefusableButton } from "../../components/RefusableButton";
import { usePageWords, useTooltips } from "../../components/tooltips";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { useLeavingWatch } from "../../hooks/useFocusHandOff";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { useInboxOpenElementTiming } from "../../lib/inbox-open-paint";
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
        // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so LINUX-3826 draws nothing differently outside the Inbox open
        className={`fixed inset-0 z-40 ${page === null ? backdrop40 : ON_PAGE.backdrop}`}
        onClick={onClose}
      />
      {/* biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so LINUX-3826 draws nothing differently outside the Inbox open */}
      <div className="pointer-events-none fixed inset-0 z-40 flex items-start justify-center p-4 pt-20">
        {/* biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged */}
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
            {/* biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged */}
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
        // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so LINUX-3826 draws nothing differently outside the Inbox open
        className={`fixed inset-0 z-40 ${page === null ? backdrop40 : ON_PAGE.backdrop}`}
        onClick={onClose}
      />
      {/* biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so LINUX-3826 draws nothing differently outside the Inbox open */}
      <div className="pointer-events-none fixed inset-0 z-40 flex items-start justify-center p-4 pt-20">
        {/* biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged */}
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
            {/* biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged */}
            <button
              // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so LINUX-3826 draws nothing differently outside the Inbox open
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
  const labelBox = useInboxOpenElementTiming();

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
      settlePress(at);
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

  const [sentReview, setSentReview] = useState<CreateArtifactReviewInput["state"] | null>(null);
  const sentWatch = useLeavingWatch();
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
    if (pending) return true;
    settledAction.current = null;
    sentWatch.take();
    movePageFocus(target);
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
    if (
      takeFormRefusalFocus(formRefusalKey, refusalSurface, chipRef.current, { kind: "chip" }) &&
      approveButton.current
    ) {
      movePageFocus(approveButton.current);
    }
  }, [formRefusal, formRefusalKey, refusalSurface]);
  if (approval === undefined || approval.state === "draft") {
    return null;
  }

  const approveLabel =
    approval.state === "stale" ? `Approve v${approval.latest_version}` : "Approve";
  const label = approvalLabel(approval, page?.CONTROL_LABELS.approval_latest);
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
      {/* biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged */}
      <button
        aria-haspopup="dialog"
        className={approvalPillClassName(approval.state, size, page !== null)}
        data-approval-artifact={page === null ? undefined : artifact.id}
        onClick={(event) => {
          movePageFocus(event.currentTarget, { pressed: true });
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
        {labelBox === undefined ? (
          label
        ) : (
          <InboxOpenTextBox
            attributes={{ "data-approval-chip-label": "" }}
            className="block"
            identifier={labelBox}
            shows={[label]}
          >
            {label}
          </InboxOpenTextBox>
        )}
      </button>
      {variant === "header" && showActions ? (
        <ActionsGroup together={keepActionsTogether}>
          {!approve || approval.state === "approved" ? null : (
            // biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged
            <button
              aria-label={actionNames?.approve}
              className={
                size === "compact"
                  ? // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so LINUX-3826 draws nothing differently outside the Inbox open
                    `inline-flex min-h-6 shrink-0 items-center rounded-[7px] border px-2.5 text-xs leading-5 font-medium refused:cursor-not-allowed refused:opacity-50 md:min-h-0 md:py-px ${pageInkBorder} ${pageInkFill} ${focusVisibleRing}`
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
          {/* biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged */}
          <button
            aria-label={submittingChanges ? requestChangesLabel : actionNames?.requestChanges}
            className={
              size === "compact"
                ? pageHeaderControl
                : `${page === null ? secondaryButton : `min-h-11 rounded-lg border px-3 py-2 text-sm font-medium ${ON_PAGE.action}`} md:min-h-8 md:py-1`
            }
            aria-disabled={requestChangesPress["aria-disabled"]}
            onClick={(event) => {
              if (event.detail > 0 && !pending) {
                movePageFocus(event.currentTarget, { pressed: true });
              }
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
