import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";

import {
  handoffsQuery,
  issueAskThreadsQuery,
  issueHeadEventQuery,
  issueMessagesQuery,
  issueUnreadBoundaryQuery,
  myRepliesOwnerQuery,
  ownerCommentsQuery,
  whoAmIQuery,
} from "../../api/queries";
import type { UserState } from "../../api/types";
import { isHuman } from "../../hooks/useIsHuman";
import { AskCardReads, askNewestWrite } from "../inbox/AskCard";
import { stateForIssue } from "../issue/pins";
import { askRepliesOwner } from "../threads/useMarkThreadRead";
import { ConversationScopeReads, listedScope } from "./ConversationScopeReads";
import { conversationCommentsQuery } from "./conversation-comments";
import {
  askTurnThread,
  buildConversations,
  type Conversation,
  type ConversationInput,
  type MessageConversation,
} from "./conversation-model";
import { FIRST_CARDS } from "./near-cards";
import { messageThreadNewest, useMessageThreadRead } from "./thread-mark";

/** What one message thread of the tab reads as it mounts (`Thread`): its read mark
 *  (`useMessageThreadRead`). It draws nothing. */
function MessageThreadReads({
  issueKey,
  root,
}: {
  issueKey: string;
  root: MessageConversation;
}): null {
  useMessageThreadRead(issueKey, root);
  return null;
}

/**
 * Whether the card `item` of `issueKey`'s Conversation, drawn as one of the list's first cards,
 * reads the reader's unread threads of the issue as it mounts, through its read mark
 * (`useMarkThreadRead`), by the mark's own rule: a card that shows a newest write watches it, on
 * its owner. A message thread's card watches its newest reply (`messageThreadNewest`), on the
 * issue; an ask's card its newest reply or its recorded answer (`askNewestWrite`), on the ask's
 * owner (`askRepliesOwner`), which must be the issue. The ask's row stands for the record the
 * card's form holds as the card first draws, which is the row once the ask is no longer open,
 * and an open ask reads as no record does. A comment's card is drawn collapsed, which watches
 * nothing, and a handoff's has no mark.
 */
function readsUnreadSet(item: Conversation, issueKey: string): boolean {
  switch (item.kind) {
    case "message":
    case "targeted-message":
      return messageThreadNewest(item) !== undefined;
    case "ask": {
      const owner = askRepliesOwner(item.ask);
      return (
        owner !== undefined &&
        "issue" in owner &&
        owner.issue === issueKey &&
        askNewestWrite(item.ask, item.ask.thread.replies).at !== undefined
      );
    }
    default:
      return false;
  }
}

/**
 * The reader's unread threads of `issueKey` (`myRepliesOwnerQuery`), read under the key and with
 * the options the cards' read marks read them by (`useMarkThreadRead`), so the cards find the
 * read out or answered and ask nothing: read while the first cards of `cards` (`FIRST_CARDS`),
 * the cards the list will draw first, hold one that reads it (`readsUnreadSet`), and, as the
 * marks read it, only for a person, whose sign-in holds the scope the route requires
 * (`isHuman`), as the page's sign-in check has answered it: that check is the page's own read,
 * which this neither asks nor waits on with a read of its own. A card past those holds its reads
 * until it comes near the screen, so it starts nothing here. It follows no answer of the set:
 * the cards draw what it answers.
 */
export function useUnreadSetRead(
  issueKey: string,
  cards: readonly Conversation[] | undefined
): void {
  const first = (cards ?? []).slice(0, FIRST_CARDS);
  const watched = first.some((item) => readsUnreadSet(item, issueKey));
  const human = isHuman(useQuery({ ...whoAmIQuery(), enabled: false }).data);
  useQuery({
    ...myRepliesOwnerQuery({ issue: issueKey }),
    enabled: watched && human,
    notifyOnChangeProps: [],
  });
}

/**
 * The page data a landing at the tab seeds (`seedIssuePage`) that the Conversation's cards are
 * built from (`buildConversations`), read from the cache alone: the issue's asks with their
 * threads, its message threads, its handoffs, and its whole comment list. Undefined until all four
 * are in the cache; the same object while the four are the same lists.
 *
 * The tab reads the comments a page of threads at a time (`conversationCommentsQuery`), and the
 * landing holds them all. Both come to the same cards: `buildConversations` groups comments into
 * threads (`commentThreads`), as the tab groups a whole list it is answered where a page of the
 * walk would stand (`wholeListPage`); and while every thread is on the walk's first page the tab
 * shows every conversation it lists (`activityFrontier` is undefined), in the same order. So the
 * cards the tab draws are known with the page's first draw, before that page has answered: what
 * reads the tab's cards ahead of its code builds them from these lists (`ConversationTabReads`),
 * and so does the tab while its own lists are out (`ConversationTab`), so both name the same
 * cards in the first draw. The names of every card the lists hold are read from their records
 * (`listedScope`), which builds no card.
 *
 * Where the issue's threads fill more than one page, the tab draws at first only the
 * conversations at least as new as the last thread of its first page (`activityFrontier`), and
 * the rest as its walk brings their pages. Which those are is known only once that page has
 * answered, a wave after the landing, so the lists name every conversation the walk ends on: the
 * first cards built from them are the tab's first cards, the newest, and the cards later pages
 * bring follow them.
 */
export function useLandedLists(issueKey: string): ConversationInput | undefined {
  const asks = useQuery({ ...issueAskThreadsQuery(issueKey), enabled: false }).data;
  const comments = useQuery({ ...ownerCommentsQuery({ issue: issueKey }), enabled: false }).data;
  const messages = useQuery({ ...issueMessagesQuery(issueKey), enabled: false }).data;
  const handoffs = useQuery({ ...handoffsQuery(issueKey), enabled: false }).data;
  return useMemo(
    () =>
      asks === undefined ||
      comments === undefined ||
      messages === undefined ||
      handoffs === undefined
        ? undefined
        : { asks, comments, handoffs, messages },
    [asks, comments, handoffs, messages]
  );
}

/**
 * The reads today's Conversation tab (`ConversationTab`) makes as it mounts, started while the
 * page's code is still on its way (`features/issue/IssuePageReads.tsx`): the issue's log read
 * twice, for the first event after the reader's read mark and for the head, and the first page of
 * its walk of the comments (`conversationCommentsQuery`), under the keys and through the factories
 * the tab reads them by, so the tab finds each out or answered; what its cards name and read
 * before each is drawn (`listedScope`, `ConversationScopeReads`), over the landing's lists
 * (`useLandedLists`), as the tab names them while its lists are out; the reader's unread threads
 * of the issue where its first cards (`FIRST_CARDS`) read them (`useUnreadSetRead`), as the tab
 * reads them while its lists are out; and what those first cards read as they mount through their
 * read marks - each ask's card through its own form and mark (`AskCardReads`), handed what the
 * tab hands it, and each message thread through its mark (`useMessageThreadRead`). A card past
 * those holds its reads until it comes near the screen (`HeldUntilNear`), so it reads nothing
 * here but its names. It draws nothing. `state` is the reader's state the page draws the tab
 * from, which names the read mark.
 *
 * The walk's later pages are the tab's own: it asks each once the page above it has answered.
 * The tab draws its list once the four reads it is built from have answered, so the asks, the
 * message threads and the handoffs are read from the cache alone, as a landing at the tab put
 * them there: where the cache does not hold them all, the tab reads them itself and its cards'
 * reads go out once they have answered.
 */
export function ConversationTabReads({
  issueKey,
  state,
}: {
  issueKey: string;
  state: UserState;
}): ReactNode {
  useQuery(issueUnreadBoundaryQuery(issueKey, stateForIssue(state, issueKey).last_read_seq));
  useQuery(issueHeadEventQuery(issueKey));
  useInfiniteQuery(conversationCommentsQuery(issueKey));
  const asksUpdatedAt = useQuery({
    ...issueAskThreadsQuery(issueKey),
    enabled: false,
  }).dataUpdatedAt;
  const landed = useLandedLists(issueKey);
  // The tab's list is not drawn before its code is here, so the cards it will draw first are the
  // first of the cards built from the landing's lists.
  const first = useMemo(
    () => (landed === undefined ? undefined : buildConversations(landed).slice(0, FIRST_CARDS)),
    [landed]
  );
  useUnreadSetRead(issueKey, first);
  const scope = useMemo(() => listedScope(landed, first ?? []), [first, landed]);
  if (first === undefined) return null;
  return (
    <>
      <ConversationScopeReads issueKey={issueKey} scope={scope} />
      {first.map((item) => {
        switch (item.kind) {
          case "ask":
            return (
              <AskCardReads
                ask={item.ask}
                initialThread={askTurnThread(item.ask)}
                initialThreadUpdatedAt={asksUpdatedAt}
                key={item.id}
                markRead
              />
            );
          case "message":
          case "targeted-message":
            return <MessageThreadReads issueKey={issueKey} key={item.id} root={item} />;
          default:
            return null;
        }
      })}
    </>
  );
}
