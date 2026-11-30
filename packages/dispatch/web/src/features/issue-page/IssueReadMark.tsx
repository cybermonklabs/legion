import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";

import { issueStateRequest } from "../../api/client";
import { userStateQuery } from "../../api/queries";
import type { UserState } from "../../api/types";
import { stateForIssue } from "../issue/pins";
import { useDwell } from "../shell/useDwell";
import { useSendMarkOnce } from "../writes/useSendMarkOnce";

/**
 * The issue's read mark, and the only writer of it (`user_issue_state.last_read_seq`, which the
 * Inbox, the board and the issues table read): the end of the conversation on screen for a second
 * reads the issue through its head. It is the rule the panel's old list of the conversation kept
 * - the newest conversation three-quarters on screen for a second - moved to where the newest of
 * the conversation now is, the end of the outline, which the outline draws its turns last at
 * (`tree-drafts.ts`'s `ROOT_ORDER`). A single watermark cannot say "I read the third thread
 * only", so nothing above the end writes it, and under-marking never hides an unread one.
 *
 * The mark is a quiet write of the one write store (`useSendMarkOnce`): made as the person
 * reading, tried under its key until Dispatch decides it, kept across a reload and never shown;
 * one Dispatch refuses is sent again once the stored mark changes. It names its issue, so an
 * answer that lands after the reader moved on is put where it belongs. It is drawn with no view
 * on and no document open alone (`slots/foot.tsx`): a view is a part of the conversation, and
 * its end is not the conversation's.
 *
 * The foot that draws it hands it the issue's head, from the issue the page has read, and
 * whether the outline holds its asks, comments and messages, from `useOutlineReads`, which reads
 * them under the outline's keys and with its freshness. The mark reads none of them itself: one
 * place reads them, so the mark cannot drift from the keys the outline reads them by.
 */
export function IssueReadMark({
  headSeq,
  issueKey,
  outlineHeld,
}: {
  /** The issue's head: what a dwell on the end marks read, and nothing while it is 0. It is the
   *  issue read's `last_seq`, the seq of the newest event the issue owns, which every event of
   *  the issue moves and refreshes (`event-refresh.ts`), and which a project list's unread dot
   *  compares with the same stored mark (`UnreadDot.tsx`). The page makes that read and keeps it
   *  fresh (`IssueOutlinePage.tsx`), and the foot hands its `last_seq` here, so the mark sends no
   *  read of the issue nor of the issue's events. */
  readonly headSeq: number;
  readonly issueKey: string;
  /** Whether the outline holds the reads it draws the conversation from: its asks, its comments
   *  and its messages, which the foot reads through `useOutlineReads`, under the outline's keys
   *  and with its freshness (`EVENT_FRESH`). Until each holds an answer the outline is short of
   *  what it will draw - its empty line, or the documents' rows alone - and the end under it
   *  stands on screen with none of the conversation above it, so the dwell waits on them, as
   *  main's Conversation tab draws no end of the conversation before its reads answer. One whose
   *  first read failed holds none, and the issue is not marked read over rows never drawn. An
   *  answer held is enough: a refetch that fails keeps the rows the outline drew. */
  readonly outlineHeld: boolean;
}): ReactNode {
  const queryClient = useQueryClient();
  const state = useQuery(userStateQuery());
  const lastReadSeq = stateForIssue(state.data, issueKey).last_read_seq;
  const [readThrough, setReadThrough] = useState<{
    readonly issueKey: string;
    readonly seq: number;
  }>();
  const read = readThrough?.issueKey === issueKey ? readThrough : undefined;
  const register = useDwell({
    enabled: headSeq > 0 && outlineHeld,
    onDwell: () => setReadThrough({ issueKey, seq: headSeq }),
    resetKey: `${issueKey} ${headSeq}`,
    shouldDwell: () => headSeq > Math.max(lastReadSeq, read?.seq ?? 0),
  });
  useSendMarkOnce({
    mark: read === undefined ? undefined : { key: `${read.issueKey} ${read.seq}`, value: read },
    onSuccess: (next, mark) =>
      queryClient.setQueryData<UserState>(userStateQuery().queryKey, (current) => ({
        ...current,
        [mark.issueKey]: next,
      })),
    request: (mark: { issueKey: string; seq: number }) =>
      issueStateRequest(mark.issueKey, { last_read_seq: mark.seq }),
    shouldSend: read !== undefined && read.seq > lastReadSeq,
    target: `read:issue:${issueKey}`,
    wake: lastReadSeq,
  });
  return <div aria-hidden="true" className="h-px" data-outline-end="" ref={register} />;
}
