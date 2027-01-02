import type { MyReplyRow } from "@legion/contracts";
import type { MouseEvent, ReactNode } from "react";
import { isPlainClick } from "../../lib/plain-click";
import { textMutedOnCanvas, unreadDotBg } from "../../theme/classes";
import { textPrimaryOnCanvas } from "../../theme/shell-classes";
import { useAgentText } from "../refs/AgentName";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { plainHeadlineText } from "../refs/markdown-engine";
import { EditedMark } from "../refs/PostMarks";
import { type PlainHeadlineReads, PlainText, usePlainHeadline } from "../refs/plain-text";
import { deletedLineText, postDeletion } from "../refs/post-marks";
import { ReferenceHostIs } from "../refs/reference-host";
import { EMPTY_CUT } from "../refs/task-comments";
import { type TextSource, textSourceKind, textSourceOf } from "../refs/text-references";

export function threadSubjectSource(thread: MyReplyRow): TextSource | undefined {
  return textSourceOf(
    textSourceKind(thread.kind),
    thread.thread_id,
    thread.issue?.key,
    thread.question_document,
    thread.root_author?.kind
  );
}

const NO_WORDS = { deleted_at: undefined, deleted_by: undefined } as const;

export function useThreadLine(thread: MyReplyRow | undefined): {
  readonly line: string | undefined;
  readonly reads: PlainHeadlineReads;
} {
  const { deleted_at, deleted_by } = thread ?? NO_WORDS;
  const agentText = useAgentText(deleted_at, deleted_by);
  const deleted = thread === undefined ? null : postDeletion(thread);
  const named = deleted === null ? thread : undefined;
  const { reads, text } = usePlainHeadline(named?.subject_tree, named?.subject, {
    source: named === undefined ? undefined : threadSubjectSource(named),
    surface: "inbox-thread-title",
    taskComments: EMPTY_CUT,
  });
  return {
    line: deleted === null ? plainHeadlineText(text) : deletedLineText(deleted, agentText),
    reads,
  };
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
  return deleted === null ? (
    <PlainText
      taskComments={EMPTY_CUT}
      markdown={thread.subject}
      source={threadSubjectSource(thread)}
      surface="inbox-thread-title"
      tree={thread.subject_tree}
    >
      {(_, label) => children(label)}
    </PlainText>
  ) : (
    children(deletedLineText(deleted, text))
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
        markdown={thread.subject}
        source={threadSubjectSource(thread)}
        surface="inbox-thread-title"
        tree={thread.subject_tree}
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
