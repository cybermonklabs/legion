import type { ReactNode } from "react";

import type { MyReplyRow } from "../../api/types";
import { inlineWarningText } from "../../theme/classes";
import { textPrimaryOnCanvas } from "../../theme/shell-classes";
import { CHANGED_TEXT_SENTENCE } from "../doc/changed-text";
import { PostPreview } from "../refs/PostBody";
import { EditedMark } from "../refs/PostMarks";
import { postDeletion } from "../refs/post-marks";
import { EMPTY_CUT } from "../refs/task-comments";
import { textSourceKind, textSourceOf } from "../refs/text-references";

function ThreadSubject({ thread }: { thread: MyReplyRow }): ReactNode {
  const deleted = postDeletion(thread);
  return (
    <h2
      className={`flex min-w-0 items-baseline gap-1 text-sm font-semibold ${textPrimaryOnCanvas}`}
      data-inbox-thread-subject=""
    >
      <PostPreview
        taskComments={EMPTY_CUT}
        className="min-w-0"
        deleted={deleted}
        lines={1}
        markdown={thread.subject}
        source={textSourceOf(textSourceKind(thread.kind), thread.thread_id, thread.issue?.key)}
        surface="my-reply-subject"
        tree={thread.subject_tree}
        wholeText={!thread.subject_piece}
      />
      <EditedMark at={thread.edited_at} className="shrink-0" deleted={deleted} />
    </h2>
  );
}

export type ThreadPaneBody = "agent" | "ask" | "document" | "issue";

export interface ThreadBodyProps {
  body: ThreadPaneBody;
  fallback?: boolean;
  quote: boolean;
  textChanged?: boolean;
  thread: MyReplyRow;
}

export function ThreadAlone({
  body,
  children,
  early = false,
  fallback = false,
  textChanged = false,
  thread,
}: Omit<ThreadBodyProps, "quote"> & { children: ReactNode; early?: boolean }): ReactNode {
  return (
    <div
      data-inbox-pane-body={body}
      data-inbox-pane-early={early ? "" : undefined}
      data-inbox-pane-fallback={fallback ? "" : undefined}
    >
      <ThreadSubject thread={thread} />
      {textChanged ? (
        <p className={`mt-2 text-xs font-medium ${inlineWarningText}`}>{CHANGED_TEXT_SENTENCE}</p>
      ) : null}
      {children}
    </div>
  );
}
