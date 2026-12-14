import type { ReactNode } from "react";

import type { MyReplyRow } from "../../api/types";
import { unreadDotBg } from "../../theme/classes";
import { textMutedOnSurfaceMuted, textPrimaryOnCanvas } from "../../theme/shell-classes";
import { useAgentText } from "../refs/AgentName";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { EditedMark } from "../refs/PostMarks";
import { PlainText } from "../refs/plain-text";
import { deletedLineText, postDeletion } from "../refs/post-marks";
import { ReferenceHostIs } from "../refs/reference-host";
import { textSourceKind, textSourceOf } from "../refs/text-references";

/** What an unread thread's words look like, and a read thread's, wherever a row draws them:
 *  the one place unread looks like anything, for the title beside the column and the phone
 *  row's text alike. A read thread's words are the stronger muted shade, which holds 4.5:1 on
 *  the selected row's muted surface (`InboxRowShell`) as on the list's canvas and a card. */
export function threadWordsTone(unread: boolean): string {
  return unread ? `font-semibold ${textPrimaryOnCanvas}` : textMutedOnSurfaceMuted;
}

/**
 * What a thread row is about as plain text, for every name a row's controls carry - its
 * checkbox's, its Dismiss's: the one plain-text projection of the thread's subject, from the
 * same reader that draws the row's own line and with the record that line names
 * (`ThreadTitle`), or, for a root its author deleted, whose subject the delete cleared, the
 * deleted line's words (`deletedLineText`). One reading, so every name a row carries says the
 * same thing. A name holds no markup, so `children` takes the line as words: undefined until
 * the projection has answered.
 */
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
      markdown={thread.subject}
      source={textSourceOf(textSourceKind(thread.kind), thread.thread_id, thread.issue?.key)}
      surface="inbox-thread-title"
      tree={thread.subject_tree}
    >
      {children}
    </PlainText>
  ) : (
    children(deletedLineText(deleted, text))
  );
}

/**
 * What a thread row is about, in one line, in three named groups in this order:
 *
 * - **Subject**: the thread's line - the root's subject, or the deleted line where its author
 *   deleted the root - as the link `o` follows on the short row, or as plain text on the card.
 *   It is the one group that shortens: at any width it ends in an ellipsis inside itself, its
 *   whole text as its title, and never pushes the two groups after it out of the line.
 * - **Edited**: ` · edited`, on a root its author edited, outside the cut so no ellipsis takes it.
 * - **Unread**: the dot, while the thread holds a write the reader has not read; the line is
 *   bold then.
 *
 * The three never wrap: Edited and Unread keep their width and stand right after the Subject.
 * They are drawn as three items of the host's line (a fragment), so in the short row they are the
 * run of its **Title** group between the kind's icon and the time, and on the card the run
 * between the icon and the reply's time; the host sizes the Subject (`className`).
 *
 * The deleted line is its words alone (`deletedLineText`), in the deleted line's own italic, with
 * no time: the row already shows its own age, and that age is the one time a row holds, the part
 * of a short row that is neither the owner link nor a control, where the pointer selects the row
 * (`selectRow` in the browser suite).
 *
 * The subject is the thread root's own markdown, so it is drawn by the one renderer
 * (`MarkdownPreview`, clamped to one line): a heading, a bold word and a reference read here as
 * they read in the thread itself. `fullTitle` gives a pointer reader the same line as plain
 * text, from the same reader; a deleted root's hover text is the deleted line's words.
 *
 * What unread looks like is `threadWordsTone`'s.
 */
export function ThreadTitle({
  className,
  href,
  thread,
  unreadMark = true,
}: {
  /** The classes the host's line gives the title; the unread weight is added to them. The host
   *  cuts the line (`truncate`), as it did when it drew the subject as words, so the preview is
   *  drawn as the host's inline text (`inline`), and the ellipsis falls where it did. */
  className: string;
  /** Where the title links, for the host that draws it as a link; plain text without one. */
  href?: string;
  thread: MyReplyRow;
  /** Whether the dot of an unread thread follows the title: false for the compact row, which
   *  draws it at its line's start (the panels design, 18.2). */
  unreadMark?: boolean;
}): ReactNode {
  const agentText = useAgentText(thread.deleted_at, thread.deleted_by);
  const deleted = postDeletion(thread);
  const deletedWords = deleted === null ? undefined : deletedLineText(deleted, agentText);
  const text = `${className} ${threadWordsTone(thread.unread)}`;
  // Below 1280 px, where a pointer of the device is coarse, every link is an `inline-flex` touch
  // target (styles.css's 44 px floor), which makes the Subject inside the title's link a flex
  // item that draws in lines of its own: there it cuts its own line, with its own ellipsis
  // (`truncate`), the preview and the deleted line alike - a deleting actor's name has no cap.
  // Drawn inline, as the host's text, with a mouse and from 1280 px, the host's ellipsis cuts it
  // and `truncate` does nothing.
  const line =
    deletedWords === undefined ? (
      <MarkdownPreview
        className="inline min-w-0 truncate"
        fullTitle
        lines={1}
        markdown={thread.subject}
        source={textSourceOf(textSourceKind(thread.kind), thread.thread_id, thread.issue?.key)}
        surface="inbox-thread-title"
        tree={thread.subject_tree}
        wholeText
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
        // The title is the link the row's `o` follows, so a reference in the subject reads as a
        // link inside it and is none. The link keeps the row's own classes, the weight that
        // says the thread is unread among them, as it did when it drew the words itself.
        <ReferenceHostIs host="control">
          <a className={text} data-inbox-owner="" href={href} title={deletedWords}>
            {line}
          </a>
        </ReferenceHostIs>
      )}
      <EditedMark
        at={thread.edited_at}
        className={`shrink-0 text-xs ${textMutedOnSurfaceMuted}`}
        deleted={deleted}
      />
      {unreadMark && thread.unread ? <UnreadMark /> : null}
    </>
  );
}

/** The blue dot that says a thread, or a reply in it, holds what the reader has not read: the
 *  design's one unread mark. It is an image with its own name, so a reader who cannot see it is
 *  told just the same. */
export function UnreadMark(): ReactNode {
  return (
    <span
      aria-label="Unread"
      className={`size-2 shrink-0 rounded-full ${unreadDotBg}`}
      role="img"
    />
  );
}
