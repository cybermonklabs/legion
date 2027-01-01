import type { CreateMessageInput } from "@legion/contracts";
import { Button, GrowingTextarea } from "@legion/design/ui";
import { cancelListTabExit } from "@legion/proof-editor/list-tab-exit";
import { hashKey, type MutationKey } from "@tanstack/react-query";
import { type ReactNode, useEffect, useRef } from "react";

import { ApiError, api } from "../../api/client";
import type { DeliveryCapability, Message } from "../../api/types";
import {
  armHeldClick,
  heldField,
  heldPress,
  useHeldThroughAnswer,
} from "../../components/held-press";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { resetTextareaHistory, useTextareaHistory } from "../../hooks/textarea-history";
import { useSending } from "../../hooks/useSending";
import { ownWords } from "../../lib/own-words";
import { pageComposer, pageFailedText, pageLineField } from "../../theme/classes";
import { composerNameOf } from "../conversation/composer-names";
import { deliveryCapabilities, deliveryModesOf } from "../conversation/delivery";
import { deliveryPlan } from "../conversation/send-request";
import { textareaListNewline } from "../conversation/textarea-list-keys";
import { textareaListKey } from "../conversation/textarea-list-tab";
import { useUnsentDrafts } from "../conversation/unsent-drafts";
import {
  type AgentRow,
  addressNames,
  registeredAgent,
  useAgentStates,
} from "../refs/agent-registry";
import { partyOfAddress } from "../refs/party-mention";
import { roleHolders } from "../refs/role-holders";
import { useQuoteIntake, useQuotePlacement } from "../threads/quote-reply";
import { type ThreadMessage, threadMessageWrite } from "../threads/thread-message-write";
import { retryCanHelp, stoppedNote } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { REPLY_SEND_WORDS, SEND_KIND_WORDS } from "../writes/write-words";
import { MESSAGE_WORDS } from "./message-words";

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
    recipient !== undefined && deliveryModesOf(deliveryCapabilities(recipient)).length === 0;
  const write = useKeyedWrite<Message, MessagePress, unknown, ThreadMessage>({
    detail: (press) => ({ body: press.body, issueKey }),
    inline: true,
    kind: threadMessageWrite,
    label: (press) =>
      press.input.in_reply_to === undefined ? MESSAGE_WORDS.new_thread : MESSAGE_WORDS.reply,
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
          <Button
            data-page-chrome=""
            onClick={armHeldClick}
            pending={held}
            refused={
              address === undefined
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
      {write.isError && !sending ? (
        <p className={`flex flex-wrap items-center gap-2 text-sm ${pageFailedText}`} role="alert">
          {doubted === undefined && write.error instanceof ApiError ? (
            <span data-author-text="">{write.error.message}</span>
          ) : (
            <span data-page-chrome="">
              {doubted ??
                (address?.inReplyTo === undefined
                  ? MESSAGE_WORDS.message_not_sent
                  : MESSAGE_WORDS.reply_not_sent)}
            </span>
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
