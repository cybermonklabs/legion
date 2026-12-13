import { useQuery } from "@tanstack/react-query";
import {
  type ComponentProps,
  type CSSProperties,
  memo,
  type ReactNode,
  useCallback,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

import { whoAmIQuery } from "../../api/queries";
import type { Artifact } from "../../api/types";
import { pageQuietText } from "../../theme/shell-classes";
import { useAgentText } from "../refs/AgentName";
import { EVENT_FRESH } from "../refs/reference-target";
import type { PointMark } from "./current-point";
import { useDocumentAdmissions } from "./document-admission";
import { documentOfNode } from "./issue-artifacts";
import type { TreeNode } from "./issue-tree";
import { DepthGuides, NodeRow } from "./NodeRow";
import type { ThreadMark } from "./outline-thread-read";
import { authorText, pageChrome } from "./page-structure";
import { type AuthorKind, authorKind, CONTROL_LABELS, isReader } from "./page-words";
import type { RowPaint } from "./row-paint";
import type { DrawnRow } from "./tree-fold";
import { rowKeyOf } from "./tree-keys";
import { nodeEditable } from "./useNodeEditing";

/**
 * The rows of the issue's tree, drawn.
 *
 * It is the drawing alone: which rows there are is the fold's (`tree-fold.ts`), and what the
 * reader opened, pinned, focused and is editing in is `IssueTree.tsx`'s, which hands each row
 * what it is. A row below the levels the fold drew is one line saying how many nodes it holds
 * and opening them in place.
 */
export function TreeRows({
  artifacts,
  context,
  cycle,
  editing,
  focused,
  isClosed,
  onFocus,
  onOpenDeeper,
  onPin,
  onToggle,
  paint,
  pinned,
  points,
  report,
  rows,
  tabStop,
  threads,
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
  onOpenDeeper: (id: string) => void;
  onPin: (row: string) => void;
  onToggle: (node: TreeNode, expanded: boolean | undefined) => void;
  /** The tree's task-sliced drawing queue. */
  paint: RowPaint;
  /** The keys of the rows whose bodies the reader pinned open. */
  pinned: ReadonlySet<string>;
  /** Each row that carries the conversation's current point, by its key (`current-point.ts`'s
   *  `pointMarks`, R12): a row it holds no key of is not marked. */
  points: ReadonlyMap<string, PointMark>;
  /** What a key reported when it had nowhere to go, and the key of the row it was pressed on,
   *  which draws it (`NodeRow`'s `report`). */
  report?: { readonly line: string; readonly row: string | undefined };
  rows: readonly DrawnRow[];
  /** The key of the row that is the tree's one tab stop. */
  tabStop: string | undefined;
  /** Each thread's newest write by the node that draws it (`threadMarks`). */
  threads: ReadonlyMap<string, ThreadMark>;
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
  // The fold rebuilds row wrappers even when their authors and answerers stay the same.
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
  // The reader, whose own words carry the ink rule and whose name is drawn in the ink.
  const reader = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data?.login;
  // What each document's room last admitted the page to, read once for every row: a row of a
  // document its room admitted read-only takes no typing (`nodeEditable`).
  const admissions = useDocumentAdmissions();
  const acts = useRef({ onFocus, onPin, onToggle, rows });
  useLayoutEffect(() => {
    acts.current = { onFocus, onPin, onToggle, rows };
  });
  const actions = useMemo(
    () => ({
      focus: (key: string) => {
        const row = acts.current.rows.find((row) => rowKeyOf(row) === key);
        if (row?.kind === "node") acts.current.onFocus(key, row.node);
      },
      pin: (key: string) => acts.current.onPin(key),
      // The fold the row's control shows: a press does what the control says, whatever newer
      // state the row's queued draw still waits to show (`QueuedNodeRow`).
      toggle: (key: string, expanded: boolean | undefined) => {
        const row = acts.current.rows.find((row) => rowKeyOf(row) === key);
        if (row?.kind === "node") acts.current.onToggle(row.node, expanded);
      },
    }),
    []
  );
  return rows.map((row) => {
    const key = rowKeyOf(row);
    if (row.kind === "deeper") {
      return (
        <QueuedBranchMore
          held={row.held}
          key={key}
          level={row.level}
          onOpen={() => onOpenDeeper(row.of.id)}
          paint={paint}
          rowKey={key}
        />
      );
    }
    const place = documentOfNode(row.node.id, artifacts);
    return (
      <QueuedNodeRow
        actions={actions}
        answerer={row.node.answer === undefined ? undefined : agentText.author(row.node.answer.by)}
        authorKind={authorKind(row.node.author)}
        authorName={agentText.author(row.node.author)}
        body={
          focused === key || pinned.has(key) || editing?.row === key || drawsBody(cycle, row.level)
        }
        context={context.has(row.node.id)}
        current={points.get(key)}
        document={place?.artifact}
        editable={nodeEditable(place, isClosed, admissions)}
        editing={editing?.row === key ? editing.artifactId : undefined}
        expanded={row.expanded}
        focused={focused === key}
        foldable={!(row.level === 1 && row.node.id === zoomRoot)}
        folded={row.folded}
        isClosed={isClosed}
        key={key}
        level={row.level}
        node={row.node}
        ownAnswer={isReader(row.node.answer?.by, reader)}
        paint={paint}
        pinned={pinned.has(key)}
        placesItself={unplaced !== key}
        reader={isReader(row.node.author, reader)}
        report={report?.row === key ? report.line : undefined}
        rowKey={key}
        tabStop={tabStop === key}
        threadRead={threads.get(row.node.id)}
      />
    );
  });
}

/** Row-local values only: a new focus or a new slice does not redraw every earlier NodeRow. */
type RowDrawing = Omit<
  ComponentProps<typeof NodeRow>,
  "author" | "onFocus" | "onPin" | "onToggle"
> & {
  readonly actions: {
    readonly focus: (key: string) => void;
    readonly pin: (key: string) => void;
    readonly toggle: (key: string, expanded: boolean | undefined) => void;
  };
  readonly authorKind: AuthorKind;
  readonly authorName: string;
  readonly paint: RowPaint;
  readonly reader: boolean;
};

/** Whether a drawn row's change is drawn in the commit that makes it rather than queued: the
 *  row's focus, its editor, its tab stop and what a key reported at it are the reader's place,
 *  and its pin is the answer to their press of Keep open or Let close on it, focused or not,
 *  whose words say what the next press does. */
function drawsAtOnce(next: RowDrawing, drawn: RowDrawing): boolean {
  return (
    next.focused ||
    drawn.focused ||
    next.editing !== undefined ||
    drawn.editing !== undefined ||
    next.tabStop !== drawn.tabStop ||
    next.report !== drawn.report ||
    next.pinned !== drawn.pinned
  );
}

/** Keep the row's React identity through later slices, updates and moves. A focused row's
 *  controls and an editor hand-off are drawn at once; bulk mounts and body changes are queued,
 *  but where the commit that makes them draws what it brings itself (`RowPaint`'s
 *  `drawInCommit`): a row it mounts is drawn from its first render, and a drawn row it renders
 *  again in that render. A row waiting to be drawn keeps its one place in the queue whatever its
 *  props become, and is drawn by its latest committed props when its turn comes; a reader's act
 *  that changes it makes it one of the act's rows, drawn before the rest (`expedite`), and the
 *  row the act is made from, where it is drawn already, is drawn again in the act's own task
 *  (`RowPaint`'s `endCommit`). Until then a drawn row shows its last drawn state, and its fold
 *  control, and the arrows on it (`useTreeKeymap.ts`'s `rowsDrawnLater`), do what it shows.
 *  A row the page's own focus is about to land on (`RowPaint`'s `arrive`) is drawn focused, its
 *  body open, from its first draw, so the landing a frame later adds nothing to its height. */
const QueuedNodeRow = memo(function QueuedNodeRow(props: RowDrawing): ReactNode {
  const { paint, rowKey } = props;
  const [drawn, setDrawn] = useState<RowDrawing | undefined>(() =>
    paint.drawsInCommit() ? props : undefined
  );
  const latest = useRef(props);
  // The release of the row's queued draw while it waits (`RowPaint`'s `add`).
  const queued = useRef<(() => void) | undefined>(undefined);
  const draw = useCallback(() => {
    queued.current = undefined;
    setDrawn(latest.current);
  }, []);
  const watch = useCallback(
    (changed: () => void) => paint.watchArrival(rowKey, changed),
    [paint, rowKey]
  );
  const arrival = useSyncExternalStore(watch, () => paint.arrivalOf(rowKey));
  const atOnce =
    (drawn !== props && paint.drawsInCommit()) ||
    (drawn !== undefined && drawsAtOnce(props, drawn));
  // Leaving the page gives the place up, and StrictMode's simulated remount then queues the row
  // again below; a change of props keeps it.
  useLayoutEffect(
    () => () => {
      queued.current?.();
      queued.current = undefined;
    },
    []
  );
  useLayoutEffect(() => {
    latest.current = props;
    if (drawn === props) return;
    if (atOnce) {
      queued.current?.();
      queued.current = undefined;
      setDrawn(props);
      return;
    }
    queued.current ??= paint.add(rowKey, draw, drawn !== undefined);
    paint.expedite(rowKey);
  }, [atOnce, draw, drawn, paint, props, rowKey]);
  const shown = atOnce ? props : drawn;
  if (shown === undefined) return null;
  return arrival === undefined || arrival.mayFocus?.() === false || shown.focused ? (
    <DrawNodeRow {...shown} />
  ) : (
    <DrawNodeRow {...shown} body focused placesItself={arrival.placesItself} />
  );
});

const DrawNodeRow = memo(function DrawNodeRow({
  actions,
  authorKind,
  authorName,
  paint: _paint,
  reader,
  ...drawing
}: RowDrawing): ReactNode {
  const { rowKey } = drawing;
  const focus = useCallback(() => actions.focus(rowKey), [actions, rowKey]);
  const pin = useCallback(() => actions.pin(rowKey), [actions, rowKey]);
  const toggle = useCallback(
    () => actions.toggle(rowKey, drawing.expanded),
    [actions, rowKey, drawing.expanded]
  );
  const author = useMemo(
    () => ({ kind: authorKind, name: authorName, reader }),
    [authorKind, authorName, reader]
  );
  return <NodeRow {...drawing} author={author} onFocus={focus} onPin={pin} onToggle={toggle} />;
});

/** A branch's counted line, drawn by the same queue as the rows around it, in their order, or
 *  in the commit that brings it where that commit draws what it brings (`drawInCommit`); one a
 *  reader's act brings is one of the act's rows (`RowPaint`'s `add`). */
function QueuedBranchMore({
  paint,
  rowKey,
  ...line
}: {
  held: number;
  level: number;
  onOpen: () => void;
  paint: RowPaint;
  rowKey: string;
}): ReactNode {
  const [drawn, setDrawn] = useState(() => paint.drawsInCommit());
  useLayoutEffect(() => {
    if (!drawn) return paint.add(rowKey, () => setDrawn(true));
  }, [drawn, paint, rowKey]);
  return drawn ? <BranchMore {...line} /> : null;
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

/** The one row a branch below the drawn levels folds to: how many rows it holds, in words
 *  that agree with the count, and the control that opens them in place, at the level its nodes
 *  would stand at and under the guides of the levels above it. */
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
      <DepthGuides depth={depth} />
      <button
        className="dispatch-inline-link font-medium underline decoration-page-hair underline-offset-[3px]"
        onClick={onOpen}
        tabIndex={-1}
        type="button"
        {...pageChrome}
      >
        {/* One run of text: below 1280 px, where a pointer of the device is coarse, `styles.css`
            makes the button a flex box. It lays the count's span and the following words side by
            side and drops the space at the start of the words, yielding "21more rows below". */}
        <span>
          <span {...authorText}>{held}</span>{" "}
          {held === 1 ? CONTROL_LABELS.deeper_row : CONTROL_LABELS.deeper_rows}
        </span>
      </button>
    </div>
  );
}
