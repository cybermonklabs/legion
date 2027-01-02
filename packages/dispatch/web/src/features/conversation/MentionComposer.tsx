import {
  type DispatchWriting,
  type DispatchWritingBox,
  dispatchWritingBox,
} from "@legion/contracts/dispatch-writing-boxes";
import { Button, PaletteScope } from "@legion/design/ui";
import { type MutationKey, useQueryClient } from "@tanstack/react-query";
import {
  type ComponentProps,
  type KeyboardEvent,
  type MouseEvent,
  type ReactElement,
  type ReactNode,
  type Ref,
  type RefObject,
  type SubmitEvent,
  useCallback,
  useEffect,
  useEffectEvent,
  useId,
  useImperativeHandle,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import {
  ApiError,
  apiErrorMessage,
  canReadAgain,
  isAnchorMissing,
  isCapExceeded,
  isDecisionBlockInBody,
} from "../../api/client";
import type { AskUrgency } from "../../api/types";
import { dsControlBox } from "../../components/design-controls";
import { errorGoes, pressOfWrite, type WritePress } from "../../components/focus-place";
import { refusedFor, useHeldThroughAnswer } from "../../components/held-press";
import { focusGoesTo } from "../../components/press-focus";
import { QueryError, type QueryErrorProps, RETRYING } from "../../components/QueryError";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { ownRead, useReadButton } from "../../hooks/read-button";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { resetTextareaHistory } from "../../hooks/textarea-history";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { useFootInset } from "../../hooks/useFootInset";
import type { HeldPress } from "../../hooks/useHeldThroughPress";
import { useSettled } from "../../hooks/useSettled";
import { beginNamedPress, registerNamedWrite } from "../../lib/browser-timings";
import { TIMING_ACTION, TIMING_MARK } from "../../lib/timing-contract";
import { usePressCapture } from "../../lib/usePressCapture";
import {
  pageComposer,
  pageFailedText,
  quoteAccentBorder,
  quoteBodyText,
} from "../../theme/classes";
import {
  calloutWarningBg,
  calloutWarningBorder,
  calloutWarningText,
  dangerText,
  primaryButtonBg,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import {
  DraftUploadStatus,
  namesTheVersionThatStands,
  uploadFailureNote,
} from "../artifacts/ArtifactUpload";
import { useReplySent } from "../ask-body/held-foot";
import { INBOX_NOT_REFRESHED } from "../inbox/inbox-read-back";
import { useInboxComposerHold, useSendFormRef } from "../inbox/send-form-landing";
import { useComposerRegistry } from "../margin/margin-context";
import { useAgentText, useCachedAgentText } from "../refs/AgentName";
import {
  type AgentRow,
  addressNames,
  readAgentStates,
  useAgentRows,
  useAgentStates,
} from "../refs/agent-registry";
import type { DraftParties } from "../refs/draft-party-markdown";
import {
  type DraftPartyReader,
  loadDraftParties,
  loadedDraftPartyReader,
  NO_DRAFT_PARTIES,
  readDraftParties,
  useDraftPartyReader,
} from "../refs/draft-party-reader";
import { type MentionOption, mentionOptions } from "../refs/party-options";
import { partyReferenceCandidates } from "../refs/party-references";
import { postDeletion } from "../refs/post-marks";
import type { RefPickerWords } from "../refs/ref-picker";
import { textSourceOf } from "../refs/text-references";
import { SEARCH_DEBOUNCE_MS } from "../refs/useRefPicker";
import { useInHeldFoot } from "../threads/held-foot-context";
import { useFieldTextarea, useQuoteIntake, useQuotePlacement } from "../threads/quote-reply";
import { endedWithoutVerdict, retryEffect, SendInterruptedError } from "../writes/keyed-write";
import { KEY_HOURS, lastAnswerText, type SEND_KIND_WORDS } from "../writes/write-words";
import { type FollowedBlocks, followEdit } from "./block-spans";
import type { AgentNames } from "./CachedAuthor";
import { ComposerAskSettings } from "./ComposerAskSettings";
import { ComposerDeliveryNotices } from "./ComposerDeliveryNotices";
import { ComposerFoot } from "./ComposerFoot";
import { ComposerForm } from "./ComposerForm";
import { ComposerHeader } from "./ComposerHeader";
import {
  ComposerGoneStatementOffers,
  ComposerKeptOffers,
  splitKeptAway,
} from "./ComposerKeptDrafts";
import { ComposerReplyRow } from "./ComposerReplyRow";
import {
  ComposerOutlineUploadStatus,
  ComposerRefusalRow,
  ComposerSendState,
} from "./ComposerSendState";
import {
  effectiveTargetsOf,
  oneOrMany,
  resolveOutbound,
  resolveOutboundDelivery,
  resolvePlainDelivery,
  targetNameOf,
} from "./composer-delivery";
import {
  type AskOptionDraft,
  type Draft,
  openingSeeds,
  prefillMentions,
  replyPrefill,
  type SeededMention,
  seededDraft,
  seedHostedDraft,
  withoutOpeningSeeds,
} from "./composer-draft";
import { createHeldSend, heldThroughAnswer } from "./composer-held-send";
import {
  composerBodyLabel,
  composerFieldsetClass,
  composerFootInsetActive,
  composerFormPresentation,
  composerNamesOf,
  composerOwnLabel,
  composerPickerScope,
  composerPillsDraft,
  composerReadsAgents,
  composerSendBusy,
  composerTitle,
  composerTones,
  composerWords,
  composerWrites,
  isComposerDormant,
  isRefusedKind,
  type TONES,
} from "./composer-look";
import {
  type AnchorRefusal,
  type ComposerAnchor,
  type ComposerKind,
  type ComposerOwner,
  commentListKey,
  type DraftIntake,
  isIssueDocumentCommentKey,
  type ListedReplies,
  type ReplyListing,
  type ReplyParent,
  type ReplyTarget,
} from "./composer-model";
import { composeRequest, sentRequestOf } from "./composer-request";
import {
  composerDiscardLabel,
  type ElsewhereWords,
  elsewhereReasonOf,
  resolveDeletedReply,
  resolveOutlineReason,
  resolveSubmitReason,
  sendRetry,
} from "./composer-send-reason";
import {
  COMPOSER_WORDS,
  CONFLICT_READ_FAILED,
  type ComposerWords,
  EDIT_READ_FAILED,
  KEPT_EDIT_WORDS,
  OFFER_REFUSAL,
} from "./composer-words";
import { draftSource, useDraftPills } from "./draft-pills";
import { sendOnEnter } from "./held-composer";
import { type HeldSend, heldText } from "./held-sends";
import type { GoneReplyWords, KeptReplyWords } from "./KeptReply";
import { MentionField, type MentionFieldChange, type MentionFieldHandle } from "./MentionField";
import { OutlineKindChips } from "./OutlineKindChips";
import { OutlineTargetLine } from "./OutlineTargetLine";
import { PageSend } from "./PageSend";
import { ReplyQuote } from "./ReplyQuote";
import { useUnsentReply } from "./reply-delivery";
import {
  type Address,
  addressWords,
  doubtedSendNote,
  heldSeeds,
  KeptEditNotHeldError,
  KeptEditUncheckedError,
  offeredBesideComment,
  type SaveCommentEdit,
  SendMovedError,
  type SentDraft,
  type SentRequest,
  type StatementAnchor,
  sendKind,
  unedited,
  waitsBesideComment,
} from "./send-request";
import { useUnsentDrafts } from "./unsent-drafts";
import { useComposerEscape } from "./useComposerEscape";
import { useComposerFocus } from "./useComposerFocus";
import { createDiscard, type DraftHost, useComposerMoves } from "./useComposerMoves";
import { type PreparedSend, useComposerSend } from "./useComposerSend";
import { askOptionRows, useAppendToField, useDraftFields } from "./useDraftFields";
import { type DraftHomes, useDraftHomes } from "./useDraftHomes";
import { type FailedEditRead, useEditBlocks } from "./useEditBlocks";
import { type MountDraft, mountDraft, type OfferedDraft, useKeptDrafts } from "./useKeptDrafts";
import { usePressedReason } from "./usePressedReason";
import { useReplyPrefill } from "./useReplyPrefill";

export function canSubmitComposer(
  refusal: string | undefined,
  isSaving: boolean,
  pendingUploads: number
): boolean {
  return refusal === undefined && !isSaving && pendingUploads === 0;
}

export function DiscardDraftPrompt({
  onDiscard,
  onKeep,
}: {
  onDiscard: () => void;
  onKeep: () => void;
}): ReactNode {
  return (
    <div
      className={`flex items-center gap-3 rounded-lg border p-2 text-sm ${calloutWarningBorder} ${calloutWarningBg} ${calloutWarningText}`}
      role="alert"
    >
      <span>Discard draft?</span>
      <Button data-acts-at-once="" onClick={onDiscard} type="button" variant="link-danger">
        Discard
      </Button>
      <Button onClick={onKeep} type="button" variant="link">
        Keep
      </Button>
    </div>
  );
}

function ComposerDiscardQuestion({
  confirming,
  onDiscard,
  onKeep,
}: {
  readonly confirming: boolean;
  readonly onDiscard: () => void;
  readonly onKeep: () => void;
}): ReactNode {
  return confirming ? <DiscardDraftPrompt onDiscard={onDiscard} onKeep={onKeep} /> : null;
}

function ComposerSendHint({
  footId,
  footTone,
  submitReason,
}: {
  readonly footId: string;
  readonly footTone: string;
  readonly submitReason: string | undefined;
}): ReactNode {
  return (
    <p className={`min-h-[1lh] text-xs ${footTone}`} id={footId}>
      {submitReason}
    </p>
  );
}

function keptCheckLine(refusal: Error): string {
  return refusal instanceof KeptEditUncheckedError
    ? `${KEPT_EDIT_WORDS.readFailed} ${apiErrorMessage(refusal.cause, COMPOSER_WORDS.refused.unanswered)}`
    : KEPT_EDIT_WORDS.stopped;
}

function refusalMessage(
  refusal: Error,
  request: SentRequest | undefined,
  anchor: ComposerAnchor | undefined,
  anchorRefusal: AnchorRefusal | undefined
): string {
  const anchorMissing = isAnchorMissing(refusal);
  if (anchorMissing && anchorRefusal !== undefined && anchorRefusal.markId === anchor?.mark_id) {
    return anchorRefusal.text;
  }
  if (request !== undefined && !(refusal instanceof SendMovedError)) {
    const doubted = doubtedSendNote(refusal, request);
    if (doubted !== undefined) return doubted;
  }
  return anchorMissing ||
    refusal instanceof SendMovedError ||
    isCapExceeded(refusal) ||
    isDecisionBlockInBody(refusal)
    ? refusal.message
    : `${COMPOSER_WORDS.refused.before}${apiErrorMessage(refusal, COMPOSER_WORDS.refused.unanswered)}`;
}

export const OUTLINE_REFUSAL_CODES = [
  "ANCHOR_MISSING",
  "CAP_EXCEEDED",
  "DECISION_BLOCK_IN_BODY",
  "INVALID_INPUT",
  "ISSUE_CLOSED",
  "KEY_REUSED",
  "POST_DELETED",
] as const;

export type OutlineRefusalCode = (typeof OUTLINE_REFUSAL_CODES)[number];

export type OutlineUploadRefusalCode = "PRECONDITION_FAILED" | "PRECONDITION_REQUIRED";

type OneOrMany = { readonly many: string; readonly one: string };

export interface OutlineAnswers {
  readonly changedEdit: string;
  readonly deletedReply: ComposerWords["deletedReply"];
  readonly delivery: {
    readonly deaf: {
      readonly mixed: string;
      readonly unknown: OneOrMany;
      readonly unlisted: OneOrMany;
    };
    readonly plain: ComposerWords["delivery"]["plain"];
    readonly unsupported: {
      readonly after: string;
      readonly before: OneOrMany;
      readonly instead: ComposerWords["delivery"]["unsupported"]["instead"];
    };
  };
  readonly elsewhere: ElsewhereWords;
  readonly goneReply: GoneReplyWords;
  readonly keptReply: KeptReplyWords;
  readonly late: string;
  readonly refusals: ComposerWords["refusals"];
  readonly refused: Readonly<Record<OutlineRefusalCode | "other", string>>;
  readonly stopped: OutlineDoubtWords & {
    readonly interrupted: Readonly<Record<keyof typeof SEND_KIND_WORDS, string>>;
    readonly moved: Readonly<
      Record<keyof typeof SEND_KIND_WORDS, { readonly after: string; readonly before: string }>
    >;
  };
  readonly upload: {
    readonly gone: string;
    readonly other: string;
    readonly refused: Readonly<Record<OutlineUploadRefusalCode, string>>;
    readonly stopped: OutlineDoubtWords;
  };
}

export interface OutlineNames {
  readonly field: { readonly ask: string; readonly comment: string; readonly edit: string };
  readonly form: string;
  readonly targets: string;
}

function isOutlineRefusalCode(code: string | undefined): code is OutlineRefusalCode {
  return OUTLINE_REFUSAL_CODES.some((known) => known === code);
}

interface OutlineDoubtWords {
  readonly doubted: string;
  readonly expired: string;
  readonly unconfirmed: { readonly after: string; readonly before: string };
}

function outlineDoubt(ending: Error, { doubted, expired, unconfirmed }: OutlineDoubtWords): string {
  const said = {
    expired,
    once: `${unconfirmed.before}${KEY_HOURS}${unconfirmed.after}`,
    twice: doubted,
  }[retryEffect(ending)];
  return ending instanceof ApiError ? `${said} ${lastAnswerText(ending.message)}` : said;
}

function outlineRefusalMessage(
  refusal: Error,
  request: SentRequest | undefined,
  answers: OutlineAnswers
): string {
  if (refusal instanceof SendMovedError) {
    const { after, before } = answers.stopped.moved[sendKind(refusal.stopped)];
    return `${before}${addressWords(refusal.stopped, "to")}${after}`;
  }
  const doubtedEdit = request?.edit === undefined ? undefined : doubtedSendNote(refusal, request);
  if (doubtedEdit !== undefined) return doubtedEdit;
  if (request !== undefined && refusal instanceof SendInterruptedError)
    return answers.stopped.interrupted[sendKind(request)];
  if (endedWithoutVerdict(refusal)) return outlineDoubt(refusal, answers.stopped);
  if (refusal instanceof ApiError && isOutlineRefusalCode(refusal.code)) {
    return answers.refused[refusal.code];
  }
  return answers.refused.other;
}

function outlineUploadMessage(error: Error | null, words: OutlineAnswers["upload"]): string {
  if (error !== null && endedWithoutVerdict(error)) return outlineDoubt(error, words.stopped);
  if (
    error instanceof ApiError &&
    (error.code === "PRECONDITION_FAILED" || error.code === "PRECONDITION_REQUIRED")
  ) {
    return error.code === "PRECONDITION_FAILED" && !namesTheVersionThatStands(error)
      ? words.gone
      : words.refused[error.code];
  }
  return words.other;
}

function outlineDeafMessage(
  deaf: boolean,
  sessions: readonly { readonly capabilities: readonly string[] }[],
  words: OutlineAnswers["delivery"]["deaf"] | undefined
): string | undefined {
  if (!deaf || words === undefined) return;
  const listing = sessions.filter((session) => session.capabilities.length > 0);
  if (listing.length === 0) return words.unlisted[oneOrMany(sessions)];
  return listing.length === sessions.length ? words.unknown[oneOrMany(sessions)] : words.mixed;
}

export interface OutlineKind {
  readonly kind: Exclude<ComposerKind, "suggestion">;
  readonly label: { readonly mark: string; readonly words: string };
}

export interface OutlineLook {
  readonly anchor?: StatementAnchor;
  readonly answers?: OutlineAnswers;
  readonly cancelReply: string;
  readonly discardDraft: string;
  readonly editing?: { readonly id: string };
  readonly end: () => void;
  readonly kept?: { readonly issue: string; readonly statement: string };
  readonly kinds: readonly OutlineKind[];
  readonly names?: OutlineNames;
  readonly picker?: RefPickerWords;
  readonly placeholder: string;
  readonly retry: string;
  readonly send: string;
  readonly sending: string;
  readonly uploadedUnanswered: string;
  readonly uploading: string;
  readonly statementTwice?: string;
  readonly statements?: {
    readonly drawn: (statement: StatementAnchor) => boolean;
    readonly drop: string;
    readonly gone: string;
    readonly goneWaits: string;
    readonly take: string;
  };
  readonly target?: ReactNode;
}

export function keepFocusOnPress(event: MouseEvent<HTMLElement>): void {
  if (event.target instanceof Node && event.currentTarget.contains(event.target)) {
    event.preventDefault();
  }
}

function isIssueComment(
  owner: ComposerOwner,
  kind: ComposerKind,
  edit: unknown,
  replyTo: SentRequest["replyTo"]
): owner is Extract<ComposerOwner, { kind: "issue" }> {
  return (
    owner.kind === "issue" &&
    kind === "comment" &&
    edit === undefined &&
    replyTo?.parentKind !== "message"
  );
}

const ISSUE_COMMENT_ACTION = {
  "data-dd-action-name": TIMING_ACTION.issueComment,
  "data-timing-submit": "",
};

interface ComposerRefusalProps
  extends Pick<QueryErrorProps, "message" | "onRetry" | "reads" | "retrying"> {
  readonly outline: OutlineLook | undefined;
  readonly retryLabel?: string | undefined;
}

function ComposerRefusal({
  palette,
  ...refusal
}: ComposerRefusalProps & { readonly palette: keyof typeof TONES }): ReactNode {
  if (palette === "page") return <PageRefusal {...refusal} />;
  const { outline, retryLabel = outline?.retry, ...line } = refusal;
  return <QueryError {...line} retryLabel={retryLabel} />;
}

function PageRefusal({
  message,
  onRetry,
  outline,
  reads,
  retryLabel = outline?.retry,
  retrying = false,
}: ComposerRefusalProps): ReactNode {
  const line = useRef<HTMLDivElement>(null);
  const withheld = useRef(false);
  withheld.current = onRetry === undefined;
  const retry = useReadButton({
    reads: reads ?? [ownRead(retrying)],
    ref: (control) =>
      control === null || reads === undefined
        ? undefined
        : () => errorGoes(control, withheld.current ? line.current : null),
    start: () => onRetry?.(),
    words: { busy: RETRYING, idle: retryLabel ?? "Retry", onlyPressed: reads === undefined },
  });
  return (
    <div
      className={`flex flex-wrap items-center gap-3 text-sm ${pageFailedText}`}
      onMouseDown={outline === undefined ? undefined : keepFocusOnPress}
      ref={line}
      role="alert"
    >
      <p className="wrap-anywhere whitespace-pre-line">{message}</p>
      {onRetry === undefined ? null : (
        <PaletteScope name="page">
          <div className="flex items-center any-pointer-coarse:min-h-11">
            <Button
              {...retry.props}
              data-acts-at-once={reads === undefined ? "" : undefined}
              pending={retry.out}
            >
              {retry.label}
            </Button>
          </div>
        </PaletteScope>
      )}
    </div>
  );
}

interface PreparedComment {
  readonly body: string;
  readonly parties: DraftParties;
  readonly refusal: string | null;
}

interface AddressedSend {
  readonly addressed: DraftParties;
  readonly prepared: PreparedComment | undefined;
  readonly visibleBody: string;
  readonly sentBody: string;
}

export interface HostDraft extends DraftHost {
  readonly starting: string;
  readonly onChange: (body: string) => void;
  readonly prepareComment?: (body: string, reader: DraftPartyReader) => PreparedComment;
}

interface MentionComposerProps {
  readonly agents?: readonly AgentRow[];
  readonly agentNames?: AgentNames;
  readonly anchor?: ComposerAnchor;
  readonly anchorRefusal?: AnchorRefusal;
  readonly autoFocus?: boolean;
  readonly box: DispatchWritingBox;
  readonly closeAsk?: Ref<() => void>;
  readonly closed?: boolean;
  readonly docked?: boolean;
  readonly finishing?: boolean;
  readonly focusOnReply?: boolean;
  readonly frame?: string;
  readonly edit?: { readonly body: string; readonly id: string };
  readonly hostDraft?: HostDraft;
  readonly heldSend?: boolean;
  readonly intake?: Ref<DraftIntake>;
  readonly seedMentions?: readonly { readonly target: string; readonly title: string }[];
  readonly inline?: boolean;
  readonly kind?: ComposerKind;
  readonly listed?: ListedReplies;
  readonly mutationKey?: MutationKey;
  readonly notice?: ReactNode;
  readonly onCancelReply?: (draft: SentDraft) => void;
  readonly onClose: (byReader: boolean, emptyEscape?: boolean) => void;
  readonly onSent: (answer: unknown, byReader: boolean) => unknown;
  readonly outline?: OutlineLook;
  readonly owner: ComposerOwner;
  readonly ownMoves?: number;
  readonly palette?: keyof typeof TONES;
  readonly quoteVisible?: boolean;
  readonly readPending?: boolean;
  readonly replyKept?: boolean;
  readonly replyTo?: ReplyTarget | null;
  readonly replyParent?: ReplyParent;
  readonly saveEdit?: SaveCommentEdit;
  readonly standing?: boolean;
  readonly stoppedAside?: OfferedDraft;
  readonly takeAutoFocus?: () => boolean;
  readonly onKindChange?: (kind: ComposerKind) => string | undefined;
}

export function MentionComposer({
  agentNames = "live",
  agents: suppliedAgents,
  anchor,
  anchorRefusal,
  autoFocus = false,
  box,
  closeAsk,
  closed = false,
  docked = false,
  finishing = false,
  focusOnReply = true,
  frame: callerFrame,
  edit: hostEdit,
  heldSend = false,
  hostDraft,
  seedMentions = [],
  inline = false,
  intake,
  kind = "comment",
  listed,
  mutationKey,
  notice,
  onCancelReply,
  onClose,
  onKindChange,
  onSent,
  outline,
  owner,
  ownMoves = 0,
  palette = "main",
  quoteVisible = true,
  readPending = false,
  replyKept = false,
  replyParent,
  replyTo = null,
  saveEdit,
  standing = false,
  stoppedAside,
  takeAutoFocus,
}: MentionComposerProps): ReactNode {
  const queryClient = useQueryClient();
  const statement = outline?.anchor;
  const seedKey = [owner.kind, ...seedMentions.map((mention) => mention.target)].join("\n");
  const hosted = hostDraft !== undefined;
  const [readComment, setReadComment] = useState<{
    readonly against: string;
    readonly body: string;
    readonly id: string;
  }>();
  const edit = useMemo(
    () =>
      hostEdit === undefined ||
      readComment?.id !== hostEdit.id ||
      readComment.against !== hostEdit.body
        ? hostEdit
        : { ...hostEdit, body: readComment.body },
    [hostEdit, readComment]
  );
  const composeAddress = useMemo<Address | undefined>(
    () => (hosted ? { anchor, edit, kind, owner, replyTo, statement } : undefined),
    [anchor, edit, hosted, kind, owner, replyTo, statement]
  );
  const [reply, setReply] = useState<{ readonly answer: unknown; readonly at: number }>({
    answer: undefined,
    at: 0,
  });
  const outgoing = useComposerSend(mutationKey, {
    composeAddress,
    landed: (sent, answer, press) => {
      setReply({ answer, at: Date.now() });
      landed(sent, answer, press);
    },
    refused: (held) =>
      edit !== undefined &&
      held.status === "refused" &&
      offeredBesideComment(held.request, held.refusal)
        ? offerRefused(heldText(held))
        : replaceDraft(held.draft.draft),
  });
  const inInbox = outgoing.inboxThreadId !== undefined;
  const registerComposer = useComposerRegistry();
  const { composerName, keptName } = composerNamesOf(mutationKey, hosted);
  const unsent = useUnsentDrafts();
  const [initial] = useState(
    (): MountDraft & {
      readonly seeds: readonly SeededMention[];
      readonly seedPending?: true;
    } => {
      const mounted = mountDraft({
        anchor,
        composerName: keptName,
        edit,
        held: outgoing.held,
        inline,
        kind,
        owner,
        replyTo,
        seedMentions,
        standing,
        statement,
        unsent,
      });
      if (hostDraft === undefined) return { ...mounted, seeds: [] };
      const seeded = seedHostedDraft(hostDraft.starting, seedMentions[0], loadedDraftPartyReader());
      return {
        ...mounted,
        ...(seeded ?? { body: hostDraft.starting, seedPending: true, seeds: [] }),
        ask: undefined,
        replacement: "",
        taken: false,
      };
    }
  );
  const field = useRef<MentionFieldHandle | null>(null);
  const replacementField = useRef<MentionFieldHandle | null>(null);
  const [formRef, trackForm] = useSendFormRef();
  const finishingRetry = useRef<WritePress>(null);
  const frameRef = useRef<HTMLDivElement>(null);
  const lastFocusedField = useRef<HTMLElement | null>(null);
  const optionLabelFields = useRef<Array<MentionFieldHandle | null>>([]);
  const focusAddedOption = useRef(false);
  const previousBody = useRef(initial.body);
  const previousReply = useRef<string | undefined>(undefined);
  const prefilled = useRef<string | undefined>(undefined);
  const mountedHeld = useRef(initial.taken);
  const replySeeds = useRef<readonly SeededMention[]>(heldSeeds(outgoing.held?.request));
  const hostSeeds = useRef<readonly SeededMention[]>(initial.seeds);
  const seededFor = useRef(initial.seedPending ? undefined : seedKey);
  const [body, setBody] = useState(initial.body);
  const candidates = useMemo(() => partyReferenceCandidates(body), [body]);
  const reader = useDraftPartyReader(
    candidates.length > 0 || hostDraft?.prepareComment !== undefined
  );
  const inHeldFoot = useInHeldFoot();
  const frame = inHeldFoot ? undefined : callerFrame;
  const replySent = useReplySent(body, reply.at, inHeldFoot);
  const unsentReply = useUnsentReply(reply.answer);
  const reportBody = useRef(hostDraft?.onChange);
  reportBody.current = hostDraft?.onChange;
  useEffect(() => reportBody.current?.(withoutOpeningSeeds(body, hostSeeds.current)), [body]);
  const [replacement, setReplacement] = useState(initial.replacement);
  const followedBlocks = useRef<FollowedBlocks | undefined>(undefined);
  const writeDraft = useCallback((draft: Draft) => {
    resetTextareaHistory(field.current?.textarea() ?? null, draft.body);
    resetTextareaHistory(replacementField.current?.textarea() ?? null, draft.replacement ?? "");
    setBody(draft.body);
    previousBody.current = draft.body;
    followedBlocks.current = followEdit(followedBlocks.current, draft.body, undefined, undefined);
    setReplacement(draft.replacement ?? "");
  }, []);
  const replaceDraft = useCallback(
    (draft: Draft) => {
      seededFor.current = seedKey;
      writeDraft(draft);
    },
    [seedKey, writeDraft]
  );
  const placeQuote = useQuotePlacement(useFieldTextarea(field), body);
  const insertQuote = useCallback(
    (blocks: readonly string[]) =>
      placeQuote(blocks, (quoted) => {
        previousBody.current = quoted;
        followedBlocks.current = followEdit(followedBlocks.current, quoted, undefined, undefined);
        setBody(quoted);
      }),
    [placeQuote]
  );
  const [askOptions, setAskOptions] = useState<AskOptionDraft[]>(() => askOptionRows(initial.ask));
  const [multiple, setMultiple] = useState(initial.ask?.multiple === true);
  const [urgency, setUrgency] = useState<AskUrgency>(initial.ask?.urgency ?? "med");
  const replaceAsk = useCallback((ask: SentRequest["ask"]) => {
    setAskOptions(askOptionRows(ask));
    setMultiple(ask.multiple);
    setUrgency(ask.urgency);
  }, []);
  const {
    addAskOption,
    clearDraft,
    closePicker,
    confirmingDiscard,
    dismissDiscardPrompt,
    onBodyChange,
    pickerOpen,
    readBody,
    readReplacement,
    setConfirmingDiscard,
    setPickerOpen,
    updateAskOption,
  } = useDraftFields({
    body,
    field,
    focusAddedOptionRef: focusAddedOption,
    followedBlocksRef: followedBlocks,
    host: hostDraft,
    hostSeedsRef: hostSeeds,
    previousBodyRef: previousBody,
    replaceDraft,
    replacement,
    replacementField,
    replySeedsRef: replySeeds,
    seedMentions,
    setAskOptions,
    setBody,
  });
  const [kindRefusal, setKindRefusal] = useState<KindRefusal>();
  const labels = useCachedAgentText();
  const compact = inline || edit !== undefined;
  const outlined = outline !== undefined;
  const answers = outline?.answers;
  const { refusalWords, deliveryWords } = composerWords(answers);
  const pills = useDraftPills(
    composerPillsDraft(compact, outlined, body),
    draftSource(owner, replyTo, anchor)
  );
  const pillsHold = useRef<((press: HeldPress) => void) | undefined>(undefined);

  const reseed = (
    draft: string,
    withReader: DraftPartyReader | undefined,
    seeds: readonly SeededMention[]
  ) => {
    if (hosted) {
      return seedHostedDraft(withoutOpeningSeeds(draft, seeds), seedMentions[0], withReader);
    }
    const seeded = seededDraft(seedMentions, draft, owner, withReader);
    return seeded === undefined ? undefined : { body: seeded, seeds };
  };
  const takeSeededDraft = (draft: SentDraft) => {
    const seeded = reseed(draft.body, reader, hostSeeds.current);
    seededFor.current = seeded === undefined ? undefined : seedKey;
    writeDraft({ ...draft, body: seeded?.body ?? draft.body });
  };
  const takeSeed = useEffectEvent(() => {
    if (seededFor.current === seedKey) return;
    const written = previousBody.current;
    const seeded = reseed(written, reader, hostSeeds.current);
    if (seeded === undefined) return;
    seededFor.current = seedKey;
    hostSeeds.current = seeded.seeds;
    if (seeded.body !== written) writeDraft({ body: seeded.body, replacement });
  });
  useLayoutEffect(() => {
    takeSeed();
  });
  const changedSave =
    edit !== undefined &&
    outgoing.held?.status === "refused" &&
    waitsBesideComment(outgoing.held.refusal)
      ? outgoing.held.id
      : undefined;
  const rereadCommentList = useEffectEvent(() => {
    if (owner.kind === "session") return;
    void queryClient.invalidateQueries({ queryKey: commentListKey(owner) });
  });
  useEffect(() => {
    if (changedSave !== undefined) rereadCommentList();
  }, [changedSave]);
  const editRead = useEditBlocks({
    changedSave,
    editBody: edit?.body,
    editId: edit?.id,
    followedBlocks,
    newer: (id, body) => {
      if (hostEdit?.id === id) setReadComment({ against: hostEdit.body, body, id });
    },
    previousBody,
  });
  const newerRead = editRead.newerRead;
  const heldEdit = outgoing.held?.request.edit;
  const saveSnapshot =
    editRead.snapshot ??
    (edit === undefined || heldEdit?.ifMatch === undefined || heldEdit.id !== edit.id
      ? undefined
      : { body: heldEdit.base ?? edit.body, etag: heldEdit.ifMatch, id: heldEdit.id });
  const unread = edit !== undefined && saveSnapshot === undefined;
  const legacyEdit =
    edit !== undefined && outgoing.held?.request.edit?.olderBuild === true
      ? outgoing.held
      : undefined;
  const keptEdit =
    legacyEdit === undefined
      ? undefined
      : legacyEdit.status === "refused" && legacyEdit.refusal instanceof KeptEditNotHeldError
        ? "notHeld"
        : "unchecked";
  const readFailure =
    editRead.failed === undefined
      ? undefined
      : {
          ...editRead.failed,
          words: changedSave === undefined ? EDIT_READ_FAILED : CONFLICT_READ_FAILED,
        };
  useComposerFocus(
    autoFocus,
    takeAutoFocus,
    field,
    askOptions.length,
    optionLabelFields,
    focusAddedOption
  );
  const holdsSend = outgoing.held !== undefined;
  const keepsReplySeeds =
    outlined || (box === "margin-thread-reply" && replyTo?.mentions !== undefined);
  useReplyPrefill({
    composerName,
    field,
    focusOnReply,
    holdsSend,
    mountedHeldRef: mountedHeld,
    keepsReplySeeds,
    prefilledRef: prefilled,
    previousBody,
    previousReplyRef: previousReply,
    replaceDraft,
    replyKept,
    replySeedsRef: replySeeds,
    replyTo,
    standing,
  });
  useQuoteIntake(
    composerName,
    insertQuote,
    () => quoteVisible && !outgoing.sending && !outgoing.sendingNow()
  );

  const { refusal } = outgoing;
  const inboxReadHeld = inInbox && outgoing.readHeld;
  const sending = outgoing.sending || inboxReadHeld;
  const inboxListHold = useInboxComposerHold(outgoing.inboxThreadId);
  useHeldThroughAnswer(
    (inInbox && (sending || inboxListHold !== undefined)) ||
      heldThroughAnswer(heldSend, outgoing.sending, outgoing.held),
    inInbox
      ? (outgoing.preparingFocus ??
          (outgoing.held === undefined ? inboxListHold : outgoing.held.focus) ??
          null)
      : undefined
  );
  const refusedKind = isRefusedKind(closed, kind);
  const { cancels, cancelReply, endTarget, closeOrAsk } = useComposerMoves({
    askOptions,
    body,
    confirmingDiscard,
    formRef,
    hasOffer: () => offered !== undefined,
    host: hostDraft,
    hostSeedsRef: hostSeeds,
    keepNothing: () => keepNothing(),
    lastFocusedFieldRef: lastFocusedField,
    onCancelReply,
    onClose,
    outline: outline && { aimed: outline.target !== undefined, end: outline.end },
    replacement,
    sendingNow: outgoing.sendingNow,
    setConfirmingDiscard,
  });
  const cancelReplyNow = useRef(cancelReply);
  cancelReplyNow.current = cancelReply;
  const endTargetNow = useRef(endTarget);
  endTargetNow.current = endTarget;
  const closeOrAskNow = useRef(() => closeOrAsk("escape"));
  closeOrAskNow.current = () => closeOrAsk("escape");
  const closeOrAskByPress = useRef(() => closeOrAsk());
  closeOrAskByPress.current = () => closeOrAsk();
  useImperativeHandle(closeAsk, () => () => closeOrAskByPress.current(), []);
  const appendToField = useAppendToField(field, setBody, previousBody);
  const offerLeft = useFocusHandOff(() => field.current?.textarea());
  const homes = useDraftHomes(owner, hostEdit !== undefined, appendToField);
  const { upload } = homes;
  const discardNow = useRef(() => {});
  const listingOf = (reply: ReplyTarget): ReplyListing =>
    listed === undefined ? "standing" : (listed.get(reply.id) ?? "gone");
  const {
    awayTakes,
    changed,
    dropAway,
    dropChanged,
    dropOffered,
    elsewhere,
    forgetUnsent,
    goneAway,
    keepDraft,
    keepNothing,
    keptAway,
    offered,
    offerRefused,
    takeAway,
    takeChanged,
    takeOffered,
  } = useKeptDrafts({
    anchor,
    composerName: keptName,
    discard: discardNow,
    edit,
    field: { askOptions, body, multiple, replacement, urgency },
    homes,
    initial,
    inline,
    intake,
    kind,
    listingOf,
    mountedHeld,
    moves: ownMoves + cancels,
    outgoing,
    owner,
    replaceAsk,
    replaceDraft,
    replyTo,
    seedMentions,
    seeds: keepsReplySeeds ? replySeeds : undefined,
    standing,
    statement,
    stoppedAside,
    takeSeededDraft,
    unsent,
  });
  const dormant = isComposerDormant(refusedKind, finishing, sending, refusal, offered);
  useComposerEscape({
    formRef,
    dormant,
    outlined,
    replyTo,
    standing,
    endTargetNow,
    cancelReplyNow,
    closeOrAskNow,
  });
  useFootInset(
    frame === undefined ? formRef : frameRef,
    composerFootInsetActive(dormant, docked, frame !== undefined),
    "page"
  );
  // biome-ignore lint/correctness/useExhaustiveDependencies: the name's hash is its identity; the key array itself is rebuilt by some hosts on every render, so with `mutationKey` among the dependencies the composer would register again on every render of such a host; `keepDraft` calls through a ref (useKeptDrafts), so the one registered stays current
  useEffect(() => {
    if (mutationKey === undefined) return;
    return registerComposer({ keepDraft, mutationKey });
  }, [composerName, registerComposer]);

  const prepareComment = (
    draft: string,
    withReader: DraftPartyReader | undefined,
    seeds: readonly SeededMention[]
  ) => {
    if (hostDraft?.prepareComment === undefined || withReader === undefined) return undefined;
    const [seed] = openingSeeds(draft, seeds);
    if (seed !== undefined) {
      const prose = withoutOpeningSeeds(draft, seeds);
      draft = prose === "" ? seed.text : `${seed.text}\n\n${prose}`;
    }
    return hostDraft.prepareComment(draft, withReader);
  };
  const preparedComment = prepareComment(body, reader, hostSeeds.current);
  const sendParties = useMemo(
    () =>
      preparedComment?.parties ?? readDraftParties(body, reader, candidates) ?? NO_DRAFT_PARTIES,
    [body, reader, candidates, preparedComment?.parties]
  );
  const preparedBody = preparedComment?.body ?? body;
  const readsAgents = composerReadsAgents(suppliedAgents, owner);
  useAgentRows(readsAgents && pickerOpen);
  const targets = effectiveTargetsOf(owner, replyTo, sendParties).join("\n");
  const namedTargets = useSettled(targets, targets === "" ? 0 : SEARCH_DEBOUNCE_MS);
  const parties = useAgentStates(addressNames(namedTargets.split("\n")), readsAgents, {
    keep: false,
  });
  const agents = suppliedAgents ?? parties.agents;
  const options = useMemo(() => mentionOptions(agents, labels), [agents, labels]);
  const { targetOptions, plainMode } = resolvePlainDelivery(owner, replyTo, sendParties, options);
  const composedRequest = (
    sentBody = body,
    sentReplacement = replacement,
    sentPlainMode = plainMode,
    blocks = followedBlocks.current,
    seeds = replySeeds.current
  ) =>
    composeRequest(
      {
        anchor,
        askOptions,
        edit,
        kind,
        multiple,
        owner,
        plainDelivery: sentPlainMode,
        replyTo,
        saveEdit,
        statement,
        urgency,
      },
      { body: sentBody, replacement: sentReplacement },
      blocks,
      seeds,
      saveSnapshot
    );
  const held = outgoing.held?.request;
  const heldPicked =
    held?.pickedDelivery !== undefined && unedited(held, composedRequest(preparedBody))
      ? held.pickedDelivery
      : undefined;
  const delivery = { heldPicked, owner, parties: sendParties, plainMode, replyTo };
  const outbound = resolveOutbound(preparedBody, delivery);
  const { outboundMode, unsupportedOptions, unsupported, deaf, plainNotice, alternatives } =
    resolveOutboundDelivery(outbound, { ...delivery, body, targetOptions });
  const deletedReply = resolveDeletedReply(replyTo, replyParent, answers?.deletedReply, standing);
  const elsewhereReason = elsewhereReasonOf(elsewhere, held, listingOf, answers?.elsewhere);
  const submitInput = {
    refusedKind,
    deletedReply,
    elsewhereReason,
    changed,
    offered,
    kind,
    body,
    replacement,
    preparedRefusal: preparedComment?.refusal,
    refusalWords,
    readPending,
  };
  const submitReason = resolveSubmitReason(outbound, {
    ...submitInput,
    awaitingSeed: reader === undefined && seededFor.current !== seedKey,
  });
  const footId = useId();
  const canSubmit = canSubmitComposer(
    submitReason,
    sending || (unread && editRead.reading),
    upload.pending
  );
  const outlineReason = resolveOutlineReason(outlined, deletedReply, elsewhereReason);
  const { pressedReason, pressedReasonId, pressRefusal, refusedPress } = usePressedReason(
    { anchor, edit: edit ?? outline?.editing, kind, owner, replyTo, statement },
    outlined,
    submitReason,
    outlineReason
  );
  const { heldFieldset, landed } = createHeldSend({
    client: queryClient,
    clearDraft: () => {
      clearDraft();
      if (box !== "margin-thread-reply" || replyTo?.mentions === undefined) return;
      const prefill = replyPrefill(replyTo);
      replySeeds.current = prefillMentions(replyTo);
      prefilled.current = prefill.body;
      replaceDraft(prefill);
    },
    finishingRetry,
    formRef,
    inline,
    keepNothing: isIssueDocumentCommentKey(mutationKey) ? keepNothing : undefined,
    onClose,
    onSent,
    outgoing,
    outlined,
    sending,
  });
  const commentAction = isIssueComment(owner, kind, edit ?? outline?.editing, replyTo)
    ? ISSUE_COMMENT_ACTION
    : undefined;
  const submitPress = usePressCapture(commentAction !== undefined);
  const send = (press: Event | undefined) => {
    if (unread) {
      editRead.retry();
      return;
    }
    const visible = { body: readBody(), replacement: readReplacement() };
    const seedPending = seededFor.current !== seedKey;
    const timingPress =
      owner.kind === "issue" && commentAction !== undefined
        ? beginNamedPress(TIMING_MARK.issueComment, press, owner.issueKey)
        : undefined;
    const opening = hostSeeds.current;
    const seeds = replySeeds.current;
    const blocks = followedBlocks.current;

    const readSend = (withReader: DraftPartyReader | undefined): AddressedSend | undefined => {
      const seeded = seedPending
        ? reseed(visible.body, withReader, opening)
        : { body: visible.body, seeds: opening };
      if (
        seeded === undefined ||
        (hostDraft?.prepareComment !== undefined && withReader === undefined)
      ) {
        return undefined;
      }
      const prepared = prepareComment(seeded.body, withReader, seeded.seeds);
      const sentBody = prepared?.body ?? seeded.body;
      const addressed = prepared?.parties ?? readDraftParties(sentBody, withReader);
      return addressed === undefined
        ? undefined
        : { addressed, prepared, sentBody, visibleBody: seeded.body };
    };
    const planSend = (
      { addressed, prepared, sentBody, visibleBody }: AddressedSend,
      refused: HeldSend | undefined
    ): PreparedSend | (() => Promise<PreparedSend>) | undefined => {
      const sentPlainMode = resolvePlainDelivery(owner, replyTo, addressed, options).plainMode;
      const composed = composedRequest(sentBody, visible.replacement, sentPlainMode, blocks, seeds);
      const prior = refused?.request;
      const picked =
        prior?.pickedDelivery !== undefined && unedited(prior, composed)
          ? prior.pickedDelivery
          : undefined;
      const plan = resolveOutbound(sentBody, {
        ...delivery,
        heldPicked: picked,
        parties: addressed,
        plainMode: sentPlainMode,
      });
      const reason = resolveSubmitReason(plan, {
        ...submitInput,
        body: visibleBody,
        preparedRefusal: prepared?.refusal,
        replacement: visible.replacement,
      });
      if (reason !== undefined) {
        pressRefusal(reason);
        return undefined;
      }
      dismissDiscardPrompt();
      closePicker();
      const request = sentRequestOf(hosted, refused, composed);
      if (
        isIssueComment(request.owner, request.kind, request.edit, request.replyTo) &&
        request.sendKey !== prior?.sendKey
      ) {
        registerNamedWrite(request.sendKey, timingPress);
      }
      const next = {
        request,
        visibleDraft: prepared === undefined ? undefined : { ...visible, body: visibleBody },
      };
      const sentTargets = effectiveTargetsOf(owner, replyTo, addressed);
      const waitsForStates =
        request !== prior &&
        readsAgents &&
        edit === undefined &&
        kind !== "ask" &&
        replyTo?.parentKind !== "message" &&
        picked === undefined &&
        sentTargets.length > 0 &&
        plan.body === sentBody &&
        (sentTargets.join("\n") !== namedTargets || !parties.current);
      if (waitsForStates) {
        return async () => {
          const rows = await readAgentStates(queryClient, addressNames(sentTargets));
          const { plainMode } = resolvePlainDelivery(
            owner,
            replyTo,
            addressed,
            mentionOptions(rows, labels)
          );
          forgetUnsent();
          return { ...next, request: { ...request, plainDelivery: plainMode } };
        };
      }
      forgetUnsent();
      return next;
    };
    outgoing.send((refused) => {
      const ready = readSend(loadedDraftPartyReader());
      if (ready !== undefined) return planSend(ready, refused);
      return async () => {
        const resolved = readSend(await loadDraftParties());
        if (resolved === undefined) return undefined;
        const planned = planSend(resolved, refused);
        return typeof planned === "function" ? planned() : planned;
      };
    });
  };
  const submit = (event: SubmitEvent<HTMLFormElement>) => {
    const press = submitPress.take(event);
    event.preventDefault();
    if (canSubmit) send(press);
    else refusedPress();
  };
  const discard = createDiscard({
    host: hostDraft,
    keepNothing,
    clearDraft,
    discardSend: outgoing.discard,
    dropChanged,
    dropOffered,
    dismissDiscardPrompt,
    onClose,
    sendingNow: outgoing.sendingNow,
  });
  discardNow.current = discard;
  const editing = edit !== undefined;
  const ownLabel = composerOwnLabel(editing, inline, kind);
  const bodyLabel = composerBodyLabel(ownLabel, editing, kind, outline?.names?.field);
  const title = composerTitle(editing, kind);
  const writes = composerWrites(editing, kind, owner, replyTo);
  const { pickerIssue, pickerProject } = composerPickerScope(owner);
  const { tones, mutedTone, quietTone, failedTone } = composerTones(palette, outlined);
  const drawnIn = outlined ? "page" : palette;
  const discardPrompt = (
    <ComposerDiscardQuestion
      confirming={confirmingDiscard}
      onDiscard={() => {
        lastFocusedField.current?.focus();
        discard();
      }}
      onKeep={() => {
        setConfirmingDiscard(false);
        lastFocusedField.current?.focus();
      }}
    />
  );
  const intoField =
    <Args extends unknown[]>(take: (...args: Args) => void) =>
    (...args: Args) => {
      field.current?.textarea()?.focus({ preventScroll: true });
      take(...args);
    };
  const keptOffers = (
    <PaletteScope name={drawnIn === "page" ? "page" : null}>
      <ComposerKeptOffers
        answers={answers}
        changed={changed}
        gone={goneAway}
        goneTakes={awayTakes}
        keptEdit={keptEdit}
        kind={kind}
        left={offerLeft}
        offered={offered}
        onDiscardChanged={discard}
        onDropGone={dropAway}
        onDropOffered={() => {
          if (box === "margin-composer") {
            setConfirmingDiscard(false);
            field.current?.textarea()?.focus({ preventScroll: true });
          }
          dropOffered();
        }}
        onTakeChanged={newerRead && keptEdit !== "unchecked" ? intoField(takeChanged) : undefined}
        onTakeGone={intoField(takeAway)}
        refusedKind={refusedKind}
        takeOffered={intoField(takeOffered)}
      />
    </PaletteScope>
  );
  const statementLook = outline?.statements;
  const { goneStatements, keptWithLine } = splitKeptAway(keptAway, statementLook);
  const deliveryNotices = (
    <ComposerDeliveryNotices
      alternatives={alternatives}
      deaf={deaf}
      deafOutlineMessage={outlineDeafMessage(deaf, unsupportedOptions, answers?.delivery.deaf)}
      failedTone={failedTone}
      hasOutlineAnswers={answers !== undefined}
      mutedTone={mutedTone}
      outboundMode={outboundMode}
      plainMode={plainMode}
      plainNotice={plainNotice}
      unsupported={unsupported}
      unsupportedOptions={unsupportedOptions}
      words={deliveryWords}
    />
  );
  const inboxReadBack = inInbox ? (
    <>
      {inboxReadHeld && !outgoing.sending && !inHeldFoot ? (
        <p className={`text-sm ${quietTone}`} role="status">
          Your message is sent.
        </p>
      ) : null}
      {outgoing.unsettled === undefined ? null : (
        <QueryError message={`${INBOX_NOT_REFRESHED} ${outgoing.unsettled}.`} />
      )}
    </>
  ) : null;
  const sendState = (
    <ComposerSendStateSection
      anchor={anchor}
      anchorRefusal={anchorRefusal}
      canSubmit={canSubmit}
      changedSave={changedSave}
      readFailure={readFailure}
      deletedReply={deletedReply}
      discard={() => {
        if (formRef.current?.contains(document.activeElement)) field.current?.textarea()?.focus();
        discard();
      }}
      elsewhere={elsewhere}
      footId={footId}
      held={held}
      homes={homes}
      inline={inline}
      keptEdit={keptEdit}
      keptWithLine={keptWithLine}
      onCheckAgain={outgoing.retry}
      outline={outline}
      outlineReason={outlineReason}
      palette={drawnIn}
      quietTone={quietTone}
      refusal={refusal}
      refusedKind={refusedKind}
      rereadComment={editRead.retry}
      send={() => {
        finishingRetry.current = finishing ? pressOfWrite() : null;
        send(undefined);
      }}
      sending={sending}
    >
      {notice}
      {inboxReadBack}
    </ComposerSendStateSection>
  );
  const kindSwitch = (
    <ComposerKindSwitch
      anchor={anchor}
      closed={closed}
      editing={editing}
      kind={kind}
      kindRefusal={kindRefusal}
      onKindChange={onKindChange}
      owner={owner}
      setKindRefusal={setKindRefusal}
    />
  );
  const sendBusy = composerSendBusy(
    outgoing.sending,
    upload.pending,
    outline,
    unread && editRead.reading
  );
  const controls: SharedControls = {
    body,
    bodyLabel,
    box,
    changed,
    deliveryNotices,
    discardPrompt,
    draftTargets: sendParties.targets,
    field,
    footId,
    heldFieldset,
    homes,
    keptOffers,
    kind,
    offered,
    onBodyChange,
    pickerIssue,
    pickerProject,
    replySent,
    sendBusy,
    sendMark: commentAction,
    sending,
    sendState,
    setPickerOpen,
    unsentReply,
    writes,
  };
  if (dormant) return null;
  const replyQuote = !outlined && replyTo !== null && (
    <ReplyQuote
      agentNames={agentNames}
      author={replyTo.actor}
      className="min-w-0 flex-1"
      deleted={postDeletion(replyParent)}
      edited={replyParent?.edited_at}
      excerpt={replyParent === undefined ? "" : replyTo.excerpt}
      excerptTree={replyParent === undefined ? undefined : replyTo.excerptTree}
      palette={palette}
      source={textSourceOf(
        replyTo.parentKind,
        replyTo.id,
        owner.kind === "issue" ? owner.issueKey : undefined,
        replyTo.questionDocument,
        replyTo.actor?.kind
      )}
      to={replyTo.to}
    />
  );
  const formPresentation = composerFormPresentation(
    outline,
    compact,
    docked,
    pickerOpen,
    outgoing.held,
    outgoing.stop,
    quietTone
  );
  return (
    <ComposerForm
      {...formPresentation}
      formRef={trackForm}
      frame={frame}
      frameRef={frameRef}
      heldSend={heldSend || inInbox}
      outlined={outlined}
      pillsHold={pillsHold}
      pressCapture={submitPress}
      submit={submit}
    >
      {outlined ? (
        <OutlineControls
          awayTakes={awayTakes}
          controls={controls}
          dropAway={dropAway}
          endTarget={endTarget}
          goneStatements={goneStatements}
          offerLeft={offerLeft}
          onKindChange={onKindChange}
          options={options}
          outline={outline}
          outlineReason={outlineReason}
          pickerOpen={pickerOpen}
          pressedReason={pressedReason}
          pressedReasonId={pressedReasonId}
          quietTone={quietTone}
          refusedPress={refusedPress}
          statementLook={statementLook}
          submitReason={submitReason}
          takeAway={takeAway}
        />
      ) : (
        <ComposerControls
          anchor={anchor}
          askFields={{
            addAskOption,
            askOptions,
            multiple,
            setAskOptions,
            setMultiple,
            setUrgency,
            updateAskOption,
            urgency,
          }}
          cancelReply={cancelReply}
          closeOrAsk={() => closeOrAsk()}
          compact={compact}
          controls={controls}
          docked={docked}
          inline={inline}
          kindSwitch={kindSwitch}
          optionLabelFields={optionLabelFields}
          palette={palette}
          pills={pills}
          pillsHold={pillsHold}
          replacement={replacement}
          replacementField={replacementField}
          replyQuote={replyQuote}
          setConfirmingDiscard={setConfirmingDiscard}
          setReplacement={setReplacement}
          standing={standing}
          submitReason={submitReason}
          title={title}
          tones={tones}
        />
      )}
    </ComposerForm>
  );
}

function outlineUploadRefusal(outline: OutlineLook, homes: DraftHomes): string | undefined {
  const { pastedElsewhere, upload } = homes;
  if (pastedElsewhere !== undefined || !upload.isError) return;
  return outline.answers === undefined
    ? uploadFailureNote(upload.error)
    : outlineUploadMessage(upload.error, outline.answers.upload);
}

function composerUploadStatus(
  outline: OutlineLook | undefined,
  homes: DraftHomes,
  quietTone: string
): ReactNode {
  const { upload, uploadOwner, pastedElsewhere } = homes;
  if (uploadOwner === undefined) return null;
  if (outline === undefined) {
    return <DraftUploadStatus showRefusal={pastedElsewhere === undefined} upload={upload} />;
  }
  const outlineUploadError = outlineUploadRefusal(outline, homes);
  return (
    <ComposerOutlineUploadStatus
      madeUnanswered={upload.madeUnanswered !== null}
      pending={upload.pending > 0}
      quietTone={quietTone}
      uploadedUnanswered={outline.uploadedUnanswered}
      uploading={outline.uploading}
    >
      {outlineUploadError === undefined ? null : (
        <ComposerRefusal
          message={outlineUploadError}
          onRetry={upload.retry}
          outline={outline}
          palette="page"
          retrying={upload.isPending}
        />
      )}
    </ComposerOutlineUploadStatus>
  );
}

function ComposerSendStateSection({
  anchor,
  anchorRefusal,
  canSubmit,
  changedSave,
  children,
  readFailure,
  deletedReply,
  discard,
  elsewhere,
  footId,
  held,
  homes,
  inline,
  keptEdit,
  keptWithLine,
  onCheckAgain,
  outline,
  outlineReason,
  palette,
  quietTone,
  refusal,
  refusedKind,
  rereadComment,
  send,
  sending,
}: Pick<
  ComponentProps<typeof ComposerSendState>,
  "children" | "footId" | "keptWithLine" | "outlineReason" | "quietTone"
> & {
  readonly anchor: ComposerAnchor | undefined;
  readonly anchorRefusal: AnchorRefusal | undefined;
  readonly canSubmit: boolean;
  readonly changedSave: number | undefined;
  readonly readFailure: (FailedEditRead & { readonly words: string }) | undefined;
  readonly deletedReply: string | undefined;
  readonly discard: () => void;
  readonly elsewhere: string | undefined;
  readonly held: SentRequest | undefined;
  readonly homes: DraftHomes;
  readonly inline: boolean;
  readonly keptEdit: "notHeld" | "unchecked" | undefined;
  readonly onCheckAgain: () => void;
  readonly outline: OutlineLook | undefined;
  readonly palette: keyof typeof TONES;
  readonly refusal: Error | undefined;
  readonly refusedKind: boolean;
  readonly rereadComment: () => void;
  readonly sending: boolean;
  readonly send: () => void;
}): ReactNode {
  const answers = outline?.answers;
  const { statementTwice, retry } = sendRetry(refusal, outline?.statementTwice, canSubmit, send);
  const refusalText =
    refusal === undefined || changedSave !== undefined || keptEdit === "unchecked"
      ? undefined
      : (statementTwice ??
        (answers === undefined
          ? refusalMessage(refusal, held, anchor, anchorRefusal)
          : outlineRefusalMessage(refusal, held, answers)));
  const readFailureText =
    readFailure === undefined
      ? undefined
      : `${readFailure.words} ${apiErrorMessage(readFailure.error, COMPOSER_WORDS.refused.unanswered)}`;
  const conflictReadRefusal =
    readFailureText === undefined ? null : (
      <ComposerRefusal
        message={readFailureText}
        onRetry={canReadAgain(readFailure?.error) ? rereadComment : undefined}
        outline={outline}
        palette={palette}
        reads={[ownRead(readFailure?.retrying === true, readFailure?.error, readFailure?.stateNow)]}
      />
    );
  const keptCheckRefusal =
    keptEdit === "unchecked" && refusal !== undefined ? (
      <ComposerRefusal
        message={keptCheckLine(refusal)}
        onRetry={onCheckAgain}
        outline={outline}
        palette={palette}
        retryLabel={KEPT_EDIT_WORDS.checkAgain}
        retrying={sending}
      />
    ) : null;
  return (
    <>
      {composerUploadStatus(outline, homes, quietTone)}
      {homes.pastedElsewhere === undefined ? null : (
        <ComposerRefusal message={homes.pastedElsewhere} outline={outline} palette={palette} />
      )}
      <ComposerSendState
        footId={footId}
        keptReplyWords={answers?.keptReply}
        keptWithLine={keptWithLine}
        landedElsewhere={homes.landedElsewhere}
        outline={outline}
        outlineReason={outlineReason}
        quietTone={quietTone}
      >
        {children}
      </ComposerSendState>
      {conflictReadRefusal}
      {keptCheckRefusal}
      {refusalText === undefined ? null : (
        <ComposerRefusalRow
          discardLabel={composerDiscardLabel(
            refusedKind,
            elsewhere,
            deletedReply,
            refusal,
            inline,
            outline?.discardDraft
          )}
          keepFocusOnPress={keepFocusOnPress}
          onDiscard={discard}
          outline={outline}
          palette={palette}
        >
          <ComposerRefusal
            message={refusalText}
            onRetry={retry}
            outline={outline}
            palette={palette}
            retrying={sending}
          />
        </ComposerRefusalRow>
      )}
    </>
  );
}

interface SharedControls {
  readonly body: string;
  readonly bodyLabel: string;
  readonly box: DispatchWritingBox;
  readonly changed: SentDraft | undefined;
  readonly deliveryNotices: ReactNode;
  readonly discardPrompt: ReactNode;
  readonly draftTargets: readonly string[];
  readonly field: RefObject<MentionFieldHandle | null>;
  readonly footId: string;
  readonly heldFieldset: ComponentProps<"fieldset">;
  readonly homes: DraftHomes;
  readonly keptOffers: ReactNode;
  readonly kind: ComposerKind;
  readonly offered: OfferedDraft | undefined;
  readonly onBodyChange: (change: MentionFieldChange) => void;
  readonly pickerIssue: string | undefined;
  readonly pickerProject: string | undefined;
  readonly sendBusy: string | undefined;
  readonly replySent: boolean;
  readonly sendMark: typeof ISSUE_COMMENT_ACTION | undefined;
  readonly sending: boolean;
  readonly sendState: ReactNode;
  readonly setPickerOpen: (open: boolean) => void;
  readonly unsentReply: ReturnType<typeof useUnsentReply>;
  readonly writes: DispatchWriting;
}

function OutlineControls({
  awayTakes,
  controls,
  dropAway,
  endTarget,
  goneStatements,
  offerLeft,
  onKindChange,
  options,
  outline,
  outlineReason,
  pickerOpen,
  pressedReason,
  pressedReasonId,
  quietTone,
  refusedPress,
  statementLook,
  submitReason,
  takeAway,
}: {
  readonly awayTakes: ComponentProps<typeof ComposerGoneStatementOffers>["goneTakes"];
  readonly controls: SharedControls;
  readonly dropAway: ComponentProps<typeof ComposerGoneStatementOffers>["onDrop"];
  readonly endTarget: () => void;
  readonly goneStatements: ComponentProps<typeof ComposerGoneStatementOffers>["goneStatements"];
  readonly offerLeft: ComponentProps<typeof ComposerGoneStatementOffers>["left"];
  readonly onKindChange: MentionComposerProps["onKindChange"];
  readonly options: readonly MentionOption[];
  readonly outline: OutlineLook;
  readonly outlineReason: string | undefined;
  readonly pickerOpen: boolean;
  readonly pressedReason: string | undefined;
  readonly pressedReasonId: string;
  readonly quietTone: string;
  readonly refusedPress: () => void;
  readonly statementLook: OutlineLook["statements"];
  readonly submitReason: string | undefined;
  readonly takeAway: ComponentProps<typeof ComposerGoneStatementOffers>["onTake"];
}): ReactNode {
  const {
    body,
    bodyLabel,
    box,
    changed,
    field,
    homes,
    offered,
    onBodyChange,
    pickerIssue,
    pickerProject,
    sending,
    setPickerOpen,
    writes,
  } = controls;
  const text = useAgentText(body, writes, outline.names !== undefined);
  const { upload } = homes;
  const targetName = (target: string): string => targetNameOf(target, options, text.sessionShown);
  return (
    <fieldset
      className="flex min-w-0 flex-col gap-1 border-0 p-0 any-pointer-coarse:gap-2"
      {...controls.heldFieldset}
    >
      {outline.target === undefined ? null : (
        <OutlineTargetLine
          clearLabel={outline.cancelReply}
          keepFocusOnPress={keepFocusOnPress}
          onClear={endTarget}
        >
          {outline.target}
        </OutlineTargetLine>
      )}
      {controls.discardPrompt}
      {}
      <div className={`${pageComposer.line} flex-wrap`}>
        <MentionField
          body={body}
          draftTargets={controls.draftTargets}
          fieldRef={field}
          held={sending}
          issueKey={pickerIssue}
          label={bodyLabel}
          labelHidden
          look={pageComposer.field}
          newlineKey="Shift+Enter"
          onChange={onBodyChange}
          onDrop={homes.drop}
          onKeyDown={(event: KeyboardEvent<HTMLTextAreaElement>) =>
            sendOnEnter(event, pickerOpen, () => {
              if (upload.pending === 0) event.currentTarget.form?.requestSubmit();
            })
          }
          onPaste={homes.paste}
          onPickerOpenChange={setPickerOpen}
          pickerWords={outline.picker}
          placeholder={outline.placeholder}
          project={pickerProject}
          readOnly={changed !== undefined || offered !== undefined}
          targets={
            outline.names === undefined
              ? undefined
              : { label: outline.names.targets, nameOf: targetName }
          }
          writing={dispatchWritingBox(box, writes)}
        />
        {}
        {/* biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the handler only keeps a press on the buttons inside from moving the focus, and each of them is its own control. */}
        <div className={pageComposer.controls} onMouseDown={keepFocusOnPress}>
          <OutlineKindChips
            kind={controls.kind}
            kinds={outline.kinds}
            onKindChange={onKindChange}
          />
          {}
          <div className="flex max-md:-my-1 max-[761px]:group-focus-within:my-0 md:ml-1">
            <PageSend
              busy={controls.sendBusy}
              onRefusedPress={refusedPress}
              refusal={submitReason ?? null}
              refusalShownBy={
                outlineReason !== undefined && submitReason === outlineReason
                  ? controls.footId
                  : pressedReason === undefined
                    ? undefined
                    : pressedReasonId
              }
              type="submit"
              wordsMark={controls.sendMark}
            >
              {outline.send}
            </PageSend>
          </div>
        </div>
      </div>
      {}
      <p
        className={pressedReason === undefined ? "sr-only" : `text-sm ${quietTone}`}
        id={pressedReasonId}
        role="status"
      >
        {pressedReason}
      </p>
      {controls.keptOffers}
      <PaletteScope name="page">
        <ComposerGoneStatementOffers
          goneStatements={goneStatements}
          goneTakes={awayTakes}
          left={offerLeft}
          onDrop={dropAway}
          onTake={takeAway}
          words={statementLook}
        />
      </PaletteScope>
      {controls.deliveryNotices}
      {controls.sendState}
    </fieldset>
  );
}

type KindRefusal = { markId: string | undefined; text: string };

function ComposerKindSwitch({
  anchor,
  closed,
  editing,
  kind,
  kindRefusal,
  onKindChange,
  owner,
  setKindRefusal,
}: {
  readonly anchor: ComposerAnchor | undefined;
  readonly closed: boolean;
  readonly editing: boolean;
  readonly kind: ComposerKind;
  readonly kindRefusal: KindRefusal | undefined;
  readonly onKindChange: MentionComposerProps["onKindChange"];
  readonly owner: ComposerOwner;
  readonly setKindRefusal: (refusal: KindRefusal | undefined) => void;
}): ReactNode {
  if (onKindChange === undefined || editing || owner.kind === "session" || closed) return null;
  return (
    <>
      <fieldset className="flex gap-1">
        <legend className="sr-only">Kind</legend>
        {(["comment", "suggestion", "ask"] as const).map((next) => (
          <button
            aria-pressed={kind === next}
            className={`min-h-11 rounded-lg px-3 text-sm ${kind === next ? primaryButtonBg : textSecondaryOnSurface}`}
            key={next}
            onClick={() => {
              const refused = onKindChange(next);
              setKindRefusal(
                refused === undefined || anchor === undefined
                  ? undefined
                  : { markId: anchor.mark_id, text: refused }
              );
            }}
            type="button"
          >
            {next === "comment" ? "Comment" : next === "suggestion" ? "Suggest" : "Ask"}
          </button>
        ))}
      </fieldset>
      {}
      {kindRefusal === undefined || kindRefusal.markId !== anchor?.mark_id ? null : (
        <p className={`text-sm ${dangerText}`} role="status">
          {}
          {kindRefusal.text}
        </p>
      )}
    </>
  );
}

interface AskFields {
  readonly addAskOption: () => void;
  readonly askOptions: readonly AskOptionDraft[];
  readonly multiple: boolean;
  readonly setAskOptions: (options: (current: AskOptionDraft[]) => AskOptionDraft[]) => void;
  readonly setMultiple: (multiple: boolean) => void;
  readonly setUrgency: (urgency: AskUrgency) => void;
  readonly updateAskOption: (index: number, field: "description" | "label", value: string) => void;
  readonly urgency: AskUrgency;
}

const addOptionId = (composer: string) => `${composer}-add-option`;
const removeOptionId = (composer: string, index: number) => `${composer}-remove-option-${index}`;

function renderComposerAskOptionRow(
  option: AskOptionDraft,
  index: number,
  optionLabelFields: RefObject<Array<MentionFieldHandle | null>>,
  controls: SharedControls,
  askFields: AskFields,
  refusal: string | undefined
): ReactNode {
  const { footId, pickerIssue, pickerProject, sending } = controls;
  const { addAskOption, askOptions, updateAskOption } = askFields;
  const left = askOptions.length - 1;
  const landing =
    left === 0 ? addOptionId(footId) : removeOptionId(footId, Math.min(index, left - 1));
  return (
    <div className="flex flex-wrap items-start gap-2" key={option.id}>
      <fieldset
        className="min-w-0 grow basis-16 space-y-2 border-0 p-0"
        disabled={refusal !== undefined}
      >
        <MentionField
          body={option.label}
          fieldRef={(handle) => {
            optionLabelFields.current[index] = handle;
          }}
          held={sending}
          issueKey={pickerIssue}
          label={`Option ${index + 1} label`}
          labelHidden
          onChange={(change) => updateAskOption(index, "label", change.body)}
          onKeyDown={(event) => {
            if (event.key === "Enter" && !inputMethodKey(event)) {
              event.preventDefault();
              addAskOption();
            }
          }}
          placeholder="Label"
          project={pickerProject}
          start="line"
          writing={dispatchWritingBox("ask-option-label", "ask")}
        />
        <MentionField
          body={option.description}
          held={sending}
          issueKey={pickerIssue}
          label={`Option ${index + 1} description`}
          labelHidden
          onChange={(change) => updateAskOption(index, "description", change.body)}
          placeholder="Description (optional)"
          project={pickerProject}
          start="line"
          writing={dispatchWritingBox("ask-option-description", "ask")}
        />
      </fieldset>
      <Button
        aria-label={`Remove option ${index + 1}`}
        data-acts-at-once=""
        id={removeOptionId(footId, index)}
        {...focusGoesTo(`#${CSS.escape(landing)}`)}
        onClick={() =>
          askFields.setAskOptions((current) =>
            current.filter((_option, currentIndex) => currentIndex !== index)
          )
        }
        {...refusedFor(refusal)}
      >
        Remove
      </Button>
    </div>
  );
}

const HELD_FOOT_SEND = `${dsControlBox} py-0! font-semibold`;
const HELD_FOOT_ROW =
  "flex flex-wrap items-center justify-end gap-x-2 gap-y-1 [&>[role=status]]:order-first [&>p]:order-first [&>p]:mr-auto [&>p]:min-w-0";

function ComposerControls({
  anchor,
  askFields,
  cancelReply,
  closeOrAsk,
  compact,
  controls,
  docked,
  inline,
  kindSwitch,
  optionLabelFields,
  palette,
  pills,
  pillsHold,
  replacement,
  replacementField,
  replyQuote,
  setConfirmingDiscard,
  setReplacement,
  standing,
  submitReason,
  title,
  tones,
}: {
  readonly anchor: ComposerAnchor | undefined;
  readonly askFields: AskFields;
  readonly cancelReply: () => void;
  readonly closeOrAsk: () => void;
  readonly compact: boolean;
  readonly controls: SharedControls;
  readonly docked: boolean;
  readonly inline: boolean;
  readonly kindSwitch: ReactNode;
  readonly optionLabelFields: RefObject<Array<MentionFieldHandle | null>>;
  readonly palette: keyof typeof TONES;
  readonly pills: ComponentProps<typeof ComposerFoot>["pills"];
  readonly pillsHold: ComponentProps<typeof ComposerFoot>["pillsHold"];
  readonly replacement: string;
  readonly replacementField: RefObject<MentionFieldHandle | null>;
  readonly replyQuote: ReactElement | false;
  readonly setConfirmingDiscard: (value: boolean) => void;
  readonly setReplacement: (value: string) => void;
  readonly standing: boolean;
  readonly submitReason: string | undefined;
  readonly title: string;
  readonly tones: (typeof TONES)[keyof typeof TONES];
}): ReactNode {
  const {
    body,
    bodyLabel,
    box,
    changed,
    field,
    homes,
    offered,
    onBodyChange,
    pickerIssue,
    pickerProject,
    sending,
    setPickerOpen,
    writes,
  } = controls;
  const { upload } = homes;
  const refusal = offered === undefined ? undefined : OFFER_REFUSAL;
  const inHeldFoot = useInHeldFoot();
  const foot = (
    <ComposerFoot
      compact={compact}
      docked={docked}
      footId={controls.footId}
      held={controls.sending}
      hint={
        <ComposerSendHint
          footId={controls.footId}
          footTone={tones.foot}
          submitReason={submitReason}
        />
      }
      palette={palette}
      pills={pills}
      pillsHold={pillsHold}
      sendBusy={controls.sendBusy}
      sendClass={inHeldFoot ? HELD_FOOT_SEND : undefined}
      sendMark={controls.sendMark}
      sentTone={controls.replySent ? tones.foot : undefined}
      submitReason={submitReason}
      title={title}
      unsent={controls.unsentReply}
    >
      {controls.sendState}
    </ComposerFoot>
  );
  return (
    <fieldset className={composerFieldsetClass(compact, docked)} {...controls.heldFieldset}>
      {compact || anchor === undefined ? null : (
        <ComposerHeader onClose={closeOrAsk} title={title} />
      )}
      <ComposerReplyRow
        cancelReply={cancelReply}
        field={controls.field}
        palette={palette}
        sending={controls.sending}
        standing={standing}
      >
        {inHeldFoot && standing ? false : replyQuote}
      </ComposerReplyRow>
      {compact || anchor === undefined ? null : (
        <blockquote className={`border-l-2 pl-2 text-sm ${quoteAccentBorder} ${quoteBodyText}`}>
          {}
          {anchor.quote}
        </blockquote>
      )}
      {kindSwitch}
      {controls.discardPrompt}
      {controls.kind === "suggestion" ? (
        <MentionField
          body={replacement}
          fieldRef={replacementField}
          held={sending}
          issueKey={pickerIssue}
          label="Replacement"
          onChange={(change) => {
            setReplacement(change.body);
            setConfirmingDiscard(false);
          }}
          onKeyDown={submitOnModifiedEnter}
          project={pickerProject}
          readOnly={offered !== undefined}
          writing={dispatchWritingBox("suggestion-replacement", "suggestion")}
        />
      ) : null}
      <MentionField
        body={body}
        className={docked && !compact ? "mb-2" : undefined}
        draftTargets={controls.draftTargets}
        fieldRef={field}
        held={sending}
        issueKey={pickerIssue}
        label={bodyLabel}
        labelClassName={tones.label}
        labelHidden={compact}
        onChange={onBodyChange}
        onDrop={homes.drop}
        onKeyDown={(event: KeyboardEvent<HTMLTextAreaElement>) =>
          submitOnModifiedEnter(event, { disabled: upload.pending > 0 })
        }
        onPaste={homes.paste}
        onPickerOpenChange={setPickerOpen}
        placeholder={inHeldFoot && standing ? "Reply" : undefined}
        project={pickerProject}
        readOnly={changed !== undefined || offered !== undefined}
        start={inline ? "line" : "note"}
        writing={dispatchWritingBox(box, writes)}
      />
      {controls.keptOffers}
      {controls.deliveryNotices}
      {controls.kind === "ask" ? (
        <ComposerAskSettings
          addOptionId={addOptionId(controls.footId)}
          multiple={askFields.multiple}
          onAddOption={askFields.addAskOption}
          onMultipleChange={askFields.setMultiple}
          onUrgencyChange={askFields.setUrgency}
          refusal={refusal}
          sending={controls.sending}
          urgency={askFields.urgency}
        >
          {askFields.askOptions.map((option, index) =>
            renderComposerAskOptionRow(
              option,
              index,
              optionLabelFields,
              controls,
              askFields,
              refusal
            )
          )}
        </ComposerAskSettings>
      ) : null}
      {inHeldFoot ? (
        <div className={HELD_FOOT_ROW} data-held-foot-send-row="">
          {foot}
        </div>
      ) : (
        foot
      )}
    </fieldset>
  );
}
