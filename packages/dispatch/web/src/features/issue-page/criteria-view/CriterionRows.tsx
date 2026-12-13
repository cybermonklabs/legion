import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import type { Actor } from "../../../api/types";
import { useAgentText } from "../../refs/AgentName";
import { buildIssuePath } from "../../refs/page-routes";
import { NodeGlyph } from "../NodeGlyph";
import { SharedNodeRow, type SharedNodeRowProps } from "../NodeRow";
import { shortDay } from "../node-time";
import { neutralKindMark, resolveNodeMarks } from "../outline/node-marks";
import type { OutlineNode } from "../outline/outline-source";
import { authorText } from "../page-structure";
import { RowText } from "../RowText";
import {
  type ChildPlanTaskItem,
  type CriterionItem,
  criterionNodeAuthor,
  type ReadingItem,
} from "./criteria-model";

export type CriteriaTextRenderer = (node: OutlineNode) => ReactNode;

const renderWholeText: CriteriaTextRenderer = (node) => <RowText markdown={node.text} />;

interface CriteriaRowFrameProps
  extends Omit<
    SharedNodeRowProps,
    | "nodeId"
    | "nodeType"
    | "parentId"
    | "issueKey"
    | "kind"
    | "marks"
    | "words"
    | "attribution"
    | "level"
  > {
  /** The host's visible parent depth, also used by the browser's outline navigation. */
  readonly level: number;
  readonly renderText?: CriteriaTextRenderer;
  readonly children?: ReactNode;
}

export interface CriterionRowProps extends CriteriaRowFrameProps {
  readonly item: CriterionItem;
}

export interface ReadingRowProps extends CriteriaRowFrameProps {
  readonly item: ReadingItem;
}

export interface ChildPlanTaskRowProps extends CriteriaRowFrameProps {
  readonly item: ChildPlanTaskItem;
}

function Attribution({
  author,
  time,
}: {
  readonly author: Actor | undefined;
  readonly time: string | null;
}): ReactNode {
  const names = useAgentText(author?.kind, author?.id);
  const glyph =
    author === undefined
      ? "author-unknown"
      : author.kind === "user"
        ? "author-person"
        : "author-agent";
  return (
    <>
      <span className="inline-flex items-center gap-1" data-node-author="" {...authorText}>
        <NodeGlyph token={glyph} />
        {author === undefined ? "Author unknown" : names.author(author)}
      </span>
      {time === null ? null : (
        <time dateTime={time} {...authorText}>
          {shortDay(time)}
        </time>
      )}
    </>
  );
}

/** Statements remain children supplied by the host's shared outliner, not flattened prose.
 * SharedNodeRow draws the neutral kind tag and NodeMarks on its existing status line. */
export function CriterionRow({
  item,
  renderText = renderWholeText,
  children,
  ...frame
}: CriterionRowProps): ReactNode {
  return (
    <div className="min-w-0" data-criterion-item="">
      <SharedNodeRow
        {...frame}
        attribution={
          <Attribution author={criterionNodeAuthor(item.node)} time={item.node.made_at} />
        }
        issueKey={item.node.issue}
        kind={neutralKindMark("criterion")}
        marks={resolveNodeMarks(item.node.state, item.node.visibility)}
        nodeId={item.nodeId}
        nodeType="criterion"
        parentId={item.parentId}
        state={item.node.state}
        visibility={item.node.visibility}
        words={renderText(item.node)}
      />
      {children}
    </div>
  );
}

/** The parent card never supplies this row's attribution: readings remain the agent's words. */
export function ReadingRow({
  item,
  renderText = renderWholeText,
  children,
  ...frame
}: ReadingRowProps): ReactNode {
  return (
    <div className="min-w-0" data-reading-item="">
      <SharedNodeRow
        {...frame}
        attribution={<Attribution author={item.author} time={item.node.made_at} />}
        issueKey={item.node.issue}
        kind={neutralKindMark("reading")}
        marks={resolveNodeMarks(item.node.state, item.node.visibility)}
        nodeId={item.nodeId}
        nodeType="reading"
        parentId={item.parentId}
        state={item.node.state}
        visibility={item.node.visibility}
        words={renderText(item.node)}
      />
      {children}
    </div>
  );
}

/** A child task keeps its owning key and node identity at every serves placement. Timing and
 * dependency details, when read, belong in the host's context/status slots, never inferred here. */
export function ChildPlanTaskRow({
  item,
  renderText = renderWholeText,
  children,
  ...frame
}: ChildPlanTaskRowProps): ReactNode {
  return (
    <div className="min-w-0" data-child-plan-task={item.identity}>
      <SharedNodeRow
        {...frame}
        attribution={
          <>
            <Link to={buildIssuePath({ key: item.issueKey, kind: "issue" })}>{item.issueKey}</Link>
            <Attribution author={criterionNodeAuthor(item.node)} time={item.node.made_at} />
          </>
        }
        issueKey={item.issueKey}
        kind={neutralKindMark("plan_task")}
        marks={resolveNodeMarks(item.node.state, item.node.visibility)}
        nodeId={item.nodeId}
        nodeType="plan_task"
        parentId={item.parentId}
        state={item.node.state}
        visibility={item.node.visibility}
        words={renderText(item.node)}
      />
      {children}
    </div>
  );
}
