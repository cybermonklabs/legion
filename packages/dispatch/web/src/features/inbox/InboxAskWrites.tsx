import type { AskRead } from "@legion/contracts";
import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";
import { askThreadQuery } from "../../api/queries";
import type { WritePress } from "../../components/focus-place";
import type { ListPaneState, ListRow } from "../../components/list-pane/ListPane";
import type { RowSend, SendHoldInput } from "../../components/list-pane/own-send-landing";
import { useHeldSendOutcomes, useHeldSendsUnder } from "../conversation/held-sends";
import { useNotedPresses } from "../writes/second-press";
import { AskAssignWritesContext, AskAssignWritesProvider } from "./AssignToMe";
import { CheckInPressesContext, useInboxWrites } from "./ask-writes";
import { INBOX_THREAD_SEND, inboxThreadSentBy } from "./inbox-row";
import { inboxRowOf } from "./list-row";
import {
  AskAnswerWritesContext,
  AskClarificationWritesContext,
  AskDeclineWritesContext,
  AskReplyWritesContext,
  useOutstandingAnswerWrites,
} from "./outstanding-answers";
import { AskHandOnWritesContext, useAskHandOnWrites } from "./useAskHandOn";
import { AskSnoozeWritesProvider } from "./useAskSnooze";

/**
 * Every write one Inbox holds by ask (`ask-writes.ts`, `AskAssignWritesProvider`): each row's
 * snooze and Assign to me, and the hand-on, the answer, the decline, the question back and the
 * reply of every card the Inbox draws, the document page's own cards in its reading column
 * included. A control can go while its write is out - the reading column's card goes
 * whenever the reader moves the selection - and the write, its row's hold and its refusal stay.
 * The page's Inbox and the drawer's hold their own. The writes' own steps re-render this
 * component alone: what it draws re-renders only when the writes it provides change.
 */
export function InboxAskWrites({ children }: { children: ReactNode }): ReactNode {
  useNotedPresses();
  const handOns = useAskHandOnWrites();
  const answers = useOutstandingAnswerWrites();
  const declines = useOutstandingAnswerWrites();
  const clarifications = useOutstandingAnswerWrites();
  const replies = useOutstandingAnswerWrites();
  const [checkInPresses] = useState(() => new Map<string, WritePress>());
  return (
    <AskSnoozeWritesProvider>
      <AskAssignWritesProvider>
        <AskHandOnWritesContext value={handOns}>
          <AskAnswerWritesContext value={answers}>
            <AskDeclineWritesContext value={declines}>
              <AskClarificationWritesContext value={clarifications}>
                <AskReplyWritesContext value={replies}>
                  <CheckInPressesContext value={checkInPresses}>{children}</CheckInPressesContext>
                </AskReplyWritesContext>
              </AskClarificationWritesContext>
            </AskDeclineWritesContext>
          </AskAnswerWritesContext>
        </AskHandOnWritesContext>
      </AskAssignWritesProvider>
    </AskSnoozeWritesProvider>
  );
}

export function useAskWritesOut() {
  const assigns = useInboxWrites(AskAssignWritesContext);
  const handOns = useInboxWrites(AskHandOnWritesContext);
  const answers = useInboxWrites(AskAnswerWritesContext);
  const declines = useInboxWrites(AskDeclineWritesContext);
  const questionsBack = useInboxWrites(AskClarificationWritesContext);
  const replies = useInboxWrites(AskReplyWritesContext);
  const checkInPresses = useInboxWrites(CheckInPressesContext);
  const askWriteOut = (id: string, own: { readonly leaving: (id: string) => boolean }) =>
    assigns.out.has(id) ||
    handOns.out.has(id) ||
    (answers.out.has(id) && !own.leaving(id)) ||
    declines.out.has(id) ||
    questionsBack.out.has(id);
  return {
    answers,
    askWriteOut,
    assigns,
    checkInPresses,
    declines,
    handOns,
    questionsBack,
    replies,
  };
}

export function useListSendHold<Row extends ListRow>(
  own: () => Pick<ListPaneState<Row>["own"], "onComposerOutcome"> | undefined
): SendHoldInput<Row> {
  const composerSends = useHeldSendsUnder([INBOX_THREAD_SEND]);
  const askWrites = [
    useInboxWrites(AskAnswerWritesContext),
    useInboxWrites(AskDeclineWritesContext),
    useInboxWrites(AskClarificationWritesContext),
    useInboxWrites(AskReplyWritesContext),
  ];
  useHeldSendOutcomes((outcome) => own()?.onComposerOutcome(outcome));
  return { askWrites, composerSends, sendOf: listRowSend, threadOfSend: inboxThreadSentBy };
}

function listRowSend(row: ListRow): RowSend | undefined {
  const inbox = inboxRowOf(row);
  if (inbox === undefined) return undefined;
  if (inbox.kind === "ask") return { id: inbox.ask.id, kind: "ask" };
  if (inbox.kind === "answered") return { id: inbox.answered.id, kind: "answered" };
  return {
    id: inbox.thread.thread_id,
    kind: inbox.thread.kind === "ask" ? "ask-thread" : "composer",
  };
}

export function useOpenAskClosed(): (id: string) => boolean {
  const client = useQueryClient();
  return (id) => {
    const state = client.getQueryData<AskRead>(askThreadQuery(id).queryKey)?.ask.state;
    return state !== undefined && state !== "open";
  };
}
