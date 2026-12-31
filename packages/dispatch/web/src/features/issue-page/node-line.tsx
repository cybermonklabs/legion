import { type ReactNode, useMemo } from "react";
import { Link } from "react-router-dom";
import { pageQuietText } from "../../theme/shell-classes";
import { DeletedLine } from "../issue/DeletedLine";
import { authorText, pageChrome } from "../issue/page-text-marks";
import { firstLineReading, type FirstLineReading, useFirstLine } from "../refs/first-line-reading";
import { EditedMark } from "../refs/PostMarks";
import { postDeletion } from "../refs/post-marks";
import { parseNodeReference, referenceHref } from "../refs/routes";
import type { ParentLine, TreeNode } from "./issue-tree";
import { NODE_TYPE_NAMES, type NodeType } from "./page-words";
import { titleReading } from "./statement-rules";

export { DeletedLine };

export function useNodeLine(
  node: Pick<TreeNode, "id" | "source" | "text" | "tree" | "type">,
  {
    surface,
  }: {
    readonly surface:
      | "issue-pin"
      | "issue-page-history-block"
      | "node-row-first-line"
      | "node-row-parent-line"
      | "outline-crumb"
      | "plan-task-line";
  }
): { line: string | undefined; reads: ReactNode } {
  const { id, source, text, tree, type } = node;
  const reading = useMemo<FirstLineReading>(() => {
    if (type === "issue") return { key: id, tree: titleReading(text) };
    if (type === "child_issue") return { tree: titleReading(text) };
    return firstLineReading(text, tree);
  }, [id, text, tree, type]);
  return useFirstLine(reading, { issue: source?.issue, surface });
}

export function lineOrKindWord(line: string | undefined, type: NodeType): string {
  return line === "" ? NODE_TYPE_NAMES[type] : (line ?? "");
}

export function FirstLine({ node }: { node: TreeNode }): ReactNode {
  const { line, reads } = useNodeLine(node, { surface: "node-row-first-line" });
  return (
    <span data-node-first-line="" {...authorText}>
      {reads}
      {line ?? ""}
    </span>
  );
}

export function NodeParentLine({
  line,
  spaced = false,
  tabStops,
}: {
  line: ParentLine;
  spaced?: boolean;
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

function ParentLink({ line, tabStops }: { line: ParentLine; tabStops: boolean }): ReactNode {
  const parent = line.reference === undefined ? undefined : parseNodeReference(line.reference);
  const href = parent === undefined ? undefined : referenceHref(parent);
  const { line: drawn, reads } = useNodeLine(line, { surface: "node-row-parent-line" });
  const deleted = postDeletion({ deleted_at: line.deletedAt, deleted_by: line.deletedBy });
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
