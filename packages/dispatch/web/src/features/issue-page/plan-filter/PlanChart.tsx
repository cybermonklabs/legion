import {
  Fragment,
  type KeyboardEvent,
  type MouseEvent,
  memo,
  type ReactNode,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link, useNavigate } from "react-router-dom";

import { inputMethodKey } from "../../../hooks/inputMethodKey";
import { pageLinkTarget, pageListLine } from "../../../theme/classes";
import { pageInkText, pageMutedText, pageQuietText } from "../../../theme/shell-classes";
import {
  type KnownReferences,
  namesBlockByLine,
  type PublishedReferences,
  useKnownReferences,
} from "../../refs/reference-names";
import { parseNodeReference, referenceHref } from "../../refs/routes";
import { useKeymap } from "../../shell/keymap";
import { conversationPath } from "../decisions-filter/decisions-parts";
import { chipName, drawnLine } from "../first-line";
import { useSetFocusedNode } from "../focused-node";
import { focusedNodeOf, landOnRow, useReleaseFocus } from "../IssueTree";
import type { NodeChip, TreeNode } from "../issue-tree";
import { useViewRowOnScreen } from "../NodeRow";
import { lineOrKindWord, useNodeLine } from "../node-line";
import { type OneLineBox, oneLineCut, useOneLineBox } from "../one-line";
import { authorText, pageChrome } from "../page-structure";
import { BLOCK_ATTRIBUTE_LABELS, CONTROL_LABELS, PLAN_WORDS } from "../page-words";
import { RowText } from "../RowText";
import { ROWS_PENDING_ATTRIBUTE } from "../row-chunks";
import { useRowChunks } from "../useRowChunks";
import { moveToRow, treeEnterKey } from "../useTreeKeymap";
import {
  type PlanChart as Chart,
  chainStarts,
  needsChip,
  type PlanBar,
  type PlanChartRow,
  type PlanCycle,
  trackWords,
} from "./plan-order";

/** The key of a cycle's place: its tasks' ids, one space between two. */
export function cycleIds(tasks: readonly TreeNode[]): string {
  return tasks.map((one) => one.id).join(" ");
}

/** One cycle, as one line that lists the tasks in it, each a link that lands on that task, drawn
 *  over the steps (the prototype's own line above the plan, `.psum`, proto-v3.html :490). Its
 *  links take Tab as any link does there: a task of a cycle is reached by the keyboard in both
 *  drawings, the chart's row of it being one stop of the chart's Tab (`CycleWords`). */
export function CycleLine({ cycle }: { cycle: PlanCycle }): ReactNode {
  return (
    <p
      className={`mb-2.5 flex min-w-0 flex-wrap items-baseline gap-x-2 text-sm leading-5 ${pageMutedText}`}
      data-plan-cycle=""
    >
      <CycleWords cycle={cycle} inChart={false} />
    </p>
  );
}

/** What a cycle's line says: the page's words for tasks that need each other, then each task by
 *  its own first line (`TaskLink`), a space before each, which the line's flex box draws as its
 *  gap and the chart's one line of a row as a space. In the chart the line is a row of the tree,
 *  which is one stop of Tab, so its links take none and `f` reaches them. */
function CycleWords({ cycle, inChart }: { cycle: PlanCycle; inChart: boolean }): ReactNode {
  return (
    <>
      <span {...pageChrome}>{PLAN_WORDS.cycle}</span>
      {cycle.tasks.map((task) => (
        <Fragment key={task.id}>
          {" "}
          <TaskLink inChart={inChart} task={task} />
        </Fragment>
      ))}
    </>
  );
}

/** The task's one line, the line the page draws for it wherever it draws one: the node's own one
 *  line, read as the outline reads the same node's folded line (`node-line.tsx`'s
 *  `useNodeLine`): its first block that holds words, so a heading is never run into the
 *  paragraph after it, cut by R1's first-line rule with an ellipsis where the cut falls inside a
 *  sentence, and a reference in it read by its target's name once the page's batched read names
 *  it and as the words its author wrote until then (R8), as the task's row under Steps reads it,
 *  so the switch changes the drawing alone. A task that holds no words is named by the page's
 *  word for its kind, never by its id (`lineOrKindWord`), and every task by nothing until the
 *  projection answers, one pre-paint commit on a page whose engine is loaded. The marks say whose
 *  words the line is: the author's, or the page's own for a task that holds none. `reads` draws
 *  nothing, and the caller mounts it where it draws the line. */
function useTaskLine(task: TreeNode): {
  readonly marks: Readonly<Record<string, string>>;
  readonly reads: ReactNode;
  readonly words: string;
} {
  const { line, reads } = useNodeLine(task, { surface: "plan-task-line" });
  return {
    marks: line === "" ? pageChrome : authorText,
    reads,
    words: lineOrKindWord(line, task.type),
  };
}

/** The words the chart names a chip's target by - a need's, and a statement's a step serves - as
 *  a tie's chip names it (`NodeRow.tsx`'s `Chip`): a block whose words the chip's reading holds
 *  by the line the names store projects from that reading (`namesBlockByLine`,
 *  `KnownReferences.lines`), and any other target by the name the store holds for it - a task or
 *  a statement whose words hold none by the page's word for its kind (`target-naming.ts`'s
 *  `treeContext`) - each cut as a chip cuts it (`chipName`). Nothing for a chip the tree has not
 *  named (no `reading`), and nothing while the store holds no name for it. The reading list's
 *  `node-row-chip` (`DISPATCH_READING_SURFACES`) says why a chip draws its words so. */
function chipLine(
  chip: Pick<NodeChip, "reading" | "ref"> | undefined,
  { lines, names }: KnownReferences
): string {
  if (chip?.reading === undefined) return "";
  const route = parseNodeReference(chip.ref);
  const name = namesBlockByLine(route, chip.reading) ? lines.get(chip.ref) : names.get(chip.ref);
  return name === undefined ? "" : chipName(route, name);
}

/** One task of a cycle, by its own first line, as the link a reader follows to it where its
 *  address names a page (`referenceHref`): in no tab order of its own in the chart's row. */
function TaskLink({ inChart, task }: { inChart: boolean; task: TreeNode }): ReactNode {
  const route = task.reference === undefined ? undefined : parseNodeReference(task.reference);
  const href = route === undefined ? undefined : referenceHref(route);
  const line = useTaskLine(task);
  return href === undefined ? (
    <span className="min-w-0 break-words" {...line.marks}>
      {line.reads}
      {line.words}
    </span>
  ) : (
    <Link
      className={`dispatch-inline-link min-w-0 break-words underline decoration-page-hair underline-offset-[3px] ${pageMutedText}`}
      {...(inChart ? { tabIndex: -1 } : {})}
      to={href}
      {...line.marks}
    >
      {line.reads}
      {line.words}
    </Link>
  );
}

/**
 * What a row's one line takes beside the words of its label, in CSS pixels, by its classes: the
 * gutter at the chart's left where the lines of what the focused step needs are drawn (`pl-4`),
 * the space after the step's place (`mr-2`), the space between the label and the cell (`gap-2`),
 * the cell where the step's bar would stand (`w-[120px]`, design part 5.5) and the row's right
 * padding (`pr-2`).
 */
const ROW = { cell: 120, gap: 8, gutter: 16, padding: 8, place: 8 } as const;

/** The type of a label's words and of its place, in `rem`: 14 px. */
const LABEL_REM = 0.875;

/** How far into the gutter a line of what the focused step needs bends, in pixels: short of the
 *  chart's left edge by 4 px. */
const LINE_BEND = ROW.gutter - 4;

/** The row the reader is on, a step's or a cycle's, as the prototype's `.prow.focused` draws it:
 *  the step's tint and a rule of its colour at its left, so the mark is not the tint alone. */
const FOCUSED = "bg-page-step-tint shadow-[inset_3px_0_0_var(--color-page-step)]";

/** The line above a row that begins a chain of steps needing nothing of the steps above it
 *  (`chainStarts`), drawn inside the row's own height, so the row stays one line of the list's
 *  height; with the focused row's mark beside it where that row holds the focus. */
const CHAIN_LINE = "shadow-[inset_0_1px_0_var(--color-page-line)]";
const FOCUSED_CHAIN =
  "bg-page-step-tint shadow-[inset_3px_0_0_var(--color-page-step),inset_0_1px_0_var(--color-page-line)]";

/** Every row of the chart, a step's and a cycle's, in the order it is drawn. */
const CHART_ROW = "[data-plan-bar-row], [data-plan-cycle-row]";

/** One place the chart draws: its row, the key its focus and its tab stop are held under, the
 *  task it stands for - the step's own, or for a cycle the task its row gives to Details and to
 *  Enter - its place in the plan, whether a line stands above it between two chains, and what its
 *  cell says. */
interface DrawnPlace {
  readonly chainStart: boolean;
  readonly key: string;
  readonly place: number;
  readonly row: PlanChartRow;
  readonly task: TreeNode;
  readonly track: string;
}

/** The row of the chart that holds task `id`, a step's or the cycle's it is in, inside `chart`. */
function rowHolding(chart: HTMLElement, id: string): HTMLElement | null {
  const escaped = CSS.escape(id);
  return chart.querySelector<HTMLElement>(
    `[data-plan-bar-row][data-node-id="${escaped}"], [data-plan-cycle-row~="${escaped}"]`
  );
}

/**
 * The chart of time (dispatch://INFRA-6968's design part 5.5, root R26): one row per place in the
 * plan's order, at every width, one line tall - 32 px with a mouse and 44 px by touch, the list
 * line that is its own target (`pageListLine`, design part 4). A row's label is its place, the
 * places standing in one column at the chart's left, and its task's first line cut at a word to
 * the row's room (`oneLineCut`); at the row's right a cell of 120 px says why the chart draws the
 * step no bar (`trackWords`): the model holds no size for a task, so the plan holds no bar, and the
 * label takes the rest of the row. A cycle's row lists the tasks that need each other. Between two
 * chains of steps that need nothing of each other a line stands (`chainStarts`). The chart does not
 * scroll sideways: the label and the cell share the row's width.
 *
 * The lines of what a step needs are the focused row's alone, drawn from the left end of its label
 * to the left end of each needed step's label, bent into the gutter at the chart's left; no other
 * row draws any (P4). A press on a row focuses it and opens it in place - its words whole, its
 * size, the names of what it needs and the statements it serves (`OpenedStep`) - and a second
 * press, Escape or Left closes it; Right opens it from the keyboard. Details' "The row you are on"
 * draws the same, as the focus gives it the row's task.
 *
 * The places and the order are the whole plan's (`chart`), and the chart draws those that hold a
 * task of the view (`inView`): a step a words filter leaves keeps the place it has on the whole
 * plan, and its cell names, after "after", every step it waits on, drawn or not.
 *
 * It is the outline the page draws under this view, so it is one tree named as the outline is,
 * and its rows are its items: the outline's own keys work it, under the ids the outline registers
 * them with (`useTreeKeymap.ts`), so `?` names each once. Each takes the outline's label but
 * `tree-link`, `tree-edit`, `tree-unfold` and `tree-fold`, whose labels say what they do here.
 * Tab from the page itself enters the chart at its one tab stop, the arrows and `j`/`k` reach the
 * steps in order and pass over a cycle's row, Home and End the first and the last step, `f` steps
 * through the focused row's links, Escape gives a row back from its link, closes an opened row,
 * and leaves the chart from the row, and Enter goes to the row's task in the conversation, where
 * it is edited. The focus on a row puts its task in Details. A focus anywhere inside a row - the
 * row's own, or a link of it that a pointer went down on - is the focus on that row, as it is on
 * the outline's (`NodeRow.tsx`): the row takes the mark, the lines, Details and the Tab stop, and
 * the keys, which find the row that holds the focus (`at`), move from there. The focus leaving
 * the chart lets go of its row by the outline's rule (`releaseFocus`, below).
 *
 * A cycle's row takes the focus too, as a step's does: a press on it, an address naming one of
 * its tasks, and the Tab stop where the chart draws no step. It stands for the task the address
 * names, else its first, and from it the arrows go to the step after it and the step before it.
 *
 * The one Tab stop is the row the reader last stood on, else the row the address names, else the
 * first step's, else the first cycle's. The address's row is the stop so that the stage, which
 * gives a focus nobody holds to the tree's tab-stop row (`slots/stage.tsx`), gives it to that row,
 * and the landing keeps it (`landOnRow`). Each row places itself on screen by the outline's one
 * hook (`useRowOnScreen`), so the keys move the focus without the browser's own scroll, which
 * knows nothing of the band that stays at the top of the page.
 */
export function PlanChart({
  chart: whole,
  holdsEscape,
  inView,
  land,
  onLanded,
  places,
  readings,
  reveal,
}: {
  /** The whole plan's chart (`planChart`): its rows in the plan's order. */
  chart: Chart;
  /** Whether the page takes Escape from a row before the chart is left: the words filter's,
   *  which comes first in the key table's order (`slots/view-plan.tsx`). */
  holdsEscape: boolean;
  /** The view's tasks by id: a place is drawn where it holds one of them. */
  inView: ReadonlyMap<string, unknown>;
  /** The node the address names while it is the view's to put the focus on: once per address
   *  for the whole view, and not past a press of the switch (`PlanFilterBody`), since the chart
   *  is drawn anew at every press. */
  land: string | undefined;
  /** Says the address's node has taken the focus. */
  onLanded: (id: string) => void;
  /** The place of each task of the whole plan's chart, by its id (`plan-order.ts`'s
   *  `chartPlaces`), which the view reads once beside the chart. */
  places: ReadonlyMap<string, number>;
  /** How the page names each target its batched read answered (`PublishedReferences.readings`),
   *  which an opened step names the statement it is drawn under by (`OpenedStep`). */
  readings: PublishedReferences["readings"];
  /** The node the address names: the task a cycle's row stands for where it is one of its own. */
  reveal: string | undefined;
}): ReactNode {
  const navigate = useNavigate();
  const setFocusedNode = useSetFocusedNode();
  const chart = useRef<HTMLDivElement | null>(null);
  const tree = useRef<HTMLDivElement | null>(null);
  const box = useOneLineBox(tree);
  // Where each run of steps that needs nothing above it begins (`chainStarts`), read once per
  // chart rather than at each keystroke of a words filter.
  const starts = useMemo(() => chainStarts(whole.rows, places), [places, whole]);
  const rows = useMemo(() => {
    // The index of the last row drawn, so a row that a words filter draws after rows it left
    // out stands under a line wherever a chain began between the two.
    let drawnAt = -1;
    return whole.rows.flatMap((row, index): DrawnPlace[] => {
      const tasks = row.kind === "bar" ? [row.task] : row.tasks;
      if (!tasks.some((one) => inView.has(one.id))) return [];
      const task =
        row.kind === "bar" ? row.task : (tasks.find((one) => one.id === reveal) ?? tasks[0]);
      if (task === undefined) return [];
      const after = drawnAt;
      let chainStart = false;
      if (after !== -1) {
        for (let at = after + 1; at <= index && !chainStart; at += 1) chainStart = starts.has(at);
      }
      drawnAt = index;
      const waitsOn = row.needs.flatMap((needed) => {
        const place = places.get(needed.id);
        return place === undefined ? [] : [place];
      });
      return [
        {
          chainStart,
          key: row.kind === "bar" ? row.task.id : cycleIds(row.tasks),
          place: index + 1,
          row,
          task,
          track: trackWords(waitsOn),
        },
      ];
    });
  }, [inView, places, reveal, starts, whole]);
  // How many digits the plan's last place takes, which every place's column is as wide as.
  const digits = String(whole.rows.length).length;
  // The room a step's words have on its one line: the tree's width less the row's other parts.
  const room = useMemo(
    () =>
      box === undefined
        ? 0
        : box.width -
          ROW.gutter -
          box.widthOf("0".repeat(digits), LABEL_REM, 500) -
          ROW.place -
          ROW.gap -
          ROW.cell -
          ROW.padding,
    [box, digits]
  );
  const [focused, setFocused] = useState<string | undefined>(undefined);
  // The row opened in place, by its key, which a press or Right opens and a second press, Escape
  // or Left closes.
  const [opened, setOpened] = useState<string | undefined>(undefined);
  // Where the chart's one tab stop rests, which outlives the focus leaving it.
  const [stop, setStop] = useState<string | undefined>(undefined);
  const tabStop = rows.some((place) => place.key === stop)
    ? stop
    : (
        rows.find((place) => place.task.id === reveal) ??
        rows.find((place) => place.row.kind === "bar") ??
        rows[0]
      )?.key;
  // The places drawn now (`useRowChunks`): at a cold open the places that fill two screens, as
  // the tree lays them out, and every place up to the ones the page is taking the reader to of
  // its own accord - the task the address names, the tab stop - so the landing, the focus and
  // the reader's place find their row in the first frame; the rest come in chunks, each in a task
  // of its own, below those. A key that goes to a step not drawn yet draws through it first
  // (`chunks.drawThrough`).
  const placeThrough = (match: (place: DrawnPlace) => boolean): number => rows.findIndex(match) + 1;
  const chunks = useRowChunks(
    rows.length,
    Math.max(
      placeThrough((place) => place.key === tabStop),
      land === undefined ? 0 : placeThrough((place) => place.task.id === land)
    ),
    tree
  );
  const drawn = useMemo(() => rows.slice(0, chunks.count), [chunks.count, rows]);

  // The focused row gives its task to Details (`focused-node.tsx`) as the outline gives a focused
  // node, by the outline's own facts of it (`focusedNodeOf`: who wrote it, the item it is, its
  // address, its state, its first line as its title, its kind), so a step's facts in Details
  // are the same in the chart and under "Steps".
  const takeFocus = useCallback(
    (key: string, task: TreeNode) => {
      setFocused(key);
      setStop(key);
      setFocusedNode(focusedNodeOf(task));
    },
    [setFocusedNode]
  );
  // The chart lets go of its focused row by the outline's own rule (`IssueTree.tsx`'s
  // `useReleaseFocus`): the focus leaving the chart with no press under way runs `leave` at
  // once, and a press that takes it elsewhere runs it once that press has ended, unless the
  // focus is back in the chart by then, so the row's mark and its lines go as the outline's row
  // lets go of its look. Details goes back to the issue's own facts as the focus leaves, unless
  // it goes to Details or the control that opens it. A focus moving within the chart is no
  // leave. The chart edits no row (Enter goes to the conversation), so no edit holds the focus.
  const leave = useCallback(() => setFocused(undefined), []);
  const releaseFocus = useReleaseFocus({ editing: false, onLeave: leave });
  // An address that names a task puts the focus on its row, a cycle's included, and holds the
  // row on screen until the reader acts, by the outline's own landing (`IssueTree.tsx`'s
  // `landOnRow`): the rows around it are still arriving and push it down the page.
  const landingHold = useRef<AbortController | undefined>(undefined);
  useEffect(() => () => landingHold.current?.abort(), []);
  useEffect(() => {
    if (land === undefined || !rows.some((place) => place.task.id === land)) return;
    const row = chart.current?.querySelector<HTMLElement>(
      `[data-node-row][data-node-id="${CSS.escape(land)}"]`
    );
    if (row == null) return;
    onLanded(land);
    landOnRow(row, landingHold);
  }, [land, onLanded, rows]);

  // The lines of what the focused step needs, from where the browser laid the labels out: from
  // the left end of each needed step's label to the left end of the focused one's, bent into the
  // gutter at the chart's left. They are read again whenever the focus, the opened row or the
  // chart's box changes. A need whose row is not drawn - a step the words filter left - has no
  // line.
  const [links, setLinks] = useState<{
    readonly height: number;
    readonly paths: readonly { readonly d: string; readonly of: string }[];
    readonly width: number;
  }>({ height: 0, paths: [], width: 0 });
  const focusedPlace = rows.find((place) => place.key === focused);
  // The read of the lines, which the chart's box's one observer calls too, with the focused step
  // it is drawn for now.
  const measureLinks = useRef(() => {});
  measureLinks.current = () => {
    const element = chart.current;
    if (element === null) return;
    const frame = element.getBoundingClientRect();
    const labelAt = (row: HTMLElement | null) => {
      const label = row?.querySelector("[data-plan-label]")?.getBoundingClientRect();
      return label === undefined
        ? undefined
        : { x: label.left - frame.left, y: label.top - frame.top + label.height / 2 };
    };
    const to =
      focusedPlace === undefined ? undefined : labelAt(rowHolding(element, focusedPlace.task.id));
    const paths =
      focusedPlace === undefined || to === undefined
        ? []
        : focusedPlace.row.needs.flatMap((needed) => {
            const from = labelAt(rowHolding(element, needed.id));
            if (from === undefined) return [];
            const bend = Math.min(to.x, from.x) - LINE_BEND;
            return [
              {
                d: `M${from.x} ${from.y} C${bend} ${from.y} ${bend} ${to.y} ${to.x} ${to.y}`,
                of: `${needed.id} ${focusedPlace.task.id}`,
              },
            ];
          });
    // A pass that finds every line where it was keeps the lines held, and draws nothing anew.
    setLinks((previous) =>
      previous.height === frame.height &&
      previous.width === frame.width &&
      previous.paths.length === paths.length &&
      paths.every(
        (path, index) =>
          previous.paths[index]?.d === path.d && previous.paths[index]?.of === path.of
      )
        ? previous
        : { height: frame.height, paths, width: frame.width }
    );
  };
  // biome-ignore lint/correctness/useExhaustiveDependencies: the lines are read again as the focused step changes, which `measureLinks` reads
  useLayoutEffect(() => {
    measureLinks.current();
  }, [focusedPlace]);
  // One observer of the chart's box for its life, which reads the lines again as it resizes.
  useLayoutEffect(() => {
    const element = chart.current;
    if (element === null || typeof ResizeObserver === "undefined") return;
    const resized = new ResizeObserver(() => measureLinks.current());
    resized.observe(element);
    return () => resized.disconnect();
  }, []);

  /** The chart's rows as the browser holds them, steps and cycles, in the order of `rows`. */
  const items = (): HTMLElement[] => [
    ...(chart.current?.querySelectorAll<HTMLElement>(CHART_ROW) ?? []),
  ];
  /** Which of `held` the reader is on, a link inside it included, or -1 when on none. */
  const at = (held: readonly HTMLElement[]): number => {
    const active = document.activeElement;
    return active === null ? -1 : held.findIndex((row) => row === active || row.contains(active));
  };
  /** Whether the reader is reading: on the page itself, or on a row of the chart. */
  const reading = (): boolean =>
    document.activeElement === null ||
    document.activeElement === document.body ||
    at(items()) !== -1;
  /** The first step's row of `held` past `from`, going `by` rows at a time, or `from` itself
   *  where there is none, so a move key at the chart's end stays on the row it is on, as the
   *  outline's move keys stop at its ends: the keys that move the reader pass over a cycle's
   *  row. */
  const stepFrom = (held: readonly HTMLElement[], from: number, by: 1 | -1): number => {
    for (let index = from + by; index >= 0 && index < held.length; index += by) {
      if (held[index]?.hasAttribute("data-plan-bar-row") === true) return index;
    }
    return from;
  };
  /** The outline's move to the `index`th of `held` (`useTreeKeymap.ts`'s `moveToRow`). */
  const moveTo = (held: readonly HTMLElement[], index: number): void => {
    const target = held[index];
    if (target !== undefined) moveToRow(target, { preventScroll: true });
  };
  /** The row the focus is on itself, not on a link inside it, or undefined. */
  const onRow = (): DrawnPlace | undefined =>
    rows[items().indexOf(document.activeElement as HTMLElement)];
  useKeymap("issue", [
    // The chart is one tab stop: Tab from the page itself enters it at that stop, the row the
    // reader last stood on, by the outline's own key (`useTreeKeymap.ts`'s `treeEnterKey`), so
    // after Escape the same Tab goes back to the row under either drawing.
    treeEnterKey({ moveTo: (index) => moveTo(items(), index), rows: items }),
    {
      effect: "moves the reader",
      id: "tree-next",
      keys: ["j", "ArrowDown"],
      label: "Move to the next row",
      palette: false,
      run: () => {
        const on = at(items());
        const next = rows.findIndex((place, index) => index > on && place.row.kind === "bar");
        if (next !== -1) chunks.drawThrough(next);
        const held = items();
        moveTo(held, stepFrom(held, on, 1));
      },
      when: () => reading() && items().length > 0,
    },
    {
      // Up from the page itself goes to the first step, as down does.
      effect: "moves the reader",
      id: "tree-previous",
      keys: ["k", "ArrowUp"],
      label: "Move to the previous row",
      palette: false,
      run: () => {
        const held = items();
        const on = at(held);
        moveTo(held, on === -1 ? stepFrom(held, -1, 1) : stepFrom(held, on, -1));
      },
      when: () => reading() && items().length > 0,
    },
    {
      effect: "moves the reader",
      id: "tree-first",
      keys: "Home",
      label: "Move to the first row",
      palette: false,
      run: () => {
        const held = items();
        moveTo(held, stepFrom(held, -1, 1));
      },
      when: () => at(items()) !== -1,
    },
    {
      effect: "moves the reader",
      id: "tree-last",
      keys: "End",
      label: "Move to the last row",
      palette: false,
      run: () => {
        chunks.drawThrough(rows.length - 1);
        const held = items();
        moveTo(held, stepFrom(held, held.length, -1));
      },
      when: () => at(items()) !== -1,
    },
    {
      // Right opens the row the reader is on in place, as a press does, which is the WAI-ARIA
      // tree pattern's rule for the key on a closed row. The opened step draws its words under
      // the row, which moves the reader, as the outline's unfold does.
      effect: "moves the reader",
      id: "tree-unfold",
      keys: "ArrowRight",
      label: "Open the focused step in place",
      palette: false,
      run: () => setOpened(onRow()?.key),
      when: () => onRow() !== undefined,
    },
    {
      // The step's words go from under the row, which moves the reader, as the outline's fold
      // does.
      effect: "moves the reader",
      id: "tree-fold",
      keys: "ArrowLeft",
      label: "Close the focused step",
      palette: false,
      run: () => setOpened(undefined),
      when: () => onRow() !== undefined && onRow()?.key === opened,
    },
    {
      // A link of the focused row - a task of a cycle, a link of an opened step's words, a
      // statement it serves - is in no tab order of its own, and the chart is one tab stop, so a
      // key reaches it; Enter on the link it left the focus on is the browser's own. The link is
      // focused as the outline's f focuses one, letting the browser bring it on screen, so a row
      // the reader scrolled away does not keep its link off screen.
      effect: "moves the reader",
      id: "tree-link",
      keys: "f",
      label: "Move to the next link on the focused row",
      palette: false,
      run: () => {
        const held = items();
        const links = [...(held[at(held)]?.querySelectorAll<HTMLElement>("a[href]") ?? [])];
        const on = links.indexOf(document.activeElement as HTMLElement);
        links[(on + 1) % links.length]?.focus();
      },
      when: () => {
        const held = items();
        return (held[at(held)]?.querySelector("a[href]") ?? null) !== null;
      },
    },
    {
      // Enter on a row goes to its task in the conversation, where it is edited: the chart
      // draws each step and edits none. A cycle's row goes to the task it stands for. On a link
      // inside the row Enter is the link's own.
      effect: "moves the reader",
      id: "tree-edit",
      keys: "Enter",
      label: "Go to the focused step in the conversation",
      palette: false,
      run: () => {
        const task = onRow()?.task;
        const path = task === undefined ? undefined : conversationPath(task);
        if (path !== undefined) navigate(path);
      },
      when: () => onRow() !== undefined,
    },
    {
      // From a link the reader reached inside a row, Escape gives the row back, since the row
      // is where the keys that move through the chart are; from the row itself it leaves the
      // chart, once the page has cleared its words filter, which comes first in the key table's
      // order. An opened row closes first (the tree's own `onKeyDown`). The outline's own
      // Escape, under its id (`useTreeKeymap.ts`'s `tree-leave`).
      effect: "moves the reader",
      id: "tree-leave",
      keys: "Escape",
      label: "Leave the control, then the tree",
      palette: false,
      run: () => {
        const held = items();
        const active = document.activeElement as HTMLElement | null;
        if (active !== null && held.includes(active)) {
          active.blur();
          return;
        }
        moveTo(held, at(held));
      },
      when: () => at(items()) !== -1 && !(holdsEscape && onRow() !== undefined),
    },
  ]);

  // Escape on an opened row closes it, before the page's own Escape - the words filter's, or
  // leaving the chart - which the key table runs only for a key nothing took (`keymap.ts`).
  const closeOnEscape = (event: KeyboardEvent<HTMLDivElement>) => {
    if (event.key !== "Escape" || inputMethodKey(event) || opened === undefined) return;
    if (onRow()?.key !== opened) return;
    event.preventDefault();
    setOpened(undefined);
  };
  // A press on a row opens it, and a second press closes it; a press on one of its links is the
  // link's, a press on the tree between rows is no row's, and a drag that selected words opens
  // and closes nothing. The tree takes the press for its rows, as it takes their keys.
  const toggle = (event: MouseEvent<HTMLDivElement>) => {
    if (!(event.target instanceof Element) || event.target.closest("a[href], button") !== null) {
      return;
    }
    if (window.getSelection()?.isCollapsed === false) return;
    const row = event.target.closest<HTMLElement>(CHART_ROW);
    const key = row === null ? undefined : rows[items().indexOf(row)]?.key;
    if (key === undefined) return;
    setOpened((held) => (held === key ? undefined : key));
  };

  return (
    <div className="relative min-w-0" data-plan-chart="" ref={chart}>
      <div
        aria-label={CONTROL_LABELS.tree}
        className="flex min-w-0 flex-col"
        onBlur={releaseFocus}
        onClick={toggle}
        onKeyDown={closeOnEscape}
        // Marks the chart while chunks of places are still to come (`useRowChunks`), which a
        // browser row that reads the rows waits out (`row-chunks.ts`'s `ROWS_PENDING`).
        {...(chunks.pending ? { [ROWS_PENDING_ATTRIBUTE]: "" } : {})}
        ref={tree}
        role="tree"
      >
        {drawn.map((place) => (
          <ChartRow
            box={box}
            digits={digits}
            focused={focused === place.key}
            key={place.key}
            onFocus={takeFocus}
            opened={opened === place.key}
            place={place}
            readings={readings}
            room={room}
            tabStop={tabStop === place.key}
          />
        ))}
      </div>
      {/* Decoration over the rows: the focused row's cell names what it waits on and its opened
          part names each need. The lines are drawn in the step's colour. */}
      <svg
        aria-hidden="true"
        className="pointer-events-none absolute top-0 left-0 overflow-visible"
        data-plan-links=""
        height={links.height}
        width={links.width}
      >
        {links.paths.map((path) => (
          <path
            d={path.d}
            data-plan-link={path.of}
            fill="none"
            key={path.of}
            stroke="var(--color-page-step)"
            strokeWidth={2}
          />
        ))}
      </svg>
    </div>
  );
}

/**
 * One row of the chart, a step's or a cycle's: one line of its place, its label and the cell where
 * its bar would stand, and, opened, what the line does not hold. It is the outline's row to the
 * page's readers (`[data-node-row]`, its node id), so `t p` and Details reach it as any row. A
 * cycle's row stands for `place.task` - the task the address names where it is one of the cycle's,
 * else its first - and `data-plan-cycle-row` holds every task of it. A focus inside the row, on one
 * of its links as well as on the row, takes the focus for it (`PlanChart`). The focused row places
 * itself on screen, clear of the band that stays at the top, by the outline's one hook, and a
 * press on it is left where the reader pressed (`useRowOnScreen`); it is not placed while it holds
 * the view's opening focus, so the view opens at the page's top. It is drawn again only where one
 * of its props changes (`memo`): a chunk of places drawn after the first (`useRowChunks`) would
 * draw every place before it again as well; its callback is the chart's own, the same from render
 * to render, and is called with the row's own key and task.
 */
const ChartRow = memo(function ChartRow({
  box,
  digits,
  focused,
  onFocus,
  opened,
  place,
  readings,
  room,
  tabStop,
}: {
  /** The tree's one reading of its width and its face (`useOneLineBox`), which a step's words
   *  are cut against; undefined until it is read. */
  box: OneLineBox | undefined;
  /** How many digits the plan's last place takes, which the column of places is as wide as. */
  digits: number;
  focused: boolean;
  /** Takes a focus anywhere in the row: the row's key and its task. */
  onFocus: (key: string, task: TreeNode) => void;
  opened: boolean;
  place: DrawnPlace;
  readings: PublishedReferences["readings"];
  /** The pixels a step's words have on its one line. */
  room: number;
  tabStop: boolean;
}): ReactNode {
  const ref = useRef<HTMLDivElement | null>(null);
  const press = useViewRowOnScreen(ref, focused);
  const { row, task } = place;
  const look = focused
    ? place.chainStart
      ? FOCUSED_CHAIN
      : FOCUSED
    : place.chainStart
      ? CHAIN_LINE
      : "";
  // An opened cycle's line lists all its tasks, wrapping; every other label is one line.
  const wraps = opened && row.kind === "cycle";
  return (
    <div
      aria-expanded={opened}
      aria-level={1}
      className={`relative flex min-w-0 flex-col justify-center outline-none ${pageListLine} ${look}`}
      data-node-id={task.id}
      data-node-row=""
      data-node-type={task.type}
      {...(row.kind === "bar"
        ? { "data-plan-bar-row": "" }
        : { "data-plan-cycle-row": cycleIds(row.tasks) })}
      data-plan-chain-start={place.chainStart ? "" : undefined}
      data-plan-place={place.place}
      onFocus={() => onFocus(place.key, task)}
      onPointerDown={press}
      ref={ref}
      role="treeitem"
      tabIndex={tabStop ? 0 : -1}
    >
      <div
        className={`flex min-w-0 items-center gap-2 pr-2 pl-4 ${opened ? "py-1.5 any-pointer-coarse:py-3" : ""}`}
      >
        <span
          className={`min-w-0 flex-1 text-sm leading-5 ${wraps ? "break-words" : "overflow-hidden whitespace-nowrap"}`}
          data-plan-label=""
        >
          {/* The step's place is a number of the plan's, as a count is, and no word of the
              page's own. */}
          <span
            className={`mr-2 inline-block font-medium tabular-nums ${pageMutedText}`}
            style={{ minWidth: `${digits}ch` }}
            {...authorText}
          >
            {place.place}
          </span>
          {row.kind === "bar" ? (
            <StepWords box={box} room={room} task={task} />
          ) : (
            <span className={pageMutedText} data-plan-cycle="">
              <CycleWords cycle={row} inChart />
            </span>
          )}
        </span>
        {/* A step's track keeps one width so its words start on the same line in every row. */}
        <span
          className={`w-[120px] shrink-0 text-xs leading-4 whitespace-nowrap ${pageQuietText}`}
          data-keeps-width=""
          data-plan-track=""
          {...pageChrome}
        >
          <NumbersAsData words={place.track} />
        </span>
      </div>
      {opened && row.kind === "bar" ? (
        <OpenedStep bar={row} focused={focused} readings={readings} />
      ) : null}
    </div>
  );
});

/** The page's words of a cell, "after 2, 5" or "after 3 steps", with each number in them marked
 *  as the plan's data, as a count is, and the words around them as the page's own. */
function NumbersAsData({ words }: { words: string }): ReactNode {
  return words.split(/(\d+)/).map((part, at) =>
    at % 2 === 1 ? (
      // biome-ignore lint/suspicious/noArrayIndexKey: a part is its place in the words alone.
      <span key={at} {...authorText}>
        {part}
      </span>
    ) : (
      part
    )
  );
}

/** A step's first line in its label (`useTaskLine`), cut again at a word to the pixels its one
 *  line leaves it (`oneLineCut`), so the label stays one line whatever the width; drawn uncut
 *  until the tree's width is read. */
function StepWords({
  box,
  room,
  task,
}: {
  box: OneLineBox | undefined;
  room: number;
  task: TreeNode;
}): ReactNode {
  const line = useTaskLine(task);
  const words = useMemo(
    () =>
      box === undefined
        ? line.words
        : drawnLine(
            oneLineCut({
              after: 0,
              before: 0,
              room,
              text: line.words,
              widthOf: (text) => box.widthOf(text, LABEL_REM),
            })
          ),
    [box, line.words, room]
  );
  return (
    <span className={pageInkText} data-plan-words="" {...line.marks}>
      {line.reads}
      {words}
    </span>
  );
}

/**
 * What a step's row opened in place draws under its line (design part 5.5): the step's words
 * whole, then one line of its size - "No estimate", since the model holds none - the names of the
 * steps it needs and the statements it serves, each a link to its statement.
 *
 * A need is named by the task's own `needs` chip for it (`needsChip`), as the tree names it and
 * the steps' row draws it, in the needed task's marks: the author's words, or the page's own
 * where that task holds none, since the tree names it then by its kind's word. A chip the tree
 * has not named, or names by no words, names no task, so the row draws no need for it, names none
 * from the needed task's own node, and draws "· needs" only before a need it draws.
 *
 * The statements are the parent the filter draws as no row, where it is a statement, and each
 * statement the task is also under, each named as the row's needs are (`chipLine`): by the line
 * the names store projects from the reading the page published for it, and by the page's word for
 * its kind where it holds no words. The tree draws the parent no chip, so it is named by its
 * address and the reading the page published for it (`readings`). One the store holds no name for
 * yet, one the page published no reading for, and a parent the model gives no address, are named
 * by nothing, as a chip draws nothing until its name comes. Two of one task can carry the same
 * reference, since the server refuses a pointer named twice only by its raw value: each is keyed
 * by its reference, and a repeat by the count of those before it that hold it.
 */
function OpenedStep({
  bar,
  focused,
  readings,
}: {
  bar: PlanBar;
  focused: boolean;
  readings: PublishedReferences["readings"];
}): ReactNode {
  const task = bar.task;
  const known = useKnownReferences();
  const keyed = new Map<string, number>();
  const parent = task.parentLine;
  const serves = [
    ...(parent?.type !== "requirement" || parent.reference === undefined
      ? []
      : [{ reading: readings.get(parent.reference), ref: parent.reference }]),
    ...task.alsoUnder,
  ]
    .flatMap((chip) => {
      const line = chipLine(chip, known);
      return line === ""
        ? []
        : [{ line, reference: chip.ref, route: parseNodeReference(chip.ref) }];
    })
    .map((one) => {
      const base = `ref:${one.reference}`;
      const before = keyed.get(base) ?? 0;
      keyed.set(base, before + 1);
      return { ...one, key: before === 0 ? base : `${before} ${base}` };
    });
  const needs = bar.needs.flatMap((needed) => {
    const words = chipLine(needsChip(task, needed), known);
    const marks =
      needed.reference !== undefined && known.lines.has(needed.reference) ? authorText : pageChrome;
    return words === "" ? [] : [{ marks, needed, words }];
  });
  return (
    <div className="flex min-w-0 flex-col gap-1 pr-2 pb-2 pl-4" data-plan-opened="">
      <div className={`min-w-0 text-sm leading-5 break-words ${pageInkText}`} data-plan-text="">
        <RowText focused={focused} markdown={task.text} source={task.source} tree={task.tree} />
      </div>
      <p
        className={`flex min-w-0 flex-wrap items-baseline gap-x-1.5 text-xs leading-5 any-pointer-coarse:gap-x-2 any-pointer-coarse:gap-y-2 ${pageQuietText}`}
        data-plan-facts=""
      >
        <span data-plan-size="" {...pageChrome}>
          {PLAN_WORDS.no_estimate}
        </span>
        {needs.length === 0 ? null : (
          <>
            <span {...pageChrome}>· {PLAN_WORDS.needs}</span>
            {needs.map(({ marks, needed, words }) => (
              <span
                className="min-w-0 break-words"
                data-plan-need={needed.id}
                key={needed.id}
                {...marks}
              >
                {words}
              </span>
            ))}
          </>
        )}
        {serves.length === 0 ? null : (
          <>
            <span {...pageChrome}>· {BLOCK_ATTRIBUTE_LABELS.serves}</span>
            {serves.map((one) => {
              const href = one.route === undefined ? undefined : referenceHref(one.route);
              return (
                <span className="min-w-0 [overflow-wrap:anywhere]" data-plan-serve="" key={one.key}>
                  {href === undefined ? (
                    <span {...authorText}>{one.line}</span>
                  ) : (
                    <Link
                      className={`underline decoration-page-bullet underline-offset-[3px] ${pageLinkTarget} ${pageMutedText}`}
                      tabIndex={-1}
                      to={href}
                      {...authorText}
                    >
                      {one.line}
                    </Link>
                  )}
                </span>
              );
            })}
          </>
        )}
      </p>
    </div>
  );
}
