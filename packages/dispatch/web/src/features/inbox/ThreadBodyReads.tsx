import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import {
  agentMessagesQuery,
  issueMessagesQuery,
  issueQuery,
  ownerCommentsQuery,
} from "../../api/queries";
import type { MyReplyAgentRow, MyReplyRow, MyReplyThreadRow } from "../../api/types";
import { useProjectArtifact } from "../document/useProjectArtifact";
import { useAgentRegistry } from "../refs/agent-registry";
import { threadLayout, unreadWrites } from "../threads/thread-layout";
import { useThreadOrder } from "../threads/thread-order";
import { AskCardReads } from "./AskCard";
import { useInboxAskRead } from "./inbox-open-timing";
import { ThreadTurnsReads } from "./ThreadTurnsReads";
import { commentThreadTurns, commentTurn, messageTurn, type ThreadTurn } from "./thread-turns";

function Turns({
  root,
  replies,
  thread,
}: {
  readonly root: ThreadTurn | undefined;
  readonly replies: readonly ThreadTurn[];
  readonly thread: MyReplyRow;
}): ReactNode {
  const [order] = useThreadOrder();
  const all = [...(root === undefined ? [] : [root]), ...replies];
  const { shown } = threadLayout({
    collapse: true,
    order,
    replies,
    unread: unreadWrites(thread, all),
  });
  return <ThreadTurnsReads turns={[...(root === undefined ? [] : [root]), ...shown]} />;
}

function CommentReads({
  owner,
  thread,
}: {
  readonly owner: { readonly issue: string } | { readonly artifact: string };
  readonly thread: MyReplyThreadRow;
}): ReactNode {
  const issue = "issue" in owner ? owner.issue : undefined;
  useQuery({ ...issueQuery(issue), enabled: issue !== undefined });
  const comments = useQuery(ownerCommentsQuery(owner));
  if (comments.data === undefined || comments.isError) return null;
  const { replies, root } = commentThreadTurns(comments.data, thread.thread_id);
  return (
    <Turns
      root={root === undefined ? undefined : commentTurn(root)}
      replies={replies}
      thread={thread}
    />
  );
}

function MessageReads({
  issue,
  thread,
}: {
  readonly issue: string;
  readonly thread: MyReplyThreadRow;
}): ReactNode {
  useQuery(issueQuery(issue));
  const messages = useQuery(issueMessagesQuery(issue));
  const read = messages.data?.find((candidate) => candidate.message.id === thread.thread_id);
  return messages.isError ? null : (
    <Turns
      root={read === undefined ? undefined : messageTurn(read.message)}
      replies={(read?.replies ?? []).map((post) => messageTurn(post))}
      thread={thread}
    />
  );
}

function AgentReads({ thread }: { readonly thread: MyReplyAgentRow }): ReactNode {
  useAgentRegistry({ sessions: [thread.session.id] });
  const messages = useQuery(agentMessagesQuery(thread.session.id));
  const read = messages.data?.find((candidate) => candidate.message.id === thread.thread_id);
  return messages.isError ? null : (
    <Turns
      root={read === undefined ? undefined : messageTurn(read.message)}
      replies={(read?.replies ?? []).map((post) => messageTurn(post))}
      thread={thread}
    />
  );
}

function AskReads({ thread }: { readonly thread: MyReplyThreadRow }): ReactNode {
  const { thread: read } = useInboxAskRead(thread.thread_id);
  return read.data === undefined || read.isError ? null : (
    <AskCardReads ask={read.data.ask} initialThread={read.data} />
  );
}

/** The selected thread's own route reads and the same folded turn projection as ThreadBody. */
export function ThreadBodyReads({ thread }: { readonly thread: MyReplyRow }): ReactNode {
  const row = inboxThreadRow(thread);
  const document = row.kind === "agent" ? undefined : row.document;
  const anchor = row.kind === "agent" ? undefined : row.anchor;
  const artifact = useProjectArtifact(
    document === undefined || anchor !== undefined
      ? undefined
      : { kind: "document", project: document.project, slug: document.slug }
  );
  if (row.kind === "agent") return <AgentReads thread={row} />;
  if (row.kind === "ask") return <AskReads thread={row} />;
  const issue = row.issue?.key;
  if (row.kind === "message")
    return issue === undefined ? null : <MessageReads issue={issue} thread={row} />;
  if (issue !== undefined) return <CommentReads owner={{ issue }} thread={row} />;
  const id = anchor?.artifact_id ?? artifact.data?.id;
  return document === undefined || id === undefined ? null : (
    <CommentReads owner={{ artifact: id }} thread={row} />
  );
}
