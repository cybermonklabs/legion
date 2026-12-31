import { type ReactNode, useMemo } from "react";
import { Link } from "react-router-dom";
import type { DisplayTree } from "../../api/types";
import { pageQuietText } from "../../theme/shell-classes";
import { useAgentText } from "../refs/AgentName";
import type { MarkdownHeadline } from "../refs/markdown-engine";
import { DeletedBody, EditedMark } from "../refs/PostMarks";
import { useLoadedEngine } from "../refs/parsed-references";
import {
  type PlainHeadlineReads,
  type RenderedPlainHeadline,
  renderPlainHeadline,
  usePlainHeadline,
} from "../refs/plain-text";
import { type PostDeletion, postDeletion } from "../refs/post-marks";
import { parseNodeReference, referenceHref } from "../refs/routes";
import { EMPTY_CUT } from "../refs/task-comments";
import { drawnLine, firstLineOf } from "./first-line";
import { lineReading, type ParentLine, type TreeNode } from "./issue-tree";
import { authorText, pageChrome } from "./page-structure";
import { NODE_TYPE_NAMES, type NodeType } from "./page-words";

interface NodeLine {
  readonly headline: MarkdownHeadline | undefined;
  readonly line: string | undefined;
  readonly reads: PlainHeadlineReads;
  readonly rendered: RenderedPlainHeadline;
}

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
): NodeLine {
  const { id, source, text: stored, tree, type } = node;
  const reading = useMemo(
    () => lineReading({ id, text: stored, tree, type }),
    [id, stored, tree, type]
  );
  const markdown = "markdown" in reading ? reading.markdown : undefined;
  const { engine } = useLoadedEngine();
  const parsed = useMemo(
    () =>
      markdown === undefined || engine === undefined
        ? undefined
        : (engine.parse(markdown, "line")?.toJSON() as DisplayTree | undefined),
    [engine, markdown]
  );
  const { reads, text } = usePlainHeadline(
    "tree" in reading ? reading.tree : parsed,
    parsed === undefined ? undefined : markdown,
    {
      firstLine: markdown !== undefined,
      source,
      surface,
      taskComments: EMPTY_CUT,
    }
  );
  const words = "none" in reading ? "" : text?.text;
  const key = "key" in reading ? reading.key : undefined;
  const line = words === undefined ? undefined : drawnLine(firstLineOf(words, key));
  return {
    headline: text,
    line,
    reads,
    get rendered() {
      return renderPlainHeadline(line, text);
    },
  };
}

export function renderNodeLineName(
  { headline, line }: NodeLine,
  type: NodeType
): RenderedPlainHeadline {
  return line === "" ? NODE_TYPE_NAMES[type] : renderPlainHeadline(line, headline);
}

export function lineOrKindWord(line: string | undefined, type: NodeType): string {
  return line === "" ? NODE_TYPE_NAMES[type] : (line ?? "");
}

export function FirstLine({ node }: { node: TreeNode }): ReactNode {
  const { headline, line, reads } = useNodeLine(node, { surface: "node-row-first-line" });
  return (
    <span data-node-first-line="" {...authorText}>
      {reads}
      {renderPlainHeadline(line, headline)}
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
  const title = useNodeLine(line, { surface: "node-row-parent-line" });
  const deleted = postDeletion({ deleted_at: line.deletedAt, deleted_by: line.deletedBy });
  const words =
    deleted === null ? (
      <>
        {title.reads}
        {renderNodeLineName(title, line.type)}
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
