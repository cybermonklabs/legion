import { replaceEqualDeep } from "@tanstack/react-query";
import {
  type CSSProperties,
  Fragment,
  type ReactNode,
  type RefObject,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";

import type { Artifact } from "../../api/types";
import { useCopyFeedback } from "../../hooks/useCopyFeedback";
import {
  pageControlGap,
  pageControlHeight,
  pageControlHitArea,
  pageFailedText,
  pageFocusedRow,
  pageGuideLineBg,
  pageKindBullet,
  pageKindTag,
  pageOwnWordsRule,
  pagePathRing,
  pagePointRing,
  pageRowAct,
  pageRowActs,
  pageRowOption,
  pageStateText,
  pageWordsText,
} from "../../theme/classes";
import {
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
} from "../../theme/shell-classes";
import { useAgentText } from "../refs/AgentName";
import { MarkdownBody } from "../refs/MarkdownBody";
import { EditedMark } from "../refs/PostMarks";
import { usePlainHeadline } from "../refs/plain-text";
import { citedPostName, citesPost } from "../refs/post-citation";
import { deletedLineText, postDeletion } from "../refs/post-marks";
import { ReferenceHostIs } from "../refs/reference-host";
import { namesBlockByLine, useKnownReferences } from "../refs/reference-names";
import { parseNodeReference, referenceHref } from "../refs/routes";
import { DIALOG_RETURN_ATTRIBUTE } from "../shell/useDialog";
import { agentRoleWord } from "./agent-role";
import { type Clamp, clampRedrawn, sameClamp, watchClamp } from "./clamp-measurer";
import type { PointMark } from "./current-point";
import { DecisionActions } from "./DecisionActions";
import { useDocumentStage } from "./document-stage";
import { chipName } from "./first-line";
import { ChildIssueFacts, ChildIssueTag } from "./IssueChildren";
import { FoldMark } from "./IssueContents";
import { bringOnScreen, CLEARANCE, FOOT_HEIGHT_PROPERTY } from "./identity-block";
import { isStatement, type NodeAnswer, type NodeChip, type TreeNode } from "./issue-tree";
import { DETAILS_ATTRIBUTE } from "./margin-slot";
import { NodeFacts } from "./NodeFacts";
import { NodeGlyph } from "./NodeGlyph";
import { EDITOR_BOX_ATTRIBUTE } from "./node-caret";
import { DeletedLine, FirstLine, NodeParentLine } from "./node-line";
import { chipWords, documentWord } from "./node-row-chip";
import { shortDay } from "./node-time";
import { type ThreadMark, ThreadReadMark } from "./outline-thread-read";
import { type OutlineWriter, replyItemOf, takesAnswer, useOutlineWriter } from "./outline-writer";
import { authorText, freeze, pageChrome } from "./page-structure";
import {
  ANSWER_LINES,
  type AuthorKind,
  BLOCK_TYPE_NAMES,
  CONTROL_LABELS,
  CURRENT_POINT,
  GAP_LINES,
  GAP_WORDS,
  GLYPH_TOKENS,
  NODE_TYPE_NAMES,
  type NodeType,
  nodeStateWord,
  PLAN_WORDS,
} from "./page-words";
import { RowText, useOutOfTabOrder } from "./RowText";
import { abortOnReaderAct } from "./reader-acts";
import { titleReading } from "./statement-rules";
import { indentOf } from "./tree-fold";

/**
 * One row of the issue's outline, and the body it opens on focus (R1, R6, R9, R34, and the
 * architect's rulings 1, 4, 5 and 6).
 *
 * A row reads from the left as the prototype's `.card` does: its bullet in its kind's colour,
 * which is also its fold control where it holds nodes, then its words, and at their end the
 * chips that name what the node points at. At the right end of its first line stand the node's
 * kind as one tag where it has a typed kind, then its author and its time in grey, all on one
 * line in a column as wide as that line needs, and under them, on a smaller line, its state
 * where the model holds one (ruling 5). The words of every node start at one left edge, so
 * nothing stands between a bullet and its words; the reader's own words carry an ink rule and
 * its indent, which is the outline's second left edge and its last (R34). At 760 px and below
 * the tag, the author, the time and the state are one small line under the words (ruling 4). A
 * node the model holds no author for draws none on its row, and an agent is named by its role's
 * word: the body says "Author unknown", and gives an agent's whole title (rulings 5 and 6).
 *
 * A drawn row draws its node's words whole, with no limit of lines (ruling 1). A folded branch
 * is the one place a row draws a single line (R1): its first line, cut at a word by
 * `firstLineOf`, and how many nodes it holds; its focus draws its words whole and keeps the
 * count after them.
 *
 * The body is drawn for the focused row, for a row pinned open, and while the cycle key opens
 * every body: it adds what the row does not carry - an option's own words, who made it where the
 * row does not say, the facts, what the coverage read counts, the gaps in full, Keep and Change -
 * and the control that keeps it open (R6). The focus opens it, never the pointer, and no element
 * of the row carries a `title`.
 *
 * The row is a `treeitem` of the tree's one tab stop: the focused row is the only row that takes
 * the focus, and nothing inside a row takes any, so Tab from outside enters the tree once and
 * Tab from the row leaves it again (R9). What a reader does inside a row they do with a key: the
 * fold and the pin have the arrow keys and `o`, and Keep, Change and a chip's link have keys of
 * their own (`useTreeKeymap.ts`).
 *
 * A view that no tree's keys reach - the conversation's rows until part I's outline replaces
 * them, part V's Verification view and part J's Spec view - passes `tabStops`, and every control
 * the row draws keeps its place in the tab order instead, so a reader on the keyboard alone Tabs
 * to each (R9).
 */
export function NodeRow({
  answerer,
  author,
  body,
  context,
  current,
  document,
  editable = false,
  editing,
  expanded,
  focused,
  foldable = true,
  folded,
  isClosed,
  level,
  node,
  onFocus,
  onPin,
  onToggle,
  ownAbove = 0,
  ownAnswer,
  pinned,
  placesItself,
  report,
  rowKey,
  statementNumbers,
  tabStop,
  tabStops = false,
  threadRead,
  trailUnderWords = false,
}: {
  /** The name of the person whose answer this ask carries (`AgentText.author`), where it
   *  carries one. */
  answerer?: string;
  /** Who made the node: the name the page draws an author with (`AgentText.author`), never an
   *  id (R9, R22), the kind of author, which picks its shape, and whether it is the reader, whose
   *  name is drawn in the ink and whose words carry the ink rule (R34). */
  author: { readonly kind: AuthorKind; readonly name: string; readonly reader: boolean };
  /** Whether this row draws its body: it has the focus, the reader pinned it open, or the cycle
   *  key opens every body. */
  body: boolean;
  /** Whether the view draws this row only as the ancestor of a match: the row is faint and
   *  marked, and the arrow keys reach it as they reach any other row (R2). */
  context: boolean;
  /** Whether this row carries the conversation's current point: `here` on the point's own row,
   *  `path` on a row above it on its path while its own row is folded away (R12); undefined on
   *  every other row. */
  current?: PointMark;
  /** The document this row's node is a block of, which its body writes against: a decision's
   *  Keep and Change are writes on the decisions document (R7). Undefined for a node that is
   *  no block of a document of this issue. */
  document?: Artifact;
  /** Whether the row carries `data-editable`, for a view that lets the reader edit its words in
   *  place and draws such a row its own way: part I's outline passes it, and its styles draw the
   *  cue that the row takes typing (decision 323); nothing in part G reads it. False unless the
   *  view passes it. */
  editable?: boolean;
  /** The document this row's own text lives in, while the reader is editing it here: its
   *  editor is drawn in place of the row's words and the caret is in this node's block. */
  editing?: string;
  /** `true` when its children are drawn, `false` when it holds children and they are not, and
   *  undefined for a node that holds none. */
  expanded?: boolean;
  focused: boolean;
  /** Whether the row draws its fold control where it holds children. The row a tree is zoomed
   *  to, drawn open by definition, draws none, and keeps its `aria-expanded`. True unless the
   *  view passes it. */
  foldable?: boolean;
  /** How many nodes it holds while it is folded. */
  folded?: number;
  /** Whether the issue is closed, which the writes a body offers are refused on. */
  isClosed: boolean;
  /** How deep the row sits, the tree's first row at 1 (`aria-level`). */
  level: number;
  node: TreeNode;
  onFocus: () => void;
  onPin: () => void;
  onToggle: () => void;
  /** How many rows on the path down to this one draw the reader's own words, each on R34's
   *  second left edge (`pageOwnWordsRule`'s 10 px): the row stands that much further right, so
   *  its words start one indent right of its parent's words, as every child's do (dispatch://
   *  INFRA-6968's design part 5.1). None unless the tree passes it. */
  ownAbove?: number;
  /** Whether the answer this ask carries is the reader's own, which carries the ink rule. */
  ownAnswer: boolean;
  pinned: boolean;
  /** Whether the row brings itself on screen while it has the focus (`useRowOnScreen`), which
   *  every row does but three of the outline's: its first row as the page opens on it with no
   *  question waiting on the reader, and the row a zoom leaves the reader on under the crumb line
   *  it draws, each of which stays where it stands until the reader acts, and the row the reader
   *  is editing, which the editor's own caret keeps in view while it grows as the reader writes.
   *  All three are `IssueTree.tsx`'s to set. */
  placesItself?: boolean;
  /** What a key pressed on this row answers, where it answers in words (`ANSWER_LINES`): drawn at
   *  the row, last, until the next key, a focus move or leaving the tree clears it (R22). */
  report?: string;
  /** What tells this row from every other, including another placement of the same node
   *  (`rowKeyOf`): the row the caret was taken from is found by it (`useNodeEditing.ts`). */
  rowKey: string;
  /** Each statement of the issue by its address, with its number in the whole tree
   *  (`spec-index.ts`'s `statementNumbers`): the row's line of other parents names a statement
   *  by its number, as Spec draws it. Without it each is named as a chip. */
  statementNumbers?: ReadonlyMap<string, number>;
  /** Whether this row is the tree's one tab stop: the focused row, or the tree's first row
   *  before the reader has touched it. */
  tabStop: boolean;
  /** Whether every control the row draws keeps its place in the tab order: false in a tree whose
   *  keys reach them (`useTreeKeymap.ts`), true in a view that no tree's keys reach (R9). */
  tabStops?: boolean;
  /** The thread whose newest write this row draws, which a dwell on the row marks read in the
   *  reader's Inbox (`outline-thread-read.tsx`). */
  threadRead?: ThreadMark;
  /** Whether the row draws its trail as one line of its own under its words, rather than at
   *  their end: its size, the parent the view draws as no row, its other parents, what it points
   *  at and its gaps, one line of links that wraps, and a row of the first level stands 16 px
   *  from the row above it with a line between them (Plan's Steps, dispatch://INFRA-6968's
   *  design part 5.5). A plan task's size is "No estimate", since the model holds none. False
   *  unless the tree passes it. */
  trailUnderWords?: boolean;
}): ReactNode {
  const row = useRef<HTMLDivElement | null>(null);
  const stage = useDocumentStage(editing);
  // Where the reader writes: a row's Reply and an open question's Answer set it (R16).
  const writer = useOutlineWriter();
  // A comment or a message its author deleted keeps its row, and draws the deleted line where
  // its words stood (INFRA-1523, R3).
  const deleted = postDeletion({ deleted_at: node.deletedAt, deleted_by: node.deletedBy });
  const own = isOwnTurn(author.reader, node);
  const tone = context ? "context" : toneOf(node, author.kind);
  // A folded branch draws one line and its count (R1); its focus draws its words whole.
  const collapsed = expanded === false;
  const oneLine = collapsed && !body;

  const press = useRowOnScreen(row, focused, BELOW_WHAT_STAYS, placesItself);

  const depth = indentOf(level);
  // How many nodes a folded branch holds: a quiet button at the end of its one line, and after
  // its words once its focus or its pin draws them whole, which opens the row (design part 5.1):
  // "3 rows inside". It is the page's control, 28 px tall with a mouse and 36 px by touch with
  // its 44 px hit area, and gives back above and below what it is taller than the words' 24 px
  // line, so the line does not grow.
  const count =
    folded === undefined ? null : (
      <button
        className={`-my-0.5 inline-flex items-center font-medium whitespace-nowrap underline decoration-page-hair underline-offset-[3px] any-pointer-coarse:-my-1.5 ${pageControlHeight} ${pageControlHitArea} ${pageQuietText}`}
        data-node-count=""
        onClick={onToggle}
        onMouseDown={(event) => event.preventDefault()}
        tabIndex={tabStops ? undefined : -1}
        type="button"
        {...pageChrome}
      >
        {/* One run of text: the control is a flex box, which would lay the count's own span
            and the words after it out as two boxes side by side. */}
        <span>
          <span {...authorText}>{folded.toLocaleString()}</span>{" "}
          {folded === 1 ? CONTROL_LABELS.folded_row : CONTROL_LABELS.folded_rows}
        </span>
      </button>
    );
  const edges = node.alsoUnder.length > 0 || node.chips.length > 0 || node.gaps.length > 0;
  // The node's ties, its gap words and a focused branch's count, at the end of its words, on
  // their line, as the prototype's `.trail` stands inside its `.body` (ruling 5). Where the words
  // are being edited, they stand under them instead, so the editor never hides one. By touch a
  // line of them that wraps stands 20 px under the one above it, so the 36 px chips of two lines
  // stand 8 px apart and their 44 px hit areas meet and do not overlap (design part 4).
  const trail =
    !edges && count === null ? null : (
      <span
        className={`${trailUnderWords ? "" : "ml-1.5 "}inline-flex max-w-full flex-wrap items-baseline gap-x-2 align-baseline text-xs leading-6 any-pointer-coarse:gap-y-5 ${pageQuietText}`}
        data-node-trail=""
      >
        {count}
        {edges ? (
          <NodeEdges node={node} statementNumbers={statementNumbers} tabStops={tabStops} />
        ) : null}
      </span>
    );
  const trailInWords = editing === undefined && !trailUnderWords;
  // Under Plan's Steps a task's size opens its line, which the model holds none of.
  const sized = trailUnderWords && node.type === "plan_task";
  return (
    <div
      // The conversation's current point (R12), named by the screen reader's own words for the
      // current location. It is no control: it takes no focus and answers no press.
      aria-current={current === "here" ? CURRENT_POINT : undefined}
      aria-expanded={expanded}
      aria-level={level}
      // The row's indent (design part 5.1): 16 px a level in an outline column under 480 px and
      // 24 px from 480 px (`--row-step`, read off the tree's own width, `IssueTree.tsx`'s
      // container), six levels at most (`indentOf`), and the 10 px of R34's second left edge for
      // each of the reader's own rows above it (`ownAbove`). Under each row 4 px with a mouse, so
      // its last line stands 8 px above the next row's first; and by touch 8 px under its box,
      // whose first line its card centres in 36 px (below), so two rows' 36 px fold controls
      // stand 8 px apart and their 44 px hit areas meet and do not overlap (design part 4). A
      // row of the first level stands 8 px further down, but the tree's first, and under Plan's
      // Steps 16 px from the row above with a line between (`STEP_APART`).
      className={`relative min-w-0 pb-1 pl-[calc(var(--row-depth)*var(--row-step)+var(--own-above)*10px)] outline-none [--row-step:16px] any-pointer-coarse:pb-2 @min-[480px]:[--row-step:24px] ${level === 1 ? (trailUnderWords ? STEP_APART : "mt-2 first:mt-0") : ""}`}
      data-current-point={current}
      data-editable={editable ? "" : undefined}
      data-folded-count={folded}
      data-node-context={context ? "" : undefined}
      data-node-id={node.id}
      data-node-row=""
      data-node-state={node.state}
      data-node-type={node.type}
      data-row-key={rowKey}
      onFocus={onFocus}
      onPointerDown={press}
      ref={row}
      role="treeitem"
      style={{ "--own-above": ownAbove, "--row-depth": depth } as CSSProperties}
      tabIndex={tabStop ? 0 : -1}
      // A dialog opened from one of the row's acts, which go as the row loses the focus to it,
      // gives the focus back to the row as it closes (decision 396).
      {...{ [DIALOG_RETURN_ATTRIBUTE]: "" }}
    >
      {/* One faint guide per level above the row, each at the middle of that level's bullet,
          one indent apart (`--row-step`), 9 px into a level of an 18 px bullet column, 8 px into
          one of 16 px on a phone, and by touch 18 px in, the middle of the bullet's 36 px
          column. The rows stand one under another, the space under each inside it, so a
          level's guides join into one line down its whole branch. */}
      {Array.from({ length: depth }, (_unused, guide) => (
        <span
          aria-hidden="true"
          className={`absolute inset-y-0 w-px left-[calc(var(--guide)*var(--row-step)+9px)] max-[761px]:left-[calc(var(--guide)*var(--row-step)+8px)] any-pointer-coarse:left-[calc(var(--guide)*var(--row-step)+18px)] max-[761px]:any-pointer-coarse:left-[calc(var(--guide)*var(--row-step)+18px)] ${pageGuideLineBg}`}
          // biome-ignore lint/suspicious/noArrayIndexKey: a guide is its level and nothing else.
          key={guide}
          style={{ "--guide": guide } as CSSProperties}
        />
      ))}
      {/* By touch the card takes 6 px above and below its first line, so a row of one line is
          36 px tall, its fold control's box (`NODE_ROW_LAYOUT.foldControl`). */}
      <div
        className={`${NODE_ROW_LAYOUT.box} any-pointer-coarse:py-1.5 ${focused ? pageFocusedRow : ""}`}
        data-node-card=""
      >
        <Bullet
          current={current}
          expanded={expanded}
          foldable={foldable}
          onToggle={onToggle}
          tabStops={tabStops}
          tone={tone}
        />
        <div
          className={`${NODE_ROW_LAYOUT.content} ${own ? pageOwnWordsRule : ""}`}
          data-node-content=""
          data-node-own={own ? "" : undefined}
        >
          {oneLine ? (
            <p
              className={`text-[15px] leading-6 break-words ${context ? pageQuietText : pageWordsText}`}
            >
              {deleted === null ? (
                <FirstLine node={node} />
              ) : (
                <span data-node-first-line="" {...authorText}>
                  <DeletedLine deleted={deleted} />
                </span>
              )}
              {count === null ? null : (
                <span className={`ml-1.5 text-xs ${pageQuietText}`}>{count}</span>
              )}
            </p>
          ) : (
            <div
              className={`relative text-[15px] leading-6 ${
                context ? pageQuietText : own ? pageInkText : pageWordsText
              }`}
              data-node-words=""
            >
              {editing !== undefined ? (
                <div className="flex min-w-0 flex-col" ref={stage} {...authorText} />
              ) : deleted !== null ? (
                <p className="break-words" {...authorText}>
                  <DeletedLine deleted={deleted} />
                </p>
              ) : node.child === undefined ? (
                <RowText
                  focused={focused}
                  markdown={node.text}
                  source={node.source}
                  tabStops={tabStops}
                  tree={node.tree}
                />
              ) : (
                // A child issue's row is one line, as the prototype's `.kr` draws it: its title,
                // then how it stands, what blocks it and who holds it, small and grey (ruling 5).
                <p className="break-words">
                  {/* A title holds no markup: the reading list's `node-row-child-title`. */}
                  <span {...authorText}>{node.text}</span>
                  <ChildIssueFacts child={node.child} tabStops={tabStops} />
                </p>
              )}
              {trailInWords ? trail : null}
            </div>
          )}
          {trailUnderWords ? (
            sized || node.parentLine !== undefined || (!oneLine && trail !== null) ? (
              <div
                className={`mt-1 flex min-w-0 flex-wrap items-baseline gap-x-2 text-xs leading-6 any-pointer-coarse:gap-y-5 ${pageQuietText}`}
                data-node-trail-line=""
              >
                {sized ? (
                  <span data-node-size="" {...pageChrome}>
                    {PLAN_WORDS.no_estimate}
                  </span>
                ) : null}
                {node.parentLine === undefined ? null : (
                  <NodeParentLine line={node.parentLine} tabStops={tabStops} />
                )}
                {oneLine ? null : trail}
              </div>
            ) : null
          ) : oneLine || trailInWords || trail === null ? null : (
            <p className="flex min-w-0 flex-wrap items-baseline">{trail}</p>
          )}
          {node.options === undefined || oneLine ? null : (
            <NodeOptions body={body} node={node} tabStops={tabStops} writer={writer} />
          )}
          {node.answer === undefined || oneLine ? null : (
            <AskAnswer
              answerer={answerer ?? ""}
              focused={focused}
              node={node}
              own={ownAnswer}
              tabStops={tabStops}
            />
          )}
          {/* Under a filter, the node's parent where the filter draws it as no row: one line,
              its kind's word and its first line (R2, R1's first-line rule), in the trail's own
              line where the row draws one. */}
          {node.parentLine === undefined || trailUnderWords ? null : (
            <NodeParentLine line={node.parentLine} tabStops={tabStops} />
          )}
          {body ? (
            <NodeBody
              author={author}
              document={document}
              isClosed={isClosed}
              node={node}
              onPin={onPin}
              pinned={pinned}
              tabStops={tabStops}
            />
          ) : null}
          {focused ? (
            <RowActs node={node} ownAnswer={ownAnswer} tabStops={tabStops} writer={writer} />
          ) : null}
          {report === undefined ? null : (
            <p
              className={`text-xs leading-5 ${pageMutedText}`}
              data-row-report=""
              role="status"
              {...pageChrome}
            >
              {report}
            </p>
          )}
        </div>
        <RowMargin author={author} context={context} node={node} tabStops={tabStops} tone={tone} />
        {threadRead === undefined || oneLine ? null : <ThreadReadMark mark={threadRead} />}
      </div>
    </div>
  );
}

/** A step's row under Plan's Steps (`trailUnderWords`, dispatch://INFRA-6968's design part 5.5):
 *  16 px from the row above with a line in the middle of them, 8 px on each side. Above the line
 *  the row above gives its own space under it, 4 px with a mouse and 8 px by touch, so the row
 *  adds 4 px with a mouse and none by touch; the tree's first row draws no line. */
const STEP_APART = `mt-1 border-t pt-2 any-pointer-coarse:mt-0 first:mt-0 first:border-t-0 first:pt-0 ${pageLineBorder}`;

/** The bullet's box, as every row draws it, its dot centred in it, and itself centred in the
 *  bullet's column, so a box wider than the column stands over it evenly on each side. */
const BULLET_BOX =
  "col-start-1 row-start-1 flex items-center justify-center self-start justify-self-center";

/**
 * Where the parts of a row stand (the prototype's `.card`, `.bul`, `.nc` and `.mg`, and its
 * media query at 760 px), for every row that reads as the outline's: this one, and a filter's own
 * row, which c-row reads by the same marks.
 *
 * From 761 px up the row is three columns: the bullet's 18 px, the words, and the column of the
 * kind's tag, the author and the time, which is as wide as that one line needs and never more
 * than two fifths of the row; a state takes a second, smaller line under it (ruling 5). At 760 px
 * and below the bullet's column is 16 px and the tag, the author, the time and the state stand on
 * one small line under the words, the tag first (ruling 4, the 390 px pictures). By touch the
 * bullet's column is 36 px at every width, the box of the fold control it holds (design part 4).
 *
 * A phone class is `max-[761px]:`, not `max-[760px]:`: Tailwind writes an arbitrary `max-[N]`
 * as `(width < N)`, so only 761 draws 760 px itself as a phone, as the prototype's query and the
 * header's (`HEADER_SCROLLS_QUERY`, `(max-width: 760px)`) do. The row's indent and its guides
 * follow the same rule.
 */
export const NODE_ROW_LAYOUT = {
  /** The bullet's column: 18 px, and 16 px on a phone, its dot at the column's middle; 24 px
   *  tall, the height of the words' first line. */
  bullet: `${BULLET_BOX} h-6 w-[18px] max-[761px]:w-4`,
  /** The bullet of a node that holds others, which is its fold control (design part 4): a box
   *  of the page's control height, 28 px square with a mouse, over its column by 5 px on each
   *  side, which reaches no word, and 36 px square by touch, the whole column, with its 44 px
   *  hit area, which reaches 4 px into the row's left gutter and 4 px into the gap before the
   *  words, and none of them. Its dot stays at the column's middle, where the guide of the level
   *  under it hangs, and its box at the middle of the words' first line: the margins it takes
   *  above and below give back what it is taller than that line, so no row grows. */
  foldControl: `${BULLET_BOX} ${pageControlHeight} ${pageControlHitArea} -my-0.5 w-7 cursor-pointer any-pointer-coarse:-my-1.5 any-pointer-coarse:w-9`,
  /** The box the row's parts stand in (the prototype's `.card`). Below 768 px the words stand
   *  6 px past the bullet's column, as the prototype's do (the architect's ruling on this part's
   *  pull request). Not named `card`: `text-on-background.test.ts` reads that name as
   *  `shell-classes.ts`'s `card` ground, which a row is not drawn on. */
  box: "relative grid min-w-0 grid-cols-[18px_minmax(0,1fr)_fit-content(40%)] gap-x-2 rounded-md py-0.5 pr-1.5 max-[768px]:gap-x-1.5 max-[761px]:grid-cols-[16px_minmax(0,1fr)] max-[761px]:pr-1 any-pointer-coarse:grid-cols-[36px_minmax(0,1fr)_fit-content(40%)] max-[761px]:any-pointer-coarse:grid-cols-[36px_minmax(0,1fr)]",
  /** The words' column, and everything the row draws under them. */
  content: "col-start-2 row-start-1 min-w-0",
  /** The column of the tag, the author, the time and the state, and on a phone their line. */
  margin:
    "col-start-3 row-start-1 min-w-0 self-start text-right text-xs leading-6 max-[761px]:col-start-2 max-[761px]:row-start-2 max-[761px]:text-left max-[761px]:leading-4",
  /** Its first line: the tag, then the author and the time. */
  marginLine:
    "flex flex-wrap items-baseline justify-end gap-x-[7px] max-[761px]:mr-1.5 max-[761px]:inline-flex max-[761px]:justify-start max-[761px]:gap-x-1.5",
  /** Its second, smaller line: the state; on a phone, after the first on the same line. */
  marginState:
    "flex flex-wrap items-center justify-end gap-x-1.5 leading-4 font-semibold max-[761px]:inline-flex max-[761px]:justify-start",
} as const;

/**
 * Brings the focused row inside the viewport and clear of the sticky identity block after every
 * move, by the one rule the whole page places a target with (R9, `identity-block.ts`), then below
 * everything else that stays at the top of the screen above the rows (`belowWhatStays`); and
 * again whenever the row grows under it, until the reader's first act since it took the focus: a
 * body draws more once it is open - the editor a reader puts the caret in arrives on the row's
 * stage after the row has the focus (`document-stage.tsx`) - and the text would otherwise push
 * its foot off the screen. From the reader's first scroll, wheel, touch or key on
 * (`READER_ACTS`), the row grows where it stands: the page stays where the reader put it, and
 * does not move back to the row the page landed them on as another session's words change its
 * size (dispatch://INFRA-6968's design parts 3.3 and 5.1, survey C1). A move to another row is
 * placed again, as that row takes the focus.
 *
 * Except while a press inside the row is held. A press on an unfocused row focuses it on
 * mousedown, before the press ends, and a scroll then moves what the pointer went down on: the
 * press ends on something else and the control it was on never hears it. Measured at 1440 px on
 * the Decisions preset, a row whose top sat 24 px under the identity block scrolled 32 px
 * between mousedown and mouseup, and the reader's Keep was never sent. The reader pressed what
 * they could see, so there is nothing to bring on screen.
 *
 * Answers the row's own `onPointerDown`, which marks a press. Every row of the outline and of a
 * filter's body places itself by this one hook. `below` is how far below what stays a row that
 * lay under it is placed, `BELOW_WHAT_STAYS` unless a view places its rows by a step of its own,
 * as a view whose sticky heads stand taller than the outline's does.
 *
 * Not while `placesItself` is false: then a focused row is placed neither as it takes the focus
 * nor as it grows. The outline's first row the page opens on is one, and its body opens with the
 * focus, so a row taller than the screen would be put at its top under the band and the
 * page would open scrolled past its header. Read when the row is placed rather than as a
 * cause of placing it, so the row turning back to placing itself moves nothing at that moment.
 *
 * `afterPlacing` is a view's own placing step, run on the row each time the rule has placed it,
 * as it takes the focus and as it grows, and never while a press is held: a view whose own
 * sticky heads stand under the band places its rows below them by it (decision 373), with no
 * second observer or press tracking of its own.
 *
 * A control inside the row that takes the keyboard focus while the row holds it - a link or a
 * control `f` stops on, a block Tab stops on to scroll it, the field Change opens - is scrolled
 * clear of the row's held line of acts and of the box at the foot (`clearOfHeldActs`, R25), as
 * it takes the focus and again each time the row is placed, which puts the row's start back at
 * the band and the control back under the line. Never while a press is held, for the reason
 * above.
 */
export function useRowOnScreen(
  row: RefObject<HTMLElement | null>,
  focused: boolean,
  below: number = BELOW_WHAT_STAYS,
  placesItself = true,
  afterPlacing?: (element: HTMLElement) => void
): () => void {
  const pressed = useRef(false);
  const placing = useRef(placesItself);
  placing.current = placesItself;
  const step = useRef(afterPlacing);
  step.current = afterPlacing;
  const press = () => {
    pressed.current = true;
    const ended = new AbortController();
    const release = () => {
      pressed.current = false;
      ended.abort();
    };
    window.addEventListener("pointerup", release, { capture: true, signal: ended.signal });
    window.addEventListener("pointercancel", release, { capture: true, signal: ended.signal });
  };
  useLayoutEffect(() => {
    const element = row.current;
    if (!focused || element === null) return;
    const clear = () => {
      const control = document.activeElement;
      if (pressed.current || control === element || !(control instanceof HTMLElement)) return;
      if (element.contains(control)) clearOfHeldActs(element, control);
    };
    const place = () => {
      if (!placing.current) return;
      if (pressed.current) return;
      bringOnScreen(element);
      belowWhatStays(element, below);
      step.current?.(element);
      clear();
    };
    place();
    element.addEventListener("focusin", clear);
    const grown = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(place);
    grown?.observe(element);
    const acted = abortOnReaderAct(() => grown?.disconnect());
    return () => {
      element.removeEventListener("focusin", clear);
      grown?.disconnect();
      acted.abort();
    };
  }, [below, focused, row]);
  return press;
}

/** How far below what stays a row that lay under it is placed, as `bringOnScreen` places a
 *  target below the band: enough that it does not sit flush against it. */
const BELOW_WHAT_STAYS = 8;

/**
 * Scrolls `element`, which `bringOnScreen` has placed, down to `below` px below everything that
 * stays at the top of the screen above the rows where its top still lies under it: at 760 px and
 * below, a focused row there lay under the view row that stays. That height is the page's
 * `scroll-padding-top`, which `styles.css` keeps equal to it, so this reads the padding itself
 * and no height of its own. `bringOnScreen` clears the header's band alone, which at 760 px and
 * below, under a header that publishes no band, leaves the view row that stays over the row.
 * Where the page sets no padding (`auto`), there is nothing more to clear.
 *
 * A row in Details' drawer is brought into the drawer's own scroll box, which stands over the
 * page and nothing of the page's top covers, so it is left where `bringOnScreen` put it.
 */
function belowWhatStays(element: HTMLElement, below: number): void {
  if (element.closest(`aside[${DETAILS_ATTRIBUTE}]`) !== null) return;
  const stays = Number.parseFloat(getComputedStyle(document.documentElement).scrollPaddingTop);
  if (!Number.isFinite(stays)) return;
  const top = element.getBoundingClientRect().top;
  if (top < stays) window.scrollBy({ top: top - stays - below });
}

/**
 * Scrolls the page until `control`, which holds the keyboard focus inside the focused `row`,
 * stands clear of the row's line of acts while it is held above the box at the foot
 * (`STICKY_ROW_ACTS`), and of the box itself, so the focus is never hidden under either (R25,
 * WCAG 2.2's 2.4.11). A focused row taller than the room stands with its start at the band and
 * its end under the box, and the browser scrolls a focused control only until it is inside the
 * window, so it leaves one that the line or the box covers where it is.
 *
 * A control the row draws before the line must end above the place the line is held at: the
 * box's top less the line's own height. A row that fits the room draws each of them above that
 * place already, so nothing is scrolled there. A control drawn after the line - on a phone, one
 * in the line of the tag, the author and the time (`NODE_ROW_LAYOUT`) - stands under the line's
 * own place, so it must end above the box alone. A control that ends lower than its edge is
 * scrolled to `CLEARANCE` above it, as `bringOnScreen` leaves a target it scrolls, so it does
 * not sit flush against what covered it. The scroll never takes the control's start above what
 * stays at the top of the screen (the page's `scroll-padding-top`, as `belowWhatStays` reads
 * it), so a block taller than the room keeps its start in view.
 *
 * The page measures this itself and sets no `scroll-padding-bottom` for the browser's own focus
 * scroll to keep. CSS reads neither whether the line is held nor how tall it draws, which is
 * more than one line where its acts wrap. And the line's own controls and those of the box at
 * the foot stay inside such a padding, so each focus that entered one would scroll the page
 * while the control stayed where it is, as `styles.css` records of the band at the top.
 *
 * Left where they are: a control a pointer focused (`:focus-visible` is the browser's own
 * keyboard-versus-pointer verdict, as `RefPreview.tsx` reads it), since a scroll under a press
 * moves what the pointer went down on; the line's own controls, which stand in the line; a
 * control in the row's editor box, which the editor scrolls inside itself while the row holds
 * that box to the room (`node-caret.ts`'s `holdEditorAtBlock`); and a row in Details' drawer,
 * which the page's scroll does not move.
 */
function clearOfHeldActs(row: HTMLElement, control: HTMLElement): void {
  const acts = row.querySelector<HTMLElement>("[data-row-acts]");
  if (acts === null || acts.contains(control) || !control.matches(":focus-visible")) return;
  if (control.closest(`[${EDITOR_BOX_ATTRIBUTE}], aside[${DETAILS_ATTRIBUTE}]`) !== null) return;
  const published = getComputedStyle(document.documentElement);
  const px = (value: string) => {
    const length = Number.parseFloat(value);
    return Number.isFinite(length) ? length : 0;
  };
  const floor = window.innerHeight - px(published.getPropertyValue(FOOT_HEIGHT_PROPERTY));
  const before = (acts.compareDocumentPosition(control) & Node.DOCUMENT_POSITION_PRECEDING) !== 0;
  const ceiling = before ? floor - acts.getBoundingClientRect().height : floor;
  const box = control.getBoundingClientRect();
  if (box.bottom <= ceiling) return;
  const top = Math.min(box.bottom - ceiling + CLEARANCE, box.top - px(published.scrollPaddingTop));
  if (top > 0) window.scrollBy({ top });
}

/** The kinds of node the page draws no tag for: what somebody said, which is the conversation's
 *  own words rather than a kind it revealed (R34: "as one tag where the node has a typed
 *  kind"). Every other kind is a typed node, and its tag names it. */
export const UNTYPED: Readonly<Partial<Record<NodeType, true>>> = { comment: true, message: true };

/** Whether a row draws the reader's own words, on R34's second left edge with its ink rule
 *  (`pageOwnWordsRule`): a turn a person wrote who is the reader, `reader`. An ask, a block or a
 *  decision is not a turn, so its words are never the reader's here, whoever asked it. The rows
 *  under such a row stand as much further right (`NodeRow`'s `ownAbove`). */
export function isOwnTurn(reader: boolean, node: Pick<TreeNode, "type">): boolean {
  return reader && (node.type === "comment" || node.type === "message");
}

/** A node's colour, as `pageKindBullet` and `pageKindTag` name them, by what it is and, for a
 *  turn, by who wrote it: a person's words are the ink, an agent's the quiet grey. */
export type Tone = keyof typeof pageKindBullet;

function toneOf(node: Pick<TreeNode, "statement" | "type">, author: AuthorKind): Tone {
  switch (node.type) {
    case "ask":
      return "question";
    case "check":
    case "result":
      return "check";
    case "child_issue":
      return "child";
    case "comment":
    case "message":
      return author === "person" ? "person" : "agent";
    case "decision":
      return "decision";
    // A reading is an agent's reading of a person's answer, inside the ask or the decision it
    // reads, and always an agent's words: it takes an agent's quiet grey, never the colour of the
    // question or the decision it reads, so it never reads as the person's decision itself (R9).
    case "reading":
      return "agent";
    case "plan_role":
    case "plan_task":
      return "step";
    case "requirement":
      // Only the spec's own requirement is a statement (`isStatement`); one of any other
      // document is a block and nothing more, in a block's colour (decision 246).
      return isStatement(node) ? "statement" : "issue";
    case "callout":
    case "document":
    case "handoff":
    case "image":
    case "issue":
      return "issue";
  }
}

/** The colour a state is drawn in, beside its word and its shape (R6): what waits on the reader,
 *  and a decision the reader kept or asked to change, in the decisions' violet. */
function stateTone(node: TreeNode): keyof typeof pageStateText {
  if (node.waiting) return node.type === "decision" ? "decision" : "waiting";
  if (node.type === "decision" && (node.state === "kept" || node.state === "change_requested")) {
    return "decision";
  }
  if (node.type === "check" && node.state === "passed") return "passed";
  if (node.type === "check" && node.state === "failed") return "failed";
  return "quiet";
}

/**
 * The bullet: a 7 px dot in the node's colour in an 18 px column (the prototype's `.bul`), and,
 * where the node holds nodes, its fold control in the bullet's box instead: a chevron in the
 * node's colour that says whether the row is open, pointing down while it is and right while it
 * is folded (dispatch://INFRA-6968's design part 5.1, survey C3), named by what pressing it
 * does. Out of the tab order, as every control inside a row is (R9), unless `tabStops` holds. A
 * press leaves the focus where it is, as 'more', an option and the acts do: focusing the row
 * would open its body, and a folded row with its body open draws its words whole, not the one
 * line the fold is for (R1). The fold control's box is the page's control height, 28 px with a
 * mouse and 36 px by touch, with its 44 px hit area by touch (`NODE_ROW_LAYOUT.foldControl`).
 *
 * A row that carries the conversation's current point rings its dot or its chevron (R12,
 * `pointRing`): quietly on the point's own row, lighter on each row above it on its path while
 * its own row is folded away. The ring is drawn, never a control, and moves no focus.
 */
function Bullet({
  current,
  expanded,
  foldable,
  onToggle,
  tabStops,
  tone,
}: {
  current?: PointMark;
  expanded?: boolean;
  foldable: boolean;
  onToggle: () => void;
  tabStops: boolean;
  tone: Tone;
}): ReactNode {
  const ring = pointRing(current);
  if (!foldable || expanded === undefined) {
    return (
      <span className={NODE_ROW_LAYOUT.bullet} data-node-bullet="">
        <i
          aria-hidden="true"
          className={`block size-[7px] rounded-full ${pageKindBullet[tone]} ${ring}`}
        />
      </span>
    );
  }
  return (
    <button
      aria-expanded={expanded}
      aria-label={expanded ? CONTROL_LABELS.fold : CONTROL_LABELS.unfold}
      className={NODE_ROW_LAYOUT.foldControl}
      data-node-bullet=""
      onClick={onToggle}
      onMouseDown={(event) => event.preventDefault()}
      tabIndex={tabStops ? undefined : -1}
      type="button"
    >
      <i aria-hidden="true" className={`inline-flex rounded-full ${pageKindTag[tone]} ${ring}`}>
        <FoldMark open={expanded} />
      </i>
    </button>
  );
}

/** The ring on the bullet's dot or chevron of a row that carries the conversation's current
 *  point (R12): the quiet ring on the point's own row and the lighter one on a row above it on
 *  its path; nothing on every other row. */
function pointRing(current: PointMark | undefined): string {
  if (current === "here") return pagePointRing;
  if (current === "path") return pagePathRing;
  return "";
}

/** What a row's edited mark draws its element with (`EditedMark`): `data-node-edited`, and the
 *  page's chrome, since ` · edited` is the page's own word. The outline's row draws it in its
 *  margin (`RowMargin`), and the Verification view's row of a node an address named after its
 *  kind (`VerificationFilterBody.tsx`'s `OtherRow`). */
export const NODE_EDITED_MARKS: Readonly<Record<string, string>> = freeze({
  "data-node-edited": "",
  ...pageChrome,
});

/**
 * What stands at the right end of the row's first line (R9, R34, the prototype's `.mg`): the
 * node's kind as one tag - its word and its shape, in its colour - where it has a typed kind,
 * then who made it, by a name and a shape, and when, in the page's short form, all on one line;
 * and under them its state, by a word and a shape, with the one word a decision the model marks
 * unsure says of itself, on a second, smaller line (ruling 5). All of it is grey but the tag, the
 * reader's own name and a state that asks something of the reader. A node the model holds no
 * author for draws none here: its body says so (`NodeBody`, ruling 5). From 761 px up it is a
 * column as wide as its first line; on a phone it is one small line under the words (ruling 4).
 */
export function RowMargin({
  author,
  context,
  node,
  tabStops,
  tone,
}: {
  author: { readonly kind: AuthorKind; readonly name: string; readonly reader: boolean };
  context: boolean;
  node: TreeNode;
  tabStops: boolean;
  tone: Tone;
}): ReactNode {
  const stateGlyphs: Readonly<Record<string, Readonly<Record<string, string>>>> =
    GLYPH_TOKENS.states;
  const stateGlyph = node.state === undefined ? undefined : stateGlyphs[node.type]?.[node.state];
  const time = node.at === undefined ? "" : shortDay(node.at);
  const authored = author.kind !== "unknown";
  const agentText = useAgentText();
  if (node.child !== undefined) {
    // A child issue's tag is its key, a link to its own page; its row names no author, no time
    // and no state, which its facts after its title say (ruling 5, the prototype's `.kr`).
    return (
      <div className={`${NODE_ROW_LAYOUT.margin} ${pageQuietText}`} data-node-margin="">
        <div className={NODE_ROW_LAYOUT.marginLine} data-node-margin-line="">
          {/* A plain span: its link stays inline, so the 6 px a link's touch target takes above
              and below it on a phone adds nothing to the line's height. */}
          <span data-node-tag="">
            <ChildIssueTag child={node.child} tabStops={tabStops} />
          </span>
        </div>
      </div>
    );
  }
  return (
    <div className={`${NODE_ROW_LAYOUT.margin} ${pageQuietText}`} data-node-margin="">
      <div className={NODE_ROW_LAYOUT.marginLine} data-node-margin-line="">
        {UNTYPED[node.type] === true ? null : (
          <span
            className={`inline-flex items-center gap-1 font-semibold whitespace-nowrap ${pageKindTag[tone]}`}
            data-node-tag=""
          >
            {/* A `requirement` block of a document other than the spec is no statement: it says
                its type's own word and draws no statement's shape (decision 246), as a `check`
                block outside the Verification document draws no state word (decision 152). */}
            {node.type === "requirement" && !isStatement(node) ? (
              <span {...pageChrome}>{BLOCK_TYPE_NAMES.requirement}</span>
            ) : (
              <>
                <NodeGlyph className="size-3 shrink-0" token={GLYPH_TOKENS.types[node.type]} />
                <span {...pageChrome}>{NODE_TYPE_NAMES[node.type]}</span>
              </>
            )}
          </span>
        )}
        {!authored && time === "" ? null : (
          <span className="min-w-0 [overflow-wrap:anywhere]" data-node-byline="">
            {/* Who made it, by a word and a shape: one shape per kind of author, so a person and
                an agent never share one (R9). The name is the page's one name for an author
                (`AgentText.author`), never an id (R22). */}
            {authored ? (
              <span
                className="inline-flex items-center gap-1"
                data-author-kind={author.kind}
                data-node-author=""
              >
                <NodeGlyph className="size-3 shrink-0" token={GLYPH_TOKENS.authors[author.kind]} />
                <span
                  className={author.reader && !context ? `font-semibold ${pageInkText}` : ""}
                  {...authorText}
                >
                  {/* An agent by its role's word; its opened body gives the whole title
                      (ruling 6). */}
                  {author.kind === "agent" ? agentRoleWord(author.name) : author.name}
                </span>
              </span>
            ) : null}
            {time === "" ? null : (
              <>
                {authored ? <span {...pageChrome}> · </span> : null}
                <span className="whitespace-nowrap" data-node-time="" {...authorText}>
                  {time}
                </span>
              </>
            )}
            {/* A post its author edited says so after its time, as its byline does on every
                surface (`EditedMark`, INFRA-1523, R2): here at the right of the row, which no
                fold of its words reaches, so a post folded to one line keeps it.
                The mark is the page's own word (`CONTROL_LABELS.post_edited`). */}
            <EditedMark
              at={node.editedAt}
              className="whitespace-nowrap"
              marks={NODE_EDITED_MARKS}
            />
          </span>
        )}
      </div>
      {node.state === undefined && node.unsure !== true ? null : (
        <div className={NODE_ROW_LAYOUT.marginState}>
          {node.state === undefined ? null : (
            <span
              className={`inline-flex items-center gap-1 ${context ? "" : pageStateText[stateTone(node)]}`}
            >
              {stateGlyph === undefined ? null : (
                <NodeGlyph className="size-3 shrink-0" token={stateGlyph} />
              )}
              <span data-node-state={node.state} {...pageChrome}>
                {nodeStateWord(node.state)}
                {/* "Kept by" names the person who kept it, by the page's one name for them (R2). */}
                {node.state === "kept" && node.keptBy !== undefined ? (
                  <>
                    {" "}
                    <span data-kept-by="" {...authorText}>
                      {agentText.author(node.keptBy)}
                    </span>
                  </>
                ) : null}
              </span>
            </span>
          )}
          {node.unsure === true ? (
            <span data-node-unsure="" {...pageChrome}>
              {CONTROL_LABELS.unsure}
            </span>
          ) : null}
        </div>
      )}
    </div>
  );
}

/**
 * The choices an ask offers, under its question (the prototype's `.opts`): each by its own
 * words, the one the person chose filled and in the ink, the others hollow and grey, and while
 * the question waits on the reader every one in the waiting colour. The words an option carries
 * beside its name are drawn in the focused node's body (R6).
 *
 * An option's name and its words are the ask's stored text, drawn by the renderer from the
 * server's reading of each, as the ask's card draws them (the reading list's `ask-option-text`).
 * Whatever that draws that takes the focus - a reference's link - is out of the tab order unless
 * `tabStops` holds, as every other control inside a row is (R9).
 *
 * An open question's options are the choices of its answer (R16, the prototype's `button.opt`):
 * a press picks one, or lets it go, in the answer the writer holds (`OutlineWriter.answer`, which
 * says what reads it), and the one picked is drawn on the waiting tint. A
 * reference inside such an option reads as a link and is none: the press is the option's.
 */
export function NodeOptions({
  body,
  node,
  tabStops = false,
  writer,
}: {
  body: boolean;
  node: TreeNode;
  /** Whether the options keep their place in the tab order (`NodeRow`'s `tabStops`). */
  tabStops?: boolean;
  writer: OutlineWriter | undefined;
}): ReactNode {
  const list = useRef<HTMLUListElement>(null);
  useOutOfTabOrder(list, !tabStops);
  const chosen = new Set(node.answer?.selected ?? []);
  const answering = writer !== undefined && takesAnswer(node);
  const picks =
    writer?.answer !== undefined && writer.answer.nodeId === node.id ? writer.answer.selected : [];
  return (
    <ul
      className={`my-0.5 text-sm leading-[21px] ${answering ? `flex flex-col ${pageControlGap}` : ""}`}
      data-node-options=""
      ref={list}
    >
      {(node.options ?? []).map((option) => {
        const picked = chosen.has(option.label);
        const words = (
          <>
            <span aria-hidden="true" className="w-3 shrink-0 text-center text-xs" {...pageChrome}>
              {picked || picks.includes(option.label) ? "●" : "○"}
            </span>
            <span className="min-w-0 break-words">
              <span {...authorText}>
                <MarkdownBody
                  markdown={option.label}
                  source={node.source}
                  surface="ask-option-text"
                  tree={option.labelTree}
                  variant="inline"
                />
              </span>
              {body && option.description !== undefined ? (
                <span className={`font-normal ${pageQuietText}`}>
                  <span {...pageChrome}> — </span>
                  <span {...authorText}>
                    <MarkdownBody
                      markdown={option.description}
                      source={node.source}
                      surface="ask-option-text"
                      tree={option.descriptionTree}
                      variant="inline"
                    />
                  </span>
                </span>
              ) : null}
            </span>
          </>
        );
        return (
          <li
            className={
              answering
                ? ""
                : `flex items-baseline gap-2 ${
                    picked
                      ? `font-semibold ${pageInkText}`
                      : node.waiting
                        ? pageStateText.waiting
                        : pageQuietText
                  }`
            }
            data-node-option={picked ? "chosen" : ""}
            key={option.label}
          >
            {answering ? (
              // Out of the tab order, as every control inside a row is, unless `tabStops` holds
              // (R9); the line at the foot draws none of them (`OutlineWriter.answer`). A
              // press leaves the focus where it is until it ends: focusing the row on mousedown
              // opens its body, whose options' own words push every option below one that has
              // them down, and the press would end on another option or on none. Once the press
              // has picked, the focus goes to the row, which opens it: one press picks the option
              // and opens the row it is drawn on (decision 120). An option is a control of the
              // page (dispatch://INFRA-6968's design part 4): its one line of 21 px is 28 px tall
              // with a mouse and 36 px by touch, by its padding, which `dispatch-inline-link`'s
              // 6 px gives way to; its words may wrap, and it grows with them; and by touch its
              // hit area is 44 px, 8 px from the next option's box (`NodeOptions`' list).
              <button
                aria-pressed={picks.includes(option.label)}
                className={`dispatch-inline-link py-[3.5px]! any-pointer-coarse:py-[7.5px]! ${pageControlHitArea} ${pageRowOption} ${
                  node.waiting ? pageStateText.waiting : pageQuietText
                }`}
                data-pick-option={option.label}
                onClick={(event) => {
                  writer.pick(node, option.label);
                  const row = event.currentTarget.closest<HTMLElement>("[data-node-row]");
                  if (row !== null && !row.contains(document.activeElement)) {
                    row.focus({ preventScroll: true });
                  }
                }}
                onMouseDown={(event) => event.preventDefault()}
                tabIndex={tabStops ? undefined : -1}
                type="button"
              >
                <ReferenceHostIs host="control">{words}</ReferenceHostIs>
              </button>
            ) : (
              words
            )}
          </li>
        );
      })}
    </ul>
  );
}

/**
 * What keeps the focused row's line of acts above the box at the foot while the row runs under
 * it. A focused row taller than the room between the band at the top and the box is placed with
 * its start at the band (`bringOnScreen`), so its end, where the acts are drawn, stands under the
 * box, and a tap on Reply there lands in the box's own field, which writes on the issue. The line
 * sticks at the box's top edge (`--issue-composer-height`, `FOOT_HEIGHT_PROPERTY` of
 * `identity-block.ts`) with no extra clearance, so it sticks only where the row's end would run
 * under the box: a row that ends at the box (`node-caret.ts`'s `holdBoxInRow`, while its editor
 * is open) keeps the line in its own place rather than pulling it up over "Keep open" or other
 * controls above it, while a taller row's start stays at the band. Under a view the box is hidden
 * and the page removes the property, so it falls back to 0 px. The line takes the focused row's
 * own background (`pageFocusedRow`) and stands over the row's words, so the words it passes over
 * do not show through it; it stays under the box (`z-[15]`, `slots/foot.tsx`) and the band
 * (`z-[19]` and `z-20`, `slots/view-row.tsx` and `IssueHeader.tsx`). What the held line covers
 * comes clear as the reader scrolls the row, and a control under it that takes the keyboard
 * focus is scrolled clear (`clearOfHeldActs`). Tailwind reads only literal class names, so the
 * class is written whole here.
 */
const STICKY_ROW_ACTS = "sticky bottom-[var(--issue-composer-height,0px)] z-10 bg-page-pane";

/**
 * What the reader can do with the focused row, on one quiet line under it (the prototype's
 * `.acts`, drawn on the focused row alone): Reply on every row that takes a reply - a comment, a
 * message, an ask whatever its state, a statement of the spec, and the issue itself, whose reply
 * is a new comment on it (R16), but never a comment or a message its author deleted, which
 * Dispatch takes no reply to (`replyItemOf`) - Answer on an open question, and Change answer on
 * a question the reader answered. Reply aims the box at the foot of the outline at the row and
 * puts the caret in it; Answer and Change answer set the page's writer to answer the question,
 * which its own row draws, and put no caret in the box (R5). `r` and `a` press Reply and Answer
 * from the keyboard (`useTreeKeymap.ts`). Every other typed node - a check, a decision, a block
 * of a document other than the spec - takes no reply in today's model, which holds no reply to
 * such a block, so it draws none; and with no writer (`OutlineWriterProvider`) the row draws none
 * of the three.
 *
 * Last, Copy reference copies the node's `dispatch://` address, as today's page offers it on the
 * same node (part G's R6, root R19). It writes nothing, so it is drawn whether or not a writer
 * is, and it carries a mark of its own (`data-row-copy`) rather than `data-row-act`, which names
 * the writer's acts alone. Its answer, copied or failed, is said after it in the page's words.
 *
 * A press leaves the focus where it is until the action moves it to the line, as the row's other
 * controls do, so the press never lands on a row that moved under it. Each is out of the tab
 * order unless `tabStops` holds (`NodeRow`'s).
 */
export function RowActs({
  node,
  ownAnswer,
  tabStops = false,
  writer,
}: {
  node: TreeNode;
  ownAnswer: boolean;
  tabStops?: boolean;
  writer: OutlineWriter | undefined;
}): ReactNode {
  const { copy, status } = useCopyFeedback();
  const acts: { readonly act: string; readonly label: string; readonly run: () => void }[] = [];
  if (writer !== undefined && takesAnswer(node)) {
    acts.push({ act: "answer", label: CONTROL_LABELS.answer, run: () => writer.answerNode(node) });
  }
  if (writer !== undefined && ownAnswer && node.type === "ask" && node.state === "answered") {
    acts.push({
      act: "change-answer",
      label: CONTROL_LABELS.change_answer,
      run: () => writer.changeAnswer(node),
    });
  }
  const item = replyItemOf(node);
  if (writer !== undefined && (item !== undefined || node.type === "issue")) {
    acts.push({
      act: "reply",
      label: CONTROL_LABELS.reply,
      run: () => (item === undefined ? writer.writeOnIssue() : writer.replyTo(item)),
    });
  }
  const reference = node.reference;
  if (acts.length === 0 && reference === undefined) return null;
  return (
    // By touch 8 px under the body's last control, Keep open, so their 44 px hit areas meet and
    // the line, which stands over what it passes, cuts none of Keep open's (design part 4).
    <p className={`${pageRowActs} ${STICKY_ROW_ACTS} any-pointer-coarse:mt-2`} data-row-acts="">
      {acts.map(({ act, label, run }) => (
        <button
          className={ROW_ACT}
          data-row-act={act}
          key={act}
          onClick={run}
          onMouseDown={(event) => event.preventDefault()}
          tabIndex={tabStops ? undefined : -1}
          type="button"
          {...pageChrome}
        >
          {label}
        </button>
      ))}
      {reference === undefined ? null : (
        <button
          className={ROW_ACT}
          data-row-copy=""
          onClick={() => copy(reference)}
          onMouseDown={(event) => event.preventDefault()}
          tabIndex={tabStops ? undefined : -1}
          type="button"
          {...pageChrome}
        >
          {CONTROL_LABELS.copy_reference}
        </button>
      )}
      {status === "idle" ? null : (
        <span
          aria-live="polite"
          className={status === "copied" ? pageStateText.passed : pageFailedText}
          {...pageChrome}
        >
          {status === "copied" ? ANSWER_LINES.copied : ANSWER_LINES.copy_failed}
        </span>
      )}
    </p>
  );
}

/** A control on the focused row's line of acts (Reply, Answer, Change answer, Copy reference)
 *  and Keep open under its body: the page's control (dispatch://INFRA-6968's design part 4), 28 px
 *  tall with a mouse and 36 px by touch, with its 44 px hit area by touch. */
const ROW_ACT = `inline-flex items-center ${pageControlHeight} ${pageControlHitArea} ${pageRowAct}`;

/**
 * A person's answer to an ask, which is part of the ask and no node of its own
 * (R1): the page's word for it, who answered by
 * a name and a shape as every author is drawn (R9), what they chose where the ask offers no list
 * to mark it in, and what they wrote, whole (R9, ruling 1). The reader's own answer carries the
 * ink rule their own words carry (R34).
 *
 * What they wrote is drawn as the row draws its node's words (`RowText`): by the renderer, from
 * the server's reading of it, and where the read sent none from the page's own parse of it. What
 * they chose is drawn by the renderer from the reading of each option's name the answer carries,
 * as the Answers page draws it (the reading list's `answers-chosen-options`).
 */
export function AskAnswer({
  answerer,
  focused = false,
  node,
  own,
  tabStops = false,
}: {
  answerer: string;
  /** Whether the row holds the focus (`RowText`'s `focused`). */
  focused?: boolean;
  node: TreeNode;
  own: boolean;
  /** Whether a link in the answer keeps its place in the tab order (`NodeRow`'s `tabStops`). */
  tabStops?: boolean;
}): ReactNode {
  const answer = node.answer;
  if (answer === undefined) return null;
  const kind = answer.by.kind === "user" ? "person" : "agent";
  return (
    <div
      className={`mt-1 flex min-w-0 flex-col ${own ? pageOwnWordsRule : ""}`}
      data-node-answer=""
    >
      <p
        className={`flex min-w-0 flex-wrap items-center gap-x-1.5 text-xs leading-5 ${pageQuietText}`}
      >
        <span {...pageChrome}>{CONTROL_LABELS.answer}</span>
        <span className="inline-flex items-center gap-1" data-answer-author="">
          <NodeGlyph className="size-3 shrink-0" token={GLYPH_TOKENS.authors[kind]} />
          <span className={own ? `font-semibold ${pageInkText}` : ""} {...authorText}>
            {answerer}
          </span>
        </span>
      </p>
      {node.options !== undefined || answer.selected.length === 0 ? null : (
        <AnswerChoices answer={answer} source={node.source} tabStops={tabStops} />
      )}
      {answer.text === "" ? null : (
        <div
          className={`text-[15px] leading-6 ${own ? pageInkText : pageWordsText}`}
          data-answer-text=""
          {...authorText}
        >
          <RowText
            focused={focused}
            markdown={answer.text}
            source={node.source}
            tabStops={tabStops}
            tree={answer.textTree}
          />
        </div>
      )}
    </div>
  );
}

/** The options an answer chose, where its ask offers no list to mark them in: each drawn by the
 *  renderer from the reading of its name the answer carries, at the same index, and every link
 *  that draws out of the tab order unless `tabStops` holds (R9). */
function AnswerChoices({
  answer,
  source,
  tabStops,
}: {
  answer: NodeAnswer;
  source: TreeNode["source"];
  tabStops: boolean;
}): ReactNode {
  const list = useRef<HTMLUListElement>(null);
  useOutOfTabOrder(list, !tabStops);
  return (
    <ul className={`flex min-w-0 flex-col text-sm leading-[21px] ${pageInkText}`} ref={list}>
      {answer.selected.map((option, index) => (
        <li
          className="break-words font-semibold"
          data-answer-choice=""
          key={option}
          {...authorText}
        >
          <MarkdownBody
            markdown={option}
            source={source}
            surface="answers-chosen-options"
            tree={answer.selectedTrees?.[index]}
            variant="inline"
          />
        </li>
      ))}
    </ul>
  );
}

/** Every edge of the node that is not the spine, and every gap on it, at the end of its words
 *  (the prototype's `.trail`): its other parents as one line of links that wraps, "Also under"
 *  and each of them, a statement by its number (dispatch://INFRA-6968's design part 5.1, survey
 *  C6); the chips naming what it points at, each with the page's word for its tie where the
 *  model gives one; and the one word each gap is known by, which its body says in full (R4,
 *  R10, ruling 5). */
export function NodeEdges({
  node,
  statementNumbers,
  tabStops = false,
}: {
  node: TreeNode;
  /** Each statement of the issue by its address, with its number (`NodeRow`'s). */
  statementNumbers?: ReadonlyMap<string, number>;
  /** Whether a chip's link keeps its place in the tab order (`NodeRow`'s `tabStops`). */
  tabStops?: boolean;
}): ReactNode {
  // A chip reads a role by the issue the node's record is on, as the node's own words do.
  const issue = node.source?.issue;
  return (
    <>
      {node.alsoUnder.length === 0 ? null : (
        <span className="min-w-0" data-other-parents="">
          <span {...pageChrome}>{CONTROL_LABELS.also_under} </span>
          {node.alsoUnder.map((chip, at) => {
            const number = statementNumbers?.get(chip.ref);
            return (
              <Fragment key={chip.ref}>
                {at === 0 ? null : <span {...pageChrome}>, </span>}
                <Chip
                  chip={chip}
                  issue={issue}
                  {...(number === undefined ? {} : { shortName: String(number) })}
                  tabStops={tabStops}
                />
              </Fragment>
            );
          })}
        </span>
      )}
      {node.chips.map((chip) => (
        <Chip chip={chip} issue={issue} key={chip.ref} label={chip.label} tabStops={tabStops} />
      ))}
      {node.gaps.map((gap) => (
        <span data-gap="" data-gap-kind={gap} key={gap} {...pageChrome}>
          {GAP_WORDS[gap]}
        </span>
      ))}
    </>
  );
}

/**
 * One tie of the node that is not the spine, on the node's own line (ruling 5): the page's word
 * for the tie where it has one, then the target by its name, cut as a chip's words are
 * (`chipName`): a block's first line, and at a word within 32 characters, as the link a reader
 * follows to it; a whole document by the page's word for it (`ReferenceNameReading.chipWord`),
 * since a chip never draws a document's file name (decision 39), though the page publishes the
 * document's name as a link to it reads it, for every plain line (`tree-drafts.ts`'s
 * `treeContext`). No address, slug or document name is drawn in its place (R22), save one: a
 * short reference that two or more targets answer to (`ambiguous`) names no one target, so it
 * is drawn as its author wrote it, as words with no link, and never as a target deleted
 * (decision 62). A target nothing answers to now says so.
 *
 * The name is the chip's address as the shared plain-text projection reads it standing alone:
 * its target's current name (R8), which for a target the page's batched read answered is the
 * name the page published for it (`refs/reference-names.tsx`) as a link to the target reads it,
 * projected from the target's own words in plain words with no list or block reading, so "1.
 * Stand the harness up." keeps its number (decisions 66 and 88); a party by its own name (R5),
 * its role read by the issue the node's record is on (`issue`); and an issue by its key and
 * title. A whole document and a block are the targets a chip names by other words than a link
 * does: a document by the page's word for it, above; a block by the first block of its words
 * that holds any, the line the names store projects beside the block's name from the reading
 * the page published for it (`KnownReferences.lines`), as a block drawn as a chip in place in a
 * node's words reads it (`RowText.tsx`), so a decision's chip is its heading. A
 * chip whose target has no name yet draws nothing until it has one - "the names come last and
 * all at once" (`useIssueTree.ts`) - which the projection's own answer says
 * (`MarkdownHeadline.named`): a chip draws no address.
 *
 * A post - a comment, an ask, a part of an ask, a message, or a block of a comment or a message -
 * is named by its citation, as the row names it (`row-references.ts`'s `rowReferenceNames`), from
 * what the page's read answered of it (`KnownReferences.cited`), its author and the actor of its
 * delete named as the row names an author (`AgentText.author`), where the published name names
 * them as no registry knows them; a block of one is named by its line, as every block. A post
 * its author deleted reads as its citation and then the deleted line without its time, all in the
 * deleted line's italic, as a link to the post does (`RefLink`), each part cut to the chip's
 * length on its own, so no cut of the citation takes the deleted line; and a post its author
 * edited by its citation cut to the chip's length, then ` · edited` (`EditedMark`), drawn after
 * the cut, so no cut takes the mark.
 */
function Chip({
  chip,
  issue,
  label,
  shortName,
  tabStops,
}: {
  chip: NodeChip;
  issue: string | undefined;
  label?: string;
  /** The page's own short name for the target, drawn in place of its name where the page has
   *  one: a statement's number in a row's line of other parents (`NodeEdges`). */
  shortName?: string;
  tabStops: boolean;
}): ReactNode {
  // A chip names a node the page may not be drawing, and the old page's decision cards reached
  // each one by its words (R18, c-nothing-lost). A target nothing answers to now, one of several
  // a short reference names, a reference the grammar cannot read, or a person, whom no page
  // shows (R5), is text: there is nowhere to go.
  const ambiguous = chip.ambiguous === true;
  const gone = chip.gone && !ambiguous;
  const target = parseNodeReference(chip.ref);
  // A whole document by the page's word for it, which the chip's reading carries (`chipWord`),
  // and where it carries none, the word the page's rule gives it by its address and the issue
  // the node's record is on: that issue's spec as the Spec, and another issue's as a document.
  const anyDocument = ambiguous ? undefined : documentWord(target, issue);
  const word = anyDocument === undefined ? undefined : (chip.reading?.chipWord ?? anyDocument);
  // A block by its first block of words, the line the store projected from the reading the page
  // published for it, which the chip carries: such a chip waits on that line and reads nothing.
  const { cited, lines } = useKnownReferences();
  const blockLine = !ambiguous && !gone && namesBlockByLine(target, chip.reading);
  const line = blockLine ? lines.get(chip.ref) : undefined;
  // A post by its citation, its actors named by the page's rule as its row names them, and a
  // deleted one's deleted line beside it. Each is cut on its own by the chip's word rule, never by
  // a block's first-line rule: a citation names a post and is no block's prose.
  const { author } = useAgentText();
  const actors = { author, label: author };
  const deleted = postDeletion({ deleted_at: chip.deletedAt, deleted_by: chip.deletedBy });
  const citation =
    ambiguous ||
    gone ||
    blockLine ||
    chip.reading === undefined ||
    target === undefined ||
    !citesPost(target)
      ? undefined
      : citedPostName(target, cited.get(chip.ref), actors);
  const deletedLine =
    citation === undefined || deleted === null
      ? undefined
      : chipWords(deletedLineText(deleted, actors));
  // The address as one text run, which the projection reads as the reference it is.
  const address = useMemo(() => titleReading(chip.ref), [chip.ref]);
  const { reads, text } = usePlainHeadline(
    ambiguous ||
      gone ||
      word !== undefined ||
      blockLine ||
      citation !== undefined ||
      shortName !== undefined
      ? undefined
      : address,
    undefined,
    { issue, surface: "node-row-chip" }
  );
  // Named only where the projection wrote its target's name in place of the address, which a
  // chip never draws (`MarkdownHeadline.named`).
  const named = text !== undefined && text.named.length > 0;
  const name =
    citation !== undefined
      ? chipWords(citation)
      : line !== undefined
        ? chipName(target, line)
        : text !== undefined && named
          ? chipName(target, text.text)
          : "";
  const words = shortName ?? (ambiguous ? chip.ref : (word ?? name));
  if (!gone && words === "") return reads;
  const href = chip.gone || target === undefined ? undefined : referenceHref(target);
  // A target's name is its author's words, but for the page's own in it: the deleted line's
  // opening and the edited mark, marked as the page's chrome (INFRA-1523, R3).
  const opening =
    deleted === null
      ? ""
      : deleted.by === null
        ? CONTROL_LABELS.post_deleted
        : CONTROL_LABELS.post_deleted_by;
  const mark =
    chip.editedAt === undefined || name === "" ? null : (
      <EditedMark at={chip.editedAt} marks={pageChrome} />
    );
  const shown =
    shortName !== undefined || ambiguous || word !== undefined ? (
      words
    ) : deletedLine !== undefined ? (
      // Each part is held whole on its own line and the space between them may break, so in a
      // narrow row the deleted line moves to the next line inside the chip (the layout rule's
      // point 2, `web/src/AGENTS.md`).
      <span className="italic whitespace-normal" data-post-deleted="" {...pageChrome}>
        <span className="whitespace-nowrap" {...authorText}>{`${name} ·`}</span>{" "}
        <span className="whitespace-nowrap">
          {opening}
          {deletedLine === opening ? null : (
            <span {...authorText}>{deletedLine.slice(opening.length)}</span>
          )}
        </span>
      </span>
    ) : (
      <>
        {name}
        {mark}
      </>
    );
  // The page's word for a document and its number for a statement are the page's, and a
  // target's own words are its author's.
  const marks = word === undefined && shortName === undefined ? authorText : pageChrome;
  return (
    <span className="min-w-0 [overflow-wrap:anywhere]" data-node-chip="">
      {reads}
      {label === undefined ? null : <span {...pageChrome}>{label} </span>}
      {/* A sentence about the target, so a colon sets it apart from the target's own words. */}
      {chip.stale === true ? <span {...pageChrome}>{CONTROL_LABELS.target_stale}: </span> : null}
      {gone ? (
        <span {...pageChrome}>{CONTROL_LABELS.target_gone}</span>
      ) : href === undefined ? (
        // An address as written may run longer than the line, so it alone may wrap.
        <span className={ambiguous ? undefined : "whitespace-nowrap"} data-chip-name="" {...marks}>
          {shown}
        </span>
      ) : (
        // Out of the tab order, as every other control inside a row is, unless `tabStops` holds:
        // the tree is one tab stop and the row's own keys reach what it holds: `f` steps to a
        // chip, and Enter on it follows the link (R9, WCAG 2.1.1, `useTreeKeymap.ts`). It is the
        // page's control (dispatch://INFRA-6968's design part 4), 28 px tall with a mouse and 36
        // px by touch with its 44 px hit area, and gives back above and below what it is taller
        // than its 24 px line, so the line does not grow.
        <Link
          className={`-my-0.5 inline-flex items-center font-medium whitespace-nowrap underline decoration-page-bullet underline-offset-[3px] any-pointer-coarse:-my-1.5 ${pageControlHeight} ${pageControlHitArea} ${pageMutedText}`}
          data-chip-name=""
          tabIndex={tabStops ? undefined : -1}
          to={href}
          {...marks}
        >
          {shown}
        </Link>
      )}
    </span>
  );
}

/**
 * What the focused node's body adds to its row (R6): who made it where the row draws no author
 * - "Author unknown", with its own shape, where the model holds none (R9, ruling 5) - the facts
 * of a check and of a result (`NodeFacts.tsx`), the gaps said in full, the two counts the
 * coverage read carries for a requirement, what a reader does with a decision
 * (`DecisionActions.tsx`), and the control that keeps the body open once the focus leaves it.
 * The node's words are the row's own, drawn whole there.
 */
function NodeBody({
  author,
  document,
  isClosed,
  node,
  onPin,
  pinned,
  tabStops,
}: {
  author: { readonly kind: AuthorKind; readonly name: string };
  document?: Artifact;
  isClosed: boolean;
  node: TreeNode;
  onPin: () => void;
  pinned: boolean;
  tabStops: boolean;
}): ReactNode {
  return (
    <div
      className="mt-1 flex min-w-0 flex-col gap-1 text-sm"
      data-node-body=""
      data-pinned={pinned ? "" : undefined}
    >
      <BodyAuthor author={author} />
      <NodeFacts facts={node.facts} tabStops={tabStops} />
      {node.gaps.map((gap) => (
        <p className={`text-xs ${pageQuietText}`} key={gap} {...pageChrome}>
          {GAP_LINES[gap]}
        </p>
      ))}
      {node.counts === undefined ? null : (
        <p className={`text-xs ${pageQuietText}`} {...pageChrome}>
          <span>{CONTROL_LABELS.serving_checks}: </span>
          <span {...authorText}>{node.counts.checks}</span>
          <span>, {CONTROL_LABELS.serving_plan_tasks}: </span>
          <span {...authorText}>{node.counts.planTasks}</span>
        </p>
      )}
      {node.type === "decision" && node.waiting ? (
        <DecisionActions
          document={document}
          isClosed={isClosed}
          nodeReference={node.reference}
          tabStops={tabStops}
        />
      ) : null}
      <KeepOpen onPin={onPin} pinned={pinned} tabStops={tabStops} />
    </div>
  );
}

/** Who made the focused node, in its body (R6, R9, ruling 5): "Author unknown", with its own
 *  shape, where the model holds no author, and an agent's session's whole title where the row
 *  names the agent by its role's word alone (ruling 6); nothing for any other author, whom the
 *  row already names whole. */
export function BodyAuthor({
  author,
}: {
  author: { readonly kind: AuthorKind; readonly name: string };
}): ReactNode {
  if (author.kind === "unknown") {
    return (
      <p
        className={`flex min-w-0 items-center gap-1 text-xs leading-5 ${pageQuietText}`}
        data-author-kind={author.kind}
        data-node-author=""
      >
        <NodeGlyph className="size-3 shrink-0" token={GLYPH_TOKENS.authors.unknown} />
        <span {...pageChrome}>{author.name}</span>
      </p>
    );
  }
  if (author.kind !== "agent" || agentRoleWord(author.name) === author.name) return null;
  return (
    <p
      className={`flex min-w-0 items-center gap-1 text-xs leading-5 ${pageQuietText}`}
      data-node-author-title=""
    >
      <NodeGlyph className="size-3 shrink-0" token={GLYPH_TOKENS.authors.agent} />
      <span className="min-w-0 break-words" {...authorText}>
        {author.name}
      </span>
    </p>
  );
}

/** Keep open, which holds the focused node's body open after the focus leaves it, and "Let
 *  close" while it does, so a second press lets it close (R6). Out of the tab order unless
 *  `tabStops` holds. */
export function KeepOpen({
  onPin,
  pinned,
  tabStops,
}: {
  onPin: () => void;
  pinned: boolean;
  tabStops: boolean;
}): ReactNode {
  return (
    <p>
      <button
        className={`inline-flex items-center text-xs font-medium ${pageControlHeight} ${pageControlHitArea} ${pageQuietText}`}
        onClick={onPin}
        // A press leaves the focus where it is, as the row's other press controls do: "Let
        // close" on a row that does not hold the focus would take it, close the body under the
        // pointer and drop the focus to the page (decision 141).
        onMouseDown={(event) => event.preventDefault()}
        tabIndex={tabStops ? undefined : -1}
        type="button"
        {...pageChrome}
      >
        {pinned ? CONTROL_LABELS.let_close : CONTROL_LABELS.keep_open}
      </button>
    </p>
  );
}

/**
 * The control under cut words (ruling 1): "more · N words", `hidden` the words the cut holds
 * back, which draws the rest in place, and "less" once `opened` holds. A press on it leaves the
 * focus where it is: focusing the row would draw the words whole under the pointer and move the
 * control before the press ends, so the press would land on nothing. It is out of the tab order
 * unless `tabStops` holds. A view that cuts a node's words draws it - `CutWords` - while the
 * outline's rows draw their words whole (R11); `className` adds the place it takes in its own
 * box.
 */
export function MoreWords({
  className,
  hidden,
  onToggle,
  opened,
  tabStops,
}: {
  className?: string;
  hidden: number;
  onToggle: () => void;
  opened: boolean;
  tabStops: boolean;
}): ReactNode {
  return (
    <button
      className={`dispatch-inline-link text-xs leading-[22px] font-medium underline decoration-page-hair underline-offset-[3px] ${pageQuietText}${className === undefined ? "" : ` ${className}`}`}
      data-node-more=""
      onClick={onToggle}
      onMouseDown={(event) => event.preventDefault()}
      tabIndex={tabStops ? undefined : -1}
      type="button"
      {...pageChrome}
    >
      {opened ? (
        CONTROL_LABELS.read_less
      ) : (
        <>
          {CONTROL_LABELS.read_more} · <span {...authorText}>{hidden.toLocaleString()}</span>{" "}
          {CONTROL_LABELS.read_more_words}
        </>
      )}
    </button>
  );
}

/**
 * Where a row cuts its words, read from the words as the browser laid them out, which is the
 * prototype's own reading (`measureClamps`), by the page's one measurer (`clamp-measurer.ts`):
 * for a row that may be cut - an agent's words and an answered question - as it mounts in view,
 * before the page is painted, and while it stands within one screen of the viewport but wholly
 * outside the view, and again when its width or its words change or the page's typeface
 * arrives; never for any other row. A row in view keeps its length until a scroll leaves it
 * wholly outside the view, save where it draws other words: `drawnFrom` is what the words are
 * drawn from, and where a commit draws them from other words, a row measured before is measured
 * again in that commit as one that mounts, before the page is painted (`clampRedrawn`). Other
 * words are words of another value, as TanStack Query's `replaceEqualDeep` compares two answers of
 * a read (`api/queries.ts`): a later read answers the same words in objects of its own - a names
 * read under a new key, which a new comment on the issue starts, shares none with the last - and
 * a row drawn from them draws nothing new, so it keeps its length. A caller that cannot say what
 * its words are drawn from passes nothing. Undefined where the words are drawn whole, or not
 * measured yet; a row the reader scrolled away from keeps the cut it last had, save one measured
 * on the fallback face, which is measured again once the typeface arrives.
 */
export function useClamp(
  words: RefObject<HTMLElement | null>,
  cuttable: boolean,
  drawnFrom?: unknown
): Clamp | undefined {
  const [clamp, setClamp] = useState<Clamp | undefined>(undefined);
  useLayoutEffect(() => {
    const element = words.current;
    if (!cuttable || element === null) {
      setClamp(undefined);
      return;
    }
    return watchClamp(element, (next) => setClamp((held) => (sameClamp(held, next) ? held : next)));
  }, [cuttable, words]);
  // After the watch above: in a commit that watches the words anew, the measurer has not
  // measured them yet, and leaves them to the mount's own pass.
  const drawn = useRef(drawnFrom);
  useLayoutEffect(() => {
    // `replaceEqualDeep` gives back the old value where the new one holds the same values.
    const same = replaceEqualDeep(drawn.current, drawnFrom) === drawn.current;
    drawn.current = drawnFrom;
    const element = words.current;
    if (!same && cuttable && element !== null) clampRedrawn(element);
  }, [cuttable, drawnFrom, words]);
  return cuttable ? clamp : undefined;
}
