import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { pageQuietText } from "../../theme/shell-classes";
import { useAgentText } from "../refs/AgentName";
import { DeletedBody, EditedMark } from "../refs/PostMarks";
import { type PostDeletion, postDeletion } from "../refs/post-marks";
import { parseNodeReference, referenceHref } from "../refs/routes";
import type { ParentLine, TreeNode } from "./issue-tree";
import { useNodeLine } from "./node-line-reads";
import { authorText, pageChrome } from "./page-structure";
import { NODE_TYPE_NAMES, type NodeType } from "./page-words";

/** The words a place that names a node by its one line draws where it must name it by
 *  something - a parent's line under a filter (`NodeParentLine`), a crumb above a zoom
 *  (`IssueTree.tsx`'s `CrumbName`) and a task's line in the Plan view (`useTaskLine`): the line
 *  (`useNodeLine`), and the page's word for the node's kind where its words hold none (R22).
 *  Nothing until the projection has answered. */
export function lineOrKindWord(line: string | undefined, type: NodeType): string {
  return line === "" ? NODE_TYPE_NAMES[type] : (line ?? "");
}

/** A folded branch's one line (`useNodeLine`): empty until the projection has answered. */
export function FirstLine({ node }: { node: TreeNode }): ReactNode {
  const { line, reads } = useNodeLine(node, { surface: "node-row-first-line" });
  return (
    <span data-node-first-line="" {...authorText}>
      {reads}
      {line ?? ""}
    </span>
  );
}

/** Under a filter, the one line a row draws for its node's parent where the filter draws that
 *  parent as no row (R2, R1's first-line rule): the page's word for the parent's kind, then its
 *  one line (`ParentLink`). The outline's row draws it (`NodeRow.tsx`) and so do the
 *  Verification view's statement and other rows, `spaced` from the words above them. */
export function NodeParentLine({
  line,
  spaced = false,
  tabStops,
}: {
  line: ParentLine;
  /** Whether the line stands 2 px under the words above it, as the Verification view's rows draw
   *  it. */
  spaced?: boolean;
  /** Whether the parent's link is a tab stop (`ParentLink`). */
  tabStops: boolean;
}): ReactNode {
  return (
    <p
      className={`${spaced ? "mt-0.5 " : ""}flex min-w-0 items-baseline gap-1 text-xs leading-5 ${pageQuietText}`}
      data-node-parent-line=""
      data-parent-id={line.id}
      data-parent-type={line.type}
    >
      <span className="shrink-0" {...pageChrome}>
        {NODE_TYPE_NAMES[line.type]}
      </span>
      <ParentLink line={line} tabStops={tabStops} />
    </p>
  );
}

/** The parent's own first line, as every one line of a node is drawn (`useNodeLine`), and the
 *  page's word for its kind where its words hold none (R22): as the link a reader follows to
 *  that node where the model gives it an address (R18, and R26: a step's row reaches the
 *  statement it serves), and as words with no link where that address names a person, whom no
 *  page shows (R5). Out of the tab order, as every other control inside a row is, unless
 *  `tabStops` holds: `f` steps to it and Enter follows it. A parent its author deleted is drawn
 *  as the deleted line, as its own row draws it (`DeletedLine`), and one its author edited says
 *  ` · edited` after its line (`EditedMark`), so the line holds both marks wherever the parent's
 *  own row is not drawn (deleted-post R2 and R3). */
function ParentLink({ line, tabStops }: { line: ParentLine; tabStops: boolean }): ReactNode {
  const parent = line.reference === undefined ? undefined : parseNodeReference(line.reference);
  const href = parent === undefined ? undefined : referenceHref(parent);
  const { line: drawn, reads } = useNodeLine(line, { surface: "node-row-parent-line" });
  const deleted = postDeletion({ deleted_at: line.deletedAt, deleted_by: line.deletedBy });
  // Nothing until the projection answers, one pre-paint commit on a page whose engine is loaded.
  const words =
    deleted === null ? (
      <>
        {reads}
        {lineOrKindWord(drawn, line.type)}
        <EditedMark at={line.editedAt} marks={pageChrome} />
      </>
    ) : (
      <DeletedLine deleted={deleted} />
    );
  return href === undefined ? (
    <span className="min-w-0 break-words" {...authorText}>
      {words}
    </span>
  ) : (
    <Link
      className={`dispatch-inline-link min-w-0 break-words underline decoration-page-bullet underline-offset-[3px] ${pageQuietText}`}
      tabIndex={tabStops ? undefined : -1}
      to={href}
      {...authorText}
    >
      {words}
    </Link>
  );
}

/**
 * A deleted post's line where its row draws its words, whole or as its one line, and where the
 * page draws its one line apart from its row - a filter's parent line (`ParentLink`), a crumb
 * above a zoom (`IssueTree.tsx`'s `CrumbLine`) (deleted-post R3): the line every surface draws in
 * a deleted post's place (`DeletedBody`), in its italic, with who deleted it and when. The actor
 * is named as the page names an author (`AgentText.author`), the rule the row's own author and
 * "Kept by" are named by, by issue page decision 342: a session nothing names reads as the
 * page's word for an agent, and never as its short id. The node's text is the same line as the
 * model writes it (`outline-core.ts`'s `deletedPostLine`), with the actor named as no registry
 * knows it and the time as stored, so the row draws the line from the delete and never from that
 * text. The line's words are the page's own, marked as its chrome and declared in
 * `page-words.ts` (`CONTROL_LABELS.post_deleted_by`), and the actor's name and the time are not
 * (deleted-post R3).
 */
export function DeletedLine({ deleted }: { deleted: PostDeletion }): ReactNode {
  const agentText = useAgentText(deleted.by);
  return (
    <DeletedBody
      {...(deleted.by === null ? {} : { actorName: agentText.author(deleted.by) })}
      deleted={deleted}
      marks={{ own: pageChrome, theirs: authorText }}
    />
  );
}
