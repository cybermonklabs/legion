import { Button } from "@legion/design/components/Button";
import {
  type KindValue,
  Person,
  type PersonValue,
  Time,
  type TimeValue,
} from "@legion/design/components/forms";
import {
  ROW_MAX_DEPTH,
  Row,
  RowBody,
  RowFoldControl,
  RowGrid,
  RowMarkPart,
  RowMetadata,
  RowState,
  RowWords,
  rowIndentPx,
} from "@legion/design/components/Row";
import { useCopyFeedback } from "@legion/design/hooks/useCopyFeedback";
import { moveTheScroll } from "@legion/design/shell/readers-place";
import { DIALOG_RETURN_ATTRIBUTE } from "@legion/design/shell/useDialog";
import { replaceEqualDeep } from "@tanstack/react-query";
import {
  type ReactNode,
  type RefObject,
  useCallback,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";
import type { Artifact } from "../../api/types";
import { useAgentText } from "../refs/AgentName";
import { MarkdownBody } from "../refs/MarkdownBody";
import { EditedMark } from "../refs/PostMarks";
import { usePlainHeadline } from "../refs/plain-text";
import { citedPostName, citesPost } from "../refs/post-citation";
import { deletedLineText, postDeletion } from "../refs/post-marks";
import { ReferenceHostIs } from "../refs/reference-host";
import { namesBlockByLine, useKnownReferences } from "../refs/reference-names";
import { parseNodeReference, referenceHref } from "../refs/routes";
import { agentRoleWord } from "./agent-role";
import { type Clamp, clampRedrawn, sameClamp, watchClamp } from "./clamp-measurer";
import type { PointMark } from "./current-point";
import { DecisionActions } from "./DecisionActions";
import { useDocumentStage } from "./document-stage";
import { chipName } from "./first-line";
import { ChildIssueFacts, ChildIssueTag } from "./IssueChildren";
import { bringOnScreen } from "./identity-block";
import { isStatement, type NodeAnswer, type NodeChip, type TreeNode } from "./issue-tree";
import { DETAILS_ATTRIBUTE } from "./margin-slot";
import { NodeFacts } from "./NodeFacts";
import { NodeGlyph } from "./NodeGlyph";
import { DeletedLine, FirstLine, NodeParentLine } from "./node-line";
import { chipWords, documentWord } from "./node-row-chip";
import { fullNodeTime, shortDay } from "./node-time";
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
} from "./page-words";
import { RowText, useOutOfTabOrder } from "./RowText";
import { titleReading } from "./statement-rules";

/**
 * One row of the issue's outline, and the body it opens on focus (R1, R6, R9, R34, and the
 * architect's rulings 1, 4, 5 and 6).
 *
 * The foundation owns the row's fold, neutral mark, words, state and attribution places.
 * Attribution moves below the words in a narrow row frame, and indentation follows the sheet.
 * The host keeps the semantic row and its custom outline keys, focus and placement identity.
 * A node with no recorded author draws none in its metadata; its body says "Author unknown".
 * An agent is named by its role's word, with its whole title in the opened body.
 *
 * A drawn row draws its node's words whole (ruling 1). An agent's words, of every kind, and an
 * answered question are cut at six lines where more than 20 words would be hidden, and
 * "more · N words" opens the rest in place; a row of pictures the sixth line crosses is drawn
 * whole, and a person's words and a question that waits on the reader are never cut. A folded
 * branch is the one place a row draws a single line (R1): its first line, cut at a word by
 * `firstLineOf`, and how many nodes it holds; its focus draws its words whole and keeps the
 * count after them.
 *
 * The body is drawn for the focused row, for a row pinned open, and while the cycle key opens
 * every body: it adds what the row does not carry - the rest of a cut text, an option's own
 * words, who made it where the row does not say, the facts, what the coverage read counts, the
 * gaps in full, Keep and Change - and the control that keeps it open (R6). The focus opens it,
 * never the pointer, and no element of the row carries a `title`.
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
  ownAnswer,
  pinned,
  placesItself,
  report,
  rowKey,
  tabStop,
  tabStops = false,
  threadRead,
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
   *  Keep and Change are writes on the document its `decision` block stands in, the spec or
   *  another of the issue's (R7). Undefined for a node that is no block of a document of this
   *  issue. */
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
  /** Whether this row is the tree's one tab stop: the focused row, or the tree's first row
   *  before the reader has touched it. */
  tabStop: boolean;
  /** Whether every control the row draws keeps its place in the tab order: false in a tree whose
   *  keys reach them (`useTreeKeymap.ts`), true in a view that no tree's keys reach (R9). */
  tabStops?: boolean;
  /** The thread whose newest write this row draws, which a dwell on the row marks read in the
   *  reader's Inbox (`outline-thread-read.tsx`). */
  threadRead?: ThreadMark;
}): ReactNode {
  const row = useRef<HTMLDivElement | null>(null);
  const words = useRef<HTMLDivElement | null>(null);
  const stage = useDocumentStage(editing);
  // Where the reader writes: a row's Reply and an open question's Answer set it (R16).
  const writer = useOutlineWriter();
  // A comment or a message its author deleted keeps its row, and draws the deleted line where
  // its words stood (INFRA-1523, R3).
  const deleted = postDeletion({ deleted_at: node.deletedAt, deleted_by: node.deletedBy });
  // The reader's own words: a turn a person wrote who is the reader (R34). An ask, a block or a
  // decision is not a turn, so its words are never the reader's here, whoever asked it.
  const own = author.reader && (node.type === "comment" || node.type === "message");
  // A folded branch draws one line and its count (R1); its focus draws its words whole.
  const collapsed = expanded === false;
  const oneLine = collapsed && !body;
  // The prototype's `CUT_LINES`: an agent's words and an answered question may be cut, the
  // reader's own words and a question waiting on the reader never are (ruling 1). An agent's
  // words are every kind's - a statement, a check, a plan task, a decision and a result, which an
  // agent's document or run holds, as much as its comment - so a twenty-line statement opens on
  // six lines in every view (ruling 6). A person's words, the issue's own and a child's title
  // are drawn whole.
  const cuttable =
    !oneLine &&
    editing === undefined &&
    (node.type === "ask"
      ? node.state === "answered" && !node.waiting
      : author.kind !== "person" && node.type !== "issue" && node.type !== "child_issue");
  // What `RowText` draws the words from: a later read that brings other words - a statement's,
  // which its document's blocks draw before the coverage read brings them - draws them cut, and
  // one that brings the same words in new objects leaves the row as it stands (`useClamp`).
  const clamp = useClamp(words, cuttable, node.tree ?? node.text);
  // A reference in the words takes its name after they are first drawn - the page's batched
  // read answers last, and a party's own read after it - and its words can run longer or shorter
  // than the words written: the row measures its cut again, as for words of another value
  // (`useClamp`), so no word is cut short of the room or drawn past it (issue page decision 350).
  const redrawn = useCallback(() => {
    const element = words.current;
    if (cuttable && element !== null) clampRedrawn(element);
  }, [cuttable]);
  const [opened, setOpened] = useState(false);
  const clamped = clamp !== undefined && !opened && !body;

  const press = useRowOnScreen(row, focused, BELOW_WHAT_STAYS, placesItself);

  const depth = level - 1;
  const hasFold = foldable && expanded !== undefined;
  const metadata = nodeMetadataOf(node, author);
  // How many nodes a folded branch holds: on its one line, and after its words once its focus
  // or its pin draws them whole, so the reader still knows what the fold hides (R1).
  const count =
    folded === undefined ? null : (
      <span className="whitespace-nowrap" data-node-count="" {...pageChrome}>
        <span {...authorText}>{folded.toLocaleString()}</span>{" "}
        {folded === 1 ? CONTROL_LABELS.folded_row : CONTROL_LABELS.folded_rows}
      </span>
    );
  const edges = node.alsoUnder.length > 0 || node.chips.length > 0 || node.gaps.length > 0;
  // The node's ties, its gap words and a focused branch's count, at the end of its words, on
  // their line, as the prototype's `.trail` stands inside its `.body` (ruling 5). Where the words
  // are cut, or being edited, they stand under them instead, beside the control that opens the
  // rest, so a cut never hides one.
  const trail =
    !edges && count === null ? null : (
      <span
        className="ml-2 inline-flex max-w-full flex-wrap items-baseline gap-x-2 align-baseline type-meta text-text-muted"
        data-node-trail=""
      >
        {count}
        {edges ? <NodeEdges node={node} tabStops={tabStops} /> : null}
      </span>
    );
  const trailInWords = !clamped && editing === undefined;
  // "more · N words" opens the rest of a cut text, and closes it again; a body draws the words
  // whole, so a row whose body is open draws no such control (ruling 1).
  const more = clamp !== undefined && !body;
  return (
    <Row
      // The conversation's current point (R12), named by the screen reader's own words for the
      // current location. It is no control: it takes no focus and answers no press.
      className="relative min-w-0 outline-none"
      data-current-point={current}
      data-editable={editable ? "" : undefined}
      data-folded-count={folded}
      data-issue-comment-result={node.type === "comment" ? node.source?.id : undefined}
      data-node-context={context ? "" : undefined}
      data-node-id={node.id}
      data-node-row=""
      data-node-state={node.state}
      data-node-type={node.type}
      data-row-key={rowKey}
      onFocus={onFocus}
      onPointerDown={press}
      ref={row}
      tabIndex={tabStop ? 0 : -1}
      selected={focused || editing !== undefined}
      treeItem={{
        level,
        expanded,
        current: current === "here" ? CURRENT_POINT : undefined,
      }}
      // A dialog opened from one of the row's acts, which go as the row loses the focus to it,
      // gives the focus back to the row as it closes (decision 396).
      {...{ [DIALOG_RETURN_ATTRIBUTE]: "" }}
    >
      <RowGrid className="rounded-control py-1 pr-2" data-node-card="" depth={depth}>
        {Array.from({ length: Math.min(Math.max(depth, 0), ROW_MAX_DEPTH) }, (_unused, guide) => (
          <span
            aria-hidden="true"
            className="pointer-events-none absolute inset-y-0 start-[calc(var(--size-control-fine)+var(--space-2)+var(--size-mark)/2)] w-px bg-border pointer-coarse:start-[calc(var(--size-control-coarse)+var(--space-2)+var(--size-mark)/2)]"
            key={guide}
            style={{ marginInlineStart: rowIndentPx(guide) }}
          />
        ))}
        <RowFoldControl
          data-node-bullet={hasFold ? "" : undefined}
          fold={
            foldable && expanded !== undefined
              ? {
                  expanded,
                  label: expanded ? CONTROL_LABELS.fold : CONTROL_LABELS.unfold,
                  onToggle,
                }
              : undefined
          }
          onMouseDown={(event) => event.preventDefault()}
          tabIndex={tabStops ? undefined : -1}
        />
        <RowMarkPart data-node-bullet={hasFold ? undefined : ""}>
          <i
            aria-hidden="true"
            className={`block size-2 rounded-full bg-text-muted ${collapsed ? "ring-4 ring-border" : ""} ${pointRing(current, collapsed)}`}
          />
        </RowMarkPart>
        <RowWords
          className={own ? "border-l-2 border-text pl-3" : undefined}
          data-node-content=""
          data-node-own={own ? "" : undefined}
        >
          {oneLine ? (
            <p
              className={`break-words type-prose ${context ? "text-text-muted" : "text-text"}`}
            >
              {deleted === null ? (
                <FirstLine node={node} />
              ) : (
                <span data-node-first-line="" {...authorText}>
                  <DeletedLine deleted={deleted} />
                </span>
              )}
              {count === null ? null : (
                <span className="ml-2 type-meta text-text-muted">{count}</span>
              )}
            </p>
          ) : (
            <div
              className={`relative type-prose ${context ? "text-text-muted" : "text-text"} ${clamped ? "overflow-clip" : ""}`}
              data-node-words=""
              ref={words}
              style={clamped ? { maxHeight: clamp.height } : undefined}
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
                  onRedrawn={redrawn}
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
              {clamped && !clamp.pictures ? (
                <span
                  aria-hidden="true"
                  className="pointer-events-none absolute inset-x-0 bottom-0 h-8 bg-linear-to-b from-transparent to-bg"
                />
              ) : null}
            </div>
          )}
          {more || (!oneLine && !trailInWords && trail !== null) ? (
            <p className="flex min-w-0 flex-wrap items-baseline">
              {more ? (
                <MoreWords
                  hidden={clamp.hidden}
                  onToggle={() => setOpened((held) => !held)}
                  opened={opened}
                  tabStops={tabStops}
                />
              ) : null}
              {trailInWords ? null : trail}
            </p>
          ) : null}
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
        </RowWords>
        <RowState>
          <NodeState context={context} node={node} />
        </RowState>
        <RowMetadata data-node-margin="">
          <span
            className="inline-flex min-w-0 max-w-full flex-wrap items-baseline gap-2 type-meta text-text-muted"
            data-node-margin-line=""
          >
            {node.child !== undefined ? (
              <span data-node-tag="">
                <ChildIssueTag child={node.child} tabStops={tabStops} />
              </span>
            ) : metadata.kind === undefined ? null : (
              <span
                className="inline-flex items-center gap-1 font-semibold whitespace-nowrap text-text-muted"
                data-node-tag=""
              >
                {metadata.kindGlyph === undefined ? null : (
                  <NodeGlyph className="size-4 shrink-0" token={metadata.kindGlyph} />
                )}
                <span {...pageChrome}>{metadata.kind.word}</span>
              </span>
            )}
            {metadata.author === undefined && metadata.time === undefined ? null : (
              <span
                className="min-w-0 type-meta text-text-muted [overflow-wrap:anywhere]"
                data-node-byline=""
              >
                {metadata.author === undefined ? null : (
                  <span
                    className="inline-flex min-w-0 max-w-full items-center gap-1"
                    data-author-kind={author.kind}
                    data-node-author=""
                  >
                    <NodeGlyph
                      className="size-3 shrink-0"
                      token={GLYPH_TOKENS.authors[author.kind]}
                    />
                    <Person
                      avatar={false}
                      className={
                        author.reader && !context ? "font-semibold [&>span]:text-text" : undefined
                      }
                      value={metadata.author}
                    />
                  </span>
                )}
                {metadata.time === undefined ? null : (
                  <>
                    {metadata.author === undefined ? null : <span {...pageChrome}> · </span>}
                    <Time
                      className="whitespace-nowrap"
                      tabIndex={tabStops ? undefined : -1}
                      value={metadata.time}
                    />
                  </>
                )}
                <EditedMark
                  at={node.editedAt}
                  className="whitespace-nowrap"
                  marks={NODE_EDITED_MARKS}
                />
              </span>
            )}
          </span>
        </RowMetadata>
        <RowBody>
          {/* Under a filter, the node's parent where the filter draws it as no row: one line,
              its kind's word and its first line (R2, R1's first-line rule). */}
          {node.parentLine === undefined ? null : (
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
              className="type-meta text-text-muted"
              data-row-report=""
              role="status"
              {...pageChrome}
            >
              {report}
            </p>
          )}
          {threadRead === undefined || oneLine ? null : <ThreadReadMark mark={threadRead} />}
        </RowBody>
      </RowGrid>
    </Row>
  );
}

/**
 * Brings the focused row inside the viewport and clear of the sticky identity block after every
 * move, by the one rule the whole page places a target with (R9, `identity-block.ts`), then below
 * everything else that stays at the top of the screen above the rows (`belowWhatStays`); and
 * again whenever the row grows under it: a body draws more once it is open - the editor a
 * reader puts the caret in arrives on the row's stage after the row has the focus
 * (`document-stage.tsx`) - and the text would otherwise push its foot off the screen.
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
 */
export function useRowOnScreen(
  row: RefObject<HTMLElement | null>,
  focused: boolean,
  below: number = BELOW_WHAT_STAYS,
  placesItself = true
): () => void {
  const pressed = useRef(false);
  const placing = useRef(placesItself);
  placing.current = placesItself;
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
    const place = () => {
      if (!placing.current) return;
      if (pressed.current) return;
      bringOnScreen(element);
      belowWhatStays(element, below);
    };
    place();
    if (typeof ResizeObserver === "undefined") return;
    const grown = new ResizeObserver(place);
    grown.observe(element);
    return () => grown.disconnect();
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
  if (top < stays) moveTheScroll(element, top - stays - below);
}

/** The kinds of node the page draws no tag for: what somebody said, which is the conversation's
 *  own words rather than a kind it revealed (R34: "as one tag where the node has a typed
 *  kind"). Every other kind is a typed node, and its tag names it. */
const UNTYPED: Readonly<Partial<Record<NodeType, true>>> = { comment: true, message: true };

/** State colour repeats the state word and shape, never the node's kind. */
function stateTone(node: TreeNode): string {
  if (node.waiting) return "bg-attention-tint text-attention";
  if (node.type === "decision" && node.state === "kept") return "text-success";
  if (node.type === "decision" && node.state === "change_requested") return "text-progress";
  if (node.type === "check" && node.state === "passed") return "text-success";
  if (node.type === "check" && node.state === "failed") return "text-danger";
  return "text-text-muted";
}

/** The ring on the bullet's dot of a row that carries the conversation's current point (R12): the
 *  quiet ring on the point's own row and the lighter one on a row above it on its path, each set
 *  outside the halo on a folded branch's dot; nothing on every other row. */
function pointRing(current: PointMark | undefined, collapsed: boolean): string {
  if (current === "here") {
    return collapsed
      ? "outline-2 outline-offset-8 outline-accent"
      : "outline-2 outline-offset-2 outline-accent";
  }
  if (current === "path") {
    return collapsed
      ? "outline-1 outline-offset-8 outline-border-strong"
      : "outline-1 outline-offset-2 outline-border-strong";
  }
  return "";
}

/** What a row's edited mark draws its element with (`EditedMark`): `data-node-edited`, and the
 *  page's chrome, since ` · edited` is the page's own word. The outline's row draws it in its
 *  metadata, and the Verification view's row of a node an address named after its kind
 *  (`VerificationFilterBody.tsx`'s `OtherRow`). */
export const NODE_EDITED_MARKS: Readonly<Record<string, string>> = freeze({
  "data-node-edited": "",
  ...pageChrome,
});

interface NodeMetadataValues {
  readonly kind?: KindValue;
  readonly kindGlyph?: string;
  readonly author?: PersonValue;
  readonly time?: TimeValue;
}

/** Shared domain values only; each real row draws them in its foundation-owned places. */
export function nodeMetadataOf(
  node: TreeNode,
  author: { readonly kind: AuthorKind; readonly name: string }
): NodeMetadataValues {
  if (node.child !== undefined) return {};
  const time = node.at === undefined ? "" : shortDay(node.at);
  const requirement = node.type === "requirement" && !isStatement(node);
  return {
    kind:
      UNTYPED[node.type] === true
        ? undefined
        : {
            kind: node.type,
            word: requirement ? BLOCK_TYPE_NAMES.requirement : NODE_TYPE_NAMES[node.type],
            dataAttributes: pageChrome,
          },
    kindGlyph: requirement ? undefined : GLYPH_TOKENS.types[node.type],
    author:
      author.kind === "unknown"
        ? undefined
        : {
            dataAttributes: authorText,
            kind: author.kind,
            name: author.kind === "agent" ? agentRoleWord(author.name) : author.name,
          },
    time:
      time === "" || node.at === undefined
        ? undefined
        : {
            dataAttributes: NODE_TIME_MARKS,
            dateTime: node.at,
            full: fullNodeTime(node.at),
            relative: time,
          },
  };
}

const NODE_TIME_MARKS = freeze({ "data-node-time": "", ...authorText });

/** Independent state, keeper and unsure facts, inside the foundation's reserved state place. */
export function NodeState({ context, node }: { context: boolean; node: TreeNode }): ReactNode {
  const agentText = useAgentText();
  const stateGlyphs: Readonly<Record<string, Readonly<Record<string, string>>>> =
    GLYPH_TOKENS.states;
  const stateGlyph = node.state === undefined ? undefined : stateGlyphs[node.type]?.[node.state];
  if (node.child !== undefined) return null;
  return (
    <>
      {node.state === undefined ? null : (
        <span
          className={`inline-flex min-w-0 items-center gap-1 type-meta font-semibold ${context ? "text-text-muted" : stateTone(node)}`}
        >
          {stateGlyph === undefined ? null : (
            <NodeGlyph className="size-3 shrink-0" token={stateGlyph} />
          )}
          <span
            className="min-w-0 [overflow-wrap:anywhere]"
            data-node-state={node.state}
            {...pageChrome}
          >
            {nodeStateWord(node.state)}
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
        <span className="type-meta text-text-muted" data-node-unsure="" {...pageChrome}>
          {CONTROL_LABELS.unsure}
        </span>
      ) : null}
    </>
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
    <ul className="my-1 type-body" data-node-options="" ref={list}>
      {(node.options ?? []).map((option) => {
        const picked = chosen.has(option.label);
        const words = (
          <>
            <span aria-hidden="true" className="w-3 shrink-0 text-center type-meta" {...pageChrome}>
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
                <span className={node.waiting ? "font-normal" : "font-normal text-text-muted"}>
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
                      ? "font-semibold text-text"
                      : node.waiting
                        ? "bg-attention-tint text-attention"
                        : "text-text-muted"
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
              // and opens the row it is drawn on (decision 120).
              <Button
                aria-pressed={picks.includes(option.label)}
                className="w-full justify-start text-left aria-pressed:font-semibold"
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
                variant="ghost"
              >
                <ReferenceHostIs host="control">
                  <span
                    className={`flex min-w-0 flex-1 items-baseline gap-2 ${
                      node.waiting ? "bg-attention-tint text-attention" : "text-text-muted"
                    }`}
                  >
                    {words}
                  </span>
                </ReferenceHostIs>
              </Button>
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
    <p
      className="flex min-w-0 flex-wrap items-center gap-x-4 type-meta text-text-muted"
      data-row-acts=""
    >
      {acts.map(({ act, label, run }) => (
        <Button
          data-row-act={act}
          key={act}
          onClick={run}
          onMouseDown={(event) => event.preventDefault()}
          tabIndex={tabStops ? undefined : -1}
          variant="ghost"
          {...pageChrome}
        >
          {label}
        </Button>
      ))}
      {reference === undefined ? null : (
        <Button
          data-row-copy=""
          onClick={() => copy(reference)}
          onMouseDown={(event) => event.preventDefault()}
          tabIndex={tabStops ? undefined : -1}
          variant="ghost"
          {...pageChrome}
        >
          {CONTROL_LABELS.copy_reference}
        </Button>
      )}
      {status === "idle" ? null : (
        <span
          aria-live="polite"
          className={status === "copied" ? "text-success" : "text-danger"}
          {...pageChrome}
        >
          {status === "copied" ? ANSWER_LINES.copied : ANSWER_LINES.copy_failed}
        </span>
      )}
    </p>
  );
}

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
  focused,
  node,
  own,
  tabStops = false,
}: {
  answerer: string;
  /** Whether the row holds the focus (`RowText`'s `focused`). */
  focused: boolean;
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
      className={`mt-1 flex min-w-0 flex-col ${own ? "border-l-2 border-text pl-3" : ""}`}
      data-node-answer=""
    >
      <p className="flex min-w-0 flex-wrap items-center gap-x-2 type-meta text-text-muted">
        <span {...pageChrome}>{CONTROL_LABELS.answer}</span>
        <span className="inline-flex items-center gap-1" data-answer-author="">
          <NodeGlyph className="size-3 shrink-0" token={GLYPH_TOKENS.authors[kind]} />
          {answerer === "" ? null : (
            <Person
              avatar={false}
              className={own ? "font-semibold" : undefined}
              value={{ dataAttributes: authorText, kind, name: answerer }}
            />
          )}
        </span>
      </p>
      {node.options !== undefined || answer.selected.length === 0 ? null : (
        <AnswerChoices answer={answer} source={node.source} tabStops={tabStops} />
      )}
      {answer.text === "" ? null : (
        <div
          className="type-prose text-text"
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
    <ul className="flex min-w-0 flex-col type-body text-text" ref={list}>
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
 *  (the prototype's `.trail`): the chips naming what it also sits under and what it points at,
 *  each with the page's word for its tie where the model gives one, and the one word each gap is
 *  known by, which its body says in full (R4, R10, ruling 5). */
export function NodeEdges({
  node,
  tabStops = false,
}: {
  node: TreeNode;
  /** Whether a chip's link keeps its place in the tab order (`NodeRow`'s `tabStops`). */
  tabStops?: boolean;
}): ReactNode {
  // A chip reads a role by the issue the node's record is on, as the node's own words do.
  const issue = node.source?.issue;
  return (
    <>
      {node.alsoUnder.map((chip) => (
        <NodeReference
          chip={chip}
          issue={issue}
          key={`also:${chip.ref}`}
          label={CONTROL_LABELS.also_under}
          tabStops={tabStops}
        />
      ))}
      {node.chips.map((chip) => (
        <NodeReference
          chip={chip}
          issue={issue}
          key={chip.ref}
          label={chip.label}
          tabStops={tabStops}
        />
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
function NodeReference({
  chip,
  issue,
  label,
  tabStops,
}: {
  chip: NodeChip;
  issue: string | undefined;
  label?: string;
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
    ambiguous || gone || word !== undefined || blockLine || citation !== undefined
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
  const words = ambiguous ? chip.ref : (word ?? name);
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
    ambiguous || word !== undefined ? (
      words
    ) : deletedLine !== undefined ? (
      // Each part is held whole on its own line and the space between them may break, so in a
      // narrow row the deleted line moves to the next line inside the chip (the layout rule's
      // point 2, `packages/design/AGENTS.md`).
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
  // The page's word for a document is the page's, and a target's own words are its author's.
  const marks = word === undefined ? authorText : pageChrome;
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
        // chip, and Enter on it follows the link (R9, WCAG 2.1.1, `useTreeKeymap.ts`).
        <Link
          className="dispatch-inline-link font-medium whitespace-nowrap text-accent underline decoration-border-strong underline-offset-4"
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
 * The node's words are the row's own, drawn whole there with the rest of a cut text once the
 * body is open.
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
      className="mt-1 flex min-w-0 flex-col gap-1 type-body"
      data-node-body=""
      data-pinned={pinned ? "" : undefined}
    >
      <BodyAuthor author={author} />
      <NodeFacts facts={node.facts} tabStops={tabStops} />
      {node.gaps.map((gap) => (
        <p className="type-meta text-text-muted" key={gap} {...pageChrome}>
          {GAP_LINES[gap]}
        </p>
      ))}
      {node.counts === undefined ? null : (
        <p className="type-meta text-text-muted" {...pageChrome}>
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
        className="flex min-w-0 items-center gap-1 type-meta text-text-muted"
        data-author-kind={author.kind}
        data-node-author=""
      >
        <NodeGlyph className="size-3 shrink-0" token={GLYPH_TOKENS.authors.unknown} />
        <Person
          avatar={false}
          value={{ dataAttributes: pageChrome, kind: "unknown", name: author.name }}
        />
      </p>
    );
  }
  if (author.kind !== "agent" || agentRoleWord(author.name) === author.name) return null;
  return (
    <p
      className="flex min-w-0 items-center gap-1 type-meta text-text-muted"
      data-node-author-title=""
    >
      <NodeGlyph className="size-3 shrink-0" token={GLYPH_TOKENS.authors.agent} />
      <Person
        avatar={false}
        value={{ dataAttributes: authorText, kind: "agent", name: author.name }}
      />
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
      <Button
        onClick={onPin}
        // A press leaves the focus where it is, as the row's other press controls do: "Let
        // close" on a row that does not hold the focus would take it, close the body under the
        // pointer and drop the focus to the page (decision 141).
        onMouseDown={(event) => event.preventDefault()}
        tabIndex={tabStops ? undefined : -1}
        variant="ghost"
        {...pageChrome}
      >
        {pinned ? CONTROL_LABELS.let_close : CONTROL_LABELS.keep_open}
      </Button>
    </p>
  );
}

/**
 * The control under cut words (ruling 1): "more · N words", `hidden` the words the cut holds
 * back, which draws the rest in place, and "less" once `opened` holds. A press on it leaves the
 * focus where it is: focusing the row would draw the words whole under the pointer and move the
 * control before the press ends, so the press would land on nothing. It is out of the tab order
 * unless `tabStops` holds. A row of the outline and `CutWords` draw it, and so can any view that
 * cuts a node's words; `className` adds the place it takes in its own box.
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
    <Button
      className={className}
      data-node-more=""
      onClick={onToggle}
      onMouseDown={(event) => event.preventDefault()}
      tabIndex={tabStops ? undefined : -1}
      variant="ghost"
      {...pageChrome}
    >
      <span>
        {opened ? (
          CONTROL_LABELS.read_less
        ) : (
          <>
            {CONTROL_LABELS.read_more} · <span {...authorText}>{hidden.toLocaleString()}</span>{" "}
            {CONTROL_LABELS.read_more_words}
          </>
        )}
      </span>
    </Button>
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
