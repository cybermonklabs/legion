import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { whoAmIQuery } from "../../api/queries";
import type { Artifact } from "../../api/types";
import { useAgentText } from "../refs/AgentName";
import { EVENT_FRESH } from "../refs/reference-target";
import type { PointMark } from "./current-point";
import { useDocumentAdmissions } from "./document-admission";
import { documentOfNode } from "./issue-artifacts";
import type { TreeNode } from "./issue-tree";
import { isOwnTurn, NodeRow } from "./NodeRow";
import type { ThreadMark } from "./outline-thread-read";
import { authorKind, isReader } from "./page-words";
import type { DrawnRow } from "./tree-fold";
import { rowKeyOf } from "./tree-keys";
import { nodeEditable } from "./useNodeEditing";

/**
 * The rows of the issue's tree, drawn.
 *
 * It is the drawing alone: which rows there are is the fold's (`tree-fold.ts`), every level of
 * them at every width, and what the reader folded, pinned, focused and is editing in is
 * `IssueTree.tsx`'s, which hands each row what it is.
 */
export function TreeRows({
  artifacts,
  context,
  cycle,
  editing,
  focused,
  isClosed,
  onFocus,
  onPin,
  onToggle,
  pinned,
  points,
  report,
  rows,
  statementNumbers,
  tabStop,
  threads,
  trailUnderWords = false,
  unplaced,
  zoomRoot,
}: {
  /** Each artifact of the issue by its slug (`issue-artifacts.ts`). */
  artifacts: ReadonlyMap<string, Artifact>;
  /** The ids of the rows this preset draws only as the ancestor of a match. */
  context: ReadonlySet<string>;
  /** Which of the cycle key's three states the tree is in (`CYCLE_STATES`). */
  cycle: number;
  /** The row the reader is editing in and the document its editor belongs to. */
  editing: { readonly artifactId: string; readonly row: string } | undefined;
  /** The key of the row whose body and acts the focus opened: the row that holds the focus, or
   *  the one a press on another control of the page took it from, which keeps them drawn until
   *  that press has ended (`IssueTree.tsx`'s `useReleaseFocus`). */
  focused: string | undefined;
  isClosed: boolean;
  onFocus: (row: string, node: TreeNode) => void;
  onPin: (row: string) => void;
  onToggle: (node: TreeNode, expanded: boolean | undefined) => void;
  /** The keys of the rows whose bodies the reader pinned open. */
  pinned: ReadonlySet<string>;
  /** Each row that carries the conversation's current point, by its key (`current-point.ts`'s
   *  `pointMarks`, R12): a row it holds no key of is not marked. */
  points: ReadonlyMap<string, PointMark>;
  /** What a key reported when it had nowhere to go, and the key of the row it was pressed on,
   *  which draws it (`NodeRow`'s `report`). */
  report?: { readonly line: string; readonly row: string | undefined };
  rows: readonly DrawnRow[];
  /** Each statement of the issue by its address, with its number in the whole tree, by which a
   *  row's line of other parents names it (`NodeRow`'s `statementNumbers`). */
  statementNumbers?: ReadonlyMap<string, number>;
  /** The key of the row that is the tree's one tab stop. */
  tabStop: string | undefined;
  /** Each thread's newest write by the node that draws it (`threadMarks`). */
  threads: ReadonlyMap<string, ThreadMark>;
  /** Whether each row draws its trail as one line of its own under its words (`NodeRow`'s
   *  `trailUnderWords`): Plan's Steps. */
  trailUnderWords?: boolean;
  /** The key of the row that, focused, does not place itself on screen (`NodeRow`'s
   *  `placesItself`): the outline's first row the page opens on and the row a zoom leaves the
   *  reader on, each until the reader acts, and the row the reader is editing in, which the
   *  editor's caret places as the reader writes. */
  unplaced: string | undefined;
  /** The id of the node the tree is zoomed to, whose row is drawn open by definition, so it
   *  draws no fold control, whose press drew nothing. Absent where the tree is drawn from the
   *  issue, which is no row, and for a view that zooms nothing. */
  zoomRoot?: string;
}): ReactNode {
  // Each row's author by the page's one rule for naming one (`AgentText.author`), read once for
  // every row rather than once a row: a name and a shape for every node, the page's own words
  // where the model holds no author.
  const agentText = useAgentText();
  // The reader, whose own words carry the ink rule and whose name is drawn in the ink.
  const reader = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data?.login;
  // What each document's room last admitted the page to, read once for every row: a row of a
  // document its room admitted read-only takes no typing (`nodeEditable`).
  const admissions = useDocumentAdmissions();
  // How many of the reader's own rows stand on the path down to the row at each level, the last
  // row drawn at that level's own included: the rows are in reading order, so the last row drawn
  // a level up is a row's parent (`NodeRow`'s `ownAbove`).
  const ownThrough: number[] = [];
  return (
    <>
      {rows.map((row) => {
        const key = rowKeyOf(row);
        const place = documentOfNode(row.node.id, artifacts);
        const mark = threads.get(row.node.id);
        const current = points.get(key);
        const ownAbove = ownThrough[row.level - 1] ?? 0;
        const readerWrote = isReader(row.node.author, reader);
        ownThrough[row.level] = ownAbove + (isOwnTurn(readerWrote, row.node) ? 1 : 0);
        return (
          <NodeRow
            {...(row.node.answer === undefined
              ? {}
              : { answerer: agentText.author(row.node.answer.by) })}
            author={{
              kind: authorKind(row.node.author),
              name: agentText.author(row.node.author),
              reader: readerWrote,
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
            key={key}
            level={row.level}
            node={row.node}
            onFocus={() => onFocus(key, row.node)}
            onPin={() => onPin(key)}
            onToggle={() => onToggle(row.node, row.expanded)}
            ownAbove={ownAbove}
            ownAnswer={isReader(row.node.answer?.by, reader)}
            pinned={pinned.has(key)}
            placesItself={unplaced !== key}
            {...(report?.row === key ? { report: report.line } : {})}
            rowKey={key}
            {...(statementNumbers === undefined ? {} : { statementNumbers })}
            tabStop={tabStop === key}
            {...(mark === undefined ? {} : { threadRead: mark })}
            trailUnderWords={trailUnderWords}
          />
        );
      })}
    </>
  );
}

/**
 * How much of the whole tree the cycle key draws, in the three states it steps through: its
 * rows as the fold left them, those rows with every body down to the second level open, and
 * everything - every branch unfolded and every body open, but for a branch the reader folds
 * while it is drawn, which is drawn folded at once. The key leaves the reader's own folds and
 * pins as they are, so the cycle comes back to the tree they had, with any fold made in the last
 * state among them.
 */
export const CYCLE_STATES = 3;

/** The state that unfolds every branch, which is the last of the three. */
export const EVERYTHING = CYCLE_STATES - 1;

/** How deep the second state of the cycle opens the bodies. */
const BODIES_TO_LEVEL = 2;

/** Whether the cycle draws the body of a row at `level`, whatever the focus and the pins say. */
function drawsBody(cycle: number, level: number): boolean {
  return cycle === EVERYTHING || (cycle === 1 && level <= BODIES_TO_LEVEL);
}
