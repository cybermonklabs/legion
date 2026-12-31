import { Button, CONTROL_ROW, PaletteScope } from "@legion/design/ui";
import type { CSSProperties, ReactNode, Ref } from "react";

import type { CommentWithTrees, MessageWithTrees } from "../../../api/types";
import { Timestamp } from "../../../components/list/age";
import { focusGoesTo } from "../../../components/press-focus";
import {
  focusVisibleRing,
  pageInkText,
  pageMutedText,
  pageQuietText,
} from "../../../theme/shell-classes";
import { postDeletion } from "../../refs/post-marks";
import { textSourceOf } from "../../refs/text-references";
import type { DwellRef } from "../../shell/useDwell";
import { QuotableText } from "../../threads/SelectedWordsBar";
import { DeletedLine } from "../node-line";
import { authorText, pageChrome, pressLine } from "../page-structure";
import { CONTROL_LABELS } from "../page-words";
import { RowText } from "../RowText";

export const ENTRY_INDENT =
  "ml-[calc(var(--row-depth)*23px)] max-[761px]:ml-[calc(var(--row-depth)*17px)]";

export function depthStyle(depth: number): CSSProperties {
  return { "--row-depth": depth } as CSSProperties;
}

export function EntryActs({
  id,
  onEdit,
  onReply,
}: {
  readonly id: string;
  readonly onEdit?: () => void;
  readonly onReply: () => void;
}): ReactNode {
  return (
    <PaletteScope name="page">
      <p className={`${CONTROL_ROW} ${pressLine}`}>
        <Button data-entry-reply={id} onClick={onReply} variant="link" {...pageChrome}>
          {CONTROL_LABELS.reply}
        </Button>
        {onEdit === undefined ? null : (
          <Button
            data-entry-edit={id}
            onClick={onEdit}
            variant="link"
            {...focusGoesTo(`[data-thread-edit="${CSS.escape(id)}"] textarea`)}
            {...pageChrome}
          >
            {CONTROL_LABELS.edit}
          </Button>
        )}
      </p>
    </PaletteScope>
  );
}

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

export function RecordEntry({
  author,
  children,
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
  readonly children?: ReactNode;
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
                source={textSourceOf(
                  kind,
                  post.id,
                  post.issue_key,
                  post.question_document,
                  post.author.kind
                )}
                tabStops
                tree={post.body_tree}
              />
            </div>
          </QuotableText>
        ))
      )}
      {children}
      {deleted !== null || edit !== undefined ? null : (
        <EntryActs id={post.id} onEdit={onEdit} onReply={onReply} />
      )}
      {markRef === undefined ? null : <ReadMarkFoot markRef={markRef} />}
    </li>
  );
}
