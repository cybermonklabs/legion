import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import type { Agent } from "../../../api/types";
import { LabelPill } from "../../../components/Pill";
import { buildInboxPath } from "../../inbox/inbox-route";

/** A whose-turn pill: a non-zero ask count linking to the Inbox narrowed to this agent's asks.
 *  `assignees` is the list's own filter: absent leaves the Inbox's default, the reader's own,
 *  which is what the `Asks waiting on you` pill counts and opens, the agent's asks on the reader's work;
 *  an empty array clears it, which is what the `Waiting on agent` pill needs, since the questions
 *  it counts sit on anybody's issue - that list is this session's whole open list, both turns,
 *  rather than the counted part alone. Neither link names the Inbox's `section`: an agent
 *  narrowing is drawn beside no Asks waiting on you switch, and the Inbox drops `section` from an
 *  address that holds an agent (`inbox-route.ts`). */
export function AskCountPill({
  agent,
  assignees,
  count,
  selected = false,
  title,
  wording,
}: {
  agent: Agent;
  assignees?: readonly string[];
  count: number;
  selected?: boolean;
  title: string;
  wording: string;
}): ReactNode {
  return (
    <Link
      className="inline-flex min-h-11 items-center rounded-full md:min-h-8"
      title={title}
      to={buildInboxPath({ agent: agent.session_id, assignees })}
    >
      <LabelPill selected={selected}>
        {wording} {count}
      </LabelPill>
    </Link>
  );
}
