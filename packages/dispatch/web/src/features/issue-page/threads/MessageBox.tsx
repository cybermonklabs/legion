import type { CreateMessageInput } from "@legion/contracts";
import { Button, GrowingTextarea, PaletteScope } from "@legion/design/ui";
import { cancelListTabExit } from "@legion/proof-editor/list-tab-exit";
import { hashKey, type MutationKey } from "@tanstack/react-query";
import { type ReactNode, useEffect, useRef } from "react";

import { ApiError, api } from "../../../api/client";
import type { DeliveryCapability, Message } from "../../../api/types";
import {
  heldField,
  heldOrDisabled,
  heldPress,
  useHeldThroughAnswer,
} from "../../../components/held-press";
import { inputMethodKey } from "../../../hooks/inputMethodKey";
import { submitOnModifiedEnter } from "../../../hooks/submitOnModifiedEnter";
import { useSending } from "../../../hooks/useSending";
import { pageComposer, pageFailedText, pageLineField, pageSend } from "../../../theme/classes";
import { composerNameOf } from "../../conversation/composer-names";
import { deliveryModesOf } from "../../conversation/delivery";
import { deliveryPlan } from "../../conversation/send-request";
import { resetTextareaHistory, useTextareaHistory } from "../../conversation/textarea-history";
import { textareaListNewline } from "../../conversation/textarea-list-keys";
import { textareaListKey } from "../../conversation/textarea-list-tab";
import { useUnsentDrafts } from "../../conversation/unsent-drafts";
import {
  type AgentRow,
  addressNames,
  registeredAgent,
  useAgentStates,
} from "../../refs/agent-registry";
import { partyOfAddress } from "../../refs/party-mention";
import { roleHolders } from "../../refs/role-holders";
import { ownWords, useQuoteIntake, useQuotePlacement } from "../../threads/quote-reply";
import { type ThreadMessage, threadMessageWrite } from "../../threads/thread-message-write";
import { retryCanHelp, stoppedNote } from "../../writes/keyed-write";
import { useKeyedWrite } from "../../writes/useKeyedWrite";
import { REPLY_SEND_WORDS, SEND_KIND_WORDS } from "../../writes/write-words";
import { authorText, pageChrome } from "../page-structure";
import { ANSWER_LINES, CONTROL_LABELS, THREADS_WORDS } from "../page-words";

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

function listedRecipient(agents: readonly AgentRow[], target: string): AgentRow | undefined {
  const party = partyOfAddress(target);
  if (party?.kind === "agent-session") return registeredAgent(agents, party.session);
  if (party?.kind === "role") return roleHolders(agents).get(party.role);
  return undefined;
}

export function MessageBox({
  address,
  autoFocus = false,
  issueKey,
  label,
  onLeave,
  onSent,
  sendKey,
}: {
  readonly address: MessageAddress | undefined;
  readonly autoFocus?: boolean;
  readonly issueKey: string;
  readonly label: string;
  readonly onLeave?: () => void;
  readonly onSent?: (message: Message) => void;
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
  const target = address?.thread?.target;
  const { agents, current } = useAgentStates(addressNames([target]), false);
  const recipient = current && target !== undefined ? listedRecipient(agents, target) : undefined;
  const takesNoMessage =
    recipient !== undefined && deliveryModesOf(recipient.capabilities ?? []).length === 0;
  const write = useKeyedWrite<Message, MessagePress, unknown, ThreadMessage>({
    detail: (press) => ({ body: press.body, issueKey }),
    inline: true,
    kind: threadMessageWrite,
    label: (press) =>
      press.input.in_reply_to === undefined ? THREADS_WORDS.new_thread : CONTROL_LABELS.reply,
    method: "POST",
    mutationKey: sendKey,
    onSuccess: (message, press) => {
      if (unsent.read(name)?.body === press.body) {
        resetTextareaHistory(field.current, "");
        unsent.write(name, undefined);
      }
      if (message !== null) onSent?.(message);
    },
    write: (press, bounds) => api.createMessage(issueKey, press.input, bounds),
  });
  const { made, what } =
    write.variables?.input.in_reply_to === undefined ? SEND_KIND_WORDS.message : REPLY_SEND_WORDS;
  const doubted = stoppedNote(write, what, made);
  useEffect(() => {
    if (autoFocus) field.current?.focus();
  }, [autoFocus]);
  const placeQuote = useQuotePlacement(field, body);
  useQuoteIntake(name, (blocks) =>
    placeQuote(blocks, (quoted) => unsent.write(name, { body: quoted, replacement: "" }))
  );
  const words = body.trimStart().startsWith("/") ? body.trim() : body;
  const empty = ownWords(body).trim() === "";
  const send = () => {
    if (empty || sendHeld() || address === undefined) return;
    const press = { body, input: messageInput(words, address) };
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
      {}
      <div className="flex min-w-0 items-end gap-2">
        <div className={`touch-floor:min-w-[44px] ${pageLineField}`}>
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
              const blocked = escapeHeld();
              if (onLeave === undefined && !blocked) return;
              event.preventDefault();
              event.stopPropagation();
              if (!blocked) onLeave?.();
            }}
            ref={fieldRef}
            value={body}
          />
        </div>
        <div className={pageComposer.controls}>
          <button
            className={`${pageSend} refused:opacity-50`}
            {...heldOrDisabled(held, empty || address === undefined)}
            type="submit"
            {...pageChrome}
          >
            {held ? ANSWER_LINES.sending : CONTROL_LABELS.send}
          </button>
        </div>
      </div>
      {takesNoMessage ? (
        <p className={`text-sm ${pageFailedText}`} {...pageChrome}>
          {ANSWER_LINES.threads_no_delivery}
        </p>
      ) : null}
      {write.isError && !sending ? (
        <p className={`flex flex-wrap items-center gap-2 text-sm ${pageFailedText}`} role="alert">
          {doubted === undefined && write.error instanceof ApiError ? (
            <span {...authorText}>{write.error.message}</span>
          ) : (
            <span {...pageChrome}>
              {doubted ??
                (address?.inReplyTo === undefined
                  ? ANSWER_LINES.threads_message_not_sent
                  : ANSWER_LINES.threads_reply_not_sent)}
            </span>
          )}
          {retryCanHelp(write.error) ? (
            <PaletteScope name="page">
              <Button
                onClick={
                  heldPress(held, () => {
                    if (!sendingNow()) write.retry();
                  }).onClick
                }
                pending={held}
                variant="link"
                {...pageChrome}
              >
                {CONTROL_LABELS.retry}
              </Button>
            </PaletteScope>
          ) : null}
        </p>
      ) : null}
    </form>
  );
}
