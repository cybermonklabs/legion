import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import {
  handoffsQuery,
  issueAskThreadsQuery,
  issueHeadEventQuery,
  issueMessagesQuery,
  issueUnreadBoundaryQuery,
  ownerCommentsQuery,
} from "../../api/queries";
import type { UserState } from "../../api/types";
import { AskCardReads } from "../inbox/AskCard";
import { stateForIssue } from "../issue/pins";
import { askTurnThread, buildConversations, type MessageConversation } from "./conversation-model";
import { useMessageThreadRead } from "./thread-mark";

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
 * The reads today's Conversation tab (`ConversationTab`) makes as it mounts, started while the
 * page's code is still on its way (`features/issue/IssuePageReads.tsx`): the issue's log read
 * twice, for the first event after the reader's read mark and for the head, under the keys and
 * through the factories the tab reads them by; and what its cards read as they mount through
 * their read marks - each ask's card through its own form and mark (`AskCardReads`), handed what
 * the tab hands it, and each message thread through its mark (`useMessageThreadRead`) - which read
 * the reader's unread threads of the issue. It draws nothing. `state` is the reader's state the
 * page draws the tab from, which names the read mark.
 *
 * The tab draws its list of conversations once the four reads it is built from have answered
 * (`buildConversations`), every conversation of it under the All filter it opens on, so those
 * four are read from the cache alone, as a landing at the tab put them there: where the cache
 * does not hold them all, the tab reads them itself and its cards' reads go out once they have
 * answered.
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
  const asks = useQuery({ ...issueAskThreadsQuery(issueKey), enabled: false });
  const comments = useQuery({ ...ownerCommentsQuery({ issue: issueKey }), enabled: false }).data;
  const messages = useQuery({ ...issueMessagesQuery(issueKey), enabled: false }).data;
  const handoffs = useQuery({ ...handoffsQuery(issueKey), enabled: false }).data;
  if (
    asks.data === undefined ||
    comments === undefined ||
    messages === undefined ||
    handoffs === undefined
  ) {
    return null;
  }
  return buildConversations({ asks: asks.data, comments, handoffs, messages }).map((item) => {
    switch (item.kind) {
      case "ask":
        return (
          <AskCardReads
            ask={item.ask}
            initialThread={askTurnThread(item.ask)}
            initialThreadUpdatedAt={asks.dataUpdatedAt}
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
  });
}
