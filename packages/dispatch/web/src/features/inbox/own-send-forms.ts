import { type Context, useContext, useRef, useState } from "react";

import { useReadBound } from "../../api/read-bound";
import { INBOX_PANE_SELECTOR, ROW_SELECTOR } from "./inbox-row";
import { AskAnswerWritesContext, type OutstandingAnswerWrites } from "./outstanding-answers";
import { InboxOwnSendContext } from "./send-form-landing";

export function useInboxAskForm() {
  const host = useContext(InboxOwnSendContext);
  const [inInbox, setInInbox] = useState(false);
  return {
    host,
    inInbox,
    onAttach: (form: HTMLFormElement) =>
      setInInbox(form.closest(`${ROW_SELECTOR}, ${INBOX_PANE_SELECTOR}`) !== null),
  };
}

export function askSendReadKey(action: "answer" | "reply" | "review", askId: string) {
  return ["inbox-ask-send", action, askId] as const;
}

interface InboxSendHold {
  readonly pending: boolean;
  readonly unsettled: string | undefined;
  readonly writing: boolean;
}

export function useInboxSendHold(
  writes: Context<OutstandingAnswerWrites | undefined>,
  action: "answer" | "reply",
  askId: string
): InboxSendHold | undefined {
  const inbox = useContext(writes);
  const host = useContext(InboxOwnSendContext);
  const [unsettled, , readHolding] = useReadBound(askSendReadKey(action, askId));
  if (inbox === undefined) return undefined;
  const { isPending, variables } = inbox.of(askId);
  return {
    pending:
      isPending || readHolding || (variables !== undefined && host?.settling(variables) === true),
    unsettled,
    writing: isPending,
  };
}

export function useDrawnThroughOwnAnswer<T>(askId: string, value: T): T {
  const held = useInboxSendHold(AskAnswerWritesContext, "answer", askId)?.pending === true;
  const drawn = useRef({ askId, value });
  if (!held || drawn.current.askId !== askId) drawn.current = { askId, value };
  return drawn.current.value;
}
