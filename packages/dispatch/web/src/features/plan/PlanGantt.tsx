import { isRequirementNodeAddress } from "@legion/contracts/dispatch-block-ref";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useCallback, useContext, useId, useMemo } from "react";
import { Link } from "react-router-dom";

import { roleDocument } from "../../api/issue-cache";
import { artifactBlocksQuery, issueStepsQuery } from "../../api/queries";
import type { IssueDetails, ReferenceTarget } from "../../api/types";
import { useNow } from "../../hooks/useNow";
import { pageHairBorder, textMutedOnCanvas } from "../../theme/classes";
import { pageMutedText } from "../../theme/shell-classes";
import { type AssembledTree, assembleTree, firstLineIn } from "../conversation-tree/assemble";
import type { ConversationPages } from "../conversation-tree/useConversationTree";
import { conversationTreeQuery } from "../conversation-tree/useConversationTree";
import { chipName, drawnLine, firstLineOf } from "../issue-page/first-line";
import type { FocusedNode } from "../issue-page/focused-node";
import { authorText, pageChrome } from "../issue-page/page-structure";
import { CONTROL_LABELS, EMPTY_STATE_LINES, PLAN_WORDS, STATE_LINES } from "../issue-page/page-words";
import { FailedLineLeaves, FailedReadLine } from "../issue-page/slots/failed-read-line";
import { EVENT_FRESH, standsFailed } from "../refs/reference-target";
import { parseNodeReference, referenceHref } from "../refs/routes";
import { documentSourceOf } from "../refs/text-references";
import { useStepsCatchUp } from "../steps/steps-catch-up";
import { GanttChart, type GanttPart } from "./gantt/GanttChart";
import { DEFAULT_TASK, estimateWords, planTaskRows } from "./gantt/gantt-rows";
import { type GanttEntry, type GanttRow, planChart, planOrder } from "./gantt/plan-order";
import { type PlanTask, planTaskNamesQuery, planTasks } from "./plan-tasks";

export type OnPlanRowFocus = (row: FocusedNode | undefined, to?: EventTarget | null) => void;

interface PlanGanttProps {
  readonly filter: string;
  readonly issue: IssueDetails;
  readonly onOpen: (taskId: string) => void;
  readonly onRowFocus: OnPlanRowFocus;
  readonly reveal: string | undefined;
}

interface TaskWords {
  readonly name: string;
  readonly target: ReferenceTarget | undefined;
  readonly task: PlanTask;
}

type Unreadable = "names" | "plan" | "steps";

const UNREADABLE_LINES: Readonly<Record<Unreadable, string>> = {
  names: STATE_LINES.names_unreadable,
  plan: STATE_LINES.plan_unreadable,
  steps: STATE_LINES.steps_unreadable,
};

function treeOf(read: ConversationPages): AssembledTree {
  return assembleTree(read.pages.flatMap((page) => page.nodes));
}

function targetWords(reference: string, target: ReferenceTarget | undefined): string {
  if (target === undefined || target.gone) return "";
  const route = parseNodeReference(reference);
  const pinned = route !== undefined && "block" in route && route.block?.pin !== undefined;
  const name = pinned ? (target.pin?.text ?? "") : target.name;
  return name === "" ? "" : chipName(route, name);
}

export function PlanGantt({ filter, issue, onOpen, onRowFocus, reveal }: PlanGanttProps): ReactNode {
  const plan = roleDocument(issue, "plan");
  const blocksRead = useQuery({
    ...artifactBlocksQuery(plan?.id ?? ""),
    enabled: plan !== undefined,
  });
  const stepsRead = useQuery({ ...issueStepsQuery(issue.key), enabled: false, retry: false });
  useStepsCatchUp(issue.key, true, "once-if-unread");
  const blocks = blocksRead.data;
  const tasks = useMemo(() => planTasks(plan, blocks), [plan, blocks]);
  const namesQuery = useMemo(() => planTaskNamesQuery(tasks), [tasks]);
  const namesRead = useQuery({ ...namesQuery, ...EVENT_FRESH });
  const tree = useQuery({
    ...conversationTreeQuery(issue.key),
    enabled: false,
    select: treeOf,
  }).data;
  const targets = useMemo(
    () => new Map((namesRead.data?.targets ?? []).map((target) => [target.ref, target])),
    [namesRead.data]
  );
  const byId = useMemo(
    () =>
      new Map(
        tasks.map((task): [string, TaskWords] => {
          const target = targets.get(task.reference);
          return [task.id, { name: target?.gone ? "" : (target?.name ?? ""), target, task }];
        })
      ),
    [targets, tasks]
  );
  const names = useMemo(
    () =>
      new Map(
        [...byId.values()].flatMap(({ name, task }) =>
          name === "" ? [] : [[task.reference, drawnLine(firstLineOf(name))] as const]
        )
      ),
    [byId]
  );
  const entries = useMemo(
    () => planOrder(planTaskRows({ blocks, issue, names, steps: stepsRead.data, tasks })),
    [blocks, issue, names, stepsRead.data, tasks]
  );

  const watched = [
    { asked: plan !== undefined, query: blocksRead, read: "plan" },
    { asked: true, query: stepsRead, read: "steps" },
    { asked: tasks.length > 0, query: namesRead, read: "names" },
  ] as const;
  const unreadable = watched.filter(({ asked, query }) => asked && standsFailed(query));
  const drawsRows = watched.every(
    ({ asked, query, read }) =>
      !asked || query.data !== undefined || (read !== "plan" && standsFailed(query))
  );
  const out = watched.some(
    ({ asked, query }) =>
      asked && query.data === undefined && (query.isFetching || !standsFailed(query))
  );

  const wanted = filter.trim().toLowerCase();
  const draws = useCallback(
    (key: string): boolean => {
      if (!drawsRows) return false;
      const task = byId.get(key);
      if (task === undefined) return wanted === "";
      return wanted === "" || (task.name || key).toLowerCase().includes(wanted);
    },
    [byId, drawsRows, wanted]
  );
  const empty = !entries.some((entry) =>
    entry.kind === "row" ? draws(entry.row.key) : entry.rows.some((row) => draws(row.key))
  );
  const saysEmpty = empty && drawsRows && wanted !== "";

  const source = plan === undefined ? undefined : documentSourceOf(plan.id, plan.issue_key);
  const focusRow = (key: string | undefined, to?: EventTarget | null): void => {
    const task = key === undefined ? undefined : byId.get(key);
    if (task === undefined) {
      onRowFocus(undefined, to);
      return;
    }
    onRowFocus({
      ...(task.target?.author === undefined ? {} : { author: task.target.author }),
      id: task.task.id,
      reference: task.task.reference,
      ...(source === undefined ? {} : { source }),
      text: task.name || task.task.id,
      ...(task.target?.text_tree === undefined ? {} : { tree: task.target.text_tree }),
      type: "plan_task",
    });
  };
  const enterRow = (key: string): void => {
    if (byId.has(key)) onOpen(key);
  };
  const rowMarks = (key: string): Readonly<Record<string, string>> => ({
    "data-node-id": key,
    "data-node-row": "",
    ...(byId.has(key) ? { "data-node-type": "plan_task" } : {}),
  });

  return (
    <div className="flex w-full min-w-0 flex-col" data-plan-body="">
      {unreadable.map(({ query, read }) => (
        <div className="mb-2.5" data-plan-unreadable={read} key={read}>
          <FailedReadLine
            failure={query.errorUpdateCount}
            message={UNREADABLE_LINES[read]}
            onRetry={() => void query.refetch()}
            retrying={query.isFetching}
          />
        </div>
      ))}
      {empty ? (
        <EmptyChart busy={out} says={saysEmpty ? EMPTY_STATE_LINES.no_match : undefined} />
      ) : (
        <PlanChart
          due={issue.due_date ?? undefined}
          draws={draws}
          entries={entries}
          holdsEscape={wanted !== ""}
          onEnterRow={enterRow}
          onFocusRow={focusRow}
          reveal={reveal}
          rowMarks={rowMarks}
        >
          {(part) => (
            <ChartPart byId={byId} part={part} targets={targets} tree={tree} />
          )}
        </PlanChart>
      )}
    </div>
  );
}

function EmptyChart({ busy, says }: { busy: boolean; says: string | undefined }): ReactNode {
  const lineId = useId();
  const leaves = useContext(FailedLineLeaves);
  const box = useCallback(
    (element: HTMLDivElement | null) =>
      element === null
        ? undefined
        : () => {
            if (element.contains(document.activeElement)) leaves?.();
          },
    [leaves]
  );
  return (
    <div className="flex min-w-0 flex-col" ref={box}>
      <div
        aria-busy={busy}
        aria-describedby={says === undefined ? undefined : lineId}
        aria-label={CONTROL_LABELS.tree}
        className="flex min-w-0 flex-col"
        role="tree"
        tabIndex={-1}
      />
      {says === undefined ? null : (
        <p className={`py-1 text-sm ${textMutedOnCanvas}`} id={lineId} {...pageChrome}>
          {says}
        </p>
      )}
    </div>
  );
}

function PlanChart({
  children,
  due,
  draws,
  entries,
  holdsEscape,
  onEnterRow,
  onFocusRow,
  reveal,
  rowMarks,
}: {
  readonly children: (part: GanttPart) => ReactNode;
  readonly due: string | undefined;
  readonly draws: (key: string) => boolean;
  readonly entries: readonly GanttEntry[];
  readonly holdsEscape: boolean;
  readonly onEnterRow: (key: string) => void;
  readonly onFocusRow: (key: string | undefined, to?: EventTarget | null) => void;
  readonly reveal: string | undefined;
  readonly rowMarks: (key: string) => Readonly<Record<string, string>>;
}): ReactNode {
  const now = useNow(60_000);
  const timeZone = useMemo(() => new Intl.DateTimeFormat().resolvedOptions().timeZone, []);
  const layout = useMemo(
    () => planChart(entries, { due, now, ticks: 12, timeZone }),
    [due, entries, now, timeZone]
  );
  return (
    <GanttChart
      draws={draws}
      heading={PLAN_WORDS.steps}
      holdsEscape={holdsEscape}
      layout={layout}
      onEnterRow={onEnterRow}
      onFocusRow={onFocusRow}
      reveal={reveal}
      rowMarks={rowMarks}
      thirdHeading={PLAN_WORDS.serves}
      timeZone={timeZone}
    >
      {children}
    </GanttChart>
  );
}

function ChartPart({
  byId,
  part,
  targets,
  tree,
}: {
  readonly byId: ReadonlyMap<string, TaskWords>;
  readonly part: GanttPart;
  readonly targets: ReadonlyMap<string, ReferenceTarget>;
  readonly tree: AssembledTree | undefined;
}): ReactNode {
  switch (part.kind) {
    case "cycle":
      return (
        <CycleLine tasks={part.rows.flatMap((row) => byId.get(row.key) ?? [])} />
      );
    case "facts": {
      const task = byId.get(part.row.key);
      return task === undefined ? (
        <EstimateWords minutes={part.row.estimate} />
      ) : (
        <TaskFacts byId={byId} row={part.row} />
      );
    }
    case "label":
      return <RowLabel row={part.row} task={byId.get(part.row.key)} />;
    case "third": {
      const task = byId.get(part.row.key);
      return task === undefined ? null : (
        <TaskServes targets={targets} task={task.task} tree={tree} />
      );
    }
    default:
      return part satisfies never;
  }
}

function RowLabel({ row, task }: { row: GanttRow; task: TaskWords | undefined }): ReactNode {
  const marks =
    task === undefined
      ? row.key === DEFAULT_TASK
        ? pageChrome
        : authorText
      : task.name === ""
        ? pageChrome
        : authorText;
  return <span {...marks}>{row.label}</span>;
}

function EstimateWords({ minutes }: { minutes: number | undefined }): ReactNode {
  return minutes === undefined ? (
    <span {...pageChrome}>{PLAN_WORDS.no_estimate}</span>
  ) : (
    <span {...authorText}>{estimateWords(minutes)}</span>
  );
}

function TaskFacts({
  byId,
  row,
}: {
  byId: ReadonlyMap<string, TaskWords>;
  row: GanttRow;
}): ReactNode {
  const needs = row.dependsOn.flatMap((id) => {
    const needed = byId.get(id);
    if (needed === undefined) return [];
    const words = targetWords(needed.task.reference, needed.target);
    return words === "" ? [] : [{ id, words }];
  });
  return (
    <>
      <EstimateWords minutes={row.estimate} />
      {needs.length === 0 ? null : (
        <>
          <span {...pageChrome}>· {PLAN_WORDS.needs}</span>
          {needs.map(({ id, words }) => (
            <span data-plan-need={id} key={id} {...authorText}>
              {words}
            </span>
          ))}
        </>
      )}
    </>
  );
}

function servedWords(
  reference: string,
  targets: ReadonlyMap<string, ReferenceTarget>,
  tree: AssembledTree | undefined
): string {
  if (!isRequirementNodeAddress(reference)) return targetWords(reference, targets.get(reference));
  if (tree === undefined) return "";
  const words = firstLineIn(tree, reference, Number.POSITIVE_INFINITY);
  return words === reference ? "" : drawnLine(firstLineOf(words));
}

function TaskServes({
  targets,
  task,
  tree,
}: {
  targets: ReadonlyMap<string, ReferenceTarget>;
  task: PlanTask;
  tree: AssembledTree | undefined;
}): ReactNode {
  const keyed = new Map<string, number>();
  const serves = task.serves.flatMap((reference) => {
    const line = servedWords(reference, targets, tree);
    if (line === "") return [];
    const base = `ref:${reference}`;
    const before = keyed.get(base) ?? 0;
    keyed.set(base, before + 1);
    const route = parseNodeReference(reference);
    return [
      {
        href: route === undefined ? undefined : referenceHref(route),
        key: before === 0 ? base : `${before} ${base}`,
        line,
      },
    ];
  });
  const look = `min-w-0 rounded-md border px-2 py-px text-xs font-semibold text-page-statement [overflow-wrap:anywhere] ${pageHairBorder}`;
  return serves.map((one) =>
    one.href === undefined ? (
      <span className={look} data-plan-serve="" key={one.key} {...authorText}>
        {one.line}
      </span>
    ) : (
      <span className={`relative ${look}`} data-plan-serve="" key={one.key}>
        <Link
          className="dispatch-inline-link after:absolute after:-inset-px after:content-['']"
          tabIndex={-1}
          to={one.href}
          {...authorText}
        >
          {one.line}
        </Link>
      </span>
    )
  );
}

function CycleLine({ tasks }: { tasks: readonly TaskWords[] }): ReactNode {
  return (
    <p
      className={`mb-3 flex min-w-0 flex-wrap items-baseline gap-x-2 text-sm ${pageMutedText}`}
      data-plan-cycle=""
    >
      <span {...pageChrome}>{PLAN_WORDS.cycle}</span>
      {tasks.map((task) => (
        <TaskLink key={task.task.id} task={task} />
      ))}
    </p>
  );
}

function TaskLink({ task }: { task: TaskWords }): ReactNode {
  const route = parseNodeReference(task.task.reference);
  const href = route === undefined ? undefined : referenceHref(route);
  const words = task.name === "" ? task.task.id : drawnLine(firstLineOf(task.name));
  const marks = task.name === "" ? pageChrome : authorText;
  return href === undefined ? (
    <span className="min-w-0 break-words" {...marks}>
      {words}
    </span>
  ) : (
    <Link
      className={`dispatch-inline-link min-w-0 break-words underline decoration-page-hair underline-offset-[3px] ${pageMutedText}`}
      tabIndex={-1}
      to={href}
      {...marks}
    >
      {words}
    </Link>
  );
}
