import {
  type QueryKey,
  type QueryKeyWithDataTag,
  queryOptions,
  type UseQueryOptions,
} from "@tanstack/react-query";
import { api } from "../../api/client";
import { askThreadQuery, myRepliesKey } from "../../api/queries";
import type { AskRead, CommentRead, MessageRead, MyReplyRow } from "../../api/types";
import { commentQuery, EVENT_FRESH, messageQuery } from "../refs/reference-target";

export function isDaemon(author: MyReplyRow["root_author"], project: string): boolean {
  return author?.kind === "session" && author.id === `legion-daemon:${project}`;
}

export const dashboardRepliesQuery = (key: string) =>
  queryOptions({
    queryKey: [...myRepliesKey, "dashboard", key],
    queryFn: () => api.listMyReplies({ approval_documents: true, issue: key, state: "unread" }),
  });

function threadTexts(
  root: string,
  replies: readonly { readonly body: string }[] | null | undefined
): readonly string[] {
  return [root, ...(replies ?? []).map((reply) => reply.body)];
}

const askTexts = (read: AskRead) => threadTexts(read.ask.question, read.replies);
const commentTexts = (read: CommentRead) => threadTexts(read.comment.body, read.replies);
const messageTexts = (read: MessageRead) => threadTexts(read.message.body, read.replies);

type ThreadTextsRead<Read, Key extends QueryKey> = UseQueryOptions<
  Read,
  Error,
  readonly string[],
  Key
> &
  QueryKeyWithDataTag<Key, Read, Error>;

export function threadQuery(
  issueKey: string,
  row: Pick<MyReplyRow, "kind" | "thread_id">
):
  | ThreadTextsRead<AskRead, string[]>
  | ThreadTextsRead<MessageRead, (string | undefined)[]>
  | ThreadTextsRead<CommentRead, (string | undefined)[]> {
  switch (row.kind) {
    case "ask":
      return { ...askThreadQuery(row.thread_id), select: askTexts };
    case "message":
      return { ...messageQuery(issueKey, row.thread_id), ...EVENT_FRESH, select: messageTexts };
    default:
      return { ...commentQuery(row.thread_id), ...EVENT_FRESH, select: commentTexts };
  }
}
