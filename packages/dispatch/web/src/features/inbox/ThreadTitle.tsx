import type { MouseEvent, ReactNode } from "react";
import type { MyReplyRow } from "../../api/types";
import { textMutedOnCanvas, unreadDotBg } from "../../theme/classes";
import { textPrimaryOnCanvas } from "../../theme/shell-classes";
import { useAgentText } from "../refs/AgentName";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { EditedMark } from "../refs/PostMarks";
import { isPlainClick } from "../refs/picture-lightbox";
import { PlainText } from "../refs/plain-text";
import { deletedLineText, postDeletion } from "../refs/post-marks";
import { ReferenceHostIs } from "../refs/reference-host";
import { EMPTY_CUT } from "../refs/task-comments";
import { type TextSource, textSourceKind, textSourceOf } from "../refs/text-references";
import { useRedactedHistoryQuestion } from "./readable-approval";

export function threadSubjectSource(thread: MyReplyRow): TextSource | undefined {
  return textSourceOf(
    textSourceKind(thread.kind),
    thread.thread_id,
    thread.issue?.key,
    thread.question_document
  );
}

export function ThreadLine({
  children,
  thread,
}: {
  children: (line: string | undefined) => ReactNode;
  thread: MyReplyRow;
}): ReactNode {
  const text = useAgentText(thread.deleted_at, thread.deleted_by);
  const deleted = postDeletion(thread);
  const redacted = useRedactedHistoryQuestion(thread.subject, thread.approval_documents);
  if (deleted !== null) return children(deletedLineText(deleted, text));
  if (redacted !== undefined) return children(redacted);
  return (
    <PlainText
      taskComments={EMPTY_CUT}
      markdown={thread.subject}
      source={threadSubjectSource(thread)}
      surface="inbox-thread-title"
      tree={thread.subject_tree}
    >
      {children}
    </PlainText>
  );
}

export function UnreadDot(): ReactNode {
  return (
    <span
      aria-label="Unread"
      className={`size-2 shrink-0 rounded-full ${unreadDotBg}`}
      role="img"
    />
  );
}

export function ThreadTitle({
  className,
  href,
  onOpen,
  thread,
}: {
  className: string;
  href?: string;
  onOpen?: (event: MouseEvent<HTMLAnchorElement>["nativeEvent"]) => void;
  thread: MyReplyRow;
}): ReactNode {
  const agentText = useAgentText(thread.deleted_at, thread.deleted_by);
  const redacted = useRedactedHistoryQuestion(thread.subject, thread.approval_documents);
  const openInPlace =
    onOpen === undefined
      ? undefined
      : (event: MouseEvent<HTMLAnchorElement>) => {
          if (!isPlainClick(event.nativeEvent)) return;
          event.preventDefault();
          onOpen(event.nativeEvent);
        };
  const deleted = postDeletion(thread);
  const deletedWords = deleted === null ? undefined : deletedLineText(deleted, agentText);
  const text = `${className} ${
    thread.unread ? `font-semibold ${textPrimaryOnCanvas}` : textMutedOnCanvas
  }`;
  const line =
    deletedWords === undefined ? (
      <MarkdownPreview
        taskComments={EMPTY_CUT}
        className="inline min-w-0 truncate"
        fullTitle
        lines={1}
        markdown={redacted ?? thread.subject}
        source={redacted === undefined ? threadSubjectSource(thread) : undefined}
        surface="inbox-thread-title"
        tree={redacted === undefined ? thread.subject_tree : undefined}
        wholeText={!thread.subject_piece}
      />
    ) : (
      <span className="inline min-w-0 truncate italic" data-post-deleted="" title={deletedWords}>
        {deletedWords}
      </span>
    );
  return (
    <>
      {href === undefined ? (
        <span className={text} title={deletedWords}>
          {line}
        </span>
      ) : (
        <ReferenceHostIs host="control">
          <a
            className={text}
            data-inbox-owner=""
            href={href}
            onClick={openInPlace}
            title={deletedWords}
          >
            {line}
          </a>
        </ReferenceHostIs>
      )}
      <EditedMark
        at={thread.edited_at}
        className={`shrink-0 text-xs ${textMutedOnCanvas}`}
        deleted={deleted}
      />
      {thread.unread ? <UnreadDot /> : null}
    </>
  );
}
