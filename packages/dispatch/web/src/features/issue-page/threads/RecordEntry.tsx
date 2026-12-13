import { Button, Row, RowGrid, RowMetadata, rowIndentPx } from "@legion/design";
import { focusVisibleRing } from "@legion/design/theme/shell-classes";
import { type CSSProperties, type ReactNode, type Ref, useId } from "react";
import type { CommentWithTrees, MessageWithTrees } from "../../../api/types";
import { postDeletion } from "../../refs/post-marks";
import { Timestamp, TimestampFact } from "../../refs/Timestamp";
import { textSourceOf } from "../../refs/text-references";
import type { DwellRef } from "../../shell/useDwell";
import { QuotableText } from "../../threads/SelectedWordsBar";
import { DeletedLine } from "../node-line";
import { authorText, pageChrome } from "../page-structure";
import { CONTROL_LABELS } from "../page-words";
import { RowText } from "../RowText";

/** Each reply and its box stand to the right of the entry they answer, using the shared row's
 *  indent and six-level cap. */
export const ENTRY_INDENT = "ml-[var(--row-indent)]";

/** The depth an element of a record stands at, for `ENTRY_INDENT`. */
export function depthStyle(depth: number): CSSProperties {
  return { "--row-indent": `${rowIndentPx(depth)}px` } as CSSProperties;
}

/** The one pixel at the foot of the record's newest entry that the read mark watches
 *  (`useMarkThreadRead`), as the outline's `ThreadReadMark` does: an entry taller than the screen
 *  is never three-quarters on it, and its foot is. */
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
 * reply control and, on the reader's own comment, Edit. A message carries no Edit. A post its
 * author deleted draws the deleted line in its words' place and takes neither, as the server
 * refuses a reply to one and an edit of one. The entry stands at the indent of its depth, and the
 * entries of a record are siblings in document order (`OpenedRecord`).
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
  children,
  focusRef,
  kind,
  markRef,
  onEdit,
  onQuote,
  onReply,
  post,
}: {
  /** The author's name, as the page names an author. */
  readonly author: string;
  readonly depth: number;
  /** The editor that stands in the words' place while the reader edits them. */
  readonly children?: ReactNode;
  /** The entry's element, where the address the record opened at focuses it. */
  readonly focusRef?: Ref<HTMLLIElement>;
  readonly kind: "comment" | "message";
  /** The read mark's watch, on the record's newest entry. */
  readonly markRef?: DwellRef;
  /** Opens the reader's own comment to edit; none where the entry takes no edit. */
  readonly onEdit?: () => void;
  /** Quote reply on the entry's words; none while the box a quote goes to takes none. */
  readonly onQuote?: (blocks: readonly string[]) => void;
  readonly onReply: () => void;
  readonly post: CommentWithTrees | MessageWithTrees;
}): ReactNode {
  const timeFactId = useId();
  const deleted = postDeletion(post);
  return (
    <li
      className={`min-w-0 space-y-1 ${ENTRY_INDENT} ${focusRef === undefined ? "" : `rounded-control ${focusVisibleRing}`}`}
      data-depth={depth}
      data-thread-entry={post.id}
      ref={focusRef}
      style={depthStyle(depth)}
      tabIndex={focusRef === undefined ? undefined : -1}
    >
      <Row>
        <RowGrid>
          <RowMetadata>
            <p className="flex min-w-0 flex-wrap items-baseline gap-x-2 type-meta text-text-muted">
              <span
                className="text-text-muted [overflow-wrap:anywhere]"
                {...authorText}
              >
                {author}
              </span>
              <Timestamp at={post.created_at} describedBy={timeFactId} />
            </p>
          </RowMetadata>
          <TimestampFact at={post.created_at} id={timeFactId} />
        </RowGrid>
      </Row>
      {deleted !== null ? (
        <DeletedLine deleted={deleted} />
      ) : (
        (children ?? (
          <QuotableText onQuote={onQuote}>
            <div className="type-body text-text">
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
      {deleted !== null || children !== undefined ? null : (
        <p className="flex gap-2 type-meta">
          <Button variant="ghost" className="underline" onClick={onReply} {...pageChrome}>
            {CONTROL_LABELS.reply}
          </Button>
          {onEdit === undefined ? null : (
            <Button variant="ghost" className="underline" onClick={onEdit} {...pageChrome}>
              {CONTROL_LABELS.edit}
            </Button>
          )}
        </p>
      )}
      {markRef === undefined ? null : <ReadMarkFoot markRef={markRef} />}
    </li>
  );
}
