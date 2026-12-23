import type { CSSProperties, ReactNode, Ref } from "react";

import type { CommentWithTrees, MessageWithTrees } from "../../../api/types";
import {
  focusVisibleRing,
  pageInkText,
  pageMutedText,
  pageQuietText,
} from "../../../theme/shell-classes";
import { postDeletion } from "../../refs/post-marks";
import { Timestamp } from "../../refs/Timestamp";
import { textSourceOf } from "../../refs/text-references";
import type { DwellRef } from "../../shell/useDwell";
import { QuotableText } from "../../threads/SelectedWordsBar";
import { DeletedLine } from "../node-line";
import { authorText, pageChrome } from "../page-structure";
import { CONTROL_LABELS } from "../page-words";
import { RowText } from "../RowText";

export const ENTRY_INDENT =
  "ml-[calc(var(--row-depth)*23px)] max-[761px]:ml-[calc(var(--row-depth)*17px)]";

export function depthStyle(depth: number): CSSProperties {
  return { "--row-depth": depth } as CSSProperties;
}

export const ENTRY_CONTROL = `rounded-md px-1 font-medium underline ${pageMutedText} ${focusVisibleRing}`;

export function ReadMarkFoot({ markRef }: { readonly markRef: DwellRef }): ReactNode {
  return (
    <span
      aria-hidden="true"
      className="pointer-events-none block h-px"
      data-thread-read=""
      ref={markRef}
    />
  );
}

/**
 * One comment or message of an opened record (dispatch://INFRA-5704/spec#b-r-open, R9): its
 * author, its time and its whole words, drawn through the outline's renderer (`RowText`), then its
 * reply control and, on the reader's own comment, Edit, each marked with the post's id
 * (`data-entry-reply`, `data-entry-edit`), which the record finds them by. A message carries no
 * Edit. A post its author deleted draws the deleted line in its words' place and takes neither, as
 * the server refuses a reply to one and an edit of one. The entry stands at the indent of its
 * depth, and the entries of a record are siblings in document order (`OpenedRecord`).
 *
 * The author is named as a row of Threads names one (`nameOf`, root R9), and the words of the
 * entry are the author's, so each stands inside `data-author-text`. The entry an address focuses
 * (`focusRef`) takes the focus from a script alone, so it adds no tab stop (R12). Its words are a
 * text of Quote reply (`threads/quote-reply.ts`) where the record hands `onQuote`: the record
 * says which box a quote of them goes to.
 */
export function RecordEntry({
  author,
  depth,
  edit,
  focusRef,
  kind,
  markRef,
  onEdit,
  onQuote,
  onReply,
  post,
}: {
  readonly author: string;
  readonly depth: number;
  readonly edit?: ReactNode;
  readonly focusRef?: Ref<HTMLLIElement>;
  readonly kind: "comment" | "message";
  readonly markRef?: DwellRef;
  readonly onEdit?: () => void;
  readonly onQuote?: (blocks: readonly string[]) => void;
  readonly onReply: () => void;
  readonly post: CommentWithTrees | MessageWithTrees;
}): ReactNode {
  const deleted = postDeletion(post);
  return (
    <li
      className={`min-w-0 space-y-1 ${ENTRY_INDENT} ${focusRef === undefined ? "" : `rounded-md ${focusVisibleRing}`}`}
      data-depth={depth}
      data-thread-entry={post.id}
      ref={focusRef}
      style={depthStyle(depth)}
      tabIndex={focusRef === undefined ? undefined : -1}
    >
      <p className={`flex min-w-0 flex-wrap items-baseline gap-x-2 text-xs ${pageQuietText}`}>
        <span className={`font-medium ${pageMutedText} [overflow-wrap:anywhere]`} {...authorText}>
          {author}
        </span>
        <Timestamp at={post.created_at} />
      </p>
      {deleted !== null ? (
        <DeletedLine deleted={deleted} />
      ) : (
        (edit ?? (
          <QuotableText onQuote={onQuote}>
            <div className={`text-sm ${pageInkText}`}>
              <RowText
                markdown={post.body}
                source={textSourceOf(kind, post.id, post.issue_key)}
                tabStops
                tree={post.body_tree}
              />
            </div>
          </QuotableText>
        ))
      )}
      {deleted !== null || edit !== undefined ? null : (
        <p className="flex gap-2 text-xs">
          <button
            className={ENTRY_CONTROL}
            data-entry-reply={post.id}
            onClick={onReply}
            type="button"
            {...pageChrome}
          >
            {CONTROL_LABELS.reply}
          </button>
          {onEdit === undefined ? null : (
            <button
              className={ENTRY_CONTROL}
              data-entry-edit={post.id}
              onClick={onEdit}
              type="button"
              {...pageChrome}
            >
              {CONTROL_LABELS.edit}
            </button>
          )}
        </p>
      )}
      {markRef === undefined ? null : <ReadMarkFoot markRef={markRef} />}
    </li>
  );
}
