import type { CreateCommentInput } from "@legion/contracts";
import { cancelListTabExit } from "@legion/proof-editor/list-tab-exit";
import type { MutationKey } from "@tanstack/react-query";
import { type ReactNode, useEffect, useRef } from "react";

import { ApiError, api } from "../../../api/client";
import type { CommentWithTrees, DeliveryCapability } from "../../../api/types";
import {
  heldField,
  heldOrDisabled,
  heldPress,
  useHeldThroughAnswer,
} from "../../../components/held-press";
import { inputMethodKey } from "../../../hooks/inputMethodKey";
import { submitOnModifiedEnter } from "../../../hooks/submitOnModifiedEnter";
import { useSending } from "../../../hooks/useSending";
import { bgTransparent, pageComposer, pageFailedText, pageSend } from "../../../theme/classes";
import { pageInkText, pageMutedText } from "../../../theme/shell-classes";
import { ComposerDeliveryNotices } from "../../conversation/ComposerDeliveryNotices";
import { resolveOutboundDelivery } from "../../conversation/composer-delivery";
import { composerNameOf } from "../../conversation/composer-names";
import { COMPOSER_WORDS } from "../../conversation/composer-words";
import { deliveryModesOf } from "../../conversation/delivery";
import { commandWithoutTextRefusal, deliveryPlan } from "../../conversation/send-request";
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
import { useKeyedWrite } from "../../writes/useKeyedWrite";
import { authorText, pageChrome } from "../page-structure";
import { ANSWER_LINES, CONTROL_LABELS, THREADS_WORDS } from "../page-words";

export interface ThreadParty {
  readonly delivery: DeliveryCapability;
  readonly target: string;
  readonly title: string;
}

interface CommentPress {
  readonly body: string;
  readonly input: CreateCommentInput;
}

function listedRecipient(agents: readonly AgentRow[], target: string): AgentRow | undefined {
  const party = partyOfAddress(target);
  if (party?.kind === "agent-session") return registeredAgent(agents, party.session);
  if (party?.kind === "role") return roleHolders(agents).get(party.role);
  return undefined;
}

export function MessageBox({
  autoFocus = false,
  issueKey,
  label,
  onSent,
  party,
  sendKey,
}: {
  readonly autoFocus?: boolean;
  readonly issueKey: string;
  readonly label: string;
  readonly onSent?: (comment: CommentWithTrees) => void;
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
  const { agents, current } = useAgentStates(addressNames([target]), false);
  const recipient = current && target !== undefined ? listedRecipient(agents, target) : undefined;
  const capabilities = recipient?.capabilities ?? [];
  const takesNoMessage = recipient !== undefined && deliveryModesOf(capabilities).length === 0;
  const write = useKeyedWrite<CommentWithTrees, CommentPress, unknown, ThreadMessage>({
    detail: (press) => ({ body: press.body, issueKey }),
    inline: true,
    kind: threadMessageWrite,
    label: () => THREADS_WORDS.new_thread,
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
  const notices = resolveOutboundDelivery(plan, {
    body: words,
    heldPicked: undefined,
    owner: { issueKey, kind: "issue" },
    parties: { named: true },
    plainMode,
    replyTo: null,
    targetOptions:
      recipient === undefined || party === undefined || takesNoMessage
        ? []
        : [{ capabilities, target: party.target, title: party.title }],
    threadMode: undefined,
  });
  const send = () => {
    if (empty || sendHeld() || target === undefined) return;
    write.mutate({
      body,
      input: { body: plan.body, delivery: plan.delivery, mentions: [{ target }] },
    });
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
        <textarea
          aria-label={label}
          className={`block max-h-[150px] min-h-[26px] min-w-0 flex-1 resize-none border-0 py-px text-[15px] leading-6 outline-none ${bgTransparent} ${pageInkText}`}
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
          rows={1}
          value={body}
        />
        <div className={pageComposer.controls}>
          <button
            className={`${pageSend} refused:opacity-50`}
            {...heldOrDisabled(held, empty || target === undefined)}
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
      ) : (
        <div {...authorText}>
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
      )}
      {write.isError && !sending ? (
        <p className={`flex flex-wrap items-center gap-2 text-sm ${pageFailedText}`} role="alert">
          {write.error instanceof ApiError ? (
            <span {...authorText}>{write.error.message}</span>
          ) : (
            <span {...pageChrome}>{ANSWER_LINES.threads_message_not_sent}</span>
          )}
          <button
            className={`font-medium underline ${pageMutedText}`}
            {...heldPress(held, () => {
              if (!sendingNow()) write.retry();
            })}
            type="button"
            {...pageChrome}
          >
            {CONTROL_LABELS.retry}
          </button>
        </p>
      ) : null}
    </form>
  );
}
