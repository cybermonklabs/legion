import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import type { IssueAskThreadRow } from "../../api/types";
import { AskCard } from "../inbox/AskCard";
import { type AnswerTarget, useOutlineWriter } from "./outline-writer";
import { issueAskThreadsQuery } from "./useIssueTree";

/** The ask a row of the new issue page draws as the card, with its thread, or undefined while
 *  that read is out, where `askId` is undefined, or outside the page's writer, which names the
 *  issue to read: the row draws its own words, options and record until the ask is here, so
 *  nothing it drew goes while the read runs.
 *
 *  It is one read for the page and not one per card (`issueAskThreadsQuery`), the same read
 *  today's Conversation tab makes; its key sits under the asks read's, so an answer written
 *  anywhere refreshes it. The card is seeded from it and reads no thread of its own. */
export function useRowAsk(
  askId: string | undefined
): { readonly ask: IssueAskThreadRow; readonly updatedAt: number } | undefined {
  const issueKey = useOutlineWriter()?.issueKey;
  const read = useQuery({
    ...issueAskThreadsQuery(issueKey ?? ""),
    enabled: askId !== undefined && issueKey !== undefined,
  });
  const ask = askId === undefined ? undefined : read.data?.find((row) => row.id === askId);
  return ask === undefined ? undefined : { ask, updatedAt: read.dataUpdatedAt };
}

/** What Snooze registers its write against while that write is out: only a list that folds the
 *  snoozed row away needs to hold it (`inbox/Inbox.tsx`), and the issue page draws no such
 *  list, so nothing is held. One function for the app's life, so the head it is handed to does
 *  not change between renders. */
const nothingHeld = (): void => undefined;

/**
 * A question drawn on a row of the new issue page as the one ask card (`inbox/AskCard.tsx`, the
 * design's 9.1): the same frame, head, question, options, thread and answer box the Inbox's
 * reading pane draws, without the issue line, since the page is that issue. Two rows draw it:
 * the Decisions view's question rows, which draw every question as the card, whole and uncut
 * (the owner's finding of 2026-11-30 22:49Z, "the same card that you would see in your inbox"),
 * and the conversation outline's question row while the reader has opened its answer, which
 * Answer and Change answer open (`OutlineWriter.answer`).
 *
 * The card is where the answer is written: its own Answer sends the answer, and its Change
 * answer opens the settled one and saves the change under `expected_answer_at`, through the
 * routes every other card writes by (`inbox/useAskAnswerForm.ts`). So the page writes no answer
 * form of its own.
 */
export function AskRowCard({
  held,
  read,
}: {
  /** The answer the page's writer holds for this row, which decides how the card opens: a
   *  change of the reader's settled answer where Change answer set it (`AnswerTarget.replacing`),
   *  and the question's own answer for every other row. */
  held?: AnswerTarget | undefined;
  /** The ask and when the page's read of it answered (`useRowAsk`), which seeds the card's
   *  thread. */
  read: { readonly ask: IssueAskThreadRow; readonly updatedAt: number };
}): ReactNode {
  const { ask, updatedAt } = read;
  return (
    <div className="my-1 min-w-0" data-row-ask-card={ask.id}>
      <AskCard
        ask={ask}
        // The head the Inbox's reading pane draws, without the issue line, since the page is
        // that issue (the design's 9.1): the kind, the urgency, the issue's priority, Snooze
        // and the "⋯" menu. Snooze writes what the Inbox's Snooze writes (`useAskSnooze`).
        head={{ issueLine: false, onSnoozeLive: nothingHeld }}
        initialSelected={held?.selected}
        initialThread={{ ask, ...ask.thread }}
        initialThreadUpdatedAt={updatedAt}
        mode={held?.replacing === undefined ? "answer" : "change"}
        variant="compact"
      />
    </div>
  );
}
