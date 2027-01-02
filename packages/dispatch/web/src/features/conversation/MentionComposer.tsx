import type { DispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { PaletteScope } from "@legion/design/ui";
import { type MutationKey, useQueryClient } from "@tanstack/react-query";
import {
  type ReactNode,
  type Ref,
  type SubmitEvent,
  useEffect,
  useId,
  useImperativeHandle,
  useMemo,
  useRef,
  useState,
} from "react";

import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { useHeldThroughAnswer } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { useFootInset } from "../../hooks/useFootInset";
import type { HeldPress } from "../../hooks/useHeldThroughPress";
import { usePressCapture } from "../../lib/usePressCapture";
import { useReplySent } from "../ask-body/held-foot";
import { INBOX_NOT_REFRESHED } from "../inbox/inbox-read-back";
import { useInboxComposerHold, useSendFormRef } from "../inbox/send-form-landing";
import { useComposerRegistry } from "../margin/margin-context";
import type { AgentRow } from "../refs/agent-registry";
import { useInHeldFoot } from "../threads/held-foot-context";
import { useQuoteIntake } from "../threads/quote-reply";
import type { AgentNames } from "./CachedAuthor";
import {
  ComposerAskFields,
  ComposerFields,
  ComposerFootRow,
  ComposerHead,
} from "./ComposerControls";
import { ComposerDeliveryNotices } from "./ComposerDeliveryNotices";
import { ComposerForm } from "./ComposerForm";
import { ComposerKindSwitch, type KindRefusal } from "./ComposerKindSwitch";
import { ComposerSendStateSection } from "./ComposerSendState";
import { type PlainModes, replyInMode } from "./composer-delivery";
import { prefillMentions, replyPrefill } from "./composer-draft";
import { createHeldSend, heldThroughAnswer } from "./composer-held-send";
import {
  composerFieldsetClass,
  composerFootInsetActive,
  composerFormPresentation,
  composerNamesOf,
  composerOwnLabel,
  composerSendBusy,
  composerTitle,
  composerWrites,
  isComposerDormant,
  isRefusedKind,
  TONES,
} from "./composer-look";
import {
  type AnchorRefusal,
  type ComposerAnchor,
  type ComposerKind,
  type ComposerOwner,
  type DraftIntake,
  isIssueDocumentCommentKey,
  type ListedReplies,
  type ReplyListing,
  type ReplyParent,
  type ReplyTarget,
} from "./composer-model";
import { createSend, issueCommentAction } from "./composer-plan-send";
import { composeRequest } from "./composer-request";
import {
  canSubmitComposer,
  resolveDeletedReply,
  resolveSubmitReason,
} from "./composer-send-reason";
import { ComposerDiscardQuestion } from "./DiscardDraftPrompt";
import { draftSource, useDraftPills } from "./draft-pills";
import { heldText } from "./held-sends";
import type { HostDraft } from "./hosted-draft";
import { KeptDraftOffers } from "./KeptDraftOffers";
import { useUnsentReply } from "./reply-delivery";
import {
  type Address,
  offeredBesideComment,
  type SaveCommentEdit,
  type SentDraft,
} from "./send-request";
import { useUnsentDrafts } from "./unsent-drafts";
import { useComposerDraft } from "./useComposerDraft";
import { useComposerEscape } from "./useComposerEscape";
import { useComposerFocus } from "./useComposerFocus";
import { createDiscard, useComposerMoves } from "./useComposerMoves";
import { useComposerSend } from "./useComposerSend";
import { useDraftDelivery } from "./useDraftDelivery";
import { useDraftHomes } from "./useDraftHomes";
import { useEditedComment, useOpenedEdit } from "./useEditedComment";
import { type OfferedDraft, useKeptDrafts } from "./useKeptDrafts";
import { useReplyPrefill } from "./useReplyPrefill";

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
  const hosted = hostDraft !== undefined;
  const { edit, takeRead } = useOpenedEdit(hostEdit);
  const composeAddress = useMemo<Address | undefined>(
    () => (hosted ? { anchor, edit, kind, owner, replyTo } : undefined),
    [anchor, edit, hosted, kind, owner, replyTo]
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
  const [formRef, trackForm] = useSendFormRef();
  const {
    addAskOption,
    appendToField,
    askOptions,
    body,
    candidates,
    clearDraft,
    closePicker,
    confirmingDiscard,
    dismissDiscardPrompt,
    field,
    focusAddedOption,
    followedBlocks,
    hostSeeds,
    initial,
    insertQuote,
    multiple,
    onBodyChange,
    optionLabelFields,
    pickerOpen,
    previousBody,
    readBody,
    reader,
    readReplacement,
    replaceAsk,
    replaceDraft,
    replacement,
    replacementField,
    replySeeds,
    reseed,
    seedPending,
    setAskOptions,
    setConfirmingDiscard,
    setMultiple,
    setPickerOpen,
    setReplacement,
    setUrgency,
    takeSeededDraft,
    updateAskOption,
    urgency,
  } = useComposerDraft({
    anchor,
    edit,
    held: outgoing.held,
    hostDraft,
    inline,
    keptName,
    kind,
    owner,
    replyTo,
    seedMentions,
    standing,
    unsent,
  });
  const finishingRetry = useRef<WritePress>(null);
  const frameRef = useRef<HTMLDivElement>(null);
  const lastFocusedField = useRef<HTMLElement | null>(null);
  const previousReply = useRef<string | undefined>(undefined);
  const prefilled = useRef<string | undefined>(undefined);
  const mountedHeld = useRef(initial.taken);
  const inHeldFoot = useInHeldFoot();
  const frame = inHeldFoot ? undefined : callerFrame;
  const replySent = useReplySent(body, reply.at, inHeldFoot);
  const unsentReply = useUnsentReply(reply.answer);
  const [kindRefusal, setKindRefusal] = useState<KindRefusal>();
  const compact = inline || edit !== undefined;
  const pills = useDraftPills(compact ? "" : body, draftSource(owner, replyTo, anchor));
  const pillsHold = useRef<((press: HeldPress) => void) | undefined>(undefined);

  const {
    changedSave,
    keptEdit,
    newerRead,
    readFailure,
    reading,
    retry: rereadComment,
    saveSnapshot,
    unread,
  } = useEditedComment({
    edit,
    followedBlocks,
    held: outgoing.held,
    owner,
    previousBody,
    takeRead,
  });
  useComposerFocus(
    autoFocus,
    takeAutoFocus,
    field,
    askOptions.length,
    optionLabelFields,
    focusAddedOption
  );
  const holdsSend = outgoing.held !== undefined;
  const keepsReplySeeds = box === "margin-thread-reply" && replyTo?.mentions !== undefined;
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
  const { cancels, cancelReply, closeOrAsk } = useComposerMoves({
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
    replacement,
    sendingNow: outgoing.sendingNow,
    setConfirmingDiscard,
  });
  const cancelReplyNow = useRef(cancelReply);
  cancelReplyNow.current = cancelReply;
  const closeOrAskNow = useRef(() => closeOrAsk("escape"));
  closeOrAskNow.current = () => closeOrAsk("escape");
  const closeOrAskByPress = useRef(() => closeOrAsk());
  closeOrAskByPress.current = () => closeOrAsk();
  useImperativeHandle(closeAsk, () => () => closeOrAskByPress.current(), []);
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
    stoppedAside,
    takeSeededDraft,
    unsent,
  });
  const dormant = isComposerDormant(refusedKind, finishing, sending, refusal, offered);
  useComposerEscape({
    formRef,
    dormant,
    replyTo,
    standing,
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

  const compose = (
    draft: SentDraft,
    modes: PlainModes,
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
        plainDelivery: modes.plainMode,
        replyTo: replyInMode(replyTo, modes.threadMode),
        saveEdit,
        urgency,
      },
      draft,
      blocks,
      seeds,
      saveSnapshot
    );
  const held = outgoing.held?.request;
  const { notices, outbound, parties, prepared, reach } = useDraftDelivery({
    body,
    candidates,
    compose: (sentBody, modes) => compose({ body: sentBody, replacement }, modes),
    held,
    hostDraft,
    hostSeeds,
    owner,
    pickerOpen,
    reader,
    replyTo,
    suppliedAgents,
  });
  const deletedReply = resolveDeletedReply(replyTo, replyParent, standing);
  const submitInput = {
    changed,
    deletedReply,
    elsewhere,
    kind,
    offered,
    readPending,
    refusedKind,
  };
  const submitReason = resolveSubmitReason(outbound, {
    ...submitInput,
    awaitingSeed: reader === undefined && seedPending(),
    body,
    preparedRefusal: prepared?.refusal,
    replacement,
  });
  const footId = useId();
  const canSubmit = canSubmitComposer(submitReason, sending || reading, upload.pending);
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
    sending,
  });
  const commentAction = issueCommentAction(owner, kind, edit, replyTo);
  const submitPress = usePressCapture(commentAction !== undefined);
  const send = createSend({
    client: queryClient,
    compose,
    draft: {
      closePicker,
      dismissDiscardPrompt,
      followedBlocks,
      hostSeeds,
      readBody,
      readReplacement,
      replySeeds,
      reseed,
      seedPending,
    },
    edit,
    forgetUnsent,
    hostDraft,
    kind,
    outgoing,
    owner,
    reach,
    replyTo,
    rereadComment,
    submitInput,
    unread,
  });
  const submit = (event: SubmitEvent<HTMLFormElement>) => {
    const press = submitPress.take(event);
    event.preventDefault();
    if (canSubmit) send(press);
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
  const bodyLabel = composerOwnLabel(editing, inline, kind);
  const title = composerTitle(editing, kind);
  const writes = composerWrites(editing, kind, owner);
  const quietTone = TONES[palette].foot;
  const discardPrompt = (
    <ComposerDiscardQuestion
      confirming={confirmingDiscard}
      onDiscard={discard}
      onKeep={() => {
        setConfirmingDiscard(false);
        lastFocusedField.current?.focus();
      }}
      palette={palette}
    />
  );
  const keptOffers = (
    <PaletteScope name={palette === "page" ? "page" : null}>
      <KeptDraftOffers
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
        onTakeChanged={newerRead && keptEdit !== "unchecked" ? takeChanged : undefined}
        onTakeGone={takeAway}
        onTakeOffered={refusedKind ? undefined : takeOffered}
      />
    </PaletteScope>
  );
  const deliveryNotices = <ComposerDeliveryNotices {...notices} />;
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
      held={held}
      homes={homes}
      inline={inline}
      keptEdit={keptEdit}
      keptAway={keptAway}
      onCheckAgain={outgoing.retry}
      palette={palette}
      quietTone={quietTone}
      refusal={refusal}
      refusedKind={refusedKind}
      rereadComment={rereadComment}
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
  const sendBusy = composerSendBusy(outgoing.sending, upload.pending, reading);
  if (dormant) return null;
  const formPresentation = composerFormPresentation(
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
      pillsHold={pillsHold}
      pressCapture={submitPress}
      submit={submit}
    >
      <fieldset className={composerFieldsetClass(compact, docked)} {...heldFieldset}>
        <ComposerHead
          agentNames={agentNames}
          anchor={anchor}
          cancelReply={cancelReply}
          closeOrAsk={() => closeOrAsk()}
          compact={compact}
          field={field}
          owner={owner}
          palette={palette}
          replyParent={replyParent}
          replyTo={replyTo}
          sending={sending}
          standing={standing}
          title={title}
        />
        {kindSwitch}
        {discardPrompt}
        <ComposerFields
          body={body}
          bodyLabel={bodyLabel}
          box={box}
          changed={changed}
          compact={compact}
          docked={docked}
          draftTargets={parties.targets}
          field={field}
          homes={homes}
          inline={inline}
          kind={kind}
          offered={offered}
          onBodyChange={onBodyChange}
          owner={owner}
          palette={palette}
          replacement={replacement}
          replacementField={replacementField}
          sending={sending}
          setConfirmingDiscard={setConfirmingDiscard}
          setPickerOpen={setPickerOpen}
          setReplacement={setReplacement}
          standing={standing}
          writes={writes}
        />
        {keptOffers}
        {deliveryNotices}
        <ComposerAskFields
          addAskOption={addAskOption}
          askOptions={askOptions}
          kind={kind}
          multiple={multiple}
          offered={offered}
          optionLabelFields={optionLabelFields}
          owner={owner}
          sending={sending}
          setAskOptions={setAskOptions}
          setMultiple={setMultiple}
          setUrgency={setUrgency}
          updateAskOption={updateAskOption}
          urgency={urgency}
        />
        <ComposerFootRow
          compact={compact}
          docked={docked}
          footId={footId}
          held={sending}
          palette={palette}
          pills={pills}
          pillsHold={pillsHold}
          replySent={replySent}
          sendBusy={sendBusy}
          sendMark={commentAction}
          submitReason={submitReason}
          title={title}
          unsent={unsentReply}
        >
          {sendState}
        </ComposerFootRow>
      </fieldset>
    </ComposerForm>
  );
}
