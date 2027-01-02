import type { ReactNode, Ref } from "react";

import { useIssueReadMark } from "../threads/use-issue-read-mark";
import type { ConversationTreeRead } from "./useConversationTree";

export function TreeFoot({
  issueKey,
  read,
  ref,
  zoomed,
}: {
  readonly issueKey: string;
  readonly read: ConversationTreeRead;
  readonly ref: Ref<HTMLDivElement>;
  readonly zoomed: boolean;
}): ReactNode {
  const fresh = read.page.fetchStatus !== "fetching" && read.page.kind === "current";
  const whole = read.nodes.length > 0 && fresh && !zoomed;
  const end = useIssueReadMark(issueKey, whole);
  return (
    <>
      <div aria-hidden className="pointer-events-none -mt-px h-px" data-tree-end="" ref={end} />
      <div aria-hidden data-tree-room="" ref={ref} />
    </>
  );
}
