import type { CSSProperties, ReactNode, Ref } from "react";

import type { CommentWithTrees, MessageWithTrees } from "../../../api/types";
import { pageWaitingChip } from "../../../theme/classes";
import {
  focusVisibleRing,
  pageInkText,
  pageMutedText,
  pageQuietText,
} from "../../../theme/shell-classes";
import { CopyRefButton } from "../../refs/CopyRefButton";
import { PostBody } from "../../refs/PostBody";
import { postDeletion } from "../../refs/post-marks";
import { Timestamp } from "../../refs/Timestamp";
import { WHOLE_TEXT } from "../../refs/task-comments";
import { textSourceOf } from "../../refs/text-references";
import type { DwellRef } from "../../shell/useDwell";
import { QuotableText } from "../../threads/SelectedWordsBar";
import { DeletedLine } from "../node-line";
import { authorText, pageChrome } from "../page-structure";
import { CONTROL_LABELS, THREADS_WORDS } from "../page-words";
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

export function RecordEntry({
  author,
  defaultPage = false,
  delivery,
  depth,
  edit,
  focusRef,
  kind,
  markRef,
  onEdit,
  onQuote,
  onReply,
  post,
  unread = false,
}: {
  readonly author: string;
  readonly defaultPage?: boolean;
  readonly delivery?: ReactNode;
  readonly depth: number;
  readonly edit?: ReactNode;
  readonly focusRef?: Ref<HTMLLIElement>;
  readonly kind: "comment" | "message";
  readonly markRef?: DwellRef;
  readonly onEdit?: () => void;
  readonly onQuote?: (blocks: readonly string[]) => void;
  readonly onReply: () => void;
  readonly post: CommentWithTrees | MessageWithTrees;
  readonly unread?: boolean;
}): ReactNode {
  const deleted = postDeletion(post);
  return (
    <li
      className={`min-w-0 space-y-1 ${ENTRY_INDENT} ${focusRef === undefined ? "" : `rounded-md ${focusVisibleRing}`}`}
      data-depth={depth}
      aria-current={focusRef === undefined ? undefined : "true"}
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
        {unread ? (
          <span
            className={`rounded-full border px-1.5 font-semibold ${pageWaitingChip}`}
            data-thread-unread=""
            {...pageChrome}
          >
            {THREADS_WORDS.unread}
          </span>
        ) : null}
        {defaultPage && post.issue_key !== null ? (
          <CopyRefButton route={{ id: post.id, key: post.issue_key, kind }} />
        ) : null}
      </p>
      {deleted !== null ? (
        <DeletedLine deleted={deleted} />
      ) : (
        (edit ?? (
          <QuotableText onQuote={onQuote}>
            <div className={`text-sm ${pageInkText}`}>
              {defaultPage ? (
                <PostBody
                  deleted={null}
                  markdown={post.body}
                  source={textSourceOf(kind, post.id, post.issue_key)}
                  surface={kind === "message" ? "conversation-reply" : "margin-comment-body"}
                  taskComments={WHOLE_TEXT}
                  tree={post.body_tree}
                  wholeText
                />
              ) : (
                <RowText
                  markdown={post.body}
                  source={textSourceOf(kind, post.id, post.issue_key)}
                  tabStops
                  tree={post.body_tree}
                />
              )}
            </div>
          </QuotableText>
        ))
      )}
      {delivery}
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
