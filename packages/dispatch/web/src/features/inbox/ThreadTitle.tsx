import type { MyReplyRow } from "@legion/contracts";
import type { ComponentProps, MouseEvent, ReactNode } from "react";
import { UnreadDot } from "../../components/list/UnreadDot";
import { isPlainClick } from "../../lib/plain-click";
import { textMutedOnCanvas } from "../../theme/classes";
import { textPrimaryOnCanvas } from "../../theme/shell-classes";
import { useAgentText } from "../refs/AgentName";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { plainHeadlineText } from "../refs/markdown-engine";
import { EditedMark } from "../refs/PostMarks";
import { type PlainHeadlineReads, usePlainHeadline } from "../refs/plain-text";
import { deletedLineText, postDeletion } from "../refs/post-marks";
import { ReferenceHostIs } from "../refs/reference-host";
import { EMPTY_CUT } from "../refs/task-comments";
import { type TextSource, textSourceKind, textSourceOf } from "../refs/text-references";
import type { CheckInRowReport } from "./check-ins/report-line";

export function threadSubjectSource(thread: MyReplyRow): TextSource | undefined {
  return textSourceOf(
    textSourceKind(thread.kind),
    thread.thread_id,
    thread.issue?.key,
    thread.question_document,
    thread.root_author?.kind
  );
}

export function useThreadLine(thread: MyReplyRow | undefined): {
  line: string | undefined;
  reads: PlainHeadlineReads;
} {
  const agent = useAgentText(thread?.deleted_at, thread?.deleted_by);
  const deleted = thread === undefined ? null : postDeletion(thread);
  const shown = deleted === null ? thread : undefined;
  const { reads, text } = usePlainHeadline(shown?.subject_tree, shown?.subject, {
    source: shown === undefined ? undefined : threadSubjectSource(shown),
    surface: "inbox-thread-title",
    taskComments: EMPTY_CUT,
  });
  return {
    line: deleted === null ? plainHeadlineText(text) : deletedLineText(deleted, agent),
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
  const { line, reads } = useThreadLine(thread);
  return (
    <>
      {reads}
      {children(line)}
    </>
  );
}

export function CheckInReportPreview(
  props: Pick<
    ComponentProps<typeof MarkdownPreview>,
    "className" | "fullTitle" | "lines" | "markdown"
  >
): ReactNode {
  return (
    <MarkdownPreview
      {...props}
      fetchProjectKeys
      linkLook="text"
      surface="inbox-thread-title"
      taskComments={EMPTY_CUT}
    />
  );
}

export function ThreadTitle({
  className,
  href,
  onOpen,
  report,
  thread,
}: {
  className: string;
  href?: string;
  onOpen?: (event: MouseEvent<HTMLAnchorElement>["nativeEvent"]) => void;
  /** On a check-in thread, the agent's newest message, whose sentence stands from its first word in
   *  place of the thread's first message (`checkInReportLine`); its writer's name is its title and
   *  is read first by a screen reader. */
  report?: CheckInRowReport | undefined;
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
  // Each form of the line is cut with an ellipsis at the room the row gives it: the text runs
  // inline in one box that truncates, as a subject's runs in the title's own box.
  const line =
    deletedWords === undefined && report !== undefined ? (
      <span className="block min-w-0 truncate" data-inbox-check-in-report="">
        <span className="sr-only">{`${agentText.author(report.author)}: `}</span>
        <CheckInReportPreview
          className="inline"
          fullTitle={agentText.author(report.author)}
          lines={1}
          markdown={report.line}
        />
      </span>
    ) : deletedWords === undefined ? (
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
