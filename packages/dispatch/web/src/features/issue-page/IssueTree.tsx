import { useQuery } from "@tanstack/react-query";
import {
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { useNavigate } from "react-router-dom";

import { myRepliesOwnerQuery, whoAmIQuery } from "../../api/queries";
import type { Artifact, DisplayTree } from "../../api/types";
import { isHuman } from "../../hooks/useIsHuman";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  firstBlockOnScreen,
  keepTheReadersPlace,
  moveTheScroll,
  scrollportHeight,
  scrollportTop,
  thePageLeftItThere,
  whatScrolls,
  whereTheReaderIs,
} from "../doc/readers-place";
import {
  movesTheReader,
  THE_READERS_EVENTS,
  theReaderIsScrolling,
  watchTheReadersScroll,
} from "../doc/readers-scroll";
import { EditedMark } from "../refs/PostMarks";
import { buildIssuePath } from "../refs/page-routes";
import { postDeletion } from "../refs/post-marks";
import { PublishedReferenceNames, type PublishedReferences } from "../refs/reference-names";
import { EVENT_FRESH } from "../refs/reference-target";
import { focusOnDocument } from "../shell/roving";
import { useMediaQuery } from "../shell/useDialog";
import { pointMarks } from "./current-point";
import { ChangeDraftsProvider } from "./DecisionActions";
import { type FocusedNode, useSetFocusedNode } from "./focused-node";
import {
  bringOnScreen,
  FOOT_BOX,
  FOOT_HEIGHT_PROPERTY,
  IDENTITY_HEIGHT_PROPERTY,
  publishedHeight,
} from "./identity-block";
import { pathToTarget } from "./issue-address";
import type { TreeNode } from "./issue-tree";
import { DETAILS_ATTRIBUTE } from "./margin-slot";
import { DeletedLine, lineOrKindWord, useNodeLine } from "./node-line";
import { useFocusBranch, useTakeOutlineRequest } from "./outline-request";
import { threadMarks } from "./outline-thread-read";
import {
  conversationItem,
  LANDING_WAIT_MS,
  type LandingSight,
  newOwnNode,
  readerWrote,
  useOutlineWriter,
} from "./outline-writer";
import { editNote, NoteOwnAct, noteAfterDraw, type OwnAct } from "./own-act";
import { authorText, pageChrome } from "./page-structure";
import { CONTROL_LABELS, nodeStateWord } from "./page-words";
import { type Press, trackPress, usePressFocus } from "./press-focus";
import { abortOnReaderAct } from "./reader-acts";
import {
  type Arrival,
  arriveUntil,
  arriveWhileWaiting,
  cancelNext,
  useRowPaint,
} from "./row-paint";
import { LAID_OUT_ATTRIBUTE, layoutLandingRows, useDrawingRows } from "./row-paint-layout";
import { FAILED_READ_RETRY, FailedReadLine } from "./slots/failed-read-line";
import { useFollowing } from "./slots/following";
import { CYCLE_STATES, EVERYTHING, TreeRows } from "./TreeRows";
import {
  type FocusedRowNote,
  focusedRowIn,
  focusedRowNote,
  focusIsLoose,
  NODE_ROW,
  nearestRowIn,
  nodeRowSelectorOf,
  rowSelectorOf,
} from "./tree-focus";
import {
  DRAWN_LEVELS,
  type DrawnRow,
  NARROW_LEVELS,
  NOTHING_OPENED,
  type OpenedBranches,
  pathTo,
  treeRows,
  zoomBreadcrumb,
} from "./tree-fold";
import { everythingOpened, nodesInOrder, rowKeyOf } from "./tree-keys";
import { type FailedRead, NO_FAILED_READS } from "./tree-read-state";
import { type OnEditing, useNodeEditing } from "./useNodeEditing";
import { moveToRow, useTreeKeymap } from "./useTreeKeymap";

/**
 * The issue's body: one folded tree of its nodes.
 *
 * The model is `issue-tree.ts`'s, the view of it the page or a filter draws is `presets.ts`'s
 * and the fold is `tree-fold.ts`'s, all three pure; this holds what only a reader's page can
 * hold - what they opened, what they pinned, and where the focus is. The rows themselves are
 * drawn by `TreeRows.tsx` and the caret in a node's own text is `useNodeEditing.ts`'s.
 *
 * The tree is the one body the page and every filter draw: the page hands it the tree its view
 * left. The issue is never a row: the header is the issue, so the outline's first row is the
 * first node under it. A filter draws its own kinds as rows and no other, each drawn whole at
 * every width, its parent a line on it where that parent is no row. A row drawn to place the
 * filter's own - a requirement under Verification - is context, faint and marked, and reached
 * by the arrow keys like any other row.
 *
 * The tree answers the WAI-ARIA tree pattern's roles and properties and keeps one tab stop: the
 * focused row is the only row that takes the focus, and the keys that move it are
 * `useTreeKeymap.ts`'s. A press on a row opens its body once the press is over, so nothing moves
 * under the pointer while it is held, and a press on another control of the page keeps the body
 * the focus opened drawn until that press has ended and its click has landed
 * (`useReleaseFocus`), so nothing moves under a press on that control either; the focus leaving
 * by Tab or a script lets the row go at once. A key that has nowhere to go says so at the row it
 * was pressed on, until the reader's next key or move.
 *
 * The page opens with the focus on the first open question that waits on the reader, its path
 * unfolded and its row in the viewport, whatever reads failed: the issue's own read brings its
 * open asks as the asks' read brings every ask, so such a question is drawn while the asks' read
 * stands failed where the issue's read holds it. Where none is drawn and a read the rows come
 * from stood failed as the reads settled, it opens on a failed read's Retry, over the tree, since
 * the question that waits may be what the read failed to bring: the asks' where they failed,
 * which bring the questions the issue's read does not hold, else the first such read's. A Retry
 * whose line leaves before the focus has come to it, its read answered, hands the opening on by
 * the same rule: to the question that waits where the reads now draw one, else to the next such
 * read's Retry. Where none of those is, it opens on the outline's first row. A write from the
 * line at the foot takes the reader to what they wrote once its read has drawn it, its branch
 * unfolded (`outline-writer.tsx`'s `Landing`).
 *
 * Below 1024 px the page with no filter on is read one node at a time: the path down to the node
 * the reader is on is a breadcrumb, and the outline draws that node and one level below it, and
 * every path the frontier holds open whatever its depth; a branch's fold control there zooms
 * into it. From 1024 px up the outline draws three levels below the node it is rooted at.
 */
export function IssueTree({
  addressActs,
  addressKey,
  artifacts,
  context,
  emptyLine,
  failedReads = NO_FAILED_READS,
  filtering,
  focusReveal,
  holdsEscape,
  isClosed,
  landingReport,
  onEditing,
  point,
  published,
  readsHeld = true,
  readsSettled = true,
  request,
  reveal,
  root,
  rootRow,
}: {
  /** The reader's acts since they followed the address (`addressKey`): a controller the page
   *  starts as each following is drawn and the reader's first act since aborts
   *  (`slots/body.tsx`). A landing whose following saw an act before the address's row drew does
   *  nothing to the page: the row takes no focus and the page does not scroll to it, so the
   *  focus and the page stay where the reader put them. Left out, the landing reads the reader's
   *  acts from the moment its row is drawn. */
  addressActs?: RefObject<AbortController | undefined>;
  /** Which following of the address `reveal` comes from (`useFollowing`, the location's key with
   *  its address), a new one at each link followed - one followed again to the address
   *  the reader is at among them - the entry's own one again at Back and Forward, and the same
   *  one at every render of it. The tree lands on the address's node once per key it has not
   *  landed on last (`slots/body.tsx`; left out, once per node): Back to an entry past a link
   *  that named another node lands again, and Back past one that named no node does not. */
  addressKey?: string;
  /** Each artifact of the issue by its slug, which is how a node names the document it is or
   *  belongs to (`issue-artifacts.ts`). */
  artifacts: ReadonlyMap<string, Artifact>;
  /** The ids of the rows the view draws as context, faint and marked. */
  context: ReadonlySet<string>;
  /** What the page says where the preset's query matched nothing under the issue, drawn only
   *  where it is given and while the reads are held (`readsHeld`). */
  emptyLine?: string;
  /** Each read the tree's rows or their names come from that stands failed
   *  (`outline-reads.ts`), in the order the page gives them: each is drawn as its line, with a
   *  Retry that asks that read alone again, over the tree and never in it (`FailedReadLine`).
   *  The rows the reads hold stay drawn under them. Where no question that waits on the reader
   *  is drawn as the reads settle (`readsSettled`) and one the rows come from stands failed, the
   *  page opens on a line's Retry: the asks' line's where it is one of them (`bringsQuestions`),
   *  else the first such line's. None unless the page gives them. */
  failedReads?: readonly FailedRead[];
  /** Whether the preset or its query filters the tree (`presets.ts`'s `PresetView.filtering`):
   *  while one does, every branch of the view it left is drawn open, and while nothing filters
   *  the fold is the frontier's alone. */
  filtering: boolean;
  /** Whether the tree puts the focus on the node the address names, which the outline always
   *  does (`slots/body.tsx`). */
  focusReveal: boolean;
  /** Whether the page takes Escape from a row before the outline is left: a filter by words to
   *  clear or a filter to turn off comes first in the key table's order (`slots/body.tsx`). */
  holdsEscape: boolean;
  /** Whether the issue is closed, which the writes a node's body offers are refused on. */
  isClosed: boolean;
  /** What the row the address lands on says once it has the focus, as a key's report is said at
   *  the row it was pressed on, until the reader's next key or move: that the thread of the turn
   *  the address names is in the history in Details, where the outline draws no row for that
   *  turn and `reveal` is the chain to its nearest drawn ancestor (`slots/body.tsx`). */
  landingReport?: string;
  /** The document the reader is editing a node of here, so the page draws that document's one
   *  editor rather than leaving the row with nothing to put a caret in, and hands that editor to
   *  the row; `undefined` whenever the reader is editing nothing. */
  onEditing: OnEditing;
  /** The ids from the issue down to the conversation's current point (`current-point.ts`'s
   *  `useCurrentPoint`, R12), read from the whole tree rather than from the view, so a filter
   *  does not move it. Undefined draws no mark. */
  point?: readonly string[];
  /** What the page publishes of its one batched read (`useIssueTree.ts`'s `published`), which
   *  the tree hands every row and crumb it draws in the render that draws it
   *  (`PublishedReferenceNames`): a reference the page is asking for waits on the page's answer
   *  from a row's first render, rather than being read again by the row (R8). The page publishes
   *  it to the names store as well, which names each target. Every caller hands it, so no tree
   *  draws a row that reads what its page asks for. */
  published: PublishedReferences;
  /** Whether each read the tree's nodes come from holds an answer, which a failed read never
   *  does: the six reads - the coverage, the decisions, the results, the asks, the comments and
   *  the messages - and each document's blocks (`outline-reads.ts`'s `readsHeld`). Until then a
   *  node the tree lacks may not have arrived yet, so a tree with no node draws no `emptyLine`,
   *  and `q` and `w` with nowhere to go say nothing (`useTreeKeymap.ts`). The names are no part
   *  of it: the page gives no `emptyLine` that reads the nodes' words until they are held
   *  (`slots/body.tsx`). Held unless the page says otherwise. */
  readsHeld?: boolean;
  /** Whether every read the tree's rows come from has answered, with its data or its failure
   *  (`outline-reads.ts`): the page's first focus waits for it, so it lands once, where every
   *  read the rows come from has drawn them; a later read that draws rows above it takes no
   *  focus from it. Settled unless the page says otherwise. */
  readsSettled?: boolean;
  /** What the Contents list last asked of the outline (`outline-request.tsx`): go to a node, and
   *  draw that node's branch alone while Focus branch is on, or the whole outline again once it
   *  is turned off. Each ask is acted on once (`useTakeOutlineRequest`). */
  request?: OutlineRequest;
  /** The chain down to the node the address names, the issue first: the tree unfolds it and
   *  puts the focus on its last node, once per address. */
  reveal: readonly TreeNode[] | undefined;
  /** The tree as the view left it. */
  root: TreeNode;
  /** Whether no filter is on (`presets.ts`'s `PresetView.rootRow`): the conversation, which is
   *  read one node at a time below 1024 px and which the page opens on what waits on the
   *  reader. A filter's rows are drawn whole at every width. */
  rootRow: boolean;
}): ReactNode {
  const [opened, setOpened] = useState<OpenedBranches>(NOTHING_OPENED);
  // The row whose body the focus opened: the row that holds the focus, or the one a press on
  // another control of the page took it from, until that press has ended (`useReleaseFocus`).
  const [focused, setFocused] = useState<string | undefined>(undefined);
  // Where the tree's one tab stop rests, which outlives the focus leaving it: Shift+Tab comes
  // back to the row the reader left, not to the first row.
  const [stop, setStop] = useState<string | undefined>(undefined);
  const [pinned, setPinned] = useState<ReadonlySet<string>>(() => new Set());
  // Focus branch is the page's, held above the tree with the Contents list's requests
  // (`outline-request.tsx`), and it outlives a view drawn in the tree's place where the zoom does
  // not: the tree drawn again as the view is turned off is a new one, and the request that zoomed
  // the one before was acted on already, so it drew every branch while the toggle read on. A tree
  // drawn while Focus branch is on is zoomed to the last request's node from its first render,
  // that node's branch alone, as the tree before it was (`branchAtMount`). It is no new request,
  // so it moves no focus: the reader is taken nowhere, and the opening stays inside the branch.
  const [focusBranch] = useFocusBranch();
  const branchAtMount = useRef(focusBranch ? request?.id : undefined);
  const [zoom, setZoom] = useState<string | undefined>(branchAtMount.current);
  // How much of the whole tree the cycle key draws: its first lines, their bodies down to the
  // second level, then everything.
  const [cycle, setCycle] = useState(0);
  // The branches the reader folded while the cycle's last state draws every branch. That state
  // holds the reader's earlier folds apart, so a fold made in it recorded a fold nobody saw: Left
  // on an open row and the row's fold control did nothing visible, and Left never reached the
  // parent. Each fold made there is drawn folded at once, every other row still drawn, and joins
  // the reader's own folds (`unfold`), so the cycle's first state, which the next press brings
  // back, keeps it.
  const [foldedInEverything, setFoldedInEverything] = useState<ReadonlySet<string>>(NO_FOLDS);
  // The node a key is taking the reader to, once the row it asked for is on the page: the row of
  // it the key named (`row`), or the node's first row where the key named none. The move is the
  // reader's until they move on: they act (`wantedActs`), or the focus goes from where the key
  // found it (`wantedFrom`) to anything that holds it.
  const [wanted, setWanted] = useState<{ readonly id: string; readonly row: string | undefined }>();
  const wantedActs = useRef<AbortController | undefined>(undefined);
  const wantedFrom = useRef<Element | null>(null);
  useEffect(() => () => wantedActs.current?.abort(), []);
  const want = useCallback((id: string, row?: string) => {
    wantedActs.current?.abort();
    wantedActs.current = abortOnReaderAct();
    wantedFrom.current = document.activeElement;
    setWanted({ id, row });
  }, []);
  // The last zoom the reader made, which the effect that places a zoom places once its rows and
  // the focus are on the page (`zoomTo`): whether it draws the crumb line (`lined`). Each zoom is
  // a new value, so a zoom made before the last one's placing has been drawn is placed too, and
  // each is placed once.
  const [zoomMade, setZoomMade] = useState<{ readonly lined: boolean }>();
  // What a key reported when it had nowhere to go, and the row it was pressed on: the row draws
  // it, so the reader reads it where they are, and the next key, move or leaving the tree lets
  // it go. `row` is undefined where the key was pressed with no row focused.
  const [report, setReport] = useState<{ readonly line: string; readonly row?: string }>();
  // A filter's rows are drawn whole at every width: they are its own kinds alone, a level or two
  // deep, and the one-node-at-a-time reading is the conversation's.
  const zoomed = useMediaQuery(ZOOMED_TREE_QUERY) && rootRow;
  const setFocusedNode = useSetFocusedNode();
  const writer = useOutlineWriter();
  const navigate = useNavigate();
  const takeRequest = useTakeOutlineRequest();
  // The reader, whose own new words a write from the line takes them to.
  const principal = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data;
  const reader = principal?.login;
  const body = useRef<HTMLDivElement | null>(null);
  const readersRowKeeper = useRef<ReadersRowKeeper | undefined>(undefined);
  const { paint, pending } = useRowPaint();
  // The row the reader is at keeps its place on screen for the tree's life, whatever the rows
  // above it do to their height (`keepTheReadersRow`). It is made before the paint's own keeper
  // below, so its size observer is called first in a frame where both see a growth: it holds the
  // reader's row itself, and that keeper then finds the page moved by somebody else and writes
  // nothing.
  useEffect(() => {
    const tree = body.current;
    if (tree === null) return;
    const keeper = keepTheReadersRow(tree);
    readersRowKeeper.current = keeper;
    return () => {
      readersRowKeeper.current = undefined;
      keeper.dispose();
    };
  }, []);
  useEffect(() => {
    const tree = body.current;
    if (pending && tree !== null) return keepTheReadersPlace(tree);
  }, [pending]);
  const crumbLine = useRef<HTMLParagraphElement | null>(null);
  // The failed reads' lines over the tree, and the one whose Retry the page opens on where no
  // question that waits on the reader is drawn (`opening`): the asks', which bring the questions
  // the issue's own read does not hold, where it is one of them, else the first whose read the
  // rows come from; -1 where none of them is.
  const lines = useRef<HTMLDivElement | null>(null);
  const asksLine = failedReads.findIndex((read) => read.bringsQuestions);
  const retryLine = asksLine !== -1 ? asksLine : failedReads.findIndex((read) => read.placesRows);
  const reportHere = useCallback((line: string) => {
    if (line === "") {
      setReport(undefined);
      return;
    }
    const row = focusedRowIn(body.current)?.dataset.rowKey;
    // The same words at the same row keep the report as it is: a key held at the tree's end says
    // its words at every repeat, and each new report drew the whole tree again for nothing.
    setReport((held) =>
      held?.line === line && held.row === row
        ? held
        : { line, ...(row === undefined ? {} : { row }) }
    );
  }, []);
  // The node the reader last acted on themselves (`own-act.ts`'s `OwnAct`): a read that drops that
  // node's row is theirs (`heldRow`, below). Each tree drawn decides whether the note lasts
  // (`noteAfterDraw`).
  const ownAct = useRef<OwnAct | undefined>(undefined);
  const drawnRoot = useRef(root);
  drawnRoot.current = root;
  // A Keep names its decision's node by its address (`own-act.ts`), and an edit names the row it
  // was made in, with the row's block as the edit left it (`useNodeEditing.ts`).
  const noteWrite = useCallback((reference: string) => {
    const tree = drawnRoot.current;
    const node = nodesInOrder(tree).find((drawn) => drawn.reference === reference);
    if (node !== undefined) ownAct.current = { id: node.id, kind: "keep", node, root: tree };
  }, []);
  const noteEdit = useCallback((row: string, block: DisplayTree) => {
    const note = editNote(body.current, row, block, drawnRoot.current);
    if (note !== undefined) ownAct.current = note;
  }, []);
  const { edit, editing, stopEditing } = useNodeEditing({
    artifacts,
    container: body,
    onEditing,
    onOwnEdit: noteEdit,
    onReport: reportHere,
  });

  const target = reveal?.at(-1);
  // Each following of an address that names a node lands on that node's row (`addressKey`), so
  // a zoom the reader holds on a branch the node is outside of is left as the following is first
  // drawn, once for it: zoomed elsewhere, the tree drew no row for the node and the landing gave
  // up with nothing said. A zoom on the chain down to the node - the node itself or a branch
  // above it - draws its row, and stays.
  const landingKey = target === undefined ? undefined : `${addressKey ?? ""}:${target.id}`;
  const [zoomLeftFor, setZoomLeftFor] = useState<string | undefined>(undefined);
  if (focusReveal && landingKey !== zoomLeftFor) {
    setZoomLeftFor(landingKey);
    if (landingKey !== undefined && zoom !== undefined && !reveal?.some((up) => up.id === zoom)) {
      setZoom(undefined);
    }
  }
  // The branches of the address's path the reader folded since its landing (`landingKey`): each
  // is let go of the path's hold for that following. They are forgotten as soon as the page
  // follows anything else, so the next following holds the whole path again: Back and Forward
  // give an earlier entry's own location key back, and a fold kept under that key drew the node
  // that entry names nowhere, and its landing never landed.
  const [released, setReleased] = useState<{
    readonly ids: ReadonlySet<string>;
    readonly landing: string | undefined;
  }>({ ids: NO_FOLDS, landing: undefined });
  if (released.landing !== undefined && released.landing !== landingKey) {
    setReleased({ ids: NO_FOLDS, landing: undefined });
  }
  // The address's path and following as last drawn, which a fold reads (`unfold`).
  const pathHold = useRef<{ readonly ids: readonly string[]; readonly landing?: string }>({
    ids: [],
  });
  // Where the zoomed tree is rooted. Nothing chosen opens it on the issue itself, so a reader
  // on a phone sees the whole issue and can reach any branch of it; an address that names a
  // node opens it on that node's parent, so the node the address named is one of the rows.
  const on = zoom ?? (target === undefined ? root.id : (reveal?.at(-2) ?? root).id);
  // A reader who zoomed into a node reads the tree from there: the node is the tree's root,
  // the path above it the breadcrumb, and everything below it folded as it was. Below 1024 px
  // the tree is always rooted somewhere, the issue itself until the reader zooms (`on`).
  const rootedAt = zoomed ? on : zoom;
  const rootedPath = (rootedAt === undefined || rootedAt === root.id
    ? undefined
    : pathTo(root, rootedAt)) ?? [root];
  const rooted = rootedPath.at(-1) ?? root;
  // The node the rows are drawn from where that is not the issue: the zoom's own row, which is
  // drawn open by definition. Undefined where the tree is drawn from the issue, which is no row.
  const zoomRoot = rooted.id === root.id ? undefined : rooted.id;
  // What a filter opens: every branch of the view it left, since the view holds only its
  // matches and the chain above each, so each branch is the path down to a match and the view
  // draws what it matched rather than its context rows alone. It opens them at every depth, as
  // the address's own path is, so a match below the drawn levels is a row of its own rather
  // than a count (`tree-fold.ts`'s `DRAWN_LEVELS`). The reader's own hand outranks it, so a
  // branch they folded shut stays shut.
  const filtered: OpenedBranches = filtering
    ? { ...everythingOpened(rooted), closed: opened.closed }
    : opened;
  // The address's own node is unfolded to whatever the reader has opened by hand, at every
  // depth: a `#b-` fragment names a block of a document the page opens folded. A branch of
  // that path the reader folded shut is opened again, since the row the address names is
  // drawn nowhere while anything above it is closed - which is the one thing the filter's own
  // opens do not do. The hold is there to land the reader: a branch of the path they fold
  // after it, and every branch below it on the path, is theirs to fold for that following
  // (`released`), since held open it recorded a fold that drew nothing and Left said nothing.
  const path = reveal ?? [];
  pathHold.current = { ids: path.map((above) => above.id), landing: landingKey };
  const releasedHere = released.landing === landingKey ? released.ids : NO_FOLDS;
  const heldPath =
    releasedHere.size === 0 ? path : path.filter((above) => !releasedHere.has(above.id));
  /** `closed` with the address's own path, as it is held, taken out of it. */
  const openPath = (closed: ReadonlySet<string>): ReadonlySet<string> =>
    heldPath.length === 0 || closed.size === 0
      ? closed
      : withoutIds(
          closed,
          heldPath.map((above) => above.id)
        );
  const shown: OpenedBranches =
    heldPath.length === 0
      ? filtered
      : {
          branches: new Set([...filtered.branches, ...heldPath.map((above) => above.id)]),
          closed: openPath(filtered.closed),
          deeper: new Set([...filtered.deeper, ...path.map((above) => above.id)]),
        };
  // The fold is seeded with the path the breadcrumb holds, so a row is keyed by its path from
  // the issue whether or not the reader has zoomed: a body they pinned, the row they are
  // editing and the tree's one tab stop are held by that key, and a zoom either way leaves
  // them where they are (`rowKeyOf`).
  const rootedAbove = rootedPath.slice(0, -1).map((one) => one.id);
  // In the cycle's last state the address's own path is opened over the reader's folds there,
  // as `shown` opens it over their other folds.
  const drawn = treeRows(
    rooted,
    cycle === EVERYTHING
      ? { ...everythingOpened(rooted), closed: openPath(foldedInEverything) }
      : shown,
    rootedAbove,
    zoomed ? NARROW_LEVELS : DRAWN_LEVELS
  );
  // The issue is no row: the header is the issue, so the nodes under it are the tree's top
  // level, with no filter on as under one. A zoom into a node keeps that node's own row, which
  // is the node the reader reads from there.
  const head = drawn[0];
  const rows =
    head?.kind === "node" && head.node.id === root.id
      ? drawn.slice(1).map((row) => ({ ...row, level: row.level - 1 }))
      : drawn;
  const breadcrumb: readonly TreeNode[] =
    rootedAt === undefined ? [] : zoomBreadcrumb(root, rootedAt);
  // Where each thread of the issue is marked read in the reader's Inbox: its newest write's row.
  const threads = useMemo(() => threadMarks(root), [root]);
  // Own the unread-set read before any row's deferred mount, as ThreadsView does for its
  // records. A ThreadReadMark then joins this read instead of starting it in a later paint task.
  // Its dwell still starts only when the marker on the drawn row is visible. The marks read its
  // answer and the tree reads none of it, so an answer redraws the marks and not the whole tree
  // (`notifyOnChangeProps`); the read is fetched, and fetched again on its events, all the same.
  const marking = rows.some((row) => row.kind === "node" && threads.has(row.node.id));
  useQuery({
    ...myRepliesOwnerQuery({ issue: root.id }),
    ...EVENT_FRESH,
    enabled: marking && isHuman(principal),
    notifyOnChangeProps: [],
  });
  // The rows that carry the conversation's current point (R12). `rows` is a new list at every
  // render, so there is nothing to memoise this on.
  const points = pointMarks(rows, point);

  // A row the page takes the reader to of its own accord - the node an address names, the open
  // question the page opens on - takes the focus while the outline's other reads are still
  // arriving, and each pushes it down the page, out of sight: the row is focused *and on
  // screen*, and held there until the reader acts or the focus leaves it (`holdOnScreen`), one
  // row at a time. It takes it in the frame after the commit that draws it (`landOnRow`), and
  // until then the landing is what this holds.
  const onScreenHold = useRef<AbortController | undefined>(undefined);
  useEffect(() => () => onScreenHold.current?.abort(), []);
  // The open question the page opens on where its row is not drawn yet, whose row is held once
  // the render that unfolds the path to it has drawn it and given it the focus (`unfoldTo`). The
  // reader acting before then lets it go. A question already drawn is landed on as an address's
  // node is (`landOnRow`).
  const holdOnFocus = useRef<string | undefined>(undefined);
  // The outline's first row the page opens on where no question waits on the reader, which does
  // not place itself on screen while it holds that focus (`NodeRow`'s `placesItself`): its body
  // opens with the focus, and the page's one rule puts a row taller than the screen at its
  // top under the band: the page opened scrolled past its header - 89 px at 1440 by 900 and
  // 161 px at 390 by 664 on a long answered question - where it is to stay at 0 px. The
  // opening names the row in `openingRow` while it focuses it, which tells that focus from every
  // other; the reader's first act, or the focus going to any other row or out of the tree, ends
  // it. The row a zoom leaves the reader on is the other that does not place itself, until the
  // reader's next act (`zoomTo`); `zoomLanding` tells the focus a zoom key gives a row, from the
  // key until the zoom is placed, from every other.
  const [unplaced, setUnplaced] = useState<string | undefined>(undefined);
  const openingRow = useRef<string | undefined>(undefined);
  const zoomLanding = useRef(false);

  const takeFocus = useCallback(
    (row: string, node: TreeNode) => {
      setFocused(row);
      setStop(row);
      setUnplaced(row === openingRow.current || zoomLanding.current ? row : undefined);
      // A move to a row is the reader going on from what a key reported.
      setReport(undefined);
      setFocusedNode(focusedNodeOf(node));
      if (holdOnFocus.current === node.id) {
        holdOnFocus.current = undefined;
        const element = body.current?.querySelector<HTMLElement>(rowSelectorOf(row));
        if (element !== null && element !== undefined) holdInPlaceOf(element, onScreenHold);
      }
    },
    [setFocusedNode]
  );
  // The focus a press gives a row is taken once the press is over, and only while that row
  // still holds the focus; a key's move takes it at once (`usePressFocus`).
  const press = usePressFocus<{ readonly node: TreeNode; readonly row: string }>(
    ({ node, row }) => takeFocus(row, node),
    ({ row }) =>
      body.current?.querySelector(rowSelectorOf(row))?.contains(document.activeElement) === true
  );
  // The focus leaving the tree lets go of the row it left: its body, its focused look and its
  // own placing on screen, the opening's row and what a key reported. By Tab or a script it goes
  // at once, and for a press on something else of the page once that press has ended and its
  // click has landed (`useReleaseFocus`, which keeps them while a row is being edited, until the
  // editing ends with the focus out of the tree, and through a press outside the tree, so nothing
  // moves under it).
  const leave = useCallback(() => {
    setFocused(undefined);
    setUnplaced(undefined);
    setReport(undefined);
  }, []);
  const releaseFocus = useReleaseFocus({ editing: editing !== undefined, onLeave: leave });
  // What the twisty and the arrow keys do to one branch. Folding a branch is held as its own
  // set and not as the absence of an opened one: the fold draws the reasoning and the path to
  // an open question of its own accord, so a reader folding one of those shut has nothing to
  // delete and their Fold would do nothing (`tree-fold.ts`'s `closed`).
  const unfold = useCallback(
    (id: string, open: boolean) => {
      setOpened((held) => {
        const branches = new Set(held.branches);
        const closed = new Set(held.closed);
        if (open) {
          branches.add(id);
          closed.delete(id);
        } else {
          branches.delete(id);
          closed.add(id);
        }
        return { branches, closed, deeper: held.deeper };
      });
      // A fold of a branch the address's path holds open lets that branch, and the path below
      // it, go of the hold for this following, so the fold is drawn.
      const { ids, landing } = pathHold.current;
      const at = open ? -1 : ids.indexOf(id);
      if (at !== -1) {
        setReleased((held) => ({
          ids: new Set([...(held.landing === landing ? held.ids : []), ...ids.slice(at)]),
          landing,
        }));
      }
      if (cycle !== EVERYTHING) return;
      setFoldedInEverything((held) => {
        const next = new Set(held);
        if (open) next.delete(id);
        else next.add(id);
        return next;
      });
    },
    [cycle]
  );
  const openDeeper = useCallback((id: string) => {
    setOpened((held) => ({
      branches: held.branches,
      closed: held.closed,
      deeper: new Set(held.deeper).add(id),
    }));
  }, []);
  const pin = useCallback((row: string) => {
    setPinned((held) => {
      const next = new Set(held);
      if (!next.delete(row)) next.add(row);
      return next;
    });
  }, []);
  // A zoom the reader makes - `.` and `,`, the arrows where the tree is read one node at a time,
  // a crumb - roots the tree at a node and draws the crumb line above its rows, which is placed
  // once they are drawn (`zoomMade`). The row it leaves the reader on - the one that keeps the
  // focus through it, a crumb's press included, or the one the key takes the focus to
  // (`zoomLanding`) - places nothing of its own from the render that draws the zoom until the
  // reader's next act, so nothing of the row's undoes where the line and the row are placed. A
  // zoom back out to the issue draws no line: the row it moves the focus to places itself as
  // every move's does, and the row that keeps the focus through it - `,` or Left on the zoom's
  // own row, or a press on the issue's crumb - is `zoomKept`, which the zoom places once the
  // whole outline is drawn (`zoomMade`), and lets go of then: held on, it kept alive a row a
  // later read had replaced.
  const zoomKept = useRef<HTMLElement | null>(null);
  const rootId = root.id;
  const zoomTo = useCallback(
    (id: string) => {
      setZoom(id);
      const lined = id !== rootId;
      const row = focusedRowIn(body.current);
      zoomLanding.current = lined;
      zoomKept.current = lined ? null : row;
      setZoomMade({ lined });
      setUnplaced(lined ? row?.dataset.rowKey : undefined);
    },
    [rootId]
  );

  // Unfolds a path down from the issue, `above`, zooming nowhere and moving no focus: each branch
  // of it is opened, and drawn whole past the drawn levels too (`OpenedBranches`'s `deeper`).
  const unfoldPath = useCallback((above: readonly string[]) => {
    setOpened((held) => ({
      branches: new Set([...held.branches, ...above]),
      closed: withoutIds(held.closed, above),
      deeper: new Set([...held.deeper, ...above]),
    }));
    // The cycle's last state draws its own folds and no other, so a branch the reader folded
    // there is opened again for the path too, or a key or address that goes to a node under
    // it found no row: nothing moved and nothing was said.
    setFoldedInEverything((held) =>
      above.some((one) => held.has(one)) ? withoutIds(held, above) : held
    );
  }, []);
  // Unfolds the path down to one node where the tree stands, zooming nowhere (`unfoldPath`), and
  // the row takes the focus once this render has drawn it. Answers the ids above the node, the
  // outermost first.
  const unfoldTo = useCallback(
    (id: string): readonly string[] => {
      const above = (pathTo(root, id) ?? []).slice(0, -1).map((node) => node.id);
      unfoldPath(above);
      want(id);
      return above;
    },
    [root, unfoldPath, want]
  );
  // Takes the reader to one node, wherever it is: the path down to it is unfolded, a zoom it
  // sits outside of is left, and the row takes the focus once this render has drawn it.
  const goToNode = useCallback(
    (id: string) => {
      const above = unfoldTo(id);
      // Where the tree is read one node at a time, the outline draws one level below the zoomed
      // node (`NARROW_LEVELS`), and deeper only along the frontier or a branch opened deeper
      // (`treeRows`), so a key that takes the reader to a node zooms to that node's parent: the
      // node itself is then one of the rows, whatever the zoom was and however deep it sits.
      // Leaving the zoom where it stood drew the second open question nowhere, and the key
      // reported nothing because the row it asked for was never on the page.
      // A zoom that already names the target is left alone: that is `.`, which zooms into the
      // focused node and then takes the reader to it (`useTreeKeymap.ts`'s `tree-zoom-in`),
      // and zooming to the parent there undid the zoom the key had just made.
      // Zooming out of a node the target sits outside of holds the issue's own id rather than
      // nothing chosen: nothing chosen falls back to where the tree opened (`on`, above), not
      // to the whole issue.
      setZoom((held) =>
        zoomed
          ? held === id
            ? held
            : (above.at(-1) ?? rootId)
          : held === undefined || held === id || above.includes(held)
            ? held
            : rootId
      );
    },
    [rootId, unfoldTo, zoomed]
  );
  /** The row of `id` where it is drawn already, focused where it stands; else `goToNode`, which
   *  unfolds the path to it and, where the tree is read one node at a time, zooms to it. */
  const reach = useCallback(
    (id: string) => {
      const row = body.current?.querySelector<HTMLElement>(nodeRowSelectorOf(id));
      if (row === null || row === undefined) goToNode(id);
      else row.focus();
    },
    [goToNode]
  );

  // The row a key took the reader to takes the focus once it is drawn, and until then it is drawn
  // before the rows nothing waits on, as the focus will leave it (`arriveWhileWaiting`). The
  // reader moving on before then ends the move, and the batch that draws the row finds it ended.
  useEffect(() => {
    if (wanted === undefined) return;
    const acts = wantedActs.current;
    if (
      acts === undefined ||
      acts.signal.aborted ||
      (document.activeElement !== wantedFrom.current && !focusIsLoose(body.current))
    ) {
      setWanted(undefined);
      return;
    }
    const named = wanted.row;
    const wantedRow =
      named === undefined
        ? nodeRowOf(rows, wanted.id)
        : rows.find((row) => rowKeyOf(row) === named);
    if (wantedRow === undefined) {
      setWanted(undefined);
      return;
    }
    const key = rowKeyOf(wantedRow);
    const row = body.current?.querySelector<HTMLElement>(rowSelectorOf(key));
    if (row === null || row === undefined) return arriveWhileWaiting(paint, key, true, acts.signal);
    setWanted(undefined);
    row.focus();
  }, [paint, rows, wanted]);

  // A zoom draws the crumb line above the rows it roots the tree at, and the line is the way
  // back out, so it is brought below the band that stays at the top by the page's one rule
  // (`bringOnScreen`). Nothing else places it: the row the zoom leaves the reader on keeps the
  // focus it held, or takes it where the key put it, so a row the page had put just under the
  // band kept its place and the line drawn above it stood under the band - at 390 by 664 px on
  // a long issue, the crumb line at -5 to 39 px under a band 51 px tall. The row is placed after
  // the line only where its first line is not on screen: placed by the page's rule, a row taller
  // than the room under the band went to its top just under the band and took the line back
  // under it, as it did again each time it grew - rows of 1,634 and 1,464 px left the line at
  // 15 to 59 and at -53 to 59 px under a band 51 px tall. Until the reader's next act the row
  // places nothing of its own (`zoomTo`). A zoom back out to the issue draws the whole outline
  // again around the row that kept the focus through it (`zoomKept`), which placed nothing of its
  // own: at 1440 by 900 px on a long issue it stood 2,000 to 40,000 px below the window until
  // the next key. It is brought on screen and held as the cycle key's row is (below); a row the
  // zoom moved the focus to is another element, which placed itself. This runs after the effect
  // above, which focuses the row a zoom key asked for, so the row it reads is that one.
  const zoomHold = useRef<AbortController | undefined>(undefined);
  const placedZoom = useRef(zoomMade);
  useEffect(() => () => zoomHold.current?.abort(), []);
  useEffect(() => {
    if (zoomMade === undefined || placedZoom.current === zoomMade) return;
    if (wanted !== undefined) {
      if (wantedActs.current?.signal.aborted === true) {
        placedZoom.current = zoomMade;
        zoomLanding.current = false;
        return;
      }
      // The node's rows are still to be drawn: the batch that draws one of them runs this again.
      const waiting = rows.filter((row) => row.kind === "node" && row.node.id === wanted.id);
      if (
        waiting.length > 0 &&
        body.current?.querySelector(nodeRowSelectorOf(wanted.id)) === null
      ) {
        return paint.awaitDraw(waiting.map(rowKeyOf));
      }
    }
    placedZoom.current = zoomMade;
    if (!zoomMade.lined) {
      const kept = zoomKept.current;
      zoomKept.current = null;
      if (kept === null || focusedRowIn(body.current) !== kept) return;
      bringOnScreen(kept);
      holdInPlaceOf(kept, onScreenHold);
      return;
    }
    zoomLanding.current = false;
    zoomHold.current?.abort();
    zoomHold.current = abortOnReaderAct(() => setUnplaced(undefined));
    const line = crumbLine.current;
    if (line !== null) bringOnScreen(line);
    const row = focusedRowIn(body.current);
    if (row !== null && !firstLineOnScreen(row)) bringOnScreen(row);
  }, [paint, rows, wanted, zoomMade]);

  // The cycle key draws bodies, or whole branches, above the focused row and moves no focus, so
  // nothing placed the row as the rows above it grew and pushed it off the screen: at 1440 by
  // 900 px on a long issue its top stood at 3,276, 3,991 and 694 px after the three presses. A
  // key that moves no focus still keeps the focused row on screen, as every move does, so once
  // the cycle's tree is drawn the row is brought on screen by the page's one rule and held there
  // while the rows above it still grow (`holdOnScreen`), as a row the page takes the reader to
  // is, until the reader's next act.
  const cycleDrawn = useRef(cycle);
  useEffect(() => {
    if (cycleDrawn.current === cycle) return;
    cycleDrawn.current = cycle;
    const row = focusedRowIn(body.current);
    if (row === null) return;
    bringOnScreen(row);
    holdInPlaceOf(row, onScreenHold);
  }, [cycle]);

  // The Contents list's asks, each acted on once. With Focus branch on, the outline is zoomed to
  // the node, which is then the tree's first row and takes the focus; turned off, the zoom is
  // left and the reader is taken to the node in the whole outline, as any other move takes them.
  // What was acted on is held by `outline-request.tsx`'s provider, above this tree, so a tree
  // drawn again - a view drawn in its place and turned off - does not move the reader again for
  // an ask made for the tree as it stood before.
  useEffect(() => {
    if (request === undefined || !takeRequest(request)) return;
    if (request.focusBranch && request.id !== undefined) {
      setZoom(request.id);
      want(request.id);
      return;
    }
    setZoom(undefined);
    if (request.id !== undefined) goToNode(request.id);
  }, [goToNode, request, takeRequest, want]);

  // The first row of the children's group, which their own address names (`issue-address.ts`'s
  // `pathToTarget`); undefined where the tree the view left holds no child.
  const firstChild = useMemo(
    () => pathToTarget(root, { id: root.id, kind: "children" })?.at(-1)?.id,
    [root]
  );
  useTreeKeymap({
    container: body,
    editing: editing !== undefined,
    holdsEscape,
    // `t h` takes the reader to the children's first row itself, each time it is pressed and
    // from any zoom (`reach`), and opens their own address too. The address alone moved the
    // focus once per address and only to a row the tree drew, so a second `t h` after the
    // reader moved on, or one pressed from a zoom that holds no child, moved nothing.
    // Where the tree holds no child the key is not offered.
    ...(firstChild === undefined
      ? {}
      : {
          onChildren: () => {
            reach(firstChild);
            navigate(buildIssuePath({ key: root.id, kind: "children" }));
          },
        }),
    // The folds made in the last state are the reader's own folds already (`unfold`), which the
    // state the key goes to draws, so the set of them starts empty at each press.
    onCycle: () => {
      setCycle((held) => (held + 1) % CYCLE_STATES);
      setFoldedInEverything(NO_FOLDS);
    },
    onEdit: edit,
    onEditEnd: stopEditing,
    onFold: unfold,
    // A key's move to a row the fold draws and the browser does not hold yet only waits for
    // that row's draw: it unfolds nothing and zooms nowhere (`want`).
    onFocusWhenDrawn: want,
    onOpenDeeper: openDeeper,
    onPin: pin,
    onReport: reportHere,
    onReveal: goToNode,
    onZoom: zoomTo,
    oneNodeAtATime: zoomed,
    readsHeld,
    rows,
    root,
    writer,
    // The node the rows are drawn from, not the zoom asked for (undefined for the issue where the
    // whole tree is drawn): a filter that leaves the zoomed node out, or a read that drops it,
    // draws from the issue while the zoom is kept for when the row comes back, and Left and `,`
    // there moved nothing and said nothing, since they read a zoom no row stood under.
    zoom: zoomed ? rooted.id : zoomRoot,
  });

  // The tree is one tab stop, and it rests where the reader last stood: before they have
  // touched it that is its first row, so Tab reaches the tree rather than passing it by, and
  // after they have left it that is the row they left, so Shift+Tab brings them back to it.
  const keys = rows.map(rowKeyOf);
  // The same keys as a set, which the stop and each mounted row are looked up in.
  const rowKeys = new Set(keys);
  const first = rows[0];
  const intendedStop =
    stop !== undefined && rowKeys.has(stop)
      ? stop
      : first === undefined
        ? undefined
        : rowKeyOf(first);
  // While that row's first draw is queued, keep one of the mounted rows in the tab order.
  const stopDrawn =
    intendedStop === undefined || body.current?.querySelector(rowSelectorOf(intendedStop)) !== null;
  const mountedStop = stopDrawn
    ? intendedStop
    : [...(body.current?.querySelectorAll<HTMLElement>(NODE_ROW) ?? [])].find((row) =>
        rowKeys.has(row.dataset.rowKey ?? "")
      )?.dataset.rowKey;
  const tabStop = mountedStop ?? intendedStop;
  // Keep this wait independent of focus cancellation: the tree must remain a tab stop. The wait
  // on the stop's row draws it before the rows nothing waits on (`RowPaint`'s `#next`). With no
  // mounted row yet, publish the next batch so one of its rows can take the stop.
  useEffect(() => {
    if (stopDrawn || intendedStop === undefined) return;
    return paint.awaitDraw(mountedStop === undefined ? undefined : [intendedStop]);
  }, [intendedStop, mountedStop, paint, stopDrawn]);

  // An address that names a node puts the focus on it, in the frame after the commit that draws
  // its row (`landOnRow`). The row is not on the page until the read that holds it has answered,
  // and the document the preset draws beside the tree mounts later still and can leave the focus
  // nowhere as it does, so this looks again on every tree the page draws and takes the focus
  // back whenever nothing holds it (`focusIsLoose`: the page itself, or the element the app
  // focuses at a page change, which holds the tree), until the reader's first act since they
  // followed the address (`addressActs`; `READER_ACTS`, which end `acts`). A reader who acted
  // before the row drew - the reads still out, a press on another control, a key, a turn of the
  // wheel - keeps the focus where they put it and the page where they had it: the landing does
  // nothing to the page - no focus, no scroll, no row's hold ended, no report - and the row is
  // drawn where it stands, the branches the address opens opened. Watched only from the row's
  // drawing, a row that drew late took the focus from the control they had moved to; brought on
  // screen alone, it took the page away from the place they had scrolled to or the row they had
  // moved to, and ended that row's hold. Whatever else holds the focus keeps it, and from the
  // reader's first act the focus is theirs wherever they put it, nowhere included - a second
  // Escape, a press on blank space: the effect takes it no more until the address is followed
  // again (`landingKey`: the following and the node), to this node or another. Keyed on the node
  // alone, a link to the node the reader had moved away from, followed again, landed nowhere; a
  // tree drawn again at the same following lands nowhere again. A tree drawn before the landing's
  // frame comes - a read answering - leaves that landing waiting (`landingAsked`): asked again, it
  // was put off by a frame at each render. The issue itself is no row: an address lands on it for
  // a turn of a thread the history holds (`agents-only.ts`) whose nearest drawn ancestor is the
  // issue (`slots/body.tsx`), and the row it lands on is then the tree's tab stop, where the tree
  // says what has no row of its own. What the landing says (`landingReport`) is said at the row
  // once it holds the focus: the focus moving there lets go of what was said before. The page's
  // own opening on its first row or its question (below) keeps its own rule.
  const taken = useRef<{ readonly acts: AbortController; readonly key: string } | undefined>(
    undefined
  );
  useEffect(() => () => taken.current?.acts.abort(), []);
  const landingAsked = useRef<
    { readonly row: HTMLElement; readonly signal: AbortSignal } | undefined
  >(undefined);
  // The row an address landed on, its top where the landing left it (`landOnRow`), and the
  // following it landed for (`landingKey`): a following of another address or entry, Back and
  // Forward among them, ends the place, since the browser puts that entry's page where it stood.
  const landingPlace = useRef<
    { readonly following: string; readonly row: HTMLElement; readonly top: number } | undefined
  >(undefined);
  const targetId = target?.id;
  // The key of the row the address names, which the landing lands on and the rows are drawn
  // outward from (`drawFrom`); undefined where the address names no node's row, the issue's
  // own included.
  const namedRow =
    targetId === undefined || targetId === rootId || !focusReveal
      ? undefined
      : nodeRowOf(rows, targetId);
  const namedKey = namedRow === undefined ? undefined : rowKeyOf(namedRow);
  // It runs after every render, so it looks again on every tree the page draws.
  useEffect(() => {
    if (landingKey === undefined || targetId === undefined || !focusReveal) return;
    const held = taken.current?.key === landingKey ? taken.current : undefined;
    const loose = focusIsLoose(body.current);
    if (held !== undefined && (held.acts.signal.aborted || !loose)) return;
    const landsOn = targetId === rootId ? tabStop : namedKey;
    if (landsOn === undefined) return;
    const row = body.current?.querySelector<HTMLElement>(rowSelectorOf(landsOn));
    if (row === null || row === undefined) {
      const acts = held === undefined ? addressActs?.current : held.acts;
      // The reader has acted since the following: the landing will do nothing to the page.
      if (held === undefined && acts?.signal.aborted === true) return;
      return arriveWhileWaiting(paint, landsOn, true, acts?.signal);
    }
    if (held === undefined) {
      taken.current?.acts.abort();
      const acted = addressActs?.current;
      if (acted?.signal.aborted === true) {
        // The landing ends as it starts: the reader has acted since the following, and the page
        // stays as they left it.
        taken.current = { acts: acted, key: landingKey };
        return;
      }
      taken.current = { acts: abortOnReaderAct(), key: landingKey };
    }
    // The landing on this row still waits for its frame.
    const asked = landingAsked.current;
    if (asked?.row === row && !asked.signal.aborted) return;
    const landed = landingReport === undefined ? undefined : () => reportHere(landingReport);
    const landing = landOnRow(row, onScreenHold, landed, (top) => {
      landingPlace.current = { following: landingKey, row, top };
    });
    // Drawn as the landing will leave it until its frame, or until the reader's act ends it.
    arriveUntil(paint, landsOn, true, landing.signal);
    landingAsked.current = { row, signal: landing.signal };
  });

  // Lay out the rows near both sides of the landing before reading its place. Rows above must
  // not grow in the frame after that read. Rows below must provide their real scroll room:
  // at their skipped height the page can clamp the correction, leaving the row too low for a
  // frame until those rows are laid out. Count actual heights, not a fixed number of rows.
  // Both render effects and batches without a tree render use the last committed landing inputs.
  // The rows no longer near the landing are let go of only after every read, by the write this
  // answers: each keeps the height it was last laid out at (`contain-intrinsic-block-size: auto`,
  // `styles.css`), so letting go moves no row, and a batch makes that write after the reads that
  // follow this one, which one layout then serves.
  const laidOut = useRef(new Set<Element>());
  const landingRow = useRef<{
    readonly acts: RefObject<AbortController | undefined> | undefined;
    readonly following: string | undefined;
    readonly key: string | undefined;
  }>({ acts: undefined, following: undefined, key: undefined });
  const placeLanding = useCallback((): (() => void) => {
    const { acts, following, key } = landingRow.current;
    const held = taken.current;
    const ended =
      acts?.current?.signal.aborted === true ||
      (held !== undefined && held.key === following && held.acts.signal.aborted);
    const element =
      ended || key === undefined ? null : body.current?.querySelector(rowSelectorOf(key));
    const previous = laidOut.current;
    const next =
      element === null || element === undefined
        ? new Set<Element>()
        : layoutLandingRows(element, previous);
    laidOut.current = next;
    const letGo = () => {
      for (const row of previous) {
        if (!laidOut.current.has(row)) row.removeAttribute(LAID_OUT_ATTRIBUTE);
      }
    };
    const place = landingPlace.current;
    if (place === undefined) return letGo;
    if (ended || place.following !== following || !place.row.isConnected) {
      landingPlace.current = undefined;
      return letGo;
    }
    const moved = place.row.getBoundingClientRect().top - place.top;
    if (moved !== 0) moveTheScroll(place.row, moved);
    return letGo;
  }, []);
  useLayoutEffect(() => {
    paint.drawFrom(namedKey, keys);
    landingRow.current = { acts: addressActs, following: landingKey, key: namedKey };
    placeLanding()();
  });

  // The page opens with the keyboard focus on the first open question that waits on the reader,
  // in the outline's own order, its path unfolded and its row in the viewport; where none waits
  // on them, on the outline's first row. It is the page opening: with no filter on, on an
  // address that names no node, before the reader has pressed, scrolled or touched anything and
  // while nothing else holds the focus. The reads arrive one after another, and a row drawn
  // before a later read could take the focus and then lose it to the row that read drew above
  // it a second later, with no act of the reader's: a second announcement to a screen reader,
  // and a key pressed in that second acted on the wrong row. So the opening waits until every
  // read the rows come from has answered (`readsSettled`), and places the focus once: on the
  // question, or on the first row, which it never moves from after. Each focus waits for the
  // frame after its row is drawn for the reason an address's node does (`landOnRow`): given in
  // the commit that draws the row, it laid the whole new page out inside the reader's press.
  // The question is where it stays until the reader acts, waiting on them or answered since, and
  // its row is held on screen while what is drawn above it settles: the page scrolls for the
  // question alone. A read that draws its row again under another key takes its old element
  // out of the page, and the browser drops the focus with it: the opening gives it back to the
  // same node's new row, the question's or the first row's (`openingMayFocus`).
  // An answer arriving for the question moves nothing: where it folds the branch the frontier
  // alone opened for the question, which takes the question's row out of the page with the
  // focus, the opening unfolds the path to it again where the tree stands, and zooms nowhere at
  // any width (`unfoldTo`). A tree drawn again zoomed to Focus branch's node (`branchAtMount`)
  // is no page opening on what waits: it opens on the branch's first row, the node itself,
  // where it stands, since going to a question would leave the zoom for one outside the branch,
  // drawing every branch while the toggle read on, and below 1024 px zoom deeper for one inside
  // it. Where no question that waits on the reader is drawn as the reads settle and a read the
  // rows come from stands failed, the opening lands on a failed read's Retry instead (below).
  // `row` is the row the opening last focused, or the question's row or the Retry from when it
  // lands there, whose landing (`landing`, with the focus it found) tells whose the focus is until
  // its frame comes; `next` is the row whose focus it has asked of the next frame and not given
  // yet, `question` the question it opened on, `placed` the node of the first row it opened on,
  // `failed` whether it goes to a failed read's Retry, as the reads settled or as the Retry it
  // went to left the page before its frame (below), and `lost` whether the render just drawn
  // ended it by drawing `placed` nowhere, which the effect that hands on a dropped row's focus
  // reads and lets go of in the same commit (`heldRow`).
  const opening = useRef<{
    done: boolean;
    failed?: boolean;
    landing?: { readonly from: Element | null; readonly signal: AbortSignal };
    lost?: boolean;
    next?: { readonly arrival: Arrival; readonly frame: number; readonly row: HTMLElement };
    placed?: string;
    question?: string;
    row?: HTMLElement;
  }>({ done: false });
  // The reader's acts since the page opened, the first of which ends the opening (`settle`): a
  // row the opening waits to draw is drawn as its focus will leave it until then.
  const openingActs = useRef<AbortController | undefined>(undefined);
  useEffect(() => {
    const settle = abortOnReaderAct(() => {
      opening.current.done = true;
      holdOnFocus.current = undefined;
      setUnplaced(undefined);
    });
    openingActs.current = settle;
    return () => settle.abort();
  }, []);
  useEffect(() => {
    const held = opening.current;
    if (held.done) return;
    if (!rootRow || targetId !== undefined) {
      held.done = true;
      return;
    }
    if (!readsSettled) return;
    // The question that waits on the reader, which the page opens on wherever the tree holds it,
    // whatever reads failed: the one it opened on, or the first in the outline's order where it
    // has opened on none and has placed no first row. A tree drawn again zoomed to Focus
    // branch's node opens on none (above). The outline is walked for it once a run at most, and
    // only where it is read: on the way to the question or the first row, and where whether the
    // opening goes to a Retry is decided (below).
    let waiting: { readonly id: string | undefined } | undefined;
    const waitingQuestion = (): string | undefined => {
      waiting ??= {
        id:
          held.question ??
          (branchAtMount.current === undefined && held.placed === undefined
            ? nodesInOrder(root).find((node) => node.type === "ask" && node.waiting)?.id
            : undefined),
      };
      return waiting.id;
    };
    // Where none is drawn as the reads settle and a read the rows come from stands failed, the
    // question that waits on the reader may be one it failed to bring, so the page does not open
    // on the first row as if none waited: it opens on the Retry of the asks' line where they
    // stand failed, since a question the issue's own read does not hold among its open asks comes
    // from them alone, else of the first line whose read the rows come from, over the tree, as
    // the stage gives a view's failed read's Retry the focus, in the frame after it is drawn
    // (`landOnRow`), and the opening is done once the Retry holds the focus. Whether it goes to a
    // Retry is read as the reads settle, so a read that fails later moves no focus, and read again
    // by the same rule where the Retry it went to leaves the page before its frame comes, its read
    // answered: the opening is handed on to the question that waits on the reader where the reads
    // now draw one, else to the Retry of the next line whose read the rows come from, where
    // another such read still stands failed, else to the first row. The names place no row, so a
    // failed names read changes nothing here; each line is drawn in the order the reads are
    // given, one Retry each.
    if (held.failed === undefined || (held.failed && held.row?.isConnected === false)) {
      held.failed = retryLine !== -1 && waitingQuestion() === undefined;
    }
    const retry =
      held.failed && retryLine !== -1
        ? lines.current?.querySelectorAll<HTMLElement>(FAILED_READ_RETRY)[retryLine]
        : undefined;
    if (retry !== undefined) {
      // Its landing still waits for its frame.
      if (held.landing?.signal.aborted === false && held.row === retry) return;
      if (!openingMayFocus(body.current, held.row)) {
        held.done = true;
        return;
      }
      held.row = retry;
      held.landing = {
        from: document.activeElement,
        signal: landOnRow(retry, onScreenHold, () => {
          held.done = true;
        }).signal,
      };
      return;
    }
    const question = waitingQuestion();
    const questionRow =
      question === undefined
        ? undefined
        : body.current?.querySelector<HTMLElement>(nodeRowSelectorOf(question));
    const active = document.activeElement;
    // The question's row holds the focus the opening gave it, by its landing or in the render
    // that unfolded the path to it (`unfoldTo`): it is the row the opening focused.
    if (questionRow?.contains(active) === true) held.row = questionRow;
    // Until its frame, the landing on the question is what tells whether the focus is still the
    // page's (`landOnRow`): nothing holds it, or it is where the landing found it - the app's
    // main element, which the page's change of address focuses - or on the question's row. A
    // focus a script put on anything else meanwhile ends the opening, as it would have once the
    // row held it.
    const landingWaits = held.landing?.signal.aborted === false;
    const mayFocus = landingWaits
      ? focusIsLoose(body.current) ||
        active === held.landing?.from ||
        held.row?.contains(active) === true
      : openingMayFocus(body.current, held.row);
    if (!mayFocus) {
      held.done = true;
      return;
    }
    if (question !== undefined) {
      // The first row's focus the next frame was to give is the question's now.
      if (held.next !== undefined) cancelNext(paint, held.next);
      held.next = undefined;
      const openedOn = held.question !== undefined;
      held.question = question;
      if (questionRow === null || questionRow === undefined) {
        // A row the fold already draws is still arriving in task slices.
        const drawnQuestion = nodeRowOf(rows, question);
        if (drawnQuestion !== undefined) {
          return arriveWhileWaiting(
            paint,
            rowKeyOf(drawnQuestion),
            true,
            openingActs.current?.signal
          );
        }
        if (!openedOn) {
          holdOnFocus.current = question;
          goToNode(question);
          return;
        }
        // The question's row the opening focused has left the page, its branch folded by an
        // answer: the path to it is unfolded again, once for that row, where the tree stands.
        // Gone to as a key goes to a node (`goToNode`), the tree below 1024 px zoomed to the
        // question's parent, and on a phone the answer drew the question's thread alone under
        // a crumb line.
        if (held.row?.isConnected !== false) return;
        held.row = undefined;
        holdOnFocus.current = question;
        unfoldTo(question);
        return;
      }
      // The question's row holds the focus, or its landing still waits for its frame.
      if (questionRow.contains(active)) return;
      if (landingWaits && questionRow === held.row) return;
      held.row = questionRow;
      const landing = landOnRow(questionRow, onScreenHold);
      const questionKey = questionRow.dataset.rowKey;
      if (questionKey !== undefined) arriveUntil(paint, questionKey, true, landing.signal);
      held.landing = { from: active, signal: landing.signal };
      return;
    }
    // Once placed, the focus is the placed node's: a row drawn above it later takes none. A
    // read that draws the placed node nowhere, its parent folded over it, ends the opening, and
    // the focus it dropped goes to the row now at its place (`lost`), as the opening's own
    // placing of the page's first focus rather than a loss of the reader's place (below).
    const first = rows.find(
      (row) => row.kind === "node" && (held.placed === undefined || row.node.id === held.placed)
    );
    if (first?.kind !== "node") {
      if (held.placed !== undefined) {
        held.done = true;
        held.lost = true;
      }
      return;
    }
    const key = rowKeyOf(first);
    const placed = first.node.id;
    const row = body.current?.querySelector<HTMLElement>(rowSelectorOf(key));
    if (row === null || row === undefined) {
      if (held.next !== undefined && held.next.row.dataset.rowKey !== key) {
        cancelNext(paint, held.next);
        held.next = undefined;
      }
      return arriveWhileWaiting(paint, key, false, openingActs.current?.signal);
    }
    // The row the next frame is to focus is still the first.
    if (row === held.next?.row) return;
    if (held.next !== undefined) cancelNext(paint, held.next);
    held.next = undefined;
    // The row the opening focused is still the first, and holds the focus.
    if (row === held.row) return;
    // Drawn as the opening's focus will leave it - its body open, placing itself nowhere - until
    // the frame that gives it that focus.
    const arrival = paint.arrive(key, false);
    const frame = requestAnimationFrame(() => {
      held.next = undefined;
      paint.arrived(arrival);
      if (held.done || !row.isConnected) return;
      // A focus something else took before the frame - a script's, which redraws no tree -
      // ends the opening as it would have once the row held it.
      if (!openingMayFocus(body.current, held.row)) {
        held.done = true;
        return;
      }
      held.row = row;
      held.placed = placed;
      openingRow.current = key;
      row.focus({ preventScroll: true });
      openingRow.current = undefined;
    });
    held.next = { arrival, frame, row };
  }, [goToNode, paint, readsSettled, retryLine, root, rootRow, rows, targetId, unfoldTo]);

  // A read can answer without the node whose row holds the focus - a comment deleted - and the
  // row then leaves the tree with the focus, which the browser drops to the page's body. Whether
  // the reader caused that loss decides where the focus goes. A loss the reader did not cause -
  // another session's change, a version a collaborator wrote - leaves the focus on the page's
  // body, where the page's keys work, and nothing scrolls, as Details does: the page, and not the
  // reader, would have chosen what stands near the lost place. The tree lets go of the row there
  // as it does where the focus leaves it by Tab (`leave`), and the panel draws the
  // issue's own facts again (`setFocusedNode`). A loss the reader caused is handed on inside the
  // tree. What changed since the render that last drew the row tells the two apart. A read gives
  // the tree another tree to draw its rows from (`root`) at the same address. The reader's own view
  // of that tree - a fold, the cycle key, a zoom, the width it is read at - draws other rows from
  // the same one, and an address they go to - a filter it sets (`?q=`), a link, Back - comes with
  // a new following (`following`): a row either takes out is theirs. A key or a press alone
  // tells nothing: one that draws nothing - Shift, PageDown, a press on the row's own words, a
  // touch that scrolls - leaves a read after it another session's. A read's loss is the reader's
  // too where it drops the row of the node they last acted on themselves (`ownAct`). Two acts are
  // noted, each with the node it acts on and the tree drawn as it is noted. Keep notes its
  // decision's node as its write lands, before its answer is drawn (`own-act.ts`): Keep on a
  // decision only the frontier unfolded folds its branch shut once that answer is drawn. The row's
  // editor notes the edited row's node at each edit of the reader's that changes the document, a
  // heading's as a paragraph's (`useNodeEditing.ts`'s `onOwnEdit`), with the words the edit left
  // in the row's block (`editWords`): the edit comes back as the document's blocks read again,
  // never as a write, and one that takes a filter's words out of the row drops it then. Each
  // tree drawn after a note decides whether it lasts (`own-act.ts`'s `noteAfterDraw`, decision
  // 409). Each render reads the note for a drop before it asks that, so the tree that ends the
  // note can still count a drop as the reader's, and a drop of the node's row uses it up. A write's
  // landing alone tells nothing of this tree: the page's store of writes is the app's one store
  // (`write-store.ts`), and a pin or a write on another issue lands there too. The loss is theirs
  // too where a write of theirs from the line at the foot put the focus on the row with its
  // landing, with no key or press of theirs since (`landedOn`, `READER_PRESSES`): the write's read
  // is sent once the write lands (`held-sends.ts`'s `refreshAfter`), so the render that drops the
  // row comes after the landing's, and other reads may draw the tree between them - their edit of
  // a comment that the filter by words no longer matches. The opening's focus is handed on too
  // where the render ends the opening by drawing its node nowhere (`lost`): the page is still
  // placing its first focus, and the reader has no place in the tree yet to lose. Handed on, the
  // nearest row still drawn takes the focus where nothing holds it (`focusIsLoose`), as a key's
  // move gives it (`moveToRow`): the tab stop and the row's body go with it, and the row brings
  // itself on screen clear of the band. Whatever holds the focus by then keeps it - a control, the
  // editor, another row - and so does the page's own placing of it, which runs first: the
  // opening, which gives a row it focused back where a read drew that row again (`opening`), and
  // an address's landing still waiting for its frame (`landingAsked`). The row is noted at every
  // render, by its key, its node and its place among the rows the focus can take, with the tree
  // and the address it was drawn from, as the focus
  // stands once that render is drawn: the render that drops the row no longer draws it, so where
  // it stood is the render before's to tell. Its key is that of the row the focus is in, not
  // `focused`, which names the row a press took the focus from until the press is over
  // (`usePressFocus`). Nothing has let the dropped row go by the time this runs: the blur
  // Chromium sends as React takes the focused row out comes during React's commit, where React
  // hears no event, so `leave` never runs for it but here.
  //
  // A render that no longer draws the row being edited ends its editing as Escape ends it
  // (`stopEditing`), the page's editor of the document and its box with it, wherever the focus
  // is: in that row, which takes the editor's focus out with it, before the focus is handed on or
  // left on the page's body (above); on another row; or out of the tree - in Details, where a
  // press leaves the editing on (`useNodeEditing.ts`), with no row noted as holding the focus at
  // the render before. The frame that end asks for, to give the row the focus back (`leaving`),
  // then finds no row and moves no focus. Left on, the editing waited for a row no read draws
  // (`useNodeEditing.ts`), and the tree held every row the focus came to as the one being edited
  // (`useReleaseFocus`): a Tab out of the tree kept that row's body and its facts in Details.
  const presses = useRef(0);
  useEffect(() => {
    const listening = new AbortController();
    const count = () => {
      presses.current += 1;
    };
    for (const type of READER_PRESSES) {
      window.addEventListener(type, count, { capture: true, signal: listening.signal });
    }
    return () => listening.abort();
  }, []);
  const following = useFollowing();
  const landedOn = useRef<{ readonly node: string; readonly presses: number } | undefined>(
    undefined
  );
  const heldRow = useRef<
    (FocusedRowNote & { readonly following: string; readonly root: TreeNode }) | undefined
  >(undefined);
  const editingRow = editing?.row;
  useEffect(() => {
    const tree = body.current;
    const order = rows.flatMap((row) => (row.kind === "node" ? [rowKeyOf(row)] : []));
    const held = heldRow.current;
    const openingLost = opening.current.lost === true;
    opening.current.lost = false;
    if (editingRow !== undefined && !order.includes(editingRow)) stopEditing();
    if (
      held !== undefined &&
      !order.includes(held.key) &&
      focusIsLoose(tree) &&
      opening.current.done &&
      landingAsked.current?.signal.aborted !== false
    ) {
      const landed = landedOn.current;
      const read = root !== held.root && following === held.following;
      const own = ownAct.current;
      const acted = own !== undefined && own.id === held.node;
      if (acted) ownAct.current = undefined;
      const caused =
        !read ||
        acted ||
        (landed !== undefined && landed.node === held.node && landed.presses === presses.current);
      if (caused || openingLost) {
        // The nearest row is the one now at the dropped row's place, or the last where none is.
        const nearest = nearestRowIn(tree, order, held.index);
        if (nearest !== null) moveToRow(nearest);
        else {
          const key = order[Math.min(held.index, order.length - 1)];
          const next = rows.find((row) => row.kind === "node" && rowKeyOf(row) === key);
          if (next?.kind === "node") unfoldTo(next.node.id);
        }
      } else {
        leave();
        setFocusedNode(undefined);
      }
    }
    // The drop check above has read the note: the tree drawn now decides whether it lasts
    // (`noteAfterDraw`).
    ownAct.current = noteAfterDraw(ownAct.current, root, editingRow);
    const focused = focusedRowNote(tree, order);
    heldRow.current = focused === undefined ? undefined : { ...focused, following, root };
  }, [editingRow, following, leave, root, rows, setFocusedNode, stopEditing, unfoldTo]);

  // A write from the line at the foot takes the reader to what they wrote: their newest
  // node under what the write answered - the reply, the comment, the question - its branch
  // unfolded, inside the viewport and focused, or, for a `self` landing, `under`'s own row. The
  // send has landed when the line asks, but the read that draws it is still out, so the nodes
  // already under it are noted first (`newOwnNode`) and their one that is new is gone to once a
  // read draws it. A read that never draws one where it was looked for - a filter's view that holds
  // no such row - leaves the reader on their newest node there, or on the row they wrote under,
  // unless they have acted since the landing (`READER_ACTS`): the focus is then where they put
  // it, and the fallback only ends the landing. A landing the writer already holds as the tree
  // mounts was asked for while no outline was drawn - under a view drawn in its place, or before
  // a reload - so the reader has been elsewhere since, and it ends with the focus where it is.
  // Each landing goes to its node as `reach` does and notes that node (`landedOn`): a read that
  // drops its row before the reader's next key or press is their write's (`heldRow`). A write
  // that answered a turn of a thread the panel's history holds, of which the tree draws no row,
  // is the history's to land (`HeldLanding.in`), and the tree leaves it alone. A landing under a
  // node the tree draws no row of - one a filter's view holds no row of - ends at once with the
  // focus where it is, so the row drawn again later, as the filter is cleared, takes the reader
  // to no earlier node of theirs under it. A reply that took such a thread out of the history - a
  // person's reply to an agents' comment thread tied to no text (`agents-only.ts`) - is the
  // tree's, and the writer says so (`HeldLanding.leavesHistory`): the comment it answers is a row
  // only from the read that brings the reply, so the tree waits for that row as it waits for the
  // new one, with none of the reader's nodes under it before, since it drew no row there to hold
  // one. Where no read draws that row, the late fallback ends the landing with the focus where it
  // is.
  const landing = writer?.landing?.in === "outline" ? writer.landing : undefined;
  const heldAtMount = useRef(landing);
  const landedFrom = useRef<LandingSight | undefined>(undefined);
  const reachWritten = useCallback(
    (id: string) => {
      landedOn.current = { node: id, presses: presses.current };
      reach(id);
    },
    [reach]
  );
  const latest = useRef({ reachWritten, reader, root, writer });
  latest.current = { reachWritten, reader, root, writer };
  useEffect(() => {
    const { writer: line } = latest.current;
    if (landing === undefined || line === undefined) return;
    if (landing === heldAtMount.current) {
      line.landed();
      return;
    }
    const parent = landingParent(root, landing.under);
    if (parent === undefined && !landing.leavesHistory) {
      line.landed();
      return;
    }
    if (landing.to === "self") {
      line.landed();
      if (parent !== undefined) reachWritten(parent.id);
      return;
    }
    const look = newOwnNode(landing, landedFrom.current, parent?.children ?? [], reader);
    if ("sight" in look) {
      landedFrom.current = look.sight;
      return;
    }
    if (look.made === undefined) return;
    line.landed();
    reachWritten(look.made.id);
  }, [landing, reachWritten, reader, root]);
  useEffect(() => {
    if (landing === undefined || landing === heldAtMount.current) return;
    const acted = abortOnReaderAct();
    const late = window.setTimeout(() => {
      const now = latest.current;
      now.writer?.landed();
      if (acted.signal.aborted) return;
      const parent = landingParent(now.root, landing.under);
      if (parent === undefined) return;
      const newest = parent.children
        .filter((child) => readerWrote(child, now.reader))
        .reduce<TreeNode | undefined>(
          (last, child) =>
            last === undefined || (child.at ?? "") >= (last.at ?? "") ? child : last,
          undefined
        );
      now.reachWritten((newest ?? parent).id);
    }, LANDING_WAIT_MS);
    return () => {
      window.clearTimeout(late);
      acted.abort();
    };
  }, [landing]);

  const { acknowledgment, measure: measureAcknowledgment } = useDrawingRows(body, pending);
  // The row the reader is at stays where they last saw it while later slices draw rows above
  // it, whatever the browser's own scroll anchoring does: its place is read before each slice
  // draws (`readersRow`) and held after the slice (`holdReadersRow`), where no landing place holds
  // a row of its own. No slice starts by laying the page out for that read: it is taken where the
  // layout is laid out already (`row-paint.ts`'s `aroundSlices`), for a queue's first slice in a
  // task of its own and for each later slice in the batch before it, once that batch has read the
  // landing's geometry and the reader's row, made the scroll either needs, which lays nothing out,
  // and read the pending text's place, and before its writes change the layout. One callback
  // fixes that order even after resubscription.
  useLayoutEffect(
    () =>
      paint.aroundSlices(() => {
        const reader = readersRow(body.current);
        return () => {
          const letGo = placeLanding();
          if (landingPlace.current === undefined) holdReadersRow(body.current, reader);
          const moveLine = measureAcknowledgment();
          return () => {
            letGo();
            moveLine();
          };
        };
      }),
    [paint, measureAcknowledgment, placeLanding]
  );
  // A scroll or a focus change between that read and its slice moves what it read, so the read
  // is taken again (`RowPaint`'s `readAgain`): a scroll the reader made since is in it and never
  // undone, and the row the hold keeps is the one that holds the focus as the slice starts. No
  // read is held while a slice draws, so a focus the slice moves is its placing's to answer.
  useLayoutEffect(() => {
    if (!pending) return;
    window.addEventListener("scroll", paint.readAgain, { capture: true, passive: true });
    document.addEventListener("focusin", paint.readAgain, true);
    document.addEventListener("focusout", paint.readAgain, true);
    return () => {
      window.removeEventListener("scroll", paint.readAgain, true);
      document.removeEventListener("focusin", paint.readAgain, true);
      document.removeEventListener("focusout", paint.readAgain, true);
    };
  }, [paint, pending]);
  // A commit can move the open body and acts without changing the tree's height, and box reads
  // can still use a skipped row's remembered height. Request the post-layout report before the
  // browser's next paint; this effect reads no geometry. Leaving the tree requests no focus place.
  useLayoutEffect(() => {
    if (focused !== undefined) readersRowKeeper.current?.afterFocus();
  }, [focused]);
  const outline = (
    <div className="mb-3 flex min-w-0 flex-col">
      {/* Over the tree and never in it: an alert inside the tree would break its structure of
          rows (`FailedReadLine`). */}
      {failedReads.length === 0 ? null : (
        <div className="mb-2 flex min-w-0 flex-col gap-2" ref={lines}>
          {failedReads.map((read) => (
            <FailedReadLine
              failure={read.failure}
              key={read.key}
              message={read.message}
              onRetry={read.retry}
              retrying={read.retrying}
              speaks={read.speaks}
            />
          ))}
        </div>
      )}
      {breadcrumb.length === 0 ? null : (
        <p
          className={`flex min-w-0 flex-wrap items-baseline gap-1 text-xs ${textMutedOnCanvas}`}
          ref={crumbLine}
        >
          {breadcrumb.map((above) => (
            <button
              // A crumb is a word in a line of text, not a control box. Below 1280 px, where a
              // pointer of the device is coarse, the button takes the 44 px floor of
              // `styles.css`. That unlayered rule exempts a button in the view row, the header
              // or a row (`[data-filter-row]`, `[data-issue-header]`, `[data-node-row]`), none
              // of which holds the crumb line:
              // `min-h-0!` and `min-w-0!` take the floor off, since a layered utility wins over
              // an unlayered rule only with `!`. A 44 px crumb was a third of the head the first
              // open question needs on a phone. Its box is 28 px tall instead below 1280 px, its
              // 16 px line and the 6 px of padding above and below that `dispatch-inline-link`
              // gives it there, and 24 px from 1280 px up, where that class gives none and `py-1`
              // gives 4 px: WCAG 2.2's 24 px (2.5.8) at every width. `py-1` is a layered utility,
              // so below 1280 px the unlayered 6 px still wins. A crumb is pressed to zoom out, so
              // it is a target whatever its tab index, and axe's `target-size` rule leaves a
              // target outside the tab order for review rather than failing it: with no padding
              // of its own, at 1440 by 900 px each crumb was its 16 px line alone, 34 by 16 and
              // 125 by 16 px on a zoom two levels deep, which axe left for review with a safe
              // space 16 px across. Measured in Chromium on that zoom with `py-1`: 34 by 24 and
              // 125 by 24 px at 1440 by 900 px, and 34 by 28 and 125 by 28 px at 390 by 664 px,
              // axe passing every crumb at both. Measured at 390 by 664 and 1024 by 768 px, on
              // crumbs of one line of words each: each crumb 28 px tall (a five-character key's
              // 34 px wide) and the line 28 px, one crumb tall, where the floor made each crumb
              // at least 44 by 44 px and the line 44 px; on a copy of a long real issue at 390 by
              // 664 px, the line one zoom draws is 28 px where it was 44, and the one a second
              // zoom draws 96 px where it was 112. Its display is left to the floor's
              // `inline-flex`: the line is a flex box, which makes each crumb a block box
              // whatever its display, and `inline-block`, `inline` and `block` drew the same box.
              // It draws one line for a node, as every place that names a node by one does
              // (`CrumbName`), and it wraps rather than being cut again mid-word by its box; the
              // issue is named by its key, since the header above draws its title, and a node
              // with no words by its kind's word, never its id, which is no name a reader reads.
              className="dispatch-inline-link min-h-0! min-w-0! max-w-full py-1 text-left underline [overflow-wrap:anywhere]"
              data-crumb={above.id}
              key={above.id}
              // Before it zooms out, the press unfolds the path down to the row the reader is on,
              // by that row's own path, since a node drawn under two parents has a row under
              // each. Without it the zoom out drew that row nowhere where a branch above it was
              // folded: the node the zoom was rooted at is drawn open as the zoom's own row, and
              // the zoom out draws it, and each node between it and the crumb's, folded unless
              // the reader, the frontier, an address or a filter opened it. A comment `.` zoomed
              // into, the focus then moved to its reply, was folded under the issue's crumb, and
              // the focus went to the row drawn at the reply's place (`heldRow`). Each branch of
              // the path is drawn whole past the drawn levels too, so the row is drawn at every
              // width, where the tree is read one node at a time as well. Where no row holds the
              // focus, the press only zooms.
              onClick={() => {
                const key = focusedRowIn(body.current)?.dataset.rowKey;
                const trail = rows.find((row) => rowKeyOf(row) === key)?.trail;
                if (trail !== undefined) unfoldPath(trail);
                zoomTo(above.id);
              }}
              // A press leaves the focus where it is, as one on a row's fold control does: the
              // zoom it makes takes the crumb off the page, since the line drawn for that zoom
              // holds no crumb of the node pressed, or no line where it is the issue, and a focus
              // the crumb took went with it to the page's body. The row the reader is on keeps
              // the focus, since the press's unfold keeps it drawn (`onClick`), and the zoom
              // places it as it places the row a key's zoom leaves the focus on (`zoomTo`).
              onMouseDown={(event) => event.preventDefault()}
              tabIndex={-1}
              type="button"
              {...authorText}
            >
              {above.id === root.id ? above.id : <CrumbName node={above} />}
            </button>
          ))}
          <span {...pageChrome}>/</span>
        </p>
      )}
      <div
        aria-label={CONTROL_LABELS.tree}
        aria-busy={pending}
        className="flex min-w-0 flex-col"
        data-row-paint-tree=""
        onBlur={releaseFocus}
        // A press in the tree, whose focus the row takes once the press is over (`press`).
        onMouseDown={press.onMouseDown}
        ref={body}
        role="tree"
      >
        {/* A decision's Change and the words typed in it outlive its row's body, which closes
            as the focus leaves the row and opens again as it comes back: the drafts are the
            tree's, as the pins are. */}
        <ChangeDraftsProvider>
          <TreeRows
            artifacts={artifacts}
            context={context}
            cycle={cycle}
            editing={editing}
            focused={focused}
            isClosed={isClosed}
            onFocus={(row, node) => press.focus({ node, row })}
            onOpenDeeper={openDeeper}
            onPin={pin}
            // A branch opens where it is at every width: below 1024 px the outline draws
            // one level under the node it is read from, so an opened branch deeper than that is
            // one counted line, which opens its nodes in place too. Zooming is `.`'s alone.
            onToggle={(node, expanded) => unfold(node.id, expanded !== true)}
            paint={paint}
            pinned={pinned}
            points={points}
            {...(report === undefined
              ? {}
              : { report: { line: report.line, row: report.row ?? tabStop } })}
            rows={rows}
            tabStop={tabStop}
            threads={threads}
            // The row the reader is editing in places nothing of its own: the editor keeps its
            // caret on screen as they write, and grows the row, and the row put back at its top
            // at each change of its size took the caret off the screen - a new line written deep
            // in the spec moved the page from 3120 px to 89 px.
            unplaced={editing?.row ?? unplaced}
            zoomRoot={zoomRoot}
          />
        </ChangeDraftsProvider>
      </div>
      {acknowledgment}
      {root.children.length === 0 && readsHeld && emptyLine !== undefined ? (
        <p className={`py-1 text-sm ${textMutedOnCanvas}`} {...pageChrome}>
          {emptyLine}
        </p>
      ) : null}
    </div>
  );
  return (
    <PublishedReferenceNames published={published}>
      <NoteOwnAct.Provider value={noteWrite}>{outline}</NoteOwnAct.Provider>
    </PublishedReferenceNames>
  );
}

/** No branch folded in the cycle's last state: the state it starts in each time. */
const NO_FOLDS: ReadonlySet<string> = new Set();

/**
 * The events of the reader's keys and presses, which the tree counts to tell whether the reader
 * has acted since a write of theirs from the line at the foot landed on a row (`landedOn`): a
 * read that drops that row before then is their write's (`heldRow`). They tell nothing more: a
 * key or a press that draws nothing takes no row out, so a read after it is still another
 * session's. A key acts at its `keydown`, and a press as late as its `click`, so each of its
 * events is counted. `READER_ACTS`' wheel and touch are not counted: a turn of the wheel only
 * scrolls, and a touch that presses is reported by its pointer events.
 */
const READER_PRESSES = ["keydown", "pointerdown", "pointerup", "click"] as const;

/** `ids` without the ids of `drop`. */
function withoutIds(ids: ReadonlySet<string>, drop: readonly string[]): ReadonlySet<string> {
  return new Set([...ids].filter((id) => !drop.includes(id)));
}

/** What a crumb above a zoom says of a node other than the issue, which is named by its key:
 *  its one line, as every place that names a node by one draws it (`useNodeLine`) - each
 *  reference in it read as its target's current name (R8) - and its kind's word where its words
 *  hold none (`lineOrKindWord`), with the marks of a post its author corrected, since a crumb
 *  draws a node's one line where its own row is not drawn, as a filter's parent line does
 *  (`node-line.tsx`'s `ParentLink`, deleted-post R2 and R3). A deleted comment or message is drawn
 *  as its deleted line, from the delete (`DeletedLine`) and never from the node's text, which
 *  names the actor as no registry knows it and the time as stored; an edited one says
 *  ` · edited` after its line (`EditedMark`). */
function CrumbName({ node }: { node: TreeNode }): ReactNode {
  const { line, reads } = useNodeLine(node, { surface: "outline-crumb" });
  const deleted = postDeletion({ deleted_at: node.deletedAt, deleted_by: node.deletedBy });
  if (deleted !== null) return <DeletedLine deleted={deleted} />;
  return (
    <>
      {reads}
      {lineOrKindWord(line, node.type)}
      {line === undefined ? null : <EditedMark at={node.editedAt} marks={pageChrome} />}
    </>
  );
}

/**
 * Holds `row`, which holds the focus on itself or on a control inside it (a chip `f` stopped
 * on), on screen while the page grows: each time the page's size changes - a read drawing
 * rows above it, a document mounting beside the tree - the row is put back on screen by the
 * page's one rule (`bringOnScreen`). Nothing else would: `NodeRow.tsx`'s `useRowOnScreen` watches
 * the row's own size, which rows drawn above it leave as it was, and the browser's scroll
 * anchoring holds still what is at the top of the viewport, which on the first screen is the
 * header and not the row. Measured with the comments' read answering after the question's, the
 * question opened on at 496 px down a 900 px screen ended 2854 px down, at the page's top. A
 * reader's own act (`READER_ACTS`) ends the hold, and so does the focus having left the row.
 * Answers the hold, which aborting ends sooner.
 *
 * It is exported for the page's views, which are to draw trees of their own and hold the row
 * each takes the reader to as the outline does.
 */
export function holdOnScreen(row: HTMLElement): AbortController {
  const hold = abortOnReaderAct();
  if (typeof ResizeObserver === "undefined") return hold;
  const grown = new ResizeObserver(() => {
    if (row.contains(document.activeElement)) bringOnScreen(row);
    else hold.abort();
  });
  grown.observe(document.body);
  hold.signal.addEventListener("abort", () => grown.disconnect());
  return hold;
}

/**
 * Lands the reader on `row`, a row the page takes them to of its own accord, in the next frame:
 * focuses it without scrolling, brings it on screen by the page's one rule (`bringOnScreen`), and
 * holds it there while the rest of the page arrives (`holdOnScreen`), in place of the row `held`
 * held. The focus waits for the frame because a focus given in the commit that draws the row
 * makes the browser lay the whole new page out there and then, inside the reader's press: on a
 * large issue, 831 ms of a 3.9 s press that changed the view. In the frame, the one read of the
 * row's box meets the layout the browser makes for that frame anyway.
 *
 * Until the frame the landing is what `held` holds, so a later landing, the hold of another row
 * or the tree leaving the page ends it, and so does the reader's own act (`READER_ACTS`): the
 * focus is then where they put it. Answers the landing, which the frame ends as it comes.
 * `landed` is called once the row holds the focus the frame gave it, and only then; `placed` is
 * told the row's top once the frame has brought it on screen, the place the landing leaves it.
 *
 * It is exported for the Plan view's chart, which is to land on the row an address names as the
 * outline does, and for the Spec view's tree, which does the same.
 */
export function landOnRow(
  row: HTMLElement,
  held: RefObject<AbortController | undefined>,
  landed?: () => void,
  placed?: (top: number) => void
): AbortController {
  held.current?.abort();
  const landing = abortOnReaderAct();
  held.current = landing;
  // The focus as the landing finds it. Moved before the frame to a control that does not hold
  // the row - a script's focus, which is no act of the reader's - it stays there, as it would
  // have had it moved just after the landing.
  const from = document.activeElement;
  const frame = requestAnimationFrame(() => {
    landing.abort();
    if (!row.isConnected) return;
    const now = document.activeElement;
    if (now !== from && !focusOnDocument() && now?.contains(row) !== true) return;
    row.focus({ preventScroll: true });
    if (row.contains(document.activeElement)) landed?.();
    bringOnScreen(row);
    placed?.(row.getBoundingClientRect().top);
    holdInPlaceOf(row, held);
  });
  landing.signal.addEventListener("abort", () => cancelAnimationFrame(frame));
  return landing;
}

/** Holds `row` on screen (`holdOnScreen`) and ends the hold of the row `held` held before, so
 *  one row is held at a time. */
function holdInPlaceOf(row: HTMLElement, held: RefObject<AbortController | undefined>): void {
  held.current?.abort();
  held.current = holdOnScreen(row);
}

/** The row the reader is at as a slice of the outline's rows starts, or as the tree's keeper
 *  takes it (`readersRow`, `keepTheReadersRow`). */
interface ReadersRow {
  /** The row: the tree's focused row, or its first drawn row on screen. */
  readonly row: Element;
  /** The row's top as it was read. */
  readonly top: number;
  /** The row of the tree that held the focus as it was read, or null where none did. */
  readonly focused: HTMLElement | null;
  /** The box that scrolls the tree - the page itself where null - and how far down it stood. */
  readonly scroller: HTMLElement | null;
  readonly offset: number;
}

/**
 * The row the reader is at in `tree` as a slice of its rows starts, before the slice draws any:
 * the row that holds the focus or contains it, where its box meets the scrollport of the box that
 * scrolls the tree (`readers-place.ts`), else the first drawn row whose box meets it; undefined
 * where no row's does. Read before the slice where the layout is laid out already, and read again
 * at a scroll or a focus change until the slice starts (`row-paint.ts`'s `aroundSlices` and
 * `readAgain`), its reads lay nothing out, and a scroll the reader made since the last slice is
 * in it, never undone. The tree's keeper shares this read (`keepTheReadersRow`).
 */
function readersRow(tree: HTMLElement | null): ReadersRow | undefined {
  if (tree === null) return undefined;
  const scroller = whatScrolls(tree);
  const edge = scrollportTop(scroller);
  const foot = edge + scrollportHeight(scroller);
  const focused = focusedRowIn(tree);
  const box = focused?.getBoundingClientRect();
  const read =
    focused !== null && box !== undefined && box.bottom > edge && box.top < foot
      ? { box, row: focused }
      : firstRowBelow(tree, edge);
  if (read === undefined || read.box.top >= foot) return undefined;
  return {
    focused,
    offset: whereTheReaderIs(scroller),
    row: read.row,
    scroller,
    top: read.box.top,
  };
}

/** Whether the focus has gone to another row of `tree` since `reader` was read. A focus that left
 *  the tree moved to no row, and the row read is still the reader's. */
function theFocusMovedFrom(tree: HTMLElement, reader: ReadersRow): boolean {
  const focused = focusedRowIn(tree);
  return focused !== null && focused !== reader.focused;
}

/** Whether the page has scrolled itself to place the reader since `reader` was read
 *  (`thePageLeftItThere`): where it left them is their place now, not a move to undo. */
function thePagePlacedThem(reader: ReadersRow): boolean {
  return whereTheReaderIs(reader.scroller) !== reader.offset && thePageLeftItThere(reader.scroller);
}

/** The first drawn row of `tree` whose foot is below `edge`, with its box. The rows stand one
 *  under another in their order, as a document's blocks do, so the binary search that finds a
 *  document's first block on screen finds it among thousands of rows (`readers-place.ts`'s
 *  `firstBlockOnScreen`). What that search does about a document's folds leaves every row as it
 *  is: those folds are the Proof editor's (`data-outline-hidden`), and no row stands in one.
 *  Undefined where every row's foot is above. */
function firstRowBelow(
  tree: HTMLElement,
  edge: number
): { readonly box: DOMRect; readonly row: Element } | undefined {
  const at = firstBlockOnScreen(tree, edge);
  const row = at === undefined ? undefined : tree.children[at];
  return row === undefined ? undefined : { box: row.getBoundingClientRect(), row };
}

/**
 * Puts the row `reader` read before the slice back where it stood then, now that the slice has
 * drawn its rows: scrolls the box that carries the tree by the row's distance from that top
 * (`moveTheScroll`, the page's own scroll, which ends no landing, hold or watch over the reader's
 * acts), so rows the slice drew above it leave it where the reader last saw it. A distance of 0
 * writes nothing, so a row the browser's own scroll anchoring already held is not moved twice. A
 * row the slice took off the page is held no more. Nor is any row where the page placed the
 * reader itself after that read: the focus went to another row, or the page scrolled itself to
 * place a row (`thePageLeftItThere`), as a key's move to a row the slice drew does, and that row
 * as it takes the focus and places itself on screen. Undoing that scroll would take the reader
 * off the row it brought on screen. Nothing is written either while the reader's own scroll may
 * still be moving the page (`readers-scroll.ts`'s `theReaderIsScrolling`), which a script's
 * scroll ends in WebKit: the rows stand where the slice drew them, and the next slice's read
 * takes the row's place again.
 */
function holdReadersRow(tree: HTMLElement | null, reader: ReadersRow | undefined): void {
  if (tree === null || reader === undefined || !reader.row.isConnected) return;
  if (theReaderIsScrolling()) return;
  if (theFocusMovedFrom(tree, reader)) return;
  const moved = reader.row.getBoundingClientRect().top - reader.top;
  if (moved === 0) return;
  if (thePagePlacedThem(reader)) return;
  moveTheScroll(tree, moved);
}

/** Where `keepTheReadersRow` keeps the reader: the row they are at (`readersRow`), and where the
 *  top of the tree's own box stood then, the box of the rows the keeper answers for. */
interface KeptRow {
  readonly reader: ReadersRow;
  readonly treeTop: number;
}

/** A tree's place keeper: request a post-layout focus place, or stop keeping it on unmount. */
interface ReadersRowKeeper {
  readonly afterFocus: () => void;
  readonly dispose: () => void;
}

/** Inputs that can start the reader's scroll; scroll notifications are read separately. */
const READER_INPUT_EVENTS = THE_READERS_EVENTS.filter((type) => type !== "scroll");

/**
 * Keeps the row the reader is at in `tree` (`readersRow`: the row that holds the focus, else the
 * first row on screen) on the same line of their screen for as long as the tree is drawn,
 * whatever the rows above it do to their height, while the paint draws them or long after it.
 * Returns the focus-commit callback and the dispose.
 *
 * What grows there is a row the browser skipped: the outline's rows stand at
 * `contain-intrinsic-block-size`'s 36 px until they near the viewport (`styles.css`), so a key's
 * move that scrolls the page brings rows above near it, and the browser lays them out at their
 * own height, hundreds of px each for a long row. Scroll anchoring answers that where the browser
 * has it, and WebKit has none: there the whole growth carries the row a key placed down the
 * screen, every slice long drawn. The slices' hold (`holdReadersRow`) answers the rows a slice
 * draws, inside the slice; this answers any change of a row's height, whenever it comes.
 *
 * It answers in a `ResizeObserver` callback on the tree's box, whose height every row's height
 * makes, and which the browser runs after its layout and before it paints: the row is back in
 * place in the frame that would have shown it moved, and the boxes read there lay nothing out.
 * The place is taken in that callback, after any correction; afresh at each scroll, which the
 * browser tells in its frame, as `keepTheReadersPlace` reads it (`readers-place.ts`); and once
 * the reader's own scroll is over, in the frame that tells it. A committed row focus requests a
 * fresh initial size report, even when the tree's total height is unchanged (the final layout
 * effect in `IssueTree`, above). That report takes the focus's first laid-out place: a box read
 * in the commit or its following scroll event can still use a skipped row's remembered height.
 * That keeper is not run for the tree's life instead: its watch over every mutation of the page
 * reads boxes in a microtask of whatever task changed it, a press's included, which lays the page
 * out inside the press, once after each turn of it that changes the page; and it holds the first
 * block on screen rather than the row the reader is at.
 *
 * It corrects the row's move on screen only as far as the rows above it in the tree account for
 * it, read as how far the row moved against the tree's own top. Where the browser's own scroll
 * anchoring has already answered the growth the row has not moved, and nothing is written, so
 * two corrections never add up. What grows above the tree - the header, a failed read's line -
 * is the page's other keepers' to answer, as it was, and a reader at the top of the page, whom no
 * row of the tree stands above, is never moved for it. A scroll is never undone: each one takes
 * the place afresh, a scroll the page made itself to place the reader since the place was taken
 * is where the reader is (`thePageLeftItThere`), as it is for the slices' hold, and so is a move
 * of the focus to another row, which makes that row the reader's place where the move left it.
 * A press in the tree is the reader's own act too: what it reflows above the row - a branch its
 * fold control folds, which leaves the focus where it was - is theirs, so the size callbacks up to
 * the frame after the press's take the place afresh rather than hold it against the press. The
 * place itself stays meanwhile, so a key's move to another row after the press is still told.
 *
 * Nothing is written either while the reader's own scroll may still be moving the page
 * (`readers-scroll.ts`'s `theReaderIsScrolling`), which a script's scroll ends in WebKit, and
 * once it is over the place is taken afresh from wherever it left them: a key among those inputs
 * that reflows the rows - the cycle, a zoom - is the reader's own move, not a growth to undo.
 * One of them scrolls nothing the engine animates: a key that moves the focus to another row,
 * which the keymap takes from the browser, and whose scroll the browser's focus or the row's own
 * placing (`bringOnScreen`) makes at once. The rows that scroll brings near the viewport grow in
 * the frames after it, while the key still counts as the reader's scroll, so a place taken where
 * such a move left the reader is held through it. The delayed scroll notification for an offset
 * already recorded is still that placement, not another move. A new input that moves the reader
 * (`movesTheReader`), or an unrecorded scroll to a different offset, gives their scroll priority.
 */
function keepTheReadersRow(tree: HTMLElement): ReadersRowKeeper {
  let place: KeptRow | undefined;
  /** Whether `place` was taken where a move of the focus to its row left the reader, while their
   *  input still counts as their scroll (above). */
  let placedByAMove = false;
  /** Whether the next size report takes a new focus's first laid-out place. A scroll told before
   *  that layout may take a place too, but cannot replace this report with a skipped height. */
  let focusNeedsLayout = false;
  /** Whether a press landed in the tree since `place` was taken, up to the frame after the
   *  press's (`pressed`). */
  let pressedInTheTree = false;
  const take = () => {
    pressedInTheTree = false;
    const reader = readersRow(tree);
    place =
      reader === undefined ? undefined : { reader, treeTop: tree.getBoundingClientRect().top };
  };
  const check = () => {
    const kept = place;
    if (focusNeedsLayout || kept === undefined || !kept.reader.row.isConnected) {
      focusNeedsLayout = false;
      take();
      return;
    }
    const { reader } = kept;
    if (theFocusMovedFrom(tree, reader)) {
      placedByAMove = theReaderIsScrolling();
      take();
      return;
    }
    // What a press reflowed is the reader's own (above).
    if (pressedInTheTree) {
      take();
      return;
    }
    // The place held before the reader's own scroll stands until that scroll is over.
    if (theReaderIsScrolling() && !placedByAMove) return;
    if (!thePagePlacedThem(reader)) {
      const moved = reader.row.getBoundingClientRect().top - reader.top;
      const grew = moved - (tree.getBoundingClientRect().top - kept.treeTop);
      // The row's move as far as the rows above it account for it: nothing where the two point
      // different ways, else the shorter of the two.
      const back =
        moved > 0 ? Math.max(0, Math.min(moved, grew)) : Math.min(0, Math.max(moved, grew));
      if (back !== 0) moveTheScroll(tree, back);
    }
    take();
  };
  const scrolled = (event: Event) => {
    // A box the tree does not stand in moved none of its rows. The page's own scroll is told at
    // the document, which holds the tree.
    if (!(event.target instanceof Node) || !event.target.contains(tree)) return;
    const kept = place;
    if (kept !== undefined && event.target === (kept.reader.scroller ?? document)) {
      if (theFocusMovedFrom(tree, kept.reader)) {
        // The commit already established this move. A later input can revoke it before the
        // native notification arrives; that notification must not grant it again.
        if (!focusNeedsLayout) placedByAMove = theReaderIsScrolling();
      } else if (
        whereTheReaderIs(kept.reader.scroller) !== kept.reader.offset &&
        !thePageLeftItThere(kept.reader.scroller)
      ) {
        placedByAMove = false;
      }
    }
    take();
  };
  // A wheel, drag or native scroll key must stand the keeper down from the input, not only its
  // first scroll: a write before that first scroll can stop the engine's animation too. A key's
  // move to another row establishes its new placement again in `afterFocus`.
  const moving = (event: Event) => {
    if (placedByAMove && movesTheReader(event)) placedByAMove = false;
  };
  // Heard at the press itself, before the tree's own handlers reflow anything, with nothing but
  // a test of where it landed. The mark lasts until the place is taken again or, where nothing
  // changes size, through the press's frame: a frame runs its animation-frame callbacks before its
  // size callbacks, so the mark is let go by an animation frame asked for in the press's frame.
  let pressFrame = 0;
  const pressed = (event: Event) => {
    if (!(event.target instanceof Node) || !tree.contains(event.target)) return;
    pressedInTheTree = true;
    cancelAnimationFrame(pressFrame);
    pressFrame = requestAnimationFrame(() => {
      pressFrame = requestAnimationFrame(() => {
        pressedInTheTree = false;
      });
    });
  };
  const sizes = new ResizeObserver(check);
  sizes.observe(tree);
  // `capture`, because a column's scroll does not bubble and a press is to be heard before the
  // tree answers it; `passive`, because this reads the place and moves nothing.
  window.addEventListener("scroll", scrolled, { capture: true, passive: true });
  window.addEventListener("click", pressed, { capture: true, passive: true });
  for (const type of READER_INPUT_EVENTS) {
    window.addEventListener(type, moving, { capture: true, passive: true });
  }
  const releaseTheirScroll = watchTheReadersScroll(() => {
    placedByAMove = false;
    take();
  });
  return {
    afterFocus: () => {
      if (focusedRowIn(tree) === null) return;
      placedByAMove = theReaderIsScrolling();
      focusNeedsLayout = true;
      sizes.unobserve(tree);
      sizes.observe(tree);
    },
    dispose: () => {
      sizes.disconnect();
      window.removeEventListener("scroll", scrolled, true);
      window.removeEventListener("click", pressed, true);
      for (const type of READER_INPUT_EVENTS) {
        window.removeEventListener(type, moving, true);
      }
      cancelAnimationFrame(pressFrame);
      releaseTheirScroll();
    },
  };
}

/** Whether the first line of `row` - the line its bullet stands on - is whole on screen: below
 *  the band that stays at the top and above the box at the foot, by the heights the page
 *  publishes for them, as `bringOnScreen` reads them (`publishedHeight`). */
function firstLineOnScreen(row: HTMLElement): boolean {
  const line = (
    row.querySelector<HTMLElement>("[data-node-bullet]") ?? row
  ).getBoundingClientRect();
  const band = publishedHeight(IDENTITY_HEIGHT_PROPERTY);
  const foot = publishedHeight(FOOT_HEIGHT_PROPERTY);
  return line.top >= band && line.bottom <= window.innerHeight - foot;
}

/** A row of the outline that draws a node, rather than a branch's counted line. */
type DrawnNodeRow = Extract<DrawnRow, { readonly kind: "node" }>;

/** The row that draws node `id`, the first where the node stands at more than one place, or
 *  undefined where the rows draw it nowhere. */
function nodeRowOf(rows: readonly DrawnRow[], id: string): DrawnNodeRow | undefined {
  return rows.find((row): row is DrawnNodeRow => row.kind === "node" && row.node.id === id);
}

/**
 * Whether the focus is the page opening's to place (`IssueTree`'s `opening`): while nothing
 * holds it, or while `focused`, the row the opening last focused, holds it. Nothing holds it on
 * the page itself, or on an element that holds `tree`: the app focuses its main element at each
 * page change but the first (`app.tsx`), so an issue opened by a link of the dashboard starts
 * with the focus there, and read as somebody's focus that ended the opening with the focus on no
 * row (`focusIsLoose`). A focus nobody holds is the opening's again where the row it focused has
 * left the page: a later read drew its node under another key - a node sits under the issue
 * until its parent's read answers, then under that parent - and the browser drops the focus of
 * an element taken out of the page. Read as somebody else's focus, that ended the opening, and
 * the page opened with the focus on no row. A row still on the page that lost the focus lost it
 * to something else, a script's blur among them, which ends the opening.
 */
function openingMayFocus(tree: HTMLElement | null, focused: HTMLElement | undefined): boolean {
  return focusIsLoose(tree)
    ? focused?.isConnected !== true
    : focused?.contains(document.activeElement) === true;
}

/** The node a write was made under, by the item the line wrote to; the tree's own root for a
 *  write on the issue itself; undefined where the view the tree draws holds no such node. */
function landingParent(
  root: TreeNode,
  under: { readonly id: string; readonly kind: string } | undefined
): TreeNode | undefined {
  return under === undefined ? root : pathToTarget(root, { id: under.id, kind: "item" })?.at(-1);
}

/** The facts of `node` the panel draws while its row has the focus: who wrote it, the item it
 *  is, its own address and its state, and its own words, which the panel names it by as every
 *  place that names a node by its one line does (`FocusedNode.text`). */
export function focusedNodeOf(node: TreeNode): FocusedNode {
  const item = conversationItem(node);
  return {
    ...(node.author === undefined ? {} : { author: node.author }),
    id: node.id,
    ...(item === undefined ? {} : { item }),
    ...(node.reference === undefined ? {} : { reference: node.reference }),
    ...(node.source === undefined ? {} : { source: node.source }),
    ...(node.state === undefined ? {} : { state: nodeStateWord(node.state) }),
    text: node.text,
    ...(node.tree === undefined ? {} : { tree: node.tree }),
    type: node.type,
  };
}

/**
 * The handler for a tree's `onBlur`, by the outline's rule for the focus leaving it.
 *
 * The focus leaving the tree with no press under way - by Tab, by a script's blur, by the tree's
 * own Escape - lets go of the row it left at once (`onLeave`): its body and acts, its focused
 * look, what a key reported at it and its own placing on screen go together, since nothing is
 * open at a row the reader has left, and a report lasts until the next key, which Tab is.
 *
 * The focus leaving it for a press on something else of the page lets go of the row one task
 * after that press ends, once its click has landed. A press focuses what it lands on as it goes
 * down, before the press ends: the body closing then shortened the page under the pointer, a
 * control below the row rose by the body's height, and the click that ends the press landed on
 * something else or on nothing, so the control never fired. A press that leaves the focus on no
 * control is such a leave too: Safari focuses no button a press lands on. The press ends as the
 * tree's own press does (`press-focus.ts`'s `trackPress`). Escape anywhere on the page lets go
 * of the row at once while a press keeps it, and the focus back in the tree by the time the
 * press has ended keeps it.
 *
 * A row the reader is editing in keeps its body (`editing`): the document's editor moves into
 * it, which drops the focus for a frame as it leaves the page, and that is no reader leaving the
 * tree. The editing ending with the focus out of the tree all the same - the reader moved on by
 * Tab, or by a press once it is over (`useNodeEditing.ts`) - is them gone, and lets go of the row
 * then, as a blur to where the focus is would have.
 *
 * The panel goes back to the issue's own facts whenever the focus leaves the tree, except for
 * Details, or the control that opens it: Details is where a reader reads the node's facts, and
 * the next row focused replaces them. Nor does it while the focus is in the box at the page's
 * foot (`FOOT_BOX`), which Tab reaches from a row before Details where Details stands beside the
 * outline, so the row's controls in Details' facts are reached by Tab too (decision 570): the
 * focus leaving the box is read as leaving the tree, kept for Details and let go for anywhere
 * else but the tree, whose row the focus comes back to sets its own facts.
 */
export function useReleaseFocus({
  editing,
  onLeave,
}: {
  /** Whether a row of the tree is being edited. */
  readonly editing: boolean;
  /** Lets go of the row the focus left - its body, its look, what a key reported at it: as the
   *  focus leaves with no press under way, and once a press that took it elsewhere has ended. */
  readonly onLeave: () => void;
}): (event: { currentTarget: HTMLElement; relatedTarget: EventTarget | null }) => void {
  const setFocusedNode = useSetFocusedNode();
  // The tree the focus left while a press was under way, whose row that keeps until the task
  // after the press ends, and the latest `onLeave`, which that task calls, or an Escape anywhere
  // on the page before it. The Escape is read in the capture phase, so a handler that answers
  // the key and stops it - a menu closing, a dialog closing - still lets the row go.
  const left = useRef<HTMLElement | null>(null);
  const leave = useRef(onLeave);
  leave.current = onLeave;
  // The tree a blur left while a row of it was being edited, which let go of nothing then: the
  // editing ending with the focus out of that tree lets go of its row (`letGo`).
  const leftEditing = useRef<HTMLElement | null>(null);
  // Whether a press is under way, from its mousedown - whose default is what moves the focus,
  // for a mouse and for a tap's mouse events alike - until the task after it ends
  // (`trackPress`). The blur it causes reads it to tell a press from Tab or a script's blur.
  const press = useRef<Press | undefined>(undefined);
  // The watch on the box at the page's foot while the focus the tree let go of is in it, which
  // ends as the focus leaves the box, as the tree lets go of another row, or as the tree goes.
  const inBox = useRef<AbortController | undefined>(undefined);
  useEffect(() => {
    // Lets go of the row a press kept, unless the focus has come back to its tree, whose row
    // that took it is the focused one now.
    const release = () => {
      const tree = left.current;
      if (tree === null) return;
      left.current = null;
      if (!tree.contains(document.activeElement)) leave.current();
    };
    const closeOnEscape = (event: KeyboardEvent) => {
      if (event.key === "Escape") release();
    };
    const listening = new AbortController();
    window.addEventListener("keydown", closeOnEscape, { capture: true, signal: listening.signal });
    press.current = trackPress({ onEnd: release, signal: listening.signal, starts: ["mousedown"] });
    return () => {
      listening.abort();
      inBox.current?.abort();
    };
  }, []);
  // Keeps the facts of the node the focus left `tree` for `to` in the panel, or lets go of them,
  // by the rule above.
  const keepFacts = useCallback(
    function keep(tree: HTMLElement, to: EventTarget | null) {
      inBox.current?.abort();
      if (to instanceof Node && tree.contains(to)) return;
      if (to instanceof Element && to.closest(`[${DETAILS_ATTRIBUTE}]`) !== null) return;
      const box = to instanceof Element ? to.closest<HTMLElement>(FOOT_BOX) : null;
      if (box === null) {
        setFocusedNode(undefined);
        return;
      }
      const watch = new AbortController();
      inBox.current = watch;
      box.addEventListener(
        "focusout",
        (event) => {
          const next = event.relatedTarget;
          if (!(next instanceof Node && box.contains(next))) keep(tree, next);
        },
        { signal: watch.signal }
      );
    },
    [setFocusedNode]
  );
  // Lets go of the row of `tree`, which the focus left for `to`, by the rule above.
  const letGo = useCallback(
    (tree: HTMLElement, to: EventTarget | null) => {
      if (to instanceof Node && tree.contains(to)) return;
      if (press.current?.pressing !== true) {
        left.current = null;
        onLeave();
      } else {
        left.current = tree;
      }
      keepFacts(tree, to);
    },
    [keepFacts, onLeave]
  );
  useEffect(() => {
    const tree = leftEditing.current;
    if (editing || tree === null) return;
    leftEditing.current = null;
    letGo(tree, document.activeElement);
  }, [editing, letGo]);
  return useCallback(
    (event: { currentTarget: HTMLElement; relatedTarget: EventTarget | null }) => {
      if (editing) {
        leftEditing.current = event.currentTarget;
        return;
      }
      letGo(event.currentTarget, event.relatedTarget);
    },
    [editing, letGo]
  );
}

/** The widths the tree is read one node at a time at, one level below the node it is on: below
 *  1024 px, where three levels of indent and a row's own words do not fit together. It is
 *  the exact negation of the width the Contents pane is drawn from (`contents-frame.tsx`'s
 *  `CONTENTS_PANE_QUERY`), so no width - a zoomed browser, a fractional device-pixel ratio -
 *  draws the pane beside a tree read one node at a time, or neither. */
export const ZOOMED_TREE_QUERY = "not all and (min-width: 64rem)";

/** One ask the Contents list makes of the outline (`outline-request.tsx`): the node to go to,
 *  where there is one, and whether Focus branch is on as it asks. `seq` is one past the last
 *  ask's, and an outline acts on each `seq` once (`useTakeOutlineRequest`). */
export interface OutlineRequest {
  readonly focusBranch: boolean;
  readonly id: string | undefined;
  readonly seq: number;
}
