import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { askThreadQuery } from "../../api/queries";
import type { MyReplyRow } from "../../api/types";
import { issuePriority } from "../issue/issue-priority";
import { blockFragment } from "../refs/block-reference";
import { ThreadHead, type ThreadHeadAsk, type ThreadHeadProps } from "../threads/ThreadHead";
import { threadOwner, threadReferenceRoute, threadType } from "./list-row";

function threadPagePath({
  sectionBlockId,
  thread,
}: {
  sectionBlockId?: string | undefined;
  thread: Pick<MyReplyRow, "ref">;
}): string {
  return sectionBlockId === undefined
    ? thread.ref
    : `${thread.ref}${blockFragment(sectionBlockId)}`;
}

interface ThreadPaneHeadProps {
  mark?: ThreadHeadProps["mark"];
  sectionBlockId?: string | undefined;
  thread: MyReplyRow;
}

function RowThreadHead({
  ask,
  mark,
  opening = false,
  sectionBlockId,
  thread,
}: ThreadPaneHeadProps & { ask?: ThreadHeadAsk; opening?: boolean }): ReactNode {
  const row = inboxThreadRow(thread);
  return (
    <ThreadHead
      ask={ask}
      dismissThread={thread}
      issueStatus={row.kind === "agent" ? undefined : row.issue_status}
      key={thread.thread_id}
      kind={threadType(thread)}
      mark={mark}
      ofAsk={thread.kind === "ask"}
      openPage={threadPagePath({ sectionBlockId, thread })}
      opening={opening}
      owner={row.kind === "agent" ? { session: row.session } : threadOwner(row)}
      priority={row.kind === "agent" || row.issue === undefined ? undefined : issuePriority(row)}
      reference={threadReferenceRoute(thread)}
    />
  );
}

function AskRowThreadHead(props: ThreadPaneHeadProps): ReactNode {
  const read = useQuery({ ...askThreadQuery(props.thread.thread_id), enabled: false });
  return <RowThreadHead {...props} ask={read.data?.ask} opening={read.isPending} />;
}

export function ThreadPaneHead(props: ThreadPaneHeadProps): ReactNode {
  return props.thread.kind === "ask" ? (
    <AskRowThreadHead {...props} />
  ) : (
    <RowThreadHead {...props} />
  );
}
