import type { Actor } from "@legion/contracts";
import type { ReactNode } from "react";

import { pageQuietText } from "../../theme/shell-classes";
import { BYLINE_NAME } from "../ask-body/ask-agent";
import { AgentName, Avatar } from "../refs/AgentName";

/** The line that holds a turn's byline in the Inbox's pane: small quiet words on one line. */
export const TURN_BYLINE_LINE = `flex min-h-7 min-w-0 items-center gap-2 text-xs ${pageQuietText}`;

/**
 * Who wrote a turn of a thread in the Inbox's pane, and its facts after the name (" · 2 hours
 * ago"): the author's small picture, then the name and the facts on one line. A turn with no
 * author known draws its facts alone. A check-in's head names its report's author with it, so the
 * report reads as the thread's messages do.
 */
export function TurnByline({
  author,
  children,
}: {
  author: Actor | undefined;
  /** The turn's facts after the name. */
  children?: ReactNode;
}): ReactNode {
  return (
    <>
      {author === undefined ? null : <Avatar actor={author} size="small" />}
      <span className="flex min-w-0 items-center whitespace-nowrap" data-reply-byline="">
        {author === undefined ? null : <AgentName actor={author} className={BYLINE_NAME} inline />}
        <span className="shrink-0 whitespace-pre">{children}</span>
      </span>
    </>
  );
}
