import {
  type ComponentType,
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";

import { Chip } from "../../../components/Chip";
import { pageMutedText } from "../../../theme/shell-classes";
import { useAgentText } from "../../refs/AgentName";
import { buildIssuePath } from "../../refs/page-routes";
import { parseNodeReference, referenceHref } from "../../refs/routes";
import { criterionNodeAuthor } from "../criteria-view/criteria-model";
import { NodeGlyph } from "../NodeGlyph";
import { NodeMarks, SharedNodeRow } from "../NodeRow";
import { shortDay } from "../node-time";
import { neutralKindMark } from "../outline/node-marks";
import type { OutlineNode, OutlineSource } from "../outline/outline-source";
import { authorText, pageChrome } from "../page-structure";
import { CONTROL_LABELS, EMPTY_STATE_LINES, PLAN_VIEW_WORDS, PLAN_WORDS } from "../page-words";
import { RowText, withoutDirectiveLines } from "../RowText";
import { moveToRow } from "../useTreeKeymap";
import {
  type PlanChartAdapter,
  type PlanChartRow,
  type PlanTaskLink,
  type PlanTaskTiming,
  projectPlan,
} from "./plan-model";

export type PlanViewReads =
  | { readonly state: "waiting" }
  | { readonly state: "answered" }
  | {
      readonly state: "failed";
      readonly message: string;
      readonly retry: () => void;
      readonly retrying: boolean;
    };

/** The queued renderer owns scheduling only. It must keep rows in their supplied order and
 * call renderRow once per row; no queue or viewport-dependent ordering is built here. */
export interface PlanRowsProps {
  readonly rows: readonly PlanChartRow[];
  readonly renderRow: (row: PlanChartRow) => ReactNode;
}

/** The host wrapper supplies the shared GanttChart's layout, clock and focus hooks.
 * rows already satisfy its GanttRow input. rowMarks preserves stored identities; renderFacts
 * keeps unknown-time reasons visible even when the supplier cannot draw a planned shape. */
export interface PlanChartProps extends PlanChartAdapter {
  readonly renderLabel: (row: PlanChartRow) => ReactNode;
  readonly renderFacts: (row: PlanChartRow) => ReactNode;
  readonly rowMarks: (key: string) => Readonly<Record<string, string>>;
  readonly Rows?: ComponentType<PlanRowsProps>;
}

export interface PlanViewBodyProps {
  readonly source: OutlineSource;
  readonly allocatedFrameWidthPx: number;
  readonly addressActs?: RefObject<AbortController | undefined>;
  readonly reveal?: string;
  readonly reads?: PlanViewReads;
  readonly timings?: readonly PlanTaskTiming[];
  readonly Chart?: ComponentType<PlanChartProps>;
  readonly Rows?: ComponentType<PlanRowsProps>;
  readonly renderText?: (node: OutlineNode) => ReactNode;
  readonly renderActions?: (row: PlanChartRow) => ReactNode;
  readonly initialFoldedNodeIds?: readonly string[];
  readonly onFocusNode?: (nodeId: string) => void;
}

const ANSWERED: PlanViewReads = { state: "answered" };
const PLAN_KIND = neutralKindMark("plan_task");

function WholeTaskText(node: OutlineNode): ReactNode {
  return <RowText markdown={withoutDirectiveLines(node.text)} />;
}

function TaskAttribution({ row }: { readonly row: PlanChartRow }): ReactNode {
  const author = criterionNodeAuthor(row.node);
  const names = useAgentText(author?.kind, author?.id);
  return (
    <>
      {row.foreign ? (
        <Link data-plan-issue-key="" to={buildIssuePath({ key: row.issueKey, kind: "issue" })}>
          {row.issueKey}
        </Link>
      ) : null}
      <span className="inline-flex items-center gap-1" data-node-author="" {...authorText}>
        <NodeGlyph
          token={
            author === undefined
              ? "author-unknown"
              : author.kind === "user"
                ? "author-person"
                : "author-agent"
          }
        />
        {author === undefined ? "Author unknown" : names.author(author)}
      </span>
      {row.node.made_at === null ? null : (
        <time dateTime={row.node.made_at} {...authorText}>
          {shortDay(row.node.made_at)}
        </time>
      )}
    </>
  );
}

function taskHref(link: PlanTaskLink): string {
  const hash = link.nodeId.lastIndexOf("#");
  const document = link.nodeId.slice(link.issueKey.length + 1, hash);
  const block = link.nodeId.slice(hash + 1).replace(/^b-/u, "");
  const documentReference = document === "spec" ? "spec" : `artifact/${document}`;
  const reference =
    hash < 0
      ? `dispatch://${link.nodeId}`
      : `dispatch://${link.issueKey}/${documentReference}#b-${block}`;
  const route = parseNodeReference(reference);
  return (
    (route === undefined ? undefined : referenceHref(route)) ??
    buildIssuePath({ key: link.issueKey, kind: "issue" })
  );
}

function TaskLinks({
  label,
  links,
}: {
  readonly label: string;
  readonly links: readonly PlanTaskLink[];
}): ReactNode {
  if (links.length === 0) return null;
  return (
    <div className="flex min-w-0 flex-wrap gap-x-2" data-plan-links={label}>
      <span {...pageChrome}>{label}</span>
      {links.map((link) => (
        <Link aria-label={link.label} key={link.nodeId} to={taskHref(link)}>
          {link.nodeId}
        </Link>
      ))}
    </div>
  );
}

/** Facts stay in this order at every width: needs, serves, recorded size, then timing reasons.
 * Groups wrap in normal flow; neither CSS order nor a viewport breakpoint changes focus order. */
function TaskFacts({ row }: { readonly row: PlanChartRow }): ReactNode {
  return (
    <div className="flex min-w-0 flex-col gap-1" data-plan-facts="">
      <TaskLinks label={PLAN_WORDS.needs} links={row.needs} />
      <TaskLinks label={PLAN_WORDS.serves} links={row.serves} />
      <span
        data-plan-estimate=""
        data-plan-reason={row.noBarReason === row.estimateLabel ? "" : undefined}
        {...pageChrome}
      >
        {row.estimateLabel}
      </span>
      {row.noBarReason === null || row.noBarReason === row.estimateLabel ? null : (
        <span data-plan-reason="" {...pageChrome}>
          {row.noBarReason}
        </span>
      )}
      {row.timingReason === null ? null : (
        <span data-plan-timing-unavailable="" {...pageChrome}>
          {row.timingReason}
        </span>
      )}
    </div>
  );
}

function StepRows({
  rows,
  renderRow,
  Rows,
}: PlanRowsProps & { readonly Rows: ComponentType<PlanRowsProps> | undefined }): ReactNode {
  const sections: PlanChartRow[][] = [];
  for (const row of rows) {
    const previous = sections.at(-1);
    if (previous === undefined || previous[0]?.cycleMembers !== row.cycleMembers) {
      sections.push([row]);
    } else {
      previous.push(row);
    }
  }
  return sections.map((section) => {
    const first = section[0];
    if (first === undefined) return null;
    return (
      <div
        className="flex min-w-0 flex-col"
        data-plan-cycle={first.inCycle ? "" : undefined}
        key={first.key}
      >
        {first.inCycle ? <TaskLinks label={PLAN_WORDS.cycle} links={first.cycleMembers} /> : null}
        {Rows === undefined ? (
          section.map(renderRow)
        ) : (
          <Rows renderRow={renderRow} rows={section} />
        )}
      </div>
    );
  });
}

/** Steps has one tree and one top-to-bottom row sequence. Each row groups whole words,
 * attribution, dependency/served-statement context and status using SharedNodeRow; a fold
 * changes only reader-controlled details, never the task's words or its dependency links.
 * When supplied, Chart is the shared chart, not a second chart implemented by this body. */
export function PlanViewBody({
  source,
  allocatedFrameWidthPx,
  reads = ANSWERED,
  timings,
  Chart,
  Rows,
  renderText = WholeTaskText,
  renderActions,
  initialFoldedNodeIds = [],
  onFocusNode,
  addressActs,
  reveal,
}: PlanViewBodyProps): ReactNode {
  const adapter = useMemo(() => projectPlan(source, timings), [source, timings]);
  const rowsById = useMemo(() => new Map(adapter.rows.map((row) => [row.nodeId, row])), [adapter]);
  const [chart, setChart] = useState(Chart !== undefined);
  const [focused, setFocused] = useState<string | undefined>(undefined);
  const tabStopId =
    focused !== undefined && rowsById.has(focused) ? focused : adapter.rows[0]?.nodeId;
  const [folded, setFolded] = useState(() => new Set(initialFoldedNodeIds));
  const tree = useRef<HTMLDivElement | null>(null);
  const landed = useRef<string | undefined>(undefined);
  useLayoutEffect(() => {
    if (reveal === undefined || landed.current === reveal) return;
    const row = [...(tree.current?.querySelectorAll<HTMLElement>("[data-node-row]") ?? [])].find(
      (element) => element.dataset.nodeId === reveal
    );
    if (row === undefined) return;
    landed.current = reveal;
    if (addressActs?.current?.signal.aborted !== true) moveToRow(row);
  }, [addressActs, reveal, source]);
  const toggle = (id: string): void => {
    setFolded((previous) => {
      const next = new Set(previous);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };
  const onKeyDown = (event: KeyboardEvent<HTMLDivElement>): void => {
    const element = event.target;
    if (!(element instanceof HTMLElement) || !element.matches("[data-node-row]")) return;
    const rows = [...(tree.current?.querySelectorAll<HTMLElement>("[data-node-row]") ?? [])];
    const index = rows.indexOf(element);
    const id = element.dataset.nodeId;
    if (index < 0 || id === undefined) return;
    let next: number | undefined;
    if (event.key === "ArrowDown") next = Math.min(index + 1, rows.length - 1);
    else if (event.key === "ArrowUp") next = Math.max(index - 1, 0);
    else if (event.key === "Home") next = 0;
    else if (event.key === "End") next = rows.length - 1;
    else if (
      event.key === "Enter" ||
      event.key === " " ||
      (event.key === "ArrowRight" && folded.has(id)) ||
      (event.key === "ArrowLeft" && !folded.has(id))
    ) {
      event.preventDefault();
      toggle(id);
      return;
    }
    if (next !== undefined) {
      event.preventDefault();
      rows[next]?.focus();
    }
  };
  const renderRow = (row: PlanChartRow): ReactNode => {
    const isFolded = folded.has(row.nodeId);
    return (
      <div
        className="min-w-0"
        data-plan-position={row.position ?? undefined}
        data-plan-task-id={row.nodeId}
        key={row.key}
      >
        <SharedNodeRow
          actions={row.node.state === "overtaken" ? undefined : renderActions?.(row)}
          allocatedFrameWidthPx={allocatedFrameWidthPx}
          attribution={<TaskAttribution row={row} />}
          contextLines={
            <>
              <TaskFacts row={row} />
              {isFolded ? null : (
                <div data-plan-step-detail="">
                  <Link to={taskHref(row)}>{row.nodeId}</Link>
                </div>
              )}
            </>
          }
          focused={focused === row.nodeId}
          fold={{ folded: isFolded, onToggle: () => toggle(row.nodeId), summary: "" }}
          issueKey={row.issueKey}
          kind={PLAN_KIND}
          marks={row.marks}
          nodeId={row.nodeId}
          nodeType="plan_task"
          onFocus={() => {
            setFocused(row.nodeId);
            onFocusNode?.(row.nodeId);
          }}
          parentId={row.node.parent?.id ?? null}
          state={row.node.state}
          status={
            <span data-plan-state={row.state} {...pageChrome}>
              {PLAN_VIEW_WORDS.states[row.state as keyof typeof PLAN_VIEW_WORDS.states]}
            </span>
          }
          tabStop={row.nodeId === tabStopId}
          visibility={row.node.visibility}
          words={renderText(row.node)}
        />
      </div>
    );
  };
  if (reads.state === "waiting") {
    return (
      <div aria-busy="true" data-plan-loading="" role="status" {...pageChrome}>
        {PLAN_VIEW_WORDS.loading}
      </div>
    );
  }
  if (reads.state === "failed") {
    return (
      <div aria-busy={reads.retrying} data-plan-failed="">
        <p role="status" {...pageChrome}>
          {reads.message}
        </p>
        <button disabled={reads.retrying} onClick={reads.retry} type="button" {...pageChrome}>
          {CONTROL_LABELS.retry}
        </button>
      </div>
    );
  }
  if (adapter.rows.length === 0) {
    return <p {...pageChrome}>{EMPTY_STATE_LINES.plan}</p>;
  }
  return (
    <div className="flex min-w-0 flex-col gap-4" data-plan-body="">
      {Chart === undefined ? null : (
        <div className="flex flex-wrap gap-2" data-plan-switch="">
          <Chip onClick={() => setChart(true)} pageShape="pill" selected={chart}>
            <span {...pageChrome}>{PLAN_WORDS.chart}</span>
          </Chip>
          <Chip onClick={() => setChart(false)} pageShape="pill" selected={!chart}>
            <span {...pageChrome}>{PLAN_WORDS.steps}</span>
          </Chip>
        </div>
      )}
      {chart && Chart !== undefined ? (
        <Chart
          {...adapter}
          renderFacts={(row) => (
            <>
              <TaskAttribution row={row} />
              <TaskFacts row={row} />
              <div className="flex flex-wrap gap-2">
                <NodeMarks marks={row.marks} place="state-line" />
                <span data-plan-state={row.state} {...pageChrome}>
                  {PLAN_VIEW_WORDS.states[row.state as keyof typeof PLAN_VIEW_WORDS.states]}
                </span>
              </div>
            </>
          )}
          renderLabel={(row) => renderText(row.node)}
          rowMarks={(key): Readonly<Record<string, string>> => {
            const row = rowsById.get(key);
            return row === undefined
              ? {}
              : {
                  "data-node-id": row.nodeId,
                  "data-node-issue": row.issueKey,
                  "data-node-type": "plan_task",
                  "data-plan-task-id": row.nodeId,
                };
          }}
          Rows={Rows}
        />
      ) : (
        <div
          aria-label={PLAN_WORDS.steps}
          className={`flex min-w-0 flex-col ${pageMutedText}`}
          data-plan-view=""
          onKeyDown={onKeyDown}
          ref={tree}
          role="tree"
          tabIndex={-1}
        >
          <StepRows renderRow={renderRow} rows={adapter.rows} Rows={Rows} />
        </div>
      )}
    </div>
  );
}
