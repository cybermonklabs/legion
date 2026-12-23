import { useQueries } from "@tanstack/react-query";
import {
  type ComponentProps,
  memo,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link, useNavigate } from "react-router-dom";

import { artifactBlocksQuery } from "../../../api/queries";
import { Chip } from "../../../components/Chip";
import { pageHairBorder, pagePaperBg, textMutedOnCanvas } from "../../../theme/classes";
import {
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
} from "../../../theme/shell-classes";
import {
  type KnownReferences,
  namesBlockByLine,
  PublishedReferenceNames,
  type PublishedReferences,
  useKnownReferences,
} from "../../refs/reference-names";
import { parseNodeReference, referenceHref } from "../../refs/routes";
import { useKeymap } from "../../shell/keymap";
import { conversationPath } from "../decisions-filter/decisions-parts";
import { chipName } from "../first-line";
import { useSetFocusedNode } from "../focused-node";
import { focusedNodeOf, IssueTree, landOnRow, useReleaseFocus } from "../IssueTree";
import { heldBy, type NodeChip, type TreeNode } from "../issue-tree";
import { useRowOnScreen } from "../NodeRow";
import { lineOrKindWord, useNodeLine } from "../node-line";
import type { OutlineReads } from "../outline-reads";
import { authorText, pageChrome } from "../page-structure";
import { CONTROL_LABELS, PLAN_WORDS, PRESET_NAMES, STATE_LINES } from "../page-words";
import { FailedLineLeaves, FailedReadLine } from "../slots/failed-read-line";
import type { FailedRead } from "../tree-read-state";
import { moveToRow, treeEnterKey } from "../useTreeKeymap";
import {
  needsChip,
  type PlanBar,
  type PlanChartRow,
  type PlanCycle,
  type PlanEntry,
  planChart,
  planOrder,
  taskDocumentIds,
  writtenOrder,
} from "./plan-order";

export type PlanRead = "plan" | "statements";

export type PlanFailedRead = Pick<FailedRead, "failure" | "retry" | "retrying"> & {
  readonly read: PlanRead;
};

export type PlanReads =
  | { readonly state: "waiting" }
  | { readonly state: "answered" }
  | {
      readonly state: "failed";
      readonly failed: readonly PlanFailedRead[];
      readonly out: boolean;
    };

export function PlanFilterBody({
  emptyLine,
  namesLine,
  plan,
  published,
  reads,
  root,
  ...tree
}: ComponentProps<typeof IssueTree> & {
  namesLine: OutlineReads["names"];
  plan: readonly TreeNode[];
  published: PublishedReferences;
  reads: PlanReads;
}): ReactNode {
  const [steps, setSteps] = useState(false);
  const { artifacts } = tree;
  const documentIds = useMemo(() => taskDocumentIds(plan, artifacts), [artifacts, plan]);
  const written = useQueries({
    combine: blockIdsOf,
    queries: documentIds.map((id) => ({ ...artifactBlocksQuery(id), enabled: false })),
  });
  const entries = useMemo(() => {
    const held = new Map<string, readonly string[]>();
    for (const [rank, id] of documentIds.entries()) {
      const blocks = written[rank];
      if (blocks !== undefined) held.set(id, blocks);
    }
    return planOrder(writtenOrder(plan, artifacts, held));
  }, [artifacts, documentIds, plan, written]);
  const answered = reads.state === "answered";
  const inView = useMemo(() => {
    const held = new Map<string, TreeNode>();
    if (!answered) return held;
    for (const node of root.children) if (!held.has(node.id)) held.set(node.id, node);
    return held;
  }, [answered, root]);
  const cycles = useMemo(
    () =>
      entries.flatMap((entry) =>
        entry.kind === "cycle" && entry.tasks.some((task) => inView.has(task.id)) ? [entry] : []
      ),
    [entries, inView]
  );
  const ordered = useMemo(() => {
    const rows = entries
      .flatMap((entry) => (entry.kind === "step" ? [entry.task] : entry.tasks))
      .flatMap((task) => {
        const node = inView.get(task.id);
        return node === undefined ? [] : [node];
      });
    return { ...root, children: rows, held: heldBy(rows) };
  }, [entries, inView, root]);
  const revealed = tree.reveal?.at(-1)?.id;
  const [taken, setTaken] = useState<string | undefined>(undefined);
  const landing = revealed !== undefined && revealed !== taken;
  const show = (next: boolean): void => {
    setTaken(revealed);
    setSteps(next);
  };
  const empty = inView.size === 0;
  const unreadable = reads.state === "failed" ? reads.failed : [];
  const failedLines = [
    ...unreadable.map(({ failure, read, retry, retrying }) => ({
      failure,
      key: read,
      message: UNREADABLE_LINES[read],
      retry,
      retrying,
    })),
    ...namesLine,
  ];
  const saysEmpty = empty && answered && emptyLine !== undefined;
  const emptyLineId = useId();
  const leaves = useContext(FailedLineLeaves);
  const treeBox = useCallback(
    (element: HTMLDivElement | null) =>
      element === null
        ? undefined
        : () => {
            if (element.contains(document.activeElement)) leaves?.();
          },
    [leaves]
  );
  const drawnBody = (
    <div
      className="mt-3 mb-[120px] flex w-full min-w-0 flex-col max-[761px]:mt-0"
      data-plan-body=""
    >
      {}
      {failedLines.map((line) => (
        <div className="mb-2.5" data-plan-unreadable={line.key} key={line.key}>
          <FailedReadLine
            failure={line.failure}
            message={line.message}
            onRetry={line.retry}
            retrying={line.retrying}
          />
        </div>
      ))}
      {/* The one control: the chart of time, or the ordered steps. A plan with no task has
          nothing to switch between. The box is 22 px under the view row, and 10 px at 760 px
          and below, as the prototype's `.plan` is: the issue's column already stands 10 px
          under the row (`pt-2.5` of `[data-testid="issue-column"]`), so the box adds 12 px, and
          nothing at 760 px and below. The 120 px above the page's foot are the box's, so the
          steps keep them as the chart does. */}
      {empty ? null : (
        // biome-ignore lint/a11y/useSemanticElements: two toggles of one control; a fieldset would draw a frame the picture has none of.
        <div
          aria-label={PRESET_NAMES.plan}
          className="mb-2.5 flex min-w-0 flex-wrap gap-1.5"
          data-plan-switch=""
          role="group"
        >
          <Chip
            hooks={{ "data-plan-view": "chart" }}
            onClick={() => show(false)}
            pageShape="pill"
            selected={!steps}
          >
            <span {...pageChrome}>{PLAN_WORDS.chart}</span>
          </Chip>
          <Chip
            hooks={{ "data-plan-view": "steps" }}
            onClick={() => show(true)}
            pageShape="pill"
            selected={steps}
          >
            <span {...pageChrome}>{PLAN_WORDS.steps}</span>
          </Chip>
        </div>
      )}
      {empty ? (
        <div className="mb-3 flex min-w-0 flex-col" ref={treeBox}>
          <div
            aria-busy={reads.state === "waiting" || (reads.state === "failed" && reads.out)}
            aria-describedby={saysEmpty ? emptyLineId : undefined}
            aria-label={CONTROL_LABELS.tree}
            className="flex min-w-0 flex-col"
            role="tree"
            tabIndex={-1}
          />
          {saysEmpty ? (
            <p className={`py-1 text-sm ${textMutedOnCanvas}`} id={emptyLineId} {...pageChrome}>
              {emptyLine}
            </p>
          ) : null}
        </div>
      ) : steps ? (
        <>
          {cycles.map((cycle) => (
            <CycleLine cycle={cycle} key={cycleIds(cycle.tasks)} />
          ))}
          {}
          <IssueTree
            {...tree}
            focusReveal={tree.focusReveal && landing}
            published={published}
            root={ordered}
          />
        </>
      ) : (
        <PlanChart
          {...(tree.addressActs === undefined ? {} : { addressActs: tree.addressActs })}
          entries={entries}
          holdsEscape={tree.holdsEscape}
          inView={inView}
          land={landing ? revealed : undefined}
          onLanded={setTaken}
          readings={published.readings}
          reveal={revealed}
        />
      )}
    </div>
  );
  return <PublishedReferenceNames published={published}>{drawnBody}</PublishedReferenceNames>;
}

const UNREADABLE_LINES: Readonly<Record<PlanRead, string>> = {
  plan: STATE_LINES.plan_unreadable,
  statements: STATE_LINES.spec_unreadable,
};

function blockIdsOf(
  answers: readonly { readonly data?: readonly { readonly id: string }[] | undefined }[]
): readonly (readonly string[] | undefined)[] {
  return answers.map((answer) => answer.data?.map((block) => block.id));
}

function cycleIds(tasks: readonly TreeNode[]): string {
  return tasks.map((one) => one.id).join(" ");
}

function CycleLine({ cycle, inChart = false }: { cycle: PlanCycle; inChart?: boolean }): ReactNode {
  return (
    <p
      className={`mb-2.5 flex min-w-0 flex-wrap items-baseline gap-x-2 text-sm leading-5 ${pageMutedText}`}
      data-plan-cycle=""
    >
      <span {...pageChrome}>{PLAN_WORDS.cycle}</span>
      {cycle.tasks.map((task) => (
        <TaskLink inChart={inChart} key={task.id} task={task} />
      ))}
    </p>
  );
}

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

function chipLine(
  chip: Pick<NodeChip, "reading" | "ref"> | undefined,
  { lines, names }: KnownReferences
): string {
  if (chip?.reading === undefined) return "";
  const route = parseNodeReference(chip.ref);
  const name = namesBlockByLine(route, chip.reading) ? lines.get(chip.ref) : names.get(chip.ref);
  return name === undefined ? "" : chipName(route, name);
}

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

const CHART_COLUMNS =
  "grid min-w-0 grid-cols-[330px_minmax(0,1fr)_320px] max-[1241px]:grid-cols-[260px_minmax(0,1fr)_220px]";

const CAP = `text-xs leading-4 font-semibold tracking-[0.08em] uppercase ${pageQuietText}`;

const FOCUSED =
  "bg-page-step-tint shadow-[inset_3px_0_0_var(--color-page-step)] max-[761px]:bg-page-paper max-[761px]:shadow-[0_0_0_2px_var(--color-page-paper),0_0_0_4px_var(--color-page-ink)]";

const CHART_ROW = "[data-plan-bar-row], [data-plan-cycle-row]";

interface DrawnPlace {
  readonly key: string;
  readonly row: PlanChartRow;
  readonly task: TreeNode;
}

function PlanChart({
  addressActs,
  entries,
  holdsEscape,
  inView,
  land,
  onLanded,
  readings,
  reveal,
}: {
  addressActs?: RefObject<AbortController | undefined>;
  entries: readonly PlanEntry[];
  holdsEscape: boolean;
  inView: ReadonlyMap<string, unknown>;
  land: string | undefined;
  onLanded: (id: string) => void;
  readings: PublishedReferences["readings"];
  reveal: string | undefined;
}): ReactNode {
  const navigate = useNavigate();
  const setFocusedNode = useSetFocusedNode();
  const chart = useRef<HTMLDivElement | null>(null);
  const { end, rows: places } = useMemo(() => planChart(entries), [entries]);
  const rows = useMemo(
    () =>
      places.flatMap((row): DrawnPlace[] => {
        if (row.kind === "bar") {
          return inView.has(row.task.id) ? [{ key: row.task.id, row, task: row.task }] : [];
        }
        const task = row.tasks.find((one) => one.id === reveal) ?? row.tasks[0];
        return task === undefined || !row.tasks.some((one) => inView.has(one.id))
          ? []
          : [{ key: cycleIds(row.tasks), row, task }];
      }),
    [inView, places, reveal]
  );
  const bars = useMemo(
    () => places.flatMap((row) => (row.kind === "bar" && inView.has(row.task.id) ? [row] : [])),
    [inView, places]
  );
  const [focused, setFocused] = useState<string | undefined>(undefined);
  const [stop, setStop] = useState<string | undefined>(undefined);
  const tabStop = rows.some((place) => place.key === stop)
    ? stop
    : (
        rows.find((place) => place.task.id === reveal) ??
        rows.find((place) => place.row.kind === "bar") ??
        rows[0]
      )?.key;

  const takeFocus = useCallback(
    (key: string, task: TreeNode) => {
      setFocused(key);
      setStop(key);
      setFocusedNode(focusedNodeOf(task));
    },
    [setFocusedNode]
  );
  const leave = useCallback(() => setFocused(undefined), []);
  const releaseFocus = useReleaseFocus({ editing: false, onLeave: leave });
  const landingHold = useRef<AbortController | undefined>(undefined);
  useEffect(() => () => landingHold.current?.abort(), []);
  useEffect(() => {
    if (land === undefined || !rows.some((place) => place.task.id === land)) return;
    const row = chart.current?.querySelector<HTMLElement>(
      `[data-node-row][data-node-id="${CSS.escape(land)}"]`
    );
    if (row == null) return;
    onLanded(land);
    landOnRow(row, landingHold, undefined, addressActs?.current?.signal);
  }, [addressActs, land, onLanded, rows]);

  const [links, setLinks] = useState<{
    readonly height: number;
    readonly paths: readonly { readonly d: string; readonly of: readonly string[] }[];
    readonly width: number;
  }>({ height: 0, paths: [], width: 0 });
  useLayoutEffect(() => {
    const element = chart.current;
    if (element === null) return;
    const measure = () => {
      const frame = element.getBoundingClientRect();
      const boxes = new Map<string, { left: number; right: number; y: number }>();
      for (const drawn of element.querySelectorAll("[data-plan-bar]")) {
        const rect = drawn.getBoundingClientRect();
        boxes.set(drawn.getAttribute("data-plan-bar") ?? "", {
          left: rect.left - frame.left,
          right: rect.right - frame.left,
          y: rect.top - frame.top + rect.height / 2,
        });
      }
      const paths = bars.flatMap((bar) => {
        const to = boxes.get(bar.task.id);
        if (to === undefined) return [];
        return bar.needs.flatMap((needed) => {
          const from = boxes.get(needed.id);
          if (from === undefined) return [];
          const bend = Math.max(18, (to.left - from.right) / 2);
          return [
            {
              d: `M${from.right} ${from.y} C${from.right + bend} ${from.y} ${to.left - bend} ${to.y} ${to.left - 1} ${to.y}`,
              of: [needed.id, bar.task.id],
            },
          ];
        });
      });
      setLinks((previous) =>
        previous.height === frame.height &&
        previous.width === frame.width &&
        previous.paths.length === paths.length &&
        paths.every((path, index) => {
          const held = previous.paths[index];
          return (
            held !== undefined &&
            held.d === path.d &&
            held.of.length === path.of.length &&
            held.of.every((id, at) => id === path.of[at])
          );
        })
          ? previous
          : { height: frame.height, paths, width: frame.width }
      );
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const resized = new ResizeObserver(measure);
    resized.observe(element);
    return () => resized.disconnect();
  }, [bars]);

  const items = (): HTMLElement[] => [
    ...(chart.current?.querySelectorAll<HTMLElement>(CHART_ROW) ?? []),
  ];
  const at = (held: readonly HTMLElement[]): number => {
    const active = document.activeElement;
    return active === null ? -1 : held.findIndex((row) => row === active || row.contains(active));
  };
  const reading = (): boolean =>
    document.activeElement === null ||
    document.activeElement === document.body ||
    at(items()) !== -1;
  const barFrom = (held: readonly HTMLElement[], from: number, by: 1 | -1): number => {
    for (let index = from + by; index >= 0 && index < held.length; index += by) {
      if (held[index]?.hasAttribute("data-plan-bar-row") === true) return index;
    }
    return from;
  };
  const moveTo = (held: readonly HTMLElement[], index: number): void => {
    const target = held[index];
    if (target !== undefined) moveToRow(target, { preventScroll: true });
  };
  useKeymap("issue", [
    treeEnterKey({ moveTo: (index) => moveTo(items(), index), rows: items }),
    {
      effect: "moves the reader",
      id: "tree-next",
      keys: ["j", "ArrowDown"],
      label: "Move to the next row",
      palette: false,
      run: () => {
        const held = items();
        moveTo(held, barFrom(held, at(held), 1));
      },
      when: () => reading() && items().length > 0,
    },
    {
      effect: "moves the reader",
      id: "tree-previous",
      keys: ["k", "ArrowUp"],
      label: "Move to the previous row",
      palette: false,
      run: () => {
        const held = items();
        const on = at(held);
        moveTo(held, on === -1 ? barFrom(held, -1, 1) : barFrom(held, on, -1));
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
        moveTo(held, barFrom(held, -1, 1));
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
        const held = items();
        moveTo(held, barFrom(held, held.length, -1));
      },
      when: () => at(items()) !== -1,
    },
    {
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
      effect: "moves the reader",
      id: "tree-edit",
      keys: "Enter",
      label: "Go to the focused step in the conversation",
      palette: false,
      run: () => {
        const task = rows[items().indexOf(document.activeElement as HTMLElement)]?.task;
        const path = task === undefined ? undefined : conversationPath(task);
        if (path !== undefined) navigate(path);
      },
      when: () => items().includes(document.activeElement as HTMLElement),
    },
    {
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
      when: () => {
        const held = items();
        const onRow = held.includes(document.activeElement as HTMLElement);
        return at(held) !== -1 && !(holdsEscape && onRow);
      },
    },
  ]);

  return (
    <div
      className={`relative min-w-0 rounded-[10px] border pb-2 max-[761px]:rounded-none max-[761px]:border-0 max-[761px]:pb-0 ${pageLineBorder} ${pagePaperBg}`}
      data-plan-chart=""
      ref={chart}
    >
      {}
      <div
        className={`${CHART_COLUMNS} min-h-10 items-center max-[761px]:hidden`}
        data-plan-head=""
      >
        <span className={`px-3.5 ${CAP}`} {...pageChrome}>
          {PLAN_WORDS.steps}
        </span>
        <div className="relative min-w-0 self-stretch">
          <Units end={end} />
        </div>
        <span className={`px-3.5 ${CAP}`} {...pageChrome}>
          {PLAN_WORDS.serves}
        </span>
      </div>
      <div aria-label={CONTROL_LABELS.tree} className="min-w-0" onBlur={releaseFocus} role="tree">
        {rows.map((place) =>
          place.row.kind === "cycle" ? (
            <CycleRow
              cycle={place.row}
              focused={focused === place.key}
              key={place.key}
              onFocus={() => takeFocus(place.key, place.task)}
              tabStop={tabStop === place.key}
              task={place.task}
            />
          ) : (
            <BarRow
              bar={place.row}
              end={end}
              focused={focused === place.key}
              key={place.key}
              onFocus={() => takeFocus(place.key, place.task)}
              readings={readings}
              tabStop={tabStop === place.key}
            />
          )
        )}
      </div>
      {}
      <svg
        aria-hidden="true"
        className="pointer-events-none absolute top-0 left-0 overflow-visible max-[761px]:hidden"
        data-plan-links=""
        height={links.height}
        width={links.width}
      >
        {links.paths.map((path) => {
          const mine = focused !== undefined && path.of.includes(focused);
          return (
            <path
              d={path.d}
              data-plan-link={path.of.join(" ")}
              fill="none"
              key={path.of.join(" ")}
              stroke={mine ? "var(--color-page-step)" : "var(--color-page-quiet)"}
              strokeWidth={mine ? 2 : 1.4}
            />
          );
        })}
      </svg>
    </div>
  );
}

function CycleRow({
  cycle,
  focused,
  onFocus,
  tabStop,
  task,
}: {
  cycle: PlanCycle;
  focused: boolean;
  onFocus: () => void;
  tabStop: boolean;
  task: TreeNode;
}): ReactNode {
  const ref = useRef<HTMLDivElement | null>(null);
  const press = useRowOnScreen(ref, focused);
  return (
    <div
      aria-level={1}
      className={`border-t px-3.5 pt-2 outline-none max-[761px]:border-0 max-[761px]:px-0 ${pageLineBorder} ${
        focused ? FOCUSED : ""
      }`}
      data-node-id={task.id}
      data-node-row=""
      data-node-type={task.type}
      data-plan-cycle-row={cycleIds(cycle.tasks)}
      onFocus={onFocus}
      onPointerDown={press}
      ref={ref}
      role="treeitem"
      tabIndex={tabStop ? 0 : -1}
    >
      <CycleLine cycle={cycle} inChart />
    </div>
  );
}

const Units = memo(function Units({ end }: { end: number }): ReactNode {
  const unit = 100 / end;
  return (
    <span
      aria-hidden="true"
      className="absolute inset-0 block max-[761px]:hidden"
      data-plan-axis=""
    >
      {Array.from({ length: end + 1 }, (_unused, tick) => (
        <i
          className="absolute inset-y-0 w-px bg-page-line"
          key={tick}
          style={tick === end ? { right: 0 } : { left: `${tick * unit}%` }}
        />
      ))}
    </span>
  );
});

function BarRow({
  bar,
  end,
  focused,
  onFocus,
  readings,
  tabStop,
}: {
  bar: PlanBar;
  end: number;
  focused: boolean;
  onFocus: () => void;
  readings: PublishedReferences["readings"];
  tabStop: boolean;
}): ReactNode {
  const task = bar.task;
  const known = useKnownReferences();
  const line = useTaskLine(task);
  const unit = 100 / end;
  const ref = useRef<HTMLDivElement | null>(null);
  const press = useRowOnScreen(ref, focused);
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
    <div
      aria-level={1}
      className={`${CHART_COLUMNS} min-h-[54px] items-center border-t outline-none max-[761px]:my-2 max-[761px]:flex max-[761px]:flex-wrap max-[761px]:gap-x-1.5 max-[761px]:gap-y-[5px] max-[761px]:rounded-lg max-[761px]:border max-[761px]:border-l-4 max-[761px]:border-l-page-step max-[761px]:px-3 max-[761px]:py-2.5 ${pageLineBorder} ${
        focused ? FOCUSED : ""
      }`}
      data-node-id={task.id}
      data-node-row=""
      data-node-type={task.type}
      data-plan-bar-row=""
      data-plan-start={bar.start}
      onFocus={onFocus}
      onPointerDown={press}
      ref={ref}
      role="treeitem"
      tabIndex={tabStop ? 0 : -1}
    >
      <div className="min-w-0 px-3.5 py-2 max-[761px]:contents">
        <p
          className={`text-[15px] leading-[22px] break-words ${pageInkText} max-[761px]:-order-2 max-[761px]:min-w-0 max-[761px]:basis-full`}
          data-node-words=""
          {...line.marks}
        >
          {line.reads}
          {line.words}
        </p>
        <p
          className={`mt-px flex min-w-0 flex-wrap gap-x-1.5 text-xs leading-[18px] ${pageQuietText} max-[761px]:contents`}
          data-plan-facts=""
        >
          <span data-plan-no-size="" {...pageChrome}>
            {PLAN_WORDS.no_size}
          </span>
          {needs.length === 0 ? null : (
            <>
              <span {...pageChrome}>· {PLAN_WORDS.needs}</span>
              {needs.map(({ marks, needed, words }) => (
                <span data-plan-need={needed.id} key={needed.id} {...marks}>
                  {words}
                </span>
              ))}
            </>
          )}
        </p>
      </div>
      <div className="relative h-[54px] min-w-0 max-[761px]:-order-1 max-[761px]:my-[3px] max-[761px]:h-2.5 max-[761px]:basis-full max-[761px]:rounded-[5px] max-[761px]:bg-page-mark">
        <Units end={end} />
        <span
          aria-hidden="true"
          className="absolute top-4 block h-[22px] rounded-[5px] border-[1.5px] border-dashed border-page-step bg-page-step-tint max-[761px]:top-0 max-[761px]:h-full"
          data-plan-bar={task.id}
          style={{ left: `${bar.start * unit}%`, width: `${unit}%` }}
        />
      </div>
      <div
        className="flex min-w-0 flex-wrap items-start gap-[5px] px-3.5 py-2 max-[761px]:contents"
        data-plan-serves=""
      >
        {serves.map((one) => {
          const href = one.route === undefined ? undefined : referenceHref(one.route);
          const look = `min-w-0 rounded-[5px] border px-1.5 text-xs leading-[18px] font-semibold text-page-statement [overflow-wrap:anywhere] ${pageHairBorder}`;
          return href === undefined ? (
            <span className={look} data-plan-serve="" key={one.key} {...authorText}>
              {one.line}
            </span>
          ) : (
            <span className={`relative ${look}`} data-plan-serve="" key={one.key}>
              <Link
                className="dispatch-inline-link after:absolute after:-inset-px after:content-['']"
                tabIndex={-1}
                to={href}
                {...authorText}
              >
                {one.line}
              </Link>
            </span>
          );
        })}
      </div>
    </div>
  );
}
