import {
  type CSSProperties,
  type ReactNode,
  type Ref,
  useCallback,
  useLayoutEffect,
  useRef,
} from "react";

import type { Actor, CommentWithTrees, MessageWithTrees } from "../../../api/types";
import { EditIcon, ReplyIcon } from "../../../components/design-controls";
import { unreadDotBg } from "../../../theme/classes";
import { focusVisibleRing, pageInkText, pageQuietText } from "../../../theme/shell-classes";
import { AskAvatar } from "../../ask-body/ask-agent";
import { authorText, pageChrome } from "../../issue/text-marks";
import { EditedMark } from "../../refs/PostMarks";
import { postDeletion } from "../../refs/post-marks";
import { Timestamp } from "../../refs/Timestamp";
import { textSourceOf } from "../../refs/text-references";
import type { DwellRef } from "../../shell/useDwell";
import { QuotableText } from "../../threads/SelectedWordsBar";
import { DeletedLine } from "../node-line";
import { CONTROL_LABELS, THREADS_WORDS } from "../page-words";
import { RowText } from "../RowText";
import { RecordAuthor } from "./message-recipient";
import { POINTER_HEIGHT, POINTER_LINE, POINTER_SQUARE, THREADS_CONTROL } from "./thread-controls";

/** Each reply and its box stand one named indent, 28 px, inside the entry they answer. */
export const ENTRY_INDENT = "ml-[calc(var(--row-depth)*28px)]";

/** An entry's byline line: one control's height, as `THREADS_CONTROL` draws Reply and Edit: 28 px,
 *  and 36 px below 768 px or with a coarse pointer (`POINTER_HEIGHT`), so the line holds its
 *  controls whole and its parts are centred on it (content U8, REC-9). Every line of a byline that
 *  wraps keeps that one pitch. */
const ENTRY_LINE = `leading-7 max-md:leading-9 ${POINTER_LINE}`;

/** A box one byline line tall, which centres what it holds on that line: the avatar and the
 *  unread dot before the byline, and the run of the age and the controls in it. */
const ENTRY_LINE_BOX = `h-7 max-md:h-9 ${POINTER_HEIGHT}`;

/** An entry's quiet control on its byline, Reply or Edit: its mark beside its word, and on a
 *  phone its mark alone in a square as tall as the line (content REC-9). It is as tall as the
 *  line, so it takes no margin out of it. */
const ENTRY_CONTROL = `${THREADS_CONTROL} px-1 text-xs! ${POINTER_SQUARE} max-md:justify-center max-md:px-0`;

export function depthStyle(depth: number): CSSProperties {
  return { "--row-depth": depth } as CSSProperties;
}

/** One entry: avatar and unread dot, then Byline (name, age, edit mark, Reply and Edit),
 * followed by Words on the 28 px column. The controls stay in the byline, never a separate row:
 * the byline's line is a control's height, and the avatar, the dot and the run of the age and
 * the controls are each centred on its first or last line (`ENTRY_LINE`). A folded parent is
 * named above the words. Deleted entries take neither Reply nor Edit. */
export function RecordEntry({
  beforeWords,
  depth,
  edit,
  focusRef,
  kind,
  markRef,
  onEdit,
  onQuote,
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
  /** Quote reply on the entry's words; none while the box a quote goes to takes none. */
  readonly onQuote?: (blocks: readonly string[]) => void;
  readonly onReply: () => void;
  readonly parent?: Actor;
  readonly post: CommentWithTrees | MessageWithTrees;
  readonly project: string;
  readonly source?: ReactNode;
  readonly unread?: boolean;
}): ReactNode {
  const byline = useRef<HTMLSpanElement>(null);
  const name = useRef<HTMLSpanElement>(null);
  const separator = useRef<HTMLSpanElement>(null);
  const age = useRef<HTMLSpanElement>(null);
  const placeSeparator = useCallback(() => {
    const dot = separator.current;
    const lastName = name.current?.getClientRects();
    const nameLine = lastName?.[lastName.length - 1];
    const ageLine = age.current?.getBoundingClientRect();
    if (dot === null || nameLine === undefined || ageLine === undefined) return;
    const top = dot.getBoundingClientRect().top;
    // Keep its room so hiding a separator at either line edge cannot move the wrap.
    dot.style.visibility =
      Math.abs(nameLine.top - top) < 8 && Math.abs(ageLine.top - top) < 8 ? "" : "hidden";
  }, []);
  useLayoutEffect(placeSeparator);
  useLayoutEffect(() => {
    const element = byline.current;
    if (element === null || typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(placeSeparator);
    observer.observe(element);
    return () => observer.disconnect();
  }, [placeSeparator]);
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
        className={`flex min-w-0 items-start gap-2 text-xs ${ENTRY_LINE} ${pageQuietText}`}
        data-thread-source={depth === 0 ? "" : undefined}
      >
        <span className={`flex shrink-0 items-center gap-2 ${ENTRY_LINE_BOX}`}>
          <AskAvatar actor={post.author} tone="page" />
          {unread ? (
            <span
              aria-label={THREADS_WORDS.unread}
              className={`size-2 shrink-0 rounded-full ${unreadDotBg}`}
              role="img"
            />
          ) : null}
        </span>
        <span className="min-w-0 flex-1" data-thread-byline="" ref={byline}>
          <span data-thread-byline-name="" ref={name}>
            <RecordAuthor actor={post.author} project={project} />
            {source}
          </span>
          <span
            className="whitespace-nowrap"
            data-thread-byline-separator=""
            ref={separator}
            {...pageChrome}
          >
            {" · "}
          </span>
          <span
            className={`inline-flex items-center gap-2 whitespace-nowrap align-top ${ENTRY_LINE_BOX}`}
          >
            <span ref={age}>
              <Timestamp at={post.created_at} />
            </span>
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
        <p className={`ml-7 text-xs ${pageQuietText}`} data-thread-parent="">
          <span {...pageChrome}>{THREADS_WORDS.in_reply_to} </span>
          <RecordAuthor actor={parent} project={project} />
        </p>
      )}
      {beforeWords}
      <div
        className={`mt-1 ${depth === 0 ? "" : "ml-7"} min-w-0 text-sm ${pageInkText}`}
        data-thread-words=""
        {...authorText}
      >
        {deleted !== null ? (
          <DeletedLine deleted={deleted} />
        ) : edit !== undefined ? (
          // The editor stands in the words' place while the reader edits them.
          edit
        ) : (
          <QuotableText onQuote={onQuote}>
            <RowText
              markdown={post.body}
              pictureRuns="side-by-side"
              referenceStyle="full"
              source={textSourceOf(kind, post.id, post.issue_key)}
              tabStops
              tree={post.body_tree}
            />
          </QuotableText>
        )}
      </div>
    </li>
  );
}
