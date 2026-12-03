import { useQuery } from "@tanstack/react-query";
import { type CSSProperties, memo, type ReactNode } from "react";

import { whoAmIQuery } from "../../api/queries";
import type { Artifact } from "../../api/types";
import { pageLineBorder } from "../../theme/shell-classes";
import { useAgentText } from "../refs/AgentName";
import { EVENT_FRESH } from "../refs/reference-target";
import type { PointMark } from "./current-point";
import { useDocumentAdmissions } from "./document-admission";
import { documentOfNode } from "./issue-artifacts";
import type { TreeNode } from "./issue-tree";
import { isOwnTurn, NodeRow } from "./NodeRow";
import type { ThreadMark } from "./outline-thread-read";
import { type AuthorKind, authorKind, isReader } from "./page-words";
import type { DrawnRow } from "./tree-fold";
import { rowKeyOf } from "./tree-keys";
import { nodeEditable } from "./useNodeEditing";

/**
 * The rows of the issue's tree, drawn.
 *
 * It is the drawing alone: which rows there are is the fold's (`tree-fold.ts`), every level of
 * them at every width, which of them are drawn yet is `useRowChunks.ts`'s - `rows` is the rows
 * drawn so far, a prefix of the tree's - and what the reader folded, pinned, focused and is
 * editing in is `IssueTree.tsx`'s, which hands each row what it is. The rows of each first-level
 * row and everything under it stand in a box of their own, the group (`GROUP_BOX`).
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
  const groups: RowGroup[] = [];
  for (const row of rows) {
    const key = rowKeyOf(row);
    const place = documentOfNode(row.node.id, artifacts);
    const mark = threads.get(row.node.id);
    const current = points.get(key);
    const ownAbove = ownThrough[row.level - 1] ?? 0;
    const readerWrote = isReader(row.node.author, reader);
    ownThrough[row.level] = ownAbove + (isOwnTurn(readerWrote, row.node) ? 1 : 0);
    // The row's own props, every one a value or an object that stays the same while the row
    // stays as it is, so a render of the tree draws again only the rows these changed for
    // (`TreeRow`): the rows a chunk adds, or the two a move of the focus changes.
    const item = (
      <TreeRow
        {...(row.node.answer === undefined
          ? {}
          : { answerer: agentText.author(row.node.answer.by) })}
        authorKind={authorKind(row.node.author)}
        authorName={agentText.author(row.node.author)}
        authorReader={readerWrote}
        body={
          focused === key || pinned.has(key) || editing?.row === key || drawsBody(cycle, row.level)
        }
        context={context.has(row.node.id)}
        {...(current === undefined ? {} : { current })}
        {...(place === undefined ? {} : { document: place.artifact })}
        editable={nodeEditable(place, isClosed, admissions)}
        {...(editing?.row === key ? { editing: editing.artifactId } : {})}
        {...(row.expanded === undefined ? {} : { expanded: row.expanded })}
        focused={focused === key}
        foldable={!(row.level === 1 && row.node.id === zoomRoot)}
        {...(row.folded === undefined ? {} : { folded: row.folded })}
        isClosed={isClosed}
        key={key}
        level={row.level}
        node={row.node}
        onFocus={onFocus}
        onPin={onPin}
        onToggle={onToggle}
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
    // The group is the first-level node the row is, or sits under, which is the second node of
    // its path from the issue (`trail` is seeded with the path down to a zoom, `rowKeyOf`), so a
    // row stays in the one box through a zoom in either direction, and the element a focus is in
    // is not drawn anew.
    const head = row.trail[1] ?? row.node.id;
    const group = groups.at(-1);
    const edited = editing?.row === key;
    if (group === undefined || group.key !== head) {
      groups.push({ edited, items: [item], key: head, rows: 1 });
    } else {
      group.items.push(item);
      group.rows += 1;
      group.edited ||= edited;
    }
  }
  return (
    <>
      {groups.map((group) => (
        <div
          className={`${GROUP_BOX} ${trailUnderWords ? STEP_APART : GROUP_APART}`}
          data-node-group=""
          {...(group.edited ? { [GROUP_EDITED_ATTRIBUTE]: "" } : {})}
          key={group.key}
          style={{ [GROUP_ROWS_PROPERTY]: group.rows } as CSSProperties}
        >
          {group.items}
        </div>
      ))}
    </>
  );
}

/** One first-level node's rows, as far as they are drawn (`TreeRows`). */
interface RowGroup {
  /** Whether the group holds the row the reader is editing in. */
  edited: boolean;
  readonly items: ReactNode[];
  /** The first-level node's id, which keys the group. */
  readonly key: string;
  /** How many rows the group holds as drawn. */
  rows: number;
}

/**
 * A first-level row and every row below it are one group, whose box takes `content-visibility:
 * auto` (`styles.css`'s `[data-node-group]`): a group off the screen skips its style, its layout
 * and its paint, and still holds every row in the document and in the accessibility tree, so
 * find in the page finds each word and a focus or a landing on a row brings its group back into
 * use. The rows stay the tree's rows (`role="treeitem"`, `aria-level`) with a box that has no
 * role between them and the tree.
 *
 * A group's paint is contained by that, so it is clipped at its padding box: the 4 px of padding
 * on every side, taken back by a margin of -4 px, keep the focused row's hairline, a fold
 * control's hit area by touch and the row's own guides whole, in the same place as before. The
 * custom property is the number of rows the group holds, from which its box is estimated while
 * it is skipped.
 *
 * The group that holds the row being edited is none of that (`GROUP_EDITED_ATTRIBUTE`): the editor
 * draws `position: fixed` elements in the row, its selection bar and an ask block's dialog, which
 * a box that holds its layout and its paint would make its own containing block and clip.
 */
const GROUP_BOX = "flex min-w-0 flex-col -mx-1 -mb-1 px-1 pb-1";

/** The room above a group, which a row of the first level had above it: 8 px, the tree's first
 *  none. The first group's own 4 px of padding are taken back as well. */
const GROUP_APART = "mt-1 pt-1 first:-mt-1";

/** A step's group under Plan's Steps (`trailUnderWords`, dispatch://INFRA-6968's design part
 *  5.5): 16 px from the group above with a line in the middle of them, 8 px on each side. Above
 *  the line the row above gives its own space under it, 4 px with a mouse and 8 px by touch, so
 *  the group adds 4 px with a mouse and none by touch; the tree's first group draws no line. */
const STEP_APART = `mt-1 border-t pt-2 any-pointer-coarse:mt-0 first:mt-0 first:border-t-0 first:pt-0 ${pageLineBorder}`;

/** The mark of the group that holds the row being edited, which `styles.css` draws in full. */
const GROUP_EDITED_ATTRIBUTE = "data-group-edited";

/** The custom property that holds the number of rows a group holds (`styles.css`). */
const GROUP_ROWS_PROPERTY = "--group-rows";

/** A row's props, each a value, or an object that stays the same while the row does: the row's
 *  author as its kind, its name and whether it is the reader, and the tree's own callbacks, which
 *  are the same from render to render. */
interface RowProps {
  readonly answerer?: string;
  readonly authorKind: AuthorKind;
  readonly authorName: string;
  readonly authorReader: boolean;
  readonly body: boolean;
  readonly context: boolean;
  readonly current?: PointMark;
  readonly document?: Artifact;
  readonly editable: boolean;
  readonly editing?: string;
  readonly expanded?: boolean;
  readonly focused: boolean;
  readonly foldable: boolean;
  readonly folded?: number;
  readonly isClosed: boolean;
  readonly level: number;
  readonly node: TreeNode;
  readonly onFocus: (row: string, node: TreeNode) => void;
  readonly onPin: (row: string) => void;
  readonly onToggle: (node: TreeNode, expanded: boolean | undefined) => void;
  readonly ownAbove: number;
  readonly ownAnswer: boolean;
  readonly pinned: boolean;
  readonly placesItself: boolean;
  readonly report?: string;
  readonly rowKey: string;
  readonly statementNumbers?: ReadonlyMap<string, number>;
  readonly tabStop: boolean;
  readonly threadRead?: ThreadMark;
  readonly trailUnderWords: boolean;
}

/**
 * One row of the tree, drawn again only when one of its props changes. The tree draws every row
 * in each of its renders, and each render of a long outline drew every row again - 254 to 434 ms
 * for the 1,162 rows of one conversation - for the one change of the focus, the report or the
 * editing that touched two of them; and a chunk of rows drawn after the first (`useRowChunks`)
 * would have drawn every row before it again as well. The callbacks are the tree's own, kept
 * the same from render to render, and each row calls them with its own key and node.
 */
const TreeRow = memo(function TreeRow({
  authorKind: kind,
  authorName,
  authorReader,
  onFocus,
  onPin,
  onToggle,
  ...row
}: RowProps): ReactNode {
  return (
    <NodeRow
      {...row}
      author={{ kind, name: authorName, reader: authorReader }}
      onFocus={() => onFocus(row.rowKey, row.node)}
      onPin={() => onPin(row.rowKey)}
      onToggle={() => onToggle(row.node, row.expanded)}
    />
  );
});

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
