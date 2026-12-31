import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { type QueryKey, useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useEffect, useId, useRef, useState } from "react";
import {
  apiErrorMessage,
  type CreateArtifactReviewInput,
  createArtifactReviewRequest,
  isCapExceeded,
  isReviewVersionMoved,
  isSpecFormRefusal,
} from "../../api/client";
import { usePageRead } from "../../api/page-error";
import { artifactReviewsQuery } from "../../api/queries";
import { readWithinBound } from "../../api/read-bound";
import type { Artifact, ArtifactApproval } from "../../api/types";
import { pressOfWrite, useFocusLossOwner, type WritePress } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { approvalPillClassName } from "../../components/Pill";
import { QueryError } from "../../components/QueryError";
import { RefreshFailed } from "../../components/RefreshFailed";
import { RefusableButton } from "../../components/RefusableButton";
import { SectionError } from "../../components/SectionError";
import { usePageWords, useTooltips } from "../../components/tooltips";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { useLeavingWatch } from "../../hooks/useFocusHandOff";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import {
  backdrop40,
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
import { withRefusalReason } from "../inbox/answer-failure";
import { AgentName } from "../refs/AgentName";
import { MarkdownBody } from "../refs/MarkdownBody";
import { WHOLE_TEXT } from "../refs/task-comments";
import { documentSourceOf } from "../refs/text-references";
import { focusIsLoose } from "../shell/roving";
import { useDialog } from "../shell/useDialog";
import { KeptWriteNotice } from "../writes/KeptWriteNotice";
import { endedWithoutVerdict, SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { LateStatus } from "../writes/LateStatus";
import { keptNote, type LateWrite, stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";
import { pressStillReaders, useWriteSelection, useWrites } from "../writes/write-store";
import { notConfirmedText, stillSendingText } from "../writes/write-words";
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
import {
  type ReviewScope,
  refusedReviews,
  reviewRefusal,
  reviewSubject,
  reviewWrite,
  useDrawnReview,
  useReadsRefusal,
  useRetryRefusal,
  withOpenTexts,
} from "./review-write";

const REVIEW_WORDS = Object.freeze({
  failed: "Could not record your review.",
  late: stillSendingText("review", "made"),
  made: "made",
  read_then_request:
    "Close this dialog and read it, then request changes again. Your reason is kept.",
  read_then_review: "Read it, then review again.",
  request_changes_anew: "Request changes sends a new review.",
  what: "your review",
} as const);

function movedText(refusal: Error, name: string, next: string): string {
  const lead = endedWithoutVerdict(refusal)
    ? `${notConfirmedText(REVIEW_WORDS.what, REVIEW_WORDS.made)} A newer version of ${name} was saved.`
    : `Nothing was recorded, because a newer version of ${name} was saved.`;
  return `${lead} ${next}`;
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
  refusal: pageQuietText,
  review: pageInkText,
} as const;

export function approvalVersion(approval: ArtifactApproval): number {
  return approval.version ?? approval.latest_version;
}

export function documentVersion(approval: ArtifactApproval, artifactId: string): number {
  return (
    approval.documents?.find(({ artifact_id }) => artifact_id === artifactId)?.version ??
    approval.latest_version
  );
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

export function ReviewsDialog({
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
  const reviews = useQuery(artifactReviewsQuery(artifactId));
  const read = usePageRead(["artifact-reviews", artifactId], reviews);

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
          <RefreshFailed reads={[read]} what="the reviews" />
          {read.replaced ? (
            <SectionError message="Could not load reviews." reads={[read]} />
          ) : reviews.data === undefined ? (
            <p className={`text-sm ${page === null ? textMutedOnSurface : ON_PAGE.pending}`}>
              Loading reviews…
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
                        source={documentSourceOf(artifactId, issueKey)}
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
  documentName,
  documentRefusal,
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
  documentName: string;
  documentRefusal: string | null;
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
  const refusal = documentRefusal ?? (trimmed === "" ? "Say what needs to change." : null);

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
            start="noteTwoByTouch"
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
              {isReviewVersionMoved(error)
                ? movedText(error, documentName, REVIEW_WORDS.read_then_request)
                : isCapExceeded(error)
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

type ApprovalChipLook =
  | { variant?: "list"; read?: undefined }
  | { variant: "header"; read: QueryKey };

export type ApprovalChipProps = ApprovalChipLook & {
  pageVersion?: number | undefined;
  actionsDocument?: string;
  alsoReads?: readonly QueryKey[] | undefined;
  approve?: boolean;
  artifact: Pick<Artifact, "approval" | "id" | "issue_key" | "name" | "project" | "slug">;
  showActions?: boolean;
  layout?: "contents" | "inline";
  keepActionsTogether?: boolean;
  size?: "compact" | "default";
  onReviewed?(): void;
};

interface DocumentReview {
  readonly artifact: ApprovalChipProps["artifact"];
  readonly input: CreateArtifactReviewInput;
  readonly refusalKey: string;
  readonly at?: FormRefusalPress;
}

export function ApprovalChip({
  actionsDocument,
  alsoReads = [],
  approve = true,
  artifact,
  keepActionsTogether = false,
  layout = "inline",
  onReviewed,
  pageVersion,
  read,
  size = "default",
  variant = "list",
  showActions = variant === "header",
}: ApprovalChipProps): ReactNode {
  const { approval } = artifact;
  const [reviewsOpen, setReviewsOpen] = useState(false);
  const [changesFor, setChangesFor] = useState<number | undefined>(undefined);
  const requestChangesOpen = changesFor !== undefined;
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
  const scope: ReviewScope = {
    others: alsoReads,
    read: read ?? [],
    requested: null,
  };
  const subject = drawsActions ? reviewSubject(artifact.id) : undefined;
  const refusalNow = () => reviewRefusal(queryClient, withOpenTexts(queryClient, subject, scope));
  const readsRefusal = useReadsRefusal(refusalNow);
  useDrawnReview(subject, scope);
  const refusalId = useId();
  const tooltips = useTooltips();
  const page = usePageWords();

  const review = useKeyedWrite({
    detail: ({ input }) => ({ ...scope, reason: input.reason ?? undefined }),
    drawnFor: subject,
    inline: ({ input }, refusal) => input.state === "approved" && isSpecFormRefusal(refusal),
    kind: reviewWrite,
    label: ({ artifact: reviewed, input }: DocumentReview) =>
      `${input.state === "approved" ? "Approval" : "Change request"} on ${reviewed.name}`,
    made: REVIEW_WORDS.made,
    onSettled: () => submitGuard.release(),
    request: ({ artifact: reviewed, input }: DocumentReview) =>
      createArtifactReviewRequest(reviewed.id, input),
    subject: ({ artifact: reviewed }: DocumentReview) => reviewSubject(reviewed.id),
    target: () => undefined,
    onError: (error, { at, input, refusalKey }) => {
      if (isReviewVersionMoved(error)) settlePress(at);
      if (input.state === "approved" && isSpecFormRefusal(error) && at !== undefined) {
        setFormRefusal(refusalKey, {
          error,
          press: at,
        });
      }
    },
    onKeptError: (error, write) => {
      const at = pressOfKeptRetry(queryClient, write.id, refusalSurface, formRefusalVersions);
      if (isSpecFormRefusal(error)) {
        setFormRefusal(formRefusalKey, { error, press: at });
        return;
      }
      settlePress(at);
      if (!isReviewVersionMoved(error)) setKeptRefusal({ artifactId: artifact.id, error });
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
      if (page === null) setChangesFor(undefined);
      onReviewed?.();
      const rereads = reviewReadKeys(reviewed).map((queryKey) =>
        queryClient.invalidateQueries({ queryKey })
      );
      if (page === null) return readWithinBound(Promise.all(rereads));
      return Promise.all(rereads).then(() => setChangesFor(undefined));
    },
  });
  const writes = useWrites();
  const keptRetryRefusal = useRetryRefusal(review.kept?.id);
  const pending = review.isPending || review.keptPending;
  const send = (press: () => void) => {
    if (refusalNow() === null) submitGuard.guard(press);
  };
  const [answeredRefusal, keptReason] = useWriteSelection(
    `refused:${artifact.id}`,
    [{ subject: reviewSubject(artifact.id) }],
    refusedReviews
  );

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
    if (pending) {
      target.focus();
      return document.activeElement === target;
    }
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

  const shownVersion = documentVersion(approval, artifact.id);
  const awaitsReview = approval.state === "awaiting" || approval.version !== shownVersion;
  const oldVersion =
    pageVersion === undefined || pageVersion === shownVersion
      ? null
      : `This page shows version ${pageVersion}. Open the current version to review it.`;
  const refusal = readsRefusal ?? oldVersion;
  const refusalProps =
    refusal === null
      ? {}
      : { "aria-describedby": refusalId, title: tooltips ? refusal : undefined };
  const approveLabel =
    approval.state === "stale" ? `Approve v${approval.latest_version}` : "Approve";
  const isChangeRequest = review.variables?.input.state === "changes_requested";
  const changeRequestRefused = isChangeRequest && review.isError;
  const answeredSince = review.error instanceof SendStoppedError && answeredRefusal !== undefined;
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
  const refused = pending || refusal !== null;
  const requestChangesPress = heldPress(refused, () => {
    settledAction.current = null;
    sentWatch.take();
    if (page === null || isReviewVersionMoved(review.error)) clearChangeRequestRefusal();
    setChangesFor(shownVersion);
  });

  const refusalLine = (words: string): ReactNode => (
    <p
      className={`basis-full min-w-0 text-sm whitespace-pre-line [overflow-wrap:anywhere] ${page === null ? dangerText : ON_PAGE.failure}`}
      role="alert"
    >
      {words}
    </p>
  );
  const shownRefusal = keptRefusal?.artifactId === artifact.id ? keptRefusal.error : undefined;
  const reviewNotice = (): ReactNode => {
    if (formRefusal !== undefined) return refusalLine(formRefusal.message);
    if (shownRefusal === undefined && isReviewVersionMoved(answeredRefusal)) {
      return pending || requestChangesOpen || !awaitsReview
        ? null
        : refusalLine(movedText(answeredRefusal, artifact.name, REVIEW_WORDS.read_then_review));
    }
    const stopped =
      review.variables?.input.state === "approved" && !answeredSince
        ? stoppedNote(review, REVIEW_WORDS.what, REVIEW_WORDS.made)
        : undefined;
    if (stopped !== undefined) {
      return (
        <div className="basis-full min-w-0">
          <QueryError
            message={stopped}
            onRetry={() => {
              if (refusalNow() === null) submitGuard.retryLast(review);
            }}
            refusal={readsRefusal}
            retrying={pending}
          />
        </div>
      );
    }
    const kept = review.kept;
    if (kept !== undefined) {
      const retryRefusal = readsRefusal ?? keptRetryRefusal;
      return (
        <>
          <KeptWriteNotice
            alert={kept.alert}
            className="basis-full min-w-0"
            message={keptNote(kept, REVIEW_WORDS.what, REVIEW_WORDS.made)}
            onDiscard={kept.discard}
            onRetry={() => {
              if ((refusalNow() ?? writes.retryRefusal(kept.id)) !== null) return;
              const chip = chipRef.current;
              pressOn(
                refusalSurface,
                formRefusalVersions,
                (node) => chip?.contains(node) === true,
                { id: kept.id, queryClient }
              );
              kept.retry();
            }}
            refusal={retryRefusal}
          />
          {readsRefusal === null && retryRefusal !== null ? (
            <p
              aria-hidden="true"
              className={`basis-full min-w-0 text-xs ${page === null ? textSecondaryOnSurface : ON_PAGE.reason}`}
            >
              {retryRefusal}
            </p>
          ) : null}
        </>
      );
    }
    if (shownRefusal === undefined) return null;
    return refusalLine(
      isCapExceeded(shownRefusal)
        ? shownRefusal.message
        : apiErrorMessage(shownRefusal, REVIEW_WORDS.failed)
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
              {...refusalProps}
              {...heldPress(refused, () =>
                send(() => {
                  settledAction.current = null;
                  setKeptRefusal(null);
                  setFormRefusal(formRefusalKey, undefined);
                  if (page !== null) sendWatched("approved");
                  const chip = chipRef.current;
                  review.mutate({
                    artifact,
                    at: pressOn(
                      refusalSurface,
                      formRefusalVersions,
                      (node) => chip?.contains(node) === true
                    ),
                    input: { state: "approved", version: shownVersion },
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
            {...refusalProps}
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
      {drawsActions && refusal !== null ? (
        <p
          className={`basis-full min-w-0 text-xs ${page === null ? textSecondaryOnSurface : ON_PAGE.reason}`}
          id={refusalId}
        >
          {refusal}
        </p>
      ) : null}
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
      {changesFor === undefined ? null : (
        <RequestChangesDialog
          documentName={artifact.name}
          documentRefusal={readsRefusal}
          error={changeRequestRefused && !answeredSince ? review.error : null}
          initialReason={
            formRefusal?.changesReason === undefined
              ? keptReason
              : withRefusalReason(formRefusal.changesReason, keptReason ?? "")
          }
          issueKey={artifact.issue_key ?? undefined}
          late={review.late}
          onClose={() => {
            clearChangeRequestRefusal();
            if (page === null) {
              setSentReview(null);
              settledAction.current = null;
              sentWatch.take();
            }
            setChangesFor(undefined);
          }}
          onStop={review.stop}
          onSubmit={(reason) =>
            send(() => {
              setKeptRefusal(null);
              sendWatched("changes_requested");
              review.mutate({
                artifact,
                input: { reason, state: "changes_requested", version: changesFor },
                refusalKey: formRefusalKey,
              });
            })
          }
          project={artifact.project}
          saving={pending}
        />
      )}
    </div>
  );
}
