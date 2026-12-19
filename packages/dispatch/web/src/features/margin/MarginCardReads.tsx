import { useQuery } from "@tanstack/react-query";
import { Fragment, type ReactNode } from "react";

import { ownerAsksQuery, ownerCommentsQuery } from "../../api/queries";
import type { AskWithTrees } from "../../api/types";
import { AskCardReads } from "../inbox/AskCard";
import { useBlockQuestion } from "../inbox/block-question";
import { useAsksTakenOut } from "../inbox/outstanding-answers";
import { MarkdownBodyNames } from "../refs/MarkdownBody";
import { PostPreviewNames } from "../refs/PostBody";
import { postDeletion } from "../refs/post-marks";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import { useMargin } from "./margin-context";
import {
  drawsRootPreview,
  listsDocument,
  marginListOwner,
  marginThreads,
  NO_HOLDS,
  needsYouAsks,
  ownerAsksOn,
  threadResolved,
  useMarginArtifact,
  useMarginOwner,
  useMarginRoutes,
} from "./margin-lists";
import type { ThreadComment } from "./useMarginItems";
import { useMarginLayout } from "./useMarginLayout";

/**
 * The reads the margin's cards make as they mount, started while the margin's own code is still
 * on its way, so a late margin chunk delays its cards and adds no wave of reads. Each card reads
 * what it shows as it mounts - an open ask's thread, the names of what each card's words cite - and
 * those reads would otherwise wait for the chunk that draws the card, after the page's own reads
 * have answered. The shell draws this in the margin's place until that chunk arrives
 * (`MarginColumn`), from what the landing put in the cache, and each read goes out under the key
 * the card reads it by, through the hook the card reads it with, so the card finds each answered or
 * still out and sends none of its own.
 *
 * It reads for exactly the cards the margin draws as it mounts, by the margin's own rules
 * (`margin-lists.ts`): the sheet the cards stand in (`useMarginLayout`'s `sheetShown`, and no
 * rail), the margin's owner and the document it stands beside, its open asks (Needs you) and its
 * open comment threads, each card collapsed. Nothing is read where the margin draws no card: a
 * route with no margin, a margin collapsed to its rail, the new issue page's Details, whose cards
 * that page's fill draws. Its lists are read from the cache alone: a list the landing did not
 * carry is the margin's own read, made as it mounts, and its cards' reads go out then.
 */
export function MarginCardReads({ collapsed }: { collapsed?: boolean }): ReactNode {
  const { railShown, sheetShown } = useMarginLayout({ collapsed });
  const routes = useMarginRoutes();
  const owner = useMarginOwner(routes);
  const { artifact, issue } = useMarginArtifact(owner, routes);
  const { blockFilterId } = useMargin();
  const listOwner = marginListOwner(owner);
  const asks = useQuery({ ...ownerAsksQuery(listOwner), enabled: false });
  const comments = useQuery({ ...ownerCommentsQuery(listOwner), enabled: false });
  const takenOut = useAsksTakenOut();
  if (!sheetShown || railShown || owner === undefined || artifact === undefined) {
    return null;
  }
  const open = needsYouAsks(
    asks.data ?? [],
    ownerAsksOn(listsDocument(listOwner), asks.data, artifact.id),
    comments.data ?? [],
    owner.kind === "document" || issue.data?.closed_at === null,
    blockFilterId,
    (id) => takenOut(id, asks.dataUpdatedAt)
  );
  // The margin draws no thread card while its comments' read has failed (`CommentsTab`).
  const threads = comments.isError
    ? []
    : marginThreads(comments.data ?? [], owner.kind, artifact.id, blockFilterId).filter(
        (thread) => !threadResolved(thread, NO_HOLDS)
      );
  return (
    <>
      {open.map((ask) => (
        <OpenAskCardReads ask={ask} key={ask.id} />
      ))}
      {threads.map((thread) => (
        <ThreadCardReads key={thread.key} root={thread.root.comment} />
      ))}
    </>
  );
}

/** What the margin's card of an open ask reads as it mounts (`MarginAskCard`, `AskCard`): what
 *  its form and its read mark read (`AskCardReads`, the mark on, as the margin's card has it),
 *  which is the ask's thread, the line its writes are named by and, once the thread has a reply,
 *  the owner's unread set; for a question written as a block, its block's document, whose
 *  question `AskBody` draws outside the block (`useBlockQuestion`); and the names of what its
 *  question and its options cite, drawn by `AskBody` and `AskOptionRow`. The form's own Other
 *  option cites nothing. Whom an answer reaches is read only once the asker's popover opens
 *  (`ask-body/AskAsker.tsx`), so the card reads no subscribers as it mounts, and neither does
 *  this. */
function OpenAskCardReads({ ask }: { ask: AskWithTrees }): ReactNode {
  useBlockQuestion(ask);
  const source = textSourceOf("ask", ask.id, ask.issue_key);
  return (
    <>
      <AskCardReads ask={ask} markRead />
      <MarkdownBodyNames
        markdown={ask.question}
        source={source}
        taskComments={WHOLE_TEXT}
        tree={ask.question_tree}
        wholeText
      />
      {(ask.options ?? []).map((option) => (
        <Fragment key={option.label}>
          <MarkdownBodyNames
            markdown={option.label}
            source={source}
            taskComments={WHOLE_TEXT}
            tree={option.label_tree}
            variant="inline"
            wholeText
          />
          {option.description === undefined ? null : (
            <MarkdownBodyNames
              markdown={option.description}
              source={source}
              taskComments={WHOLE_TEXT}
              tree={option.description_tree}
              variant="inline"
              wholeText
            />
          )}
        </Fragment>
      ))}
    </>
  );
}

/** What the margin's collapsed card of a comment thread reads as it mounts (`ThreadCard`): the
 *  names of what its root's words cite, in the preview it draws of them. */
function ThreadCardReads({ root }: { root: ThreadComment }): ReactNode {
  return drawsRootPreview(root) ? (
    <PostPreviewNames
      deleted={postDeletion(root)}
      markdown={root.body}
      source={textSourceOf("comment", root.id, root.issue_key)}
      tree={root.body_tree}
      wholeText
    />
  ) : null;
}
