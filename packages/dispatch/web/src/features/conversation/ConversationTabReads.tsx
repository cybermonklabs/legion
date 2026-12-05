import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { issueHeadEventQuery, issueUnreadBoundaryQuery } from "../../api/queries";
import type { UserState } from "../../api/types";
import { stateForIssue } from "../issue/pins";

/**
 * The reads today's Conversation tab (`ConversationTab`) makes as it mounts, started while the
 * page's code is still on its way (`features/issue/IssuePageReads.tsx`): the issue's log read
 * twice, for the first event after the reader's read mark and for the head, under the keys and
 * through the factories the tab reads them by. It draws nothing. `state` is the reader's state
 * the page draws the tab from, which names the read mark.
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
  return null;
}
