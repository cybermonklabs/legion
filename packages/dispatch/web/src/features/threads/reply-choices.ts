import { useCallback, useSyncExternalStore } from "react";

import { onRemoveReaderReads } from "../../api/query-client";
import { inboxThreadSentBy } from "../inbox/inbox-row";
import { useWrites, writesOf } from "../writes/useWrites";
import type { Write } from "../writes/write-rows";
import { type Writes, watchWriteStores } from "../writes/write-store";

interface Choices {
  readonly heard: Set<() => void>;
  readonly open: Map<string, boolean>;
}

const readersChoices = new WeakMap<Writes, Choices>();

function choicesOf(writes: Writes): Choices {
  let choices = readersChoices.get(writes);
  if (choices === undefined) {
    choices = { heard: new Set(), open: new Map() };
    readersChoices.set(writes, choices);
  }
  return choices;
}

function choose(writes: Writes, threadId: string, open: boolean): void {
  const choices = choicesOf(writes);
  choices.open.set(threadId, open);
  for (const heard of choices.heard) heard();
}

const ASK_REPLY = /^(?:reply|clarification):(.+)$/;

function repliedIn({ detail, subject }: Write): string | undefined {
  const ask = ASK_REPLY.exec(subject ?? "")?.[1];
  if (ask !== undefined) return ask;
  const send = detail as {
    readonly mutationKey?: readonly unknown[];
    readonly request?: { readonly edit?: unknown };
  } | null;
  if (send?.mutationKey === undefined || send.request?.edit !== undefined) return undefined;
  return inboxThreadSentBy(send.mutationKey);
}

export const landedReplyWatch = watchWriteStores({
  name: "landed-reply",
  opened: (writes) => {
    writes.onOutcome((outcome) => {
      const threadId = outcome.kind === "landed" ? repliedIn(outcome.write) : undefined;
      if (threadId !== undefined) choose(writes, threadId, true);
    });
  },
});

onRemoveReaderReads((client) => readersChoices.delete(writesOf(client)));

export interface RepliesChoice {
  readonly choice: boolean | undefined;
  readonly choose: (open: boolean) => void;
  readonly chosen: () => boolean | undefined;
}

export function useRepliesChoice(threadId: string): RepliesChoice {
  const writes = useWrites();
  const choices = choicesOf(writes);
  const listen = useCallback(
    (heard: () => void) => {
      choices.heard.add(heard);
      return () => {
        choices.heard.delete(heard);
      };
    },
    [choices]
  );
  const chosen = useCallback(() => choices.open.get(threadId), [choices, threadId]);
  return {
    choice: useSyncExternalStore(listen, chosen),
    choose: useCallback((open: boolean) => choose(writes, threadId, open), [threadId, writes]),
    chosen,
  };
}
