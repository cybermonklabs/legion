import type { CreateCommentInput } from "@legion/contracts";
import { cancelListTabExit } from "@legion/proof-editor/list-tab-exit";
import type { MutationKey } from "@tanstack/react-query";
import { type ReactNode, useEffect, useRef } from "react";

import { ApiError, api } from "../../../api/client";
import type { CommentWithTrees } from "../../../api/types";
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

/** The agent a new thread goes to: its address and the name the page draws it by. */
export interface ThreadParty {
  readonly target: string;
  readonly title: string;
}

/** One send of the box: the words as the reader wrote them, and the comment they went out as. */
interface CommentPress {
  readonly body: string;
  readonly input: CreateCommentInput;
}

/** The comment `body` goes out as to `target`: the party in `mentions`, so a delivery command at
 *  the body's start (`/btw`, `/aside`) stays its first word and picks the mode, else Send, as
 *  `conversation/send-request.ts` builds a reply into an agent thread. */
function commentInput(body: string, target: string): CreateCommentInput {
  const plan = deliveryPlan(body, "steer");
  return { body: plan.body, delivery: plan.delivery ?? "steer", mentions: [{ target }] };
}

function listedRecipient(agents: readonly AgentRow[], target: string): AgentRow | undefined {
  const party = partyOfAddress(target);
  if (party?.kind === "agent-session") return registeredAgent(agents, party.session);
  if (party?.kind === "role") return roleHolders(agents).get(party.role);
  return undefined;
}

/**
 * New thread's box (dispatch://INFRA-5704/spec#b-r-new-thread, R10, R11): a root comment of the
 * issue to the agent the reader chose. It is this part's own field and no `MentionField`, so `@`
 * offers nothing: the comment names its agent in `mentions`, beside the words (R11). Its row of
 * the writing list (`threads-new-thread` in `DISPATCH_WRITING_BOXES`) is not covered for the same
 * reason.
 *
 * Send writes `POST /api/v1/issues/{key}/comments` through the write store, under this part's own
 * write kind (`threadMessageWrite`), with the words and the agent's mention, in the mode a leading
 * `/btw` or `/aside` picks, else Send, whether the agent runs or is a role no session holds. The
 * words are kept under the box's send name in the composers' store of unsent drafts
 * (`useUnsentDrafts`) as the reader types them, so a box that goes and comes back shows them
 * again, as a `MentionComposer` box does. They leave the store once Dispatch took the comment.
 * While a send is out the field is held, and a refusal says why beside Retry with the words kept.
 * A box with no party yet offers no Send (R10), and neither does one that holds a quote alone or
 * a command with no words after it. A Quote reply hands the box its words by the box's send name
 * (`quoteInto`), which go at the end of what it holds.
 *
 * A failed or unread registry cannot prove a party takes no message or not this mode. Only warn
 * from a current row: an agent that advertises no delivery mode, or one that does not take the
 * mode the words pick, with the command of a mode it takes (`ComposerDeliveryNotices`). No
 * warning blocks sending. The box uses the page's source rather than starting another read
 * beside it.
 */
export function MessageBox({
  autoFocus = false,
  issueKey,
  label,
  onSent,
  party,
  sendKey,
}: {
  /** Puts the caret in the field as the box mounts. */
  readonly autoFocus?: boolean;
  readonly issueKey: string;
  /** The field's name, which is its accessible name. */
  readonly label: string;
  readonly onSent?: (comment: CommentWithTrees) => void;
  /** The agent the comment goes to, or undefined while the reader has not chosen one yet. */
  readonly party: ThreadParty | undefined;
  /** The box's send name: its words and its send are kept under it. */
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
  // The box's own undo history, which writes an undo back through the store as the box's own
  // change does where the browser makes no native edit.
  const writeBody = (next: string) =>
    unsent.write(name, next === "" ? undefined : { body: next, replacement: "" });
  const fieldRef = useTextareaHistory({ hostRef: field, value: body, write: writeBody });
  const { sending } = useSending(sendKey);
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
      // The words leave the store once Dispatch took them, unless the reader has written more
      // since, which are theirs to send.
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
  // Quote reply (`threads/quote-reply.ts`): the quote goes at the end of the
  // words, and the cursor waits on the empty line under it once the field holds it
  // (`useQuotePlacement`). One handed over while the box is mounted wakes it, and one handed
  // before it mounted is taken as it mounts.
  const placeQuote = useQuotePlacement(field, body);
  useQuoteIntake(name, (blocks) =>
    placeQuote(blocks, (quoted) => unsent.write(name, { body: quoted, replacement: "" }))
  );
  // A body sends as written, except one that opens with `/` after whitespace, which goes trimmed:
  // `deliveryPlan` reads `/btw` and `/aside` only at the start of the body.
  const words = body.trimStart().startsWith("/") ? body.trim() : body;
  const plan = deliveryPlan(words, "steer");
  // A quote alone (`> ` lines) is the words a reply answers, not the reader's own, and a command
  // with nothing after it is no message (`commandWithoutTextRefusal`).
  const empty =
    ownWords(body).trim() === "" ||
    commandWithoutTextRefusal(plan, COMPOSER_WORDS.refusals.afterCommand) !== undefined;
  const notices = resolveOutboundDelivery(
    plan,
    recipient === undefined || party === undefined || takesNoMessage
      ? []
      : [{ capabilities, target: party.target, title: party.title }]
  );
  const send = () => {
    if (empty || sending || target === undefined) return;
    write.mutate({ body, input: commentInput(words, target) });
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
          disabled={sending}
          onChange={(event) => writeBody(event.target.value)}
          onKeyDown={(event) => {
            if (textareaListKey(event, event.currentTarget)) return;
            if (submitOnModifiedEnter(event)) return;
            textareaListNewline(event, event.currentTarget, "Enter");
          }}
          ref={fieldRef}
          rows={1}
          value={body}
        />
        <div className={pageComposer.controls}>
          <button
            className={`${pageSend} disabled:cursor-default disabled:opacity-50`}
            disabled={empty || sending || target === undefined}
            type="submit"
            {...pageChrome}
          >
            {sending ? ANSWER_LINES.sending : CONTROL_LABELS.send}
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
            outboundMode={notices.outboundMode}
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
            onClick={() => write.retry()}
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
