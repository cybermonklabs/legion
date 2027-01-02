import type { CommentWithTrees, CreateCommentInput, DeliveryCapability } from "@legion/contracts";
import { Button, GrowingTextarea } from "@legion/design/ui";
import { cancelListTabExit } from "@legion/proof-editor/list-tab-exit";
import { hashKey, type MutationKey } from "@tanstack/react-query";
import { type ReactNode, useEffect, useMemo, useRef } from "react";

import { ApiError, api } from "../../api/client";
import { heldField, heldPress, useHeldThroughAnswer } from "../../components/held-press";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { resetTextareaHistory, useTextareaHistory } from "../../hooks/textarea-history";
import { useSending } from "../../hooks/useSending";
import { ownWords } from "../../lib/own-words";
import { pageComposer, pageFailedText, pageLineField } from "../../theme/classes";
import { pageMutedText } from "../../theme/shell-classes";
import { ComposerDeliveryNotices } from "../conversation/ComposerDeliveryNotices";
import { resolveOutboundDelivery, resolvePlainDelivery } from "../conversation/composer-delivery";
import { composerNameOf } from "../conversation/composer-names";
import { COMPOSER_WORDS } from "../conversation/composer-words";
import { deliveryModesOf } from "../conversation/delivery";
import { commandWithoutTextRefusal, deliveryPlan } from "../conversation/send-request";
import { textareaListNewline } from "../conversation/textarea-list-keys";
import { textareaListKey } from "../conversation/textarea-list-tab";
import { useUnsentDrafts } from "../conversation/unsent-drafts";
import {
  NO_DRAFT_PARTIES,
  readDraftParties,
  useDraftPartyReader,
} from "../refs/draft-party-reader";
import type { MentionOption } from "../refs/party-options";
import { partyReferenceCandidates } from "../refs/party-references";
import { useQuoteIntake, useQuotePlacement } from "../threads/quote-reply";
import { type ThreadMessage, threadMessageWrite } from "../threads/thread-message-write";
import { retryCanHelp, stoppedNote } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { SEND_KIND_WORDS } from "../writes/write-words";
import { MESSAGE_WORDS } from "./message-words";

export interface ThreadParty {
  readonly delivery: DeliveryCapability;
  readonly target: string;
}

interface CommentPress {
  readonly body: string;
  readonly input: CreateCommentInput;
}

export function MessageBox({
  autoFocus = false,
  issueKey,
  label,
  onSent,
  options,
  party,
  sendKey,
}: {
  readonly autoFocus?: boolean;
  readonly issueKey: string;
  readonly label: string;
  readonly onSent?: (comment: CommentWithTrees) => void;
  readonly options: readonly MentionOption[];
  readonly party: ThreadParty | undefined;
  readonly sendKey: MutationKey;
}): ReactNode {
  const unsent = useUnsentDrafts();
  const name = composerNameOf(sendKey);
  const body = unsent.useUnsent(name)?.body ?? "";
  const field = useRef<HTMLTextAreaElement>(null);
  useEffect(() => {
    const node = field.current;
    return () => cancelListTabExit(node);
  }, []);
  const writeBody = (next: string) =>
    unsent.write(name, next === "" ? undefined : { body: next, replacement: "" });
  const fieldRef = useTextareaHistory({ hostRef: field, value: body, write: writeBody });
  const { sending, sendingNow } = useSending(sendKey);
  const { sendingNow: escapeHeld } = useSending(sendKey, { untilDeadline: true });
  const held = useHeldThroughAnswer(sending);
  const sendHeld = () => held || sendingNow();
  const target = party?.target;
  const recipient = options.find((option) => option.target === target);
  const takesNoMessage =
    recipient !== undefined && deliveryModesOf(recipient.capabilities).length === 0;
  const write = useKeyedWrite<CommentWithTrees, CommentPress, unknown, ThreadMessage>({
    detail: (press) => ({ body: press.body, issueKey }),
    inline: true,
    kind: threadMessageWrite,
    label: () => MESSAGE_WORDS.new_thread,
    method: "POST",
    mutationKey: sendKey,
    onSuccess: (comment, press) => {
      if (unsent.read(name)?.body === press.body) {
        resetTextareaHistory(field.current, "");
        unsent.write(name, undefined);
      }
      if (comment !== null) onSent?.(comment);
    },
    write: (press, bounds) => api.createComment(issueKey, press.input, bounds),
  });
  const doubted = stoppedNote(write, SEND_KIND_WORDS.message.what, SEND_KIND_WORDS.message.made);
  useEffect(() => {
    if (autoFocus) field.current?.focus();
  }, [autoFocus]);
  const placeQuote = useQuotePlacement(field, body);
  useQuoteIntake(name, (blocks) =>
    placeQuote(blocks, (quoted) => unsent.write(name, { body: quoted, replacement: "" }))
  );
  const words = body.trimStart().startsWith("/") ? body.trim() : body;
  const plainMode = party?.delivery ?? "steer";
  const plan = deliveryPlan(words, plainMode);
  const empty =
    ownWords(body).trim() === "" ||
    commandWithoutTextRefusal(plan, COMPOSER_WORDS.refusals.afterCommand) !== undefined;
  const candidates = useMemo(() => partyReferenceCandidates(plan.body), [plan.body]);
  const reader = useDraftPartyReader(candidates.length > 0);
  const named = useMemo(
    () => readDraftParties(plan.body, reader, candidates) ?? NO_DRAFT_PARTIES,
    [candidates, plan.body, reader]
  );
  const owner = { issueKey, kind: "issue" } as const;
  const receivers =
    party === undefined
      ? []
      : resolvePlainDelivery(owner, { parentKind: "comment", thread: party }, named, options)
          .targetOptions;
  // MUTANT (scratch only, INFRA-7964): the notices read every message as a Send.
  const notices = resolveOutboundDelivery(deliveryPlan(words, "steer"), {
    body: words,
    heldPicked: undefined,
    owner,
    parties: { named: recipient !== undefined },
    plainMode,
    replyTo: null,
    targetOptions: takesNoMessage ? receivers.filter((option) => option !== recipient) : receivers,
    threadMode: undefined,
  });
  const send = () => {
    if (empty || sendHeld() || target === undefined) return;
    const press = {
      body,
      input: { body: plan.body, delivery: plan.delivery, mentions: [{ target }] },
    };
    if (write.isError && hashKey([press]) === hashKey([write.variables])) write.retry();
    else write.mutate(press);
  };
  return (
    <form
      className={pageComposer.box}
      onSubmit={(event) => {
        event.preventDefault();
        send();
      }}
    >
      <div className="flex min-w-0 items-end gap-2">
        <div className={`touch-floor:min-w-[44px] touch-floor:pb-0 ${pageLineField}`}>
          <GrowingTextarea
            focusShownBy="container"
            label={label}
            {...heldField(held)}
            onChange={(event) => writeBody(event.target.value)}
            onKeyDown={(event) => {
              if (textareaListKey(event, event.currentTarget)) return;
              if (submitOnModifiedEnter(event)) return;
              if (textareaListNewline(event, event.currentTarget, "Enter")) return;
              if (event.key !== "Escape" || inputMethodKey(event)) return;
              if (!escapeHeld()) return;
              event.preventDefault();
              event.stopPropagation();
            }}
            ref={fieldRef}
            value={body}
          />
        </div>
        <div className={pageComposer.controls}>
          <Button
            data-page-chrome=""
            pending={held}
            refused={
              target === undefined
                ? MESSAGE_WORDS.agent_first
                : empty
                  ? MESSAGE_WORDS.words_first
                  : undefined
            }
            size="compact"
            type="submit"
          >
            {held ? MESSAGE_WORDS.sending : MESSAGE_WORDS.send}
          </Button>
        </div>
      </div>
      {takesNoMessage ? (
        <p className={`text-sm ${pageFailedText}`} data-page-chrome="">
          {MESSAGE_WORDS.no_delivery}
        </p>
      ) : null}
      <div data-author-text="">
        <ComposerDeliveryNotices
          alternatives={notices.alternatives}
          deaf={notices.deaf}
          deafOutlineMessage={undefined}
          failedTone={pageFailedText}
          hasOutlineAnswers={false}
          mutedTone={pageMutedText}
          outboundMode={notices.outboundMode}
          plainMode={plainMode}
          plainNotice={notices.plainNotice}
          unsupported={notices.unsupported}
          unsupportedOptions={notices.unsupportedOptions}
          words={COMPOSER_WORDS.delivery}
        />
      </div>
      {write.isError && !sending ? (
        <p className={`flex flex-wrap items-center gap-2 text-sm ${pageFailedText}`} role="alert">
          {doubted === undefined && write.error instanceof ApiError ? (
            <span data-author-text="">{write.error.message}</span>
          ) : (
            <span data-page-chrome="">{doubted ?? MESSAGE_WORDS.message_not_sent}</span>
          )}
          {retryCanHelp(write.error) ? (
            <Button
              data-page-chrome=""
              onClick={
                heldPress(held, () => {
                  if (!sendingNow()) write.retry();
                }).onClick
              }
              pending={held}
              variant="link"
            >
              {MESSAGE_WORDS.retry}
            </Button>
          ) : null}
        </p>
      ) : null}
    </form>
  );
}
