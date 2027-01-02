import type { Actor, Artifact, ArtifactApproval, AskRead } from "@legion/contracts";
import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import {
  Button,
  Chip,
  ChipText,
  type ChipTextProps,
  type StatedTone,
  XL_CLEARANCE_FOR_28,
} from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type HTMLAttributes,
  type MouseEvent,
  type ReactNode,
  useCallback,
  useEffect,
  useId,
  useRef,
  useState,
} from "react";
import {
  type CreateArtifactReviewInput,
  createArtifactReviewRequest,
  isCapExceeded,
  isReviewVersionMoved,
  isSpecFormRefusal,
} from "../../api/client";
import { artifactReviewsQuery, askThreadQuery, whoAmIQuery } from "../../api/queries";
import { readWithinBound } from "../../api/read-bound";
import { pressOfWrite, useFocusLossOwner, type WritePress } from "../../components/focus-place";
import { armHeldClick } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { QueryError } from "../../components/QueryError";
import { PagePalette, usePageWords, useTooltips } from "../../components/tooltips";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { useLeavingWatch } from "../../hooks/useFocusHandOff";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { focusIsLoose } from "../../lib/roving";
import { pageFailedText, textPrimaryOnSurface } from "../../theme/classes";
import {
  dangerText,
  pageInkText,
  pageMutedText,
  pageQuietText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { mayTakeBackAnswer } from "../ask-body/answer-change";
import { ASK_RECORD_WORDS } from "../ask-body/ask-body-words";
import { MentionField } from "../conversation/MentionField";
import { clearAnswerDraft, putBackTakenWords, useTakenBackWords } from "../inbox/answer-drafts";
import { withRefusalReason } from "../inbox/answer-failure";
import { useTakeBackAnswer } from "../inbox/take-back-answer";
import { AgentName } from "../refs/AgentName";
import { isViewer } from "../refs/actor";
import { MarkdownBody } from "../refs/MarkdownBody";
import { WHOLE_TEXT } from "../refs/task-comments";
import { documentSourceOf } from "../refs/text-references";
import { AppDialog, AppDialogActions, AppDialogTitle } from "../shell/AppDialog";
import { KeptWriteNotice } from "../writes/KeptWriteNotice";
import { doubtedNote, endedWithoutVerdict, writeFailure } from "../writes/keyed-write";
import { LateStatus } from "../writes/LateStatus";
import { keptNote, type LateWrite, useDrawn, useKeyedWrite } from "../writes/useKeyedWrite";
import { useWriteSelection } from "../writes/useWrites";
import { pressStillReaders } from "../writes/write-store";
import { notConfirmedText, stillSendingText } from "../writes/write-words";
import {
  approvalRefusalRead,
  type FormRefusalPress,
  keptOfVersions,
  pressOfKeptRetry,
  pressOn,
  refusedForOlderVersion,
  setFormRefusal,
  settlePress,
  showFormRefusal,
  showKeptRefusal,
  takeFormRefusalFocus,
  useFormRefusal,
  useFormRefusalFocusOwed,
  useRefusalSurface,
} from "./form-refusals";
import { reviewReadKeys } from "./review-reads";
import { refusedReviews, reviewWrite } from "./review-write";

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

function reviewSubject(artifactId: string): string {
  return `review:${artifactId}`;
}

function movedText(refusal: Error, name: string, next: string): string {
  const lead = endedWithoutVerdict(refusal)
    ? `${notConfirmedText(REVIEW_WORDS.what, REVIEW_WORDS.made)} A newer version of ${name} was saved.`
    : `Nothing was recorded, because a newer version of ${name} was saved.`;
  return `${lead} ${next}`;
}

const ON_PAGE = {
  failure: pageFailedText,
  pending: pageQuietText,
  reason: pageMutedText,
  refusal: pageQuietText,
  review: pageInkText,
} as const;

const TONES: Readonly<Record<string, StatedTone>> = {
  approved: "success",
  awaiting: "waiting",
  changes_requested: "refused",
  stale: "waiting",
};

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

export function approvalRequested(
  approval: ArtifactApproval | null | undefined
): approval is ArtifactApproval {
  return approval != null && approval.state !== "draft";
}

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

export function ApprovalText({
  children,
  label,
  room = false,
  size,
  state = "draft",
  wrap = false,
  ...marks
}: Pick<HTMLAttributes<HTMLSpanElement>, "children" | "title"> &
  Pick<ChipTextProps, "size" | "wrap"> & {
    readonly label?: string;
    readonly room?: boolean;
    readonly state?: ArtifactApproval["state"];
  }): ReactNode {
  const page = usePageWords();
  return (
    <span
      {...page?.pageChrome}
      {...marks}
      aria-hidden={room || undefined}
      className={`flex ${wrap ? "min-w-0" : "max-w-full shrink-0"} ${room ? "invisible" : ""}`}
    >
      <PagePalette>
        <ChipText
          label={label ?? page?.CONTROL_LABELS.not_requested ?? APPROVAL_NOT_REQUESTED_LABEL}
          size={size}
          tone={TONES[state] ?? "draft"}
          wrap={wrap}
        />
      </PagePalette>
      {children}
    </span>
  );
}

export function ReviewsDialog({
  artifactId,
  issueKey,
  onClose,
  restoreFocusTo,
}: {
  artifactId: string;
  issueKey: string | null;
  onClose: () => void;
  restoreFocusTo?: () => HTMLElement | null;
}): ReactNode {
  const page = usePageWords();
  const reviews = useQuery(artifactReviewsQuery(artifactId));

  return (
    <PagePalette>
      <AppDialog
        backdrop={40}
        className="space-y-3"
        label="Reviews"
        onClose={onClose}
        placement="top-card"
        restoreFocusTo={restoreFocusTo}
        width="md"
      >
        <div className="flex items-center justify-between gap-3">
          <AppDialogTitle>Reviews</AppDialogTitle>
          <Button onClick={onClose} variant="ghost">
            Close
          </Button>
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
                  {review.withdrawn_at != null
                    ? review.state === "approved"
                      ? "took back approval of"
                      : "took back the change request on"
                    : review.state === "approved"
                      ? "approved"
                      : "requested changes on"}{" "}
                  v{review.version} · <Timestamp at={review.withdrawn_at ?? review.created_at} />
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
      </AppDialog>
    </PagePalette>
  );
}

function RequestChangesDialog({
  documentName,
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
  documentName: string;
  error: Error | null;
  initialReason?: string;
  issueKey?: string;
  late?: LateWrite;
  onClose: () => void;
  onStop?: () => void;
  onSubmit: (reason: string) => void;
  popupRef: (popup: HTMLElement | null) => void;
  project: string;
  saving: boolean;
}): ReactNode {
  const [reason, setReason] = useState(initialReason);
  const textareaRef = useRef<HTMLTextAreaElement>(null);
  const page = usePageWords();
  const trimmed = reason.trim();
  const refusalId = useId();
  const refusal = trimmed === "" ? "Say what needs to change." : null;

  return (
    <PagePalette>
      <AppDialog
        backdrop={40}
        className="space-y-3"
        initialFocusRef={textareaRef}
        label="Request changes"
        onClose={onClose}
        placement="top-card"
        popupRef={popupRef}
        width="sm"
      >
        <AppDialogTitle>Request changes</AppDialogTitle>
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
                : (doubtedNote(
                    error,
                    REVIEW_WORDS.what,
                    REVIEW_WORDS.made,
                    REVIEW_WORDS.request_changes_anew
                  ) ?? "Could not request changes. Try again.")}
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
        <AppDialogActions>
          <Button
            onClick={(event) => {
              armHeldClick(event);
              onClose();
            }}
            pending={page === null && saving}
          >
            {page !== null && saving ? page.CONTROL_LABELS.close : "Cancel"}
          </Button>
          <Button
            onClick={(event) => {
              armHeldClick(event);
              onSubmit(trimmed);
            }}
            pending={saving}
            refused={refusal === null ? undefined : { id: refusalId, words: refusal }}
            variant="primary"
          >
            {saving ? "Submitting…" : "Request changes"}
          </Button>
        </AppDialogActions>
      </AppDialog>
    </PagePalette>
  );
}

function focusPressed(event: MouseEvent<HTMLButtonElement>): void {
  if (event.detail > 0) event.currentTarget.focus();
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

type ChipDocument = Pick<Artifact, "id" | "issue_key" | "project" | "slug">;

function RequestReviewTakeBackControl({
  document,
  read,
  size,
  viewer,
}: {
  document: ChipDocument;
  read: AskRead;
  size: "compact" | undefined;
  viewer: string | undefined;
}): ReactNode {
  const queryClient = useQueryClient();
  const page = usePageWords();
  const { ask } = read;
  const { control, failure } = useTakeBackAnswer({
    answer: ask.kind === "approval" && mayTakeBackAnswer(ask, viewer) ? ask.answer : null,
    answers: read.answers ?? [],
    ask,
    onTakenBack: ({ answer, ask: from }) => {
      putBackTakenWords(from.id, answer.text);
      for (const queryKey of reviewReadKeys(document)) {
        void queryClient.invalidateQueries({ queryKey });
      }
    },
  });
  return (
    <>
      {control === undefined ? null : (
        <Button
          data-ask-take-back=""
          onClick={control.press}
          onClickCapture={focusPressed}
          pending={control.pending || control.held}
          size={size}
        >
          {control.pending ? ASK_RECORD_WORDS.taking_back : control.label}
        </Button>
      )}
      {failure === null ? null : (
        <p
          className={`basis-full min-w-0 text-sm whitespace-pre-line [overflow-wrap:anywhere] ${page === null ? dangerText : ON_PAGE.failure}`}
          role="alert"
        >
          {failure}
        </p>
      )}
    </>
  );
}

function RequestReviewTakeBack({
  askId,
  by,
  document,
  size,
}: {
  askId: string;
  by: Actor;
  document: ChipDocument;
  size: "compact" | undefined;
}): ReactNode {
  const viewer = useQuery(whoAmIQuery()).data?.login;
  const mine = isViewer(by, viewer);
  const read = useQuery({ ...askThreadQuery(askId), enabled: mine });
  if (!mine || read.data === undefined) return null;
  return (
    <RequestReviewTakeBackControl
      document={document}
      read={read.data}
      size={size}
      viewer={viewer}
    />
  );
}

function requestReviewOf(
  approval: ArtifactApproval
): { readonly askId: string; readonly by: Actor } | undefined {
  if (
    approval.state !== "approved" &&
    approval.state !== "changes_requested" &&
    approval.state !== "stale"
  ) {
    return undefined;
  }
  const { ask_id: askId, by } = approval;
  if (askId === undefined || askId === "" || by?.kind !== "user") return undefined;
  return { askId, by };
}

export interface ApprovalChipProps {
  pageVersion?: number | "failed" | "loading" | undefined;
  actionsDocument?: string;
  approve?: boolean;
  artifact: Pick<Artifact, "approval" | "id" | "issue_key" | "name" | "project" | "slug">;
  variant?: "header" | "list";
  showActions?: boolean;
  layout?: "contents" | "inline";
  keepActionsTogether?: boolean;
  size?: "compact" | "default";
  onReviewed?(): void;
}

interface DocumentReview {
  readonly artifact: ApprovalChipProps["artifact"];
  readonly input: CreateArtifactReviewInput;
  readonly refusalKey: string;
  readonly at?: FormRefusalPress;
  readonly note?: { readonly askId: string; readonly words: string };
}

function approves(body: unknown): boolean {
  return typeof body === "object" && body !== null && "state" in body && body.state === "approved";
}

export function ApprovalChip({
  actionsDocument,
  approve = true,
  artifact,
  keepActionsTogether = false,
  layout = "inline",
  onReviewed,
  pageVersion,
  size = "default",
  variant = "list",
  showActions = variant === "header",
}: ApprovalChipProps): ReactNode {
  const { approval } = artifact;
  const [reviewsOpen, setReviewsOpen] = useState(false);
  const [changesFor, setChangesFor] = useState<number | undefined>(undefined);
  const requestChangesOpen = changesFor !== undefined;
  const oldVersionId = useId();
  const drawsActions = approvalRequested(approval) && variant === "header" && showActions;
  const refusalsHere = approvalRefusalRead(artifact);
  const { key: formRefusalKey, versions: formRefusalVersions } = refusalsHere;
  const formRefusal = useFormRefusal(formRefusalKey, formRefusalVersions);
  const focusOwed = useFormRefusalFocusOwed(formRefusalKey);
  const refusalSurface = useRefusalSurface();
  const chipRef = useRef<HTMLDivElement>(null);
  const queryClient = useQueryClient();
  const submitGuard = useSubmitGuard();
  const tooltips = useTooltips();
  const page = usePageWords();
  const drawnVersions = useDrawn(formRefusalVersions);
  const requestAskId = approval?.ask_id ?? "";
  const takenBackNote = useTakenBackWords(requestAskId);
  const requestNote = requestAskId === "" ? undefined : takenBackNote;

  const review = useKeyedWrite({
    about: ({ at }: DocumentReview) => at?.versions,
    drawnFor: drawsActions ? reviewSubject(artifact.id) : undefined,
    detail: ({ input }) => ({ reason: input.reason ?? undefined }),
    inline: ({ at, input }, refusal) =>
      at?.versions !== undefined &&
      at.versions === drawnVersions.current &&
      input.state === "approved" &&
      isSpecFormRefusal(refusal),
    kind: reviewWrite,
    label: ({ artifact: reviewed, input }: DocumentReview) =>
      `${input.state === "approved" ? "Approval" : "Change request"} on ${reviewed.name}`,
    made: REVIEW_WORDS.made,
    replacesRefused: (_press, refused) => approves(refused),
    onSettled: () => submitGuard.release(),
    request: ({ artifact: reviewed, input }: DocumentReview) =>
      createArtifactReviewRequest(reviewed.id, input),
    subject: ({ artifact: reviewed }: DocumentReview) => reviewSubject(reviewed.id),
    target: () => undefined,
    onError: (error, { at, input, refusalKey }) => {
      if (isReviewVersionMoved(error)) settlePress(at);
      if (input.state === "approved" && at !== undefined) {
        showFormRefusal(queryClient, refusalKey, error, at, refusalsHere);
      }
    },
    onEndedElsewhere: ({ at, input, refusalKey }, refusal) => {
      if (input.state === "approved" && refusal !== undefined && at !== undefined) {
        const elsewhere = { ...at, byReader: false };
        showFormRefusal(queryClient, refusalKey, refusal, elsewhere, refusalsHere);
      }
    },
    onKeptRefusal: (error, row) => {
      showKeptRefusal({
        client: queryClient,
        error,
        key: formRefusalKey,
        row,
        surface: refusalSurface,
        versions: formRefusalVersions,
      });
    },
    onKeptSuccess: (_result, write) => {
      settlePress(pressOfKeptRetry(queryClient, write.id, refusalSurface, write.about));
      setFormRefusal(formRefusalKey, undefined);
      onReviewed?.();
      for (const queryKey of reviewReadKeys(artifact)) {
        void queryClient.invalidateQueries({ queryKey });
      }
    },
    onSuccess: (_result, { artifact: reviewed, at, note, refusalKey }) => {
      setFormRefusal(refusalKey, undefined);
      settlePress(at);
      if (note !== undefined) clearAnswerDraft(note.askId, note.words);
      if (page === null) setChangesFor(undefined);
      onReviewed?.();
      const rereads = reviewReadKeys(reviewed).map((queryKey) =>
        queryClient.invalidateQueries({ queryKey })
      );
      if (page === null) return readWithinBound(Promise.all(rereads));
      return Promise.all(rereads).then(() => setChangesFor(undefined));
    },
  });
  const pending = review.isPending || review.keptPending;
  const [answeredRefusal, keptReason] = useWriteSelection(
    `refused:${artifact.id}`,
    [{ subject: reviewSubject(artifact.id) }],
    refusedReviews
  );

  const [sentReview, setSentReview] = useState<CreateArtifactReviewInput["state"] | null>(null);
  const sentWatch = useLeavingWatch();
  const changesPopup = useRef<HTMLElement | null>(null);
  const holdChangesPopup = useCallback((popup: HTMLElement | null) => {
    changesPopup.current = popup;
  }, []);
  const sentPress = useRef<WritePress>(null);
  const sendWatched = (state: CreateArtifactReviewInput["state"]) => {
    setSentReview(state);
    sentPress.current = pressOfWrite();
    sentWatch.start(
      true,
      (node, by) =>
        (by === "focus" && node === document.body) ||
        [chipRef.current, changesPopup.current].some((part) => part?.contains(node) === true)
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
    if (formRefusal === undefined || !focusOwed) return;
    if (takeFormRefusalFocus(formRefusalKey, refusalSurface, chipRef.current, { kind: "chip" })) {
      approveButton.current?.focus();
    }
  }, [focusOwed, formRefusal, formRefusalKey, refusalSurface]);
  if (!approvalRequested(approval)) return null;

  const changedSince =
    tooltips && approval.state === "stale"
      ? `Approved at version ${approval.version}; the latest version is ${approval.latest_version}`
      : undefined;
  const shownVersion = documentVersion(approval, artifact.id);
  const awaitsReview = approval.state === "awaiting" || approval.version !== shownVersion;
  const oldVersion =
    pageVersion === undefined || pageVersion === shownVersion
      ? undefined
      : pageVersion === "loading"
        ? "Wait for the text of this version to load, then review it."
        : pageVersion === "failed"
          ? "The text of this version did not load. Load the page again to review it."
          : `This page shows version ${pageVersion}. Open the current version to review it.`;
  const refused = oldVersion === undefined ? undefined : { id: oldVersionId, words: oldVersion };
  const approveLabel =
    approval.state === "stale" ? `Approve v${approval.latest_version}` : "Approve";
  const buttonSize = size === "compact" ? "compact" : undefined;
  const requestReview = requestReviewOf(approval);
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

  const findings = formRefusal ?? (refusedForOlderVersion(review.error) ? review.error : null);
  const refusalLine = (words: string): ReactNode => (
    <p
      className={`basis-full min-w-0 text-sm whitespace-pre-line [overflow-wrap:anywhere] ${page === null ? dangerText : ON_PAGE.failure}`}
      role="alert"
    >
      {words}
    </p>
  );
  const reviewNotice = (): ReactNode => {
    if (findings !== null) {
      return refusalLine(
        writeFailure(
          { error: findings, method: undefined },
          REVIEW_WORDS.what,
          REVIEW_WORDS.made,
          findings.message,
          findings.message
        ).message
      );
    }
    if (isReviewVersionMoved(answeredRefusal)) {
      return pending || requestChangesOpen || !awaitsReview
        ? null
        : refusalLine(movedText(answeredRefusal, artifact.name, REVIEW_WORDS.read_then_review));
    }
    if (review.variables?.input.state === "approved" && endedWithoutVerdict(review.error)) {
      const { message, retryable } = writeFailure(
        review,
        REVIEW_WORDS.what,
        REVIEW_WORDS.made,
        REVIEW_WORDS.failed
      );
      return (
        <div className="basis-full min-w-0">
          <QueryError
            message={message}
            onRetry={retryable ? () => submitGuard.retryLast(review) : undefined}
            retrying={pending}
          />
        </div>
      );
    }
    const kept = keptOfVersions(review.kept, formRefusalVersions);
    if (kept === undefined) return null;
    const retryKept = kept.retry;
    return (
      <KeptWriteNotice
        alert={kept.alert}
        className="basis-full min-w-0"
        message={keptNote(kept, REVIEW_WORDS.what, REVIEW_WORDS.made)}
        onDiscard={kept.discard}
        onRetry={
          retryKept &&
          (() => {
            const chip = chipRef.current;
            pressOn(refusalSurface, formRefusalVersions, (node) => chip?.contains(node) === true, {
              id: kept.id,
              queryClient,
            });
            retryKept();
          })
        }
      />
    );
  };

  return (
    <div
      className={
        layout === "contents"
          ? "contents"
          : `inline-flex flex-wrap items-center gap-2 ${XL_CLEARANCE_FOR_28}`
      }
      ref={chipRef}
    >
      <PagePalette>
        <Chip
          aria-description={changedSince}
          aria-haspopup="dialog"
          data-approval-artifact={page === null ? undefined : artifact.id}
          label={approvalLabel(approval, page?.CONTROL_LABELS.approval_latest)}
          onClick={(event) => {
            event.currentTarget.focus();
            setReviewsOpen(true);
          }}
          ref={chipButton}
          size="page"
          title={changedSince}
          tone={TONES[approval.state]}
          wrap
        />
        {variant === "header" && showActions ? (
          <ActionsGroup together={keepActionsTogether}>
            {!approve || approval.state === "approved" ? null : (
              <Button
                aria-label={actionNames?.approve}
                onClickCapture={focusPressed}
                onClick={(event) => {
                  armHeldClick(event);
                  submitGuard.guard(() => {
                    settledAction.current = null;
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
                  });
                }}
                pending={pending}
                ref={approveButton}
                refused={refused}
                size={buttonSize}
                variant="primary"
              >
                {approveLabel}
              </Button>
            )}
            <Button
              aria-label={submittingChanges ? requestChangesLabel : actionNames?.requestChanges}
              onClick={(event) => {
                armHeldClick(event);
                settledAction.current = null;
                sentWatch.take();
                if (page === null || isReviewVersionMoved(review.error)) {
                  clearChangeRequestRefusal();
                }
                setChangesFor(shownVersion);
              }}
              onClickCapture={focusPressed}
              pending={pending}
              ref={requestChangesButton}
              refused={refused}
              size={buttonSize}
            >
              {requestChangesLabel}
            </Button>
          </ActionsGroup>
        ) : null}
        {drawsActions && requestReview !== undefined ? (
          <RequestReviewTakeBack
            askId={requestReview.askId}
            by={requestReview.by}
            document={artifact}
            size={buttonSize}
          />
        ) : null}
      </PagePalette>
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
      {drawsActions && oldVersion !== undefined ? (
        <p
          className={`basis-full min-w-0 text-sm [overflow-wrap:anywhere] ${page === null ? textSecondaryOnSurface : ON_PAGE.reason}`}
          id={oldVersionId}
        >
          {oldVersion}
        </p>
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
          error={changeRequestRefused ? review.error : null}
          initialReason={
            formRefusal?.changesReason === undefined
              ? (keptReason ?? requestNote)
              : withRefusalReason(formRefusal.changesReason, keptReason ?? requestNote ?? "")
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
            submitGuard.guard(() => {
              sendWatched("changes_requested");
              review.mutate({
                artifact,
                input: { reason, state: "changes_requested", version: changesFor },
                ...(requestNote === undefined
                  ? {}
                  : { note: { askId: requestAskId, words: requestNote } }),
                refusalKey: formRefusalKey,
              });
            })
          }
          popupRef={holdChangesPopup}
          project={artifact.project}
          saving={pending}
        />
      )}
    </div>
  );
}
