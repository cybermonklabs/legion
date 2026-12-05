import { type CSSProperties, type ReactNode, type Ref, useCallback } from "react";

import type { Actor, CommentWithTrees, MessageWithTrees } from "../../../api/types";
import { dsGhostControl, EditIcon, ReplyIcon } from "../../../components/design-controls";
import { unreadDotBg } from "../../../theme/classes";
import { focusVisibleRing, pageInkText, pageQuietText } from "../../../theme/shell-classes";
import { AskAvatar } from "../../ask-body/ask-agent";
import { EditedMark } from "../../refs/PostMarks";
import { postDeletion } from "../../refs/post-marks";
import { Timestamp } from "../../refs/Timestamp";
import { textSourceOf } from "../../refs/text-references";
import type { DwellRef } from "../../shell/useDwell";
import { DeletedLine } from "../node-line";
import { authorText, pageChrome } from "../page-structure";
import { CONTROL_LABELS, THREADS_WORDS } from "../page-words";
import { RowText } from "../RowText";
import { RecordAuthor } from "./message-recipient";

/** Each reply and its box stand one named indent, 28 px, inside the entry they answer. */
export const ENTRY_INDENT = "ml-[calc(var(--row-depth)*28px)]";

/** An entry's quiet control on its byline, Reply or Edit: its mark beside its word, and on a
 *  phone its mark alone in a 36 px square (content REC-9). */
const ENTRY_CONTROL = `${dsGhostControl} -my-1 px-1 text-xs! max-md:-my-2 max-md:w-9 max-md:justify-center max-md:px-0`;

export function depthStyle(depth: number): CSSProperties {
  return { "--row-depth": depth } as CSSProperties;
}

/** One entry: avatar, unread dot, then Byline (name, age, edit mark, Reply and Edit),
 * followed by Words on the 28 px column. The controls stay in the byline, never a separate row.
 * A folded parent is named above the words. Deleted entries take neither Reply nor Edit. */
export function RecordEntry({
  beforeWords,
  depth,
  edit,
  focusRef,
  kind,
  markRef,
  onEdit,
  onReply,
  parent,
  post,
  project,
  source,
  unread = false,
}: {
  readonly beforeWords?: ReactNode;
  readonly depth: number;
  readonly edit?: ReactNode;
  readonly focusRef?: Ref<HTMLLIElement>;
  readonly kind: "comment" | "message";
  readonly markRef?: DwellRef;
  readonly onEdit?: () => void;
  readonly onReply: () => void;
  readonly parent?: Actor;
  readonly post: CommentWithTrees | MessageWithTrees;
  readonly project: string;
  readonly source?: ReactNode;
  readonly unread?: boolean;
}): ReactNode {
  const deleted = postDeletion(post);
  const entryRef = useCallback(
    (element: HTMLLIElement | null) => {
      const releaseFocus = typeof focusRef === "function" ? focusRef(element) : undefined;
      if (focusRef !== undefined && focusRef !== null && typeof focusRef !== "function")
        focusRef.current = element;
      const releaseMark = markRef?.(element);
      return () => {
        releaseMark?.();
        if (typeof releaseFocus === "function") releaseFocus();
        else if (typeof focusRef === "function") focusRef(null);
        else if (focusRef !== undefined && focusRef !== null) focusRef.current = null;
      };
    },
    [focusRef, markRef]
  );
  return (
    <li
      className={`min-w-0 ${ENTRY_INDENT} ${focusRef === undefined ? "" : `rounded-md ${focusVisibleRing}`}`}
      data-depth={depth}
      data-thread-entry={post.id}
      data-thread-read={markRef === undefined ? undefined : ""}
      ref={entryRef}
      style={depthStyle(depth)}
      tabIndex={focusRef === undefined ? undefined : -1}
    >
      <div
        className={`flex min-h-7 min-w-0 items-start gap-2 py-1 text-xs ${pageQuietText}`}
        data-thread-source={depth === 0 ? "" : undefined}
      >
        <AskAvatar actor={post.author} tone="page" />
        {unread ? (
          <span
            aria-label={THREADS_WORDS.unread}
            className={`mt-1.5 size-2 shrink-0 rounded-full ${unreadDotBg}`}
            role="img"
          />
        ) : null}
        <span className="min-w-0 flex-1 leading-5" data-thread-byline="">
          <RecordAuthor actor={post.author} project={project} />
          {source}
          <span className="whitespace-nowrap" {...pageChrome}>
            {" · "}
          </span>
          <span className="inline-flex h-5 items-center gap-2 whitespace-nowrap align-top">
            <Timestamp at={post.created_at} />
            <EditedMark at={post.edited_at} deleted={deleted} />
            {deleted !== null || edit !== undefined ? null : (
              <>
                {/* Reply's and Edit's marks beside their words, and on a phone each mark alone
                    in a 36 px square, the word still its name (content REC-9, the layouts'
                    fault 23). */}
                <button className={ENTRY_CONTROL} onClick={onReply} type="button" {...pageChrome}>
                  <ReplyIcon />
                  <span className="max-md:sr-only">{CONTROL_LABELS.reply}</span>
                </button>
                {onEdit === undefined ? null : (
                  <button className={ENTRY_CONTROL} onClick={onEdit} type="button" {...pageChrome}>
                    <EditIcon />
                    <span className="max-md:sr-only">{CONTROL_LABELS.edit}</span>
                  </button>
                )}
              </>
            )}
          </span>
        </span>
      </div>
      {parent === undefined ? null : (
        <p className={`ml-7 text-xs ${pageQuietText}`}>
          <span {...pageChrome}>{THREADS_WORDS.in_reply_to} </span>
          <RecordAuthor actor={parent} project={project} />
        </p>
      )}
      {beforeWords}
      <div
        className={`mt-1 ml-7 min-w-0 text-sm ${pageInkText}`}
        data-thread-words=""
        {...authorText}
      >
        {deleted !== null ? (
          <DeletedLine deleted={deleted} />
        ) : edit !== undefined ? (
          // The editor stands in the words' place while the reader edits them.
          edit
        ) : (
          <RowText
            markdown={post.body}
            pictureRuns="side-by-side"
            referenceStyle="full"
            source={textSourceOf(kind, post.id, post.issue_key)}
            tabStops
            tree={post.body_tree}
          />
        )}
      </div>
    </li>
  );
}
