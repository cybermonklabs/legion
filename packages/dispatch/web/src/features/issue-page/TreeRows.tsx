import { useQuery } from "@tanstack/react-query";
import { type CSSProperties, Fragment, type ReactNode } from "react";

import { whoAmIQuery } from "../../api/queries";
import type { Artifact } from "../../api/types";
import { pageQuietText } from "../../theme/shell-classes";
import { type ChildPageRead, ChildPageStatus } from "../issue/ChildRows";
import { useAgentText } from "../refs/AgentName";
import { EVENT_FRESH } from "../refs/reference-target";
import type { PointMark } from "./current-point";
import { useDocumentAdmissions } from "./document-admission";
import { documentOfNode } from "./issue-artifacts";
import type { TreeNode } from "./issue-tree";
import { NodeRow } from "./NodeRow";
import type { ThreadMark } from "./outline-thread-read";
import { authorText, pageChrome } from "./page-structure";
import { authorKind, CONTROL_LABELS, isReader } from "./page-words";
import { rowDepthGuides } from "./row-depth-guides";
import type { DrawnRow } from "./tree-fold";
import { rowKeyOf } from "./tree-keys";
import { nodeEditable } from "./useNodeEditing";

export function TreeRows({
  artifacts,
  childPages,
  context,
  cycle,
  editing,
  focused,
  isClosed,
  onFocus,
  onOpenDeeper,
  onPin,
  onToggle,
  pinned,
  points,
  report,
  rows,
  tabStop,
  threads,
  unplaced,
  zoomRoot,
}: {
  artifacts: ReadonlyMap<string, Artifact>;
  childPages?: ChildPageRead | undefined;
  context: ReadonlySet<string>;
  cycle: number;
  editing: { readonly artifactId: string; readonly row: string } | undefined;
  focused: string | undefined;
  isClosed: boolean;
  onFocus: (row: string, node: TreeNode) => void;
  onOpenDeeper: (id: string) => void;
  onPin: (row: string) => void;
  onToggle: (node: TreeNode, expanded: boolean | undefined) => void;
  pinned: ReadonlySet<string>;
  points: ReadonlyMap<string, PointMark>;
  report?: { readonly line: string; readonly row: string | undefined };
  rows: readonly DrawnRow[];
  tabStop: string | undefined;
  threads: ReadonlyMap<string, ThreadMark>;
  unplaced: string | undefined;
  zoomRoot?: string;
}): ReactNode {
  const namingSource = JSON.stringify(
    rows.flatMap((row) =>
      row.kind === "node"
        ? [
            row.node.author?.kind,
            row.node.author?.id,
            row.node.answer?.by.kind,
            row.node.answer?.by.id,
          ]
        : []
    )
  );
  const agentText = useAgentText(namingSource);
  const reader = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data?.login;
  const admissions = useDocumentAdmissions();
  const childPageStatus = childPages === undefined ? null : <ChildPageStatus {...childPages} />;
  let lastChild = -1;
  if (childPages !== undefined) {
    for (let index = rows.length - 1; index >= 0; index--) {
      const row = rows[index];
      if (row?.kind === "node" && row.node.type === "child_issue") {
        lastChild = index;
        break;
      }
    }
  }
  return (
    <>
      {lastChild === -1 ? childPageStatus : null}
      {rows.map((row, index) => {
        const key = rowKeyOf(row);
        if (row.kind === "deeper") {
          return (
            <BranchMore
              held={row.held}
              key={key}
              level={row.level}
              onOpen={() => onOpenDeeper(row.of.id)}
            />
          );
        }
        const place = documentOfNode(row.node.id, artifacts);
        const mark = threads.get(row.node.id);
        const current = points.get(key);
        return (
          <Fragment key={key}>
            <NodeRow
              {...(row.node.answer === undefined
                ? {}
                : { answerer: agentText.author(row.node.answer.by) })}
              author={{
                kind: authorKind(row.node.author),
                name: agentText.author(row.node.author),
                reader: isReader(row.node.author, reader),
              }}
              body={
                focused === key ||
                pinned.has(key) ||
                editing?.row === key ||
                drawsBody(cycle, row.level)
              }
              context={context.has(row.node.id)}
              {...(current === undefined ? {} : { current })}
              {...(place === undefined ? {} : { document: place.artifact })}
              editable={nodeEditable(place, isClosed, admissions)}
              {...(editing?.row === key ? { editing: editing.artifactId } : {})}
              expanded={row.expanded}
              focused={focused === key}
              foldable={!(row.level === 1 && row.node.id === zoomRoot)}
              folded={row.folded}
              isClosed={isClosed}
              level={row.level}
              node={row.node}
              onFocus={() => onFocus(key, row.node)}
              onPin={() => onPin(key)}
              onToggle={() => onToggle(row.node, row.expanded)}
              ownAnswer={isReader(row.node.answer?.by, reader)}
              pinned={pinned.has(key)}
              placesItself={unplaced !== key}
              {...(report?.row === key ? { report: report.line } : {})}
              rowKey={key}
              tabStop={tabStop === key}
              {...(mark === undefined ? {} : { threadRead: mark })}
            />
            {index === lastChild ? childPageStatus : null}
          </Fragment>
        );
      })}
    </>
  );
}

export const CYCLE_STATES = 3;

export const EVERYTHING = CYCLE_STATES - 1;

const BODIES_TO_LEVEL = 2;

function drawsBody(cycle: number, level: number): boolean {
  return cycle === EVERYTHING || (cycle === 1 && level <= BODIES_TO_LEVEL);
}

function BranchMore({
  held,
  level,
  onOpen,
}: {
  held: number;
  level: number;
  onOpen: () => void;
}): ReactNode {
  const depth = level - 1;
  return (
    <div
      aria-level={level}
      className={`relative flex min-w-0 pl-[calc(var(--row-depth)*23px+26px)] text-xs leading-7 max-[761px]:pl-[calc(var(--row-depth)*17px+22px)] ${pageQuietText}`}
      data-branch-more=""
      role="treeitem"
      style={{ "--row-depth": depth } as CSSProperties}
      tabIndex={-1}
    >
      {rowDepthGuides(depth)}
      <button
        className="dispatch-inline-link font-medium underline decoration-page-hair underline-offset-[3px]"
        onClick={onOpen}
        tabIndex={-1}
        type="button"
        {...pageChrome}
      >
        {}
        <span>
          <span {...authorText}>{held}</span>{" "}
          {held === 1 ? CONTROL_LABELS.deeper_row : CONTROL_LABELS.deeper_rows}
        </span>
      </button>
    </div>
  );
}
