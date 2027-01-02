import type { CommentWithTrees } from "@legion/contracts";
import { Button, CONTROL_ROW, PaletteScope } from "@legion/design/ui";
import type { CSSProperties, ReactNode } from "react";

import { Timestamp } from "../../../components/list/age";
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
import { focusGoesTo } from "../../../components/press-focus";
import {
  focusVisibleRing,
  pageInkText,
  pageMutedText,
  pageQuietText,
} from "../../../theme/shell-classes";
=======
import { pageInkText, pageMutedText, pageQuietText } from "../../../theme/shell-classes";
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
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
  readonly markRef?: DwellRef;
  readonly onEdit?: () => void;
  readonly onQuote?: (blocks: readonly string[]) => void;
  readonly onReply: () => void;
  readonly post: CommentWithTrees;
}): ReactNode {
  const deleted = postDeletion(post);
  return (
    <li
      className={`min-w-0 space-y-1 ${ENTRY_INDENT}`}
      data-depth={depth}
      data-thread-entry={post.id}
      style={depthStyle(depth)}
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
                  "comment",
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
