import type { DisplayTree } from "@legion/contracts";
import { type ReactNode, useMemo } from "react";
import { useAgentText } from "../refs/AgentName";
import type { MarkdownHeadline } from "../refs/markdown-engine";
import { DeletedBody } from "../refs/PostMarks";
import { useLoadedEngine } from "../refs/parsed-references";
import {
  type PlainHeadlineReads,
  type RenderedPlainHeadline,
  renderPlainHeadline,
  usePlainHeadline,
} from "../refs/plain-text";
import type { PostDeletion } from "../refs/post-marks";
import { EMPTY_CUT } from "../refs/task-comments";
import { drawnLine, firstLineOf } from "./first-line";
import { lineReading, type TreeNode } from "./issue-tree";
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
    readonly surface: "issue-pin" | "issue-page-history-block";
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
