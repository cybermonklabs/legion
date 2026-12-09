import type { CreateMessageInput } from "@legion/contracts";
import { cancelListTabExit } from "@legion/proof-editor/list-tab-exit";
import type { MutationKey } from "@tanstack/react-query";
import { type ReactNode, useEffect, useId, useRef, useState } from "react";

import { api } from "../../../api/client";
import type { DeliveryCapability, Message } from "../../../api/types";
import { PAGE_LOOKS, RefusableButton } from "../../../components/RefusableButton";
import { inputMethodKey } from "../../../hooks/inputMethodKey";
import { submitOnModifiedEnter } from "../../../hooks/submitOnModifiedEnter";
import { useSending } from "../../../hooks/useSending";
import { focusBorder, pageFailedText, pageHairBorder, pagePaperBg } from "../../../theme/classes";
import { pageInkText, pageMutedText, pageQuietText } from "../../../theme/shell-classes";
import { composerNameOf } from "../../conversation/composer-names";
import { deliveryModesOf } from "../../conversation/delivery";
import { deliveryPlan } from "../../conversation/send-request";
import { textareaListKey } from "../../conversation/textarea-list-tab";
import { useUnsentDrafts } from "../../conversation/unsent-drafts";
import { useAgents } from "../../conversation/useAgents";
import { emptyDraftRefusal } from "../../inbox/draft-store";
import { pageChrome } from "../../issue/text-marks";
import { useQuoteIntake, useQuotePlacement, withQuote } from "../../threads/quote-reply";
import { type ThreadMessage, threadMessageWrite } from "../../threads/thread-message-write";
import { stoppedNote, useKeyedWrite } from "../../writes/useKeyedWrite";
import { ANSWER_LINES, CONTROL_LABELS, THREADS_WORDS } from "../page-words";
import { listedRecipient, MessageRecipient, type RecipientNames } from "./message-recipient";
import { POINTER_HEIGHT, THREADS_CONTROL } from "./thread-controls";

/** A message answers an entry and keeps the server thread's target and delivery mode. */
export interface MessageAddress {
  readonly inReplyTo?: string;
  readonly thread?: { readonly target: string; readonly delivery: DeliveryCapability };
}

interface MessagePress {
  readonly body: string;
  readonly input: CreateMessageInput;
}

function messageInput(body: string, address: MessageAddress): CreateMessageInput {
  const reply = address.inReplyTo === undefined ? {} : { in_reply_to: address.inReplyTo };
  const { thread } = address;
  if (thread === undefined) return { body, ...reply };
  const plan = deliveryPlan(body, thread.delivery);
  return { body: plan.body, delivery: plan.delivery, target: thread.target, ...reply };
}

/** The card's reply look over a message write: Field, then Recipient and Send on one line.
 * The field stays 96 px tall. A refused reply holds Reply and keeps Retry as its one retry, under
 * "Could not post your reply." (content BOX-12). New thread keeps its disabled Send rules and
 * says a refusal in the page's own words, "Could not send the message.", whether Dispatch refused
 * the message or gave no answer at all, as the layouts draw `new-refused`; it holds Send while
 * the refusal of the same words to the same agent stands, so Retry is the one control that sends
 * them again; a new word or another agent lifts the hold (content NEW-19).
 *
 * The field is Threads' own `<textarea>` and no `MentionField`. A message names its agent by its
 * target (R11), so `@` offers nothing and the box stores no mention. For that reason its rows of
 * the writing list, `threads-message` and `threads-new-thread` in `DISPATCH_WRITING_BOXES`, are
 * not covered. */
export function MessageBox({
  address,
  autoFocus = false,
  issueKey,
  label,
  onLeave,
  onSent,
  recipientNames,
  sendKey,
}: {
  readonly address: MessageAddress | undefined;
  readonly autoFocus?: boolean;
  readonly issueKey: string;
  readonly label: string;
  readonly onLeave?: () => void;
  readonly onSent?: (message: Message) => void;
  /** What names the To line's recipient beside the registry (`MessageRecipient`): the authors of
   *  the record the box answers, or the name New thread's chooser shows. No send reads it. */
  readonly recipientNames?: RecipientNames;
  readonly sendKey: MutationKey;
}): ReactNode {
  const unsent = useUnsentDrafts();
  const name = composerNameOf(sendKey);
  const body = unsent.useUnsent(name)?.body ?? "";
  const field = useRef<HTMLTextAreaElement>(null);
  const reasonId = useId();
  const [pressed, setPressed] = useState(false);
  useEffect(() => {
    const node = field.current;
    return () => cancelListTabExit(node);
  }, []);
  const { sending } = useSending(sendKey);
  const { agents, current } = useAgents(false);
  const target = address?.thread?.target;
  const recipient = current && target !== undefined ? listedRecipient(agents, target) : undefined;
  const takesNoMessage =
    recipient !== undefined && deliveryModesOf(recipient.capabilities ?? []).length === 0;
  const reply = address?.inReplyTo !== undefined;
  const write = useKeyedWrite<Message, MessagePress, unknown, ThreadMessage>({
    detail: (press) => ({ body: press.body, issueKey }),
    inline: true,
    kind: threadMessageWrite,
    label: (press) =>
      press.input.in_reply_to === undefined ? THREADS_WORDS.new_thread : CONTROL_LABELS.reply,
    method: "POST",
    mutationKey: sendKey,
    onSuccess: (message, press) => {
      if (unsent.read(name)?.body === press.body) unsent.write(name, undefined);
      if (message !== null) onSent?.(message);
    },
    write: (press, bounds) => api.createMessage(issueKey, press.input, bounds),
  });
  useEffect(() => {
    if (autoFocus) field.current?.focus();
  }, [autoFocus]);
  // Quote reply (`threads/quote-reply.ts`): the quote goes at the end of the
  // words, and the cursor waits on the empty line under it once the field holds it
  // (`useQuotePlacement`). One handed over while the box is mounted wakes it, and one handed
  // before it mounted is taken as it mounts.
  const placeQuote = useQuotePlacement(field, body);
  useQuoteIntake(name, (blocks) => {
    const quoted = withQuote(unsent.read(name)?.body ?? "", blocks);
    if (quoted === null) return;
    unsent.write(name, { body: quoted.text, replacement: "" });
    placeQuote(quoted);
  });
  const words = body.trim();
  const refusal = emptyDraftRefusal(body);
  const failed = write.isError && !sending;
  const refused = write.variables;
  const held =
    failed &&
    (reply ||
      (refused !== undefined &&
        refused.body === body &&
        refused.input.target === address?.thread?.target));
  const send = () => {
    if (sending || held) return;
    if (refusal !== null || address === undefined) {
      if (reply) setPressed(true);
      return;
    }
    write.mutate({ body, input: messageInput(words, address) });
  };
  return (
    <form
      className="flex min-w-0 flex-col gap-3"
      onSubmit={(event) => {
        event.preventDefault();
        send();
      }}
    >
      {/* New thread's field takes its visible label, "Message", over it in the layouts' look: 12 px
          and quiet, 4 px above the field, as the chooser's "Agent" (content NEW-17, BOX-3). A
          reply box answers the entry above it and keeps the name unseen. */}
      <div className="flex min-w-0 flex-col gap-1">
        {reply ? null : (
          <label
            className={`text-xs font-medium ${pageMutedText}`}
            data-thread-box-label=""
            htmlFor={`${reasonId}-field`}
            {...pageChrome}
          >
            {label}
          </label>
        )}
        <div className="relative">
          <textarea
            aria-label={label}
            className={`block h-24 min-h-24 w-full min-w-0 resize-none rounded-lg border px-3 py-2 text-sm leading-5 outline-none ${focusBorder} ${pageHairBorder} ${pagePaperBg} ${pageInkText}`}
            disabled={sending}
            id={`${reasonId}-field`}
            onChange={(event) => {
              const next = event.target.value;
              setPressed(false);
              unsent.write(name, next === "" ? undefined : { body: next, replacement: "" });
            }}
            onKeyDown={(event) => {
              if (textareaListKey(event, event.currentTarget)) return;
              if (submitOnModifiedEnter(event)) return;
              if (event.key === "Escape" && onLeave !== undefined && !inputMethodKey(event)) {
                event.preventDefault();
                event.stopPropagation();
                onLeave();
              }
            }}
            ref={field}
            rows={2}
            value={body}
          />
          {body === "" ? (
            <span
              className={`pointer-events-none block text-end text-xs max-md:mt-1 md:absolute md:right-3 md:bottom-2 ${pageQuietText}`}
              {...pageChrome}
            >
              {THREADS_WORDS.box.key_sends}
            </span>
          ) : null}
        </div>
      </div>
      <div className="flex min-w-0 flex-wrap items-center gap-2">
        {target !== undefined ? (
          <span className={`min-w-0 text-xs ${pageQuietText}`}>
            <span {...pageChrome}>{THREADS_WORDS.box.to} </span>
            <MessageRecipient names={recipientNames} target={target} />
          </span>
        ) : reply ? (
          <span className={`text-xs ${pageQuietText}`} {...pageChrome}>
            {ANSWER_LINES.threads_no_agent}
          </span>
        ) : null}
        {/* Each send is the card's filled control at Threads' control height (`POINTER_HEIGHT`):
            the card's own box is 36 px below 768 px alone, and a coarse pointer takes 36 px at
            every width. */}
        {reply ? (
          <RefusableButton
            busy={sending ? THREADS_WORDS.box.replying : undefined}
            className={`ml-auto ${POINTER_HEIGHT}`}
            held={held}
            look="card"
            onRefusedPress={() => setPressed(true)}
            refusal={refusal}
            refusalShownBy={pressed ? reasonId : undefined}
            type="submit"
          >
            {CONTROL_LABELS.reply}
          </RefusableButton>
        ) : (
          <button
            className={`${PAGE_LOOKS.card} ml-auto ${POINTER_HEIGHT}`}
            disabled={sending || held || refusal !== null || address === undefined}
            type="submit"
            {...pageChrome}
          >
            {sending ? ANSWER_LINES.sending : CONTROL_LABELS.send}
          </button>
        )}
      </div>
      {!pressed || refusal === null ? null : (
        <p className={`text-xs ${pageQuietText}`} id={reasonId} {...pageChrome}>
          {refusal}
        </p>
      )}
      {takesNoMessage ? (
        <p className={`text-sm ${pageFailedText}`} {...pageChrome}>
          {ANSWER_LINES.threads_no_delivery}
        </p>
      ) : null}
      {!failed ? null : (
        <p className={`flex flex-wrap items-center gap-2 text-sm ${pageFailedText}`} role="alert">
          <span {...pageChrome}>
            {stoppedNote(write, reply ? CONTROL_LABELS.reply : THREADS_WORDS.message_box, "sent") ??
              (reply ? ANSWER_LINES.threads_reply_not_sent : ANSWER_LINES.threads_message_not_sent)}
          </span>
          {/* Retry at Threads' control height (`THREADS_CONTROL`), with its 44 px press square
              under a finger. */}
          <button
            className={`${THREADS_CONTROL} underline ${pageMutedText}`}
            onClick={() => write.retry()}
            type="button"
            {...pageChrome}
          >
            {CONTROL_LABELS.retry}
          </button>
        </p>
      )}
    </form>
  );
}
