import type { SessionToolCall, SpanTime, ToolTime } from "@legion/contracts/dispatch-api-v2";
import { type ReactNode, useId } from "react";
import { Link } from "react-router-dom";
import { TruncatedText } from "../../components/TruncatedText";
import type { ChartLabel } from "../activity-strip/chart-model";
import { WORK_LINK } from "../activity-strip/design-tone";
import {
  dollarWords,
  figureWords,
  hoursFigure,
  spanWords,
  utcDayClock,
} from "../activity-strip/design-words";
import { splitMs, workSplit } from "./issue-facts";

const HATCH =
  "repeating-linear-gradient(135deg, var(--color-line-strong) 0 1px, var(--color-surface-muted) 1px 4px)";

const MINUTE = 60_000;

export function DetailCard({
  children,
  label,
  sub,
  title,
}: {
  readonly children: ReactNode;
  readonly label?: string;
  readonly sub?: string;
  readonly title: string;
}): ReactNode {
  const id = useId();
  return (
    <section
      aria-label={label}
      aria-labelledby={label === undefined ? id : undefined}
      className="mb-4 min-w-0 rounded-lg border border-line bg-surface pb-2"
    >
      <h2 className="m-0 px-3 pb-2 pt-3 text-sm font-semibold" id={id}>
        {title}
        {sub === undefined ? null : (
          <span className="ml-2 text-xs font-normal text-ink-muted">{sub}</span>
        )}
      </h2>
      {children}
    </section>
  );
}

export interface TimeRowData {
  readonly cost: number | null;
  readonly id: string;
  readonly kid?: boolean;
  readonly label: ChartLabel;
  readonly time: SpanTime | null;
}

function RowLabel({ label }: { readonly label: ChartLabel }): ReactNode {
  return (
    <>
      <TruncatedText
        className={`block min-w-0 ${label.strong === true ? "font-semibold" : ""}`}
        title={label.title ?? label.text}
      >
        {label.to === undefined ? (
          label.text
        ) : (
          <Link className={WORK_LINK} to={label.to}>
            {label.text}
          </Link>
        )}
      </TruncatedText>
      {label.count === undefined ? null : (
        <span className="text-xs text-ink-muted">{label.count}</span>
      )}
    </>
  );
}

function CostWords({ usd }: { readonly usd: number | null }): ReactNode {
  const words = usd === null ? null : dollarWords(usd);
  return words === null ? null : `at least ${words}`;
}

function hasSplit(time: SpanTime | null): boolean {
  if (time === null) return false;
  return splitMs(workSplit(time)) > 0;
}

export function anyTimeSplit(rows: readonly TimeRowData[]): boolean {
  return rows.some((row) => hasSplit(row.time));
}

function toolsLine(tools: Readonly<Record<string, ToolTime>>): string | null {
  const entries = Object.entries(tools).sort((a, b) => b[1].ms - a[1].ms);
  if (entries.length === 0) return null;
  const shown = entries
    .filter(([, time]) => time.ms >= MINUTE || entries.length <= 6)
    .slice(0, 8)
    .map(([tool, time]) => `${tool} ${spanWords(time.ms)} (${figureWords(time.calls)})`);
  return shown.length === 0 ? null : shown.join(" · ");
}

const ROW =
  "grid min-h-[30px] items-center gap-x-3 border-t border-surface-muted px-3 py-1 grid-cols-[minmax(0,1fr)_60px] [grid-template-areas:'l_c''b_b''t_t'] min-[720px]:grid-cols-[150px_minmax(0,1fr)_minmax(0,470px)_80px] min-[720px]:[grid-template-areas:'l_b_t_c'] min-[720px]:py-0";

function SplitBar({ max, time }: { readonly max: number; readonly time: SpanTime }): ReactNode {
  const split = workSplit(time);
  const width = (ms: number) => `${(ms / max) * 100}%`;
  return (
    <div aria-hidden="true" className="flex h-3 min-w-0 [grid-area:b]">
      <span
        className="block h-3 min-w-px bg-link"
        style={{ width: width(split.model) }}
        title={`model ${hoursFigure(split.model)} h`}
      />
      <span
        className="block h-3 min-w-px bg-progress"
        style={{ width: width(split.tools) }}
        title={`tools outside model calls ${hoursFigure(split.tools)} h`}
      />
      <span
        className="block h-3 bg-progress/30"
        style={{ width: width(split.waiting) }}
        title={`waiting ${hoursFigure(split.waiting)} h`}
      />
      {split.unknown > 0 ? (
        <span
          className="block h-3"
          style={{ background: HATCH, width: width(split.unknown) }}
          title={`not known if work or waiting ${hoursFigure(split.unknown)} h`}
        />
      ) : null}
    </div>
  );
}

function SplitWords({ time }: { readonly time: SpanTime | null }): ReactNode {
  if (time === null || !hasSplit(time)) {
    return <span className="text-ink-muted">no agent data</span>;
  }
  const split = workSplit(time);
  return (
    <>
      <b className="font-semibold text-ink-primary">{hoursFigure(split.work)} h work</b> · model{" "}
      {hoursFigure(split.model)} · tools {hoursFigure(split.tools)} · waiting{" "}
      {hoursFigure(split.waiting)} ·{" "}
      {split.unknown > 0 ? `not known ${hoursFigure(split.unknown)} · ` : ""}
      <span className="whitespace-nowrap text-ink-muted">
        open, not working {hoursFigure(split.idle)} h
      </span>
    </>
  );
}

export function TimeRows({
  max,
  rows,
}: {
  readonly max: number;
  readonly rows: readonly TimeRowData[];
}): ReactNode {
  return rows.map((row) => {
    const tools = row.time === null ? null : toolsLine(row.time.by_tool);
    return (
      <div data-time-row={row.id} key={row.id}>
        <div className={ROW}>
          <div
            className={`flex min-w-0 items-baseline gap-2 whitespace-nowrap [grid-area:l] ${row.kid === true ? "pl-4 text-xs text-ink-muted" : ""}`}
          >
            <RowLabel label={row.label} />
          </div>
          {row.time !== null && hasSplit(row.time) ? (
            <SplitBar max={max} time={row.time} />
          ) : (
            <div className="[grid-area:b]" />
          )}
          <div className="min-w-0 text-xs text-ink-secondary tabular-nums [grid-area:t] min-[720px]:truncate">
            <SplitWords time={row.time} />
          </div>
          <div className="whitespace-nowrap text-right text-xs text-ink-secondary [grid-area:c]">
            <CostWords usd={row.cost} />
          </div>
        </div>
        {tools === null || !hasSplit(row.time) ? null : (
          <div className="grid gap-x-3 px-3 pb-2 min-[720px]:grid-cols-[150px_minmax(0,1fr)]">
            <span className="max-[719px]:hidden" />
            <p className="m-0 text-xs text-ink-muted">{tools}</p>
          </div>
        )}
      </div>
    );
  });
}

export function rowsMax(rows: readonly TimeRowData[]): number {
  return Math.max(
    1,
    ...rows.map((row) => {
      return row.time === null ? 0 : splitMs(workSplit(row.time));
    })
  );
}

export function TimeLegend(): ReactNode {
  return (
    <div className="flex flex-wrap gap-4 border-t border-line px-3 pb-1 pt-2 text-xs text-ink-muted">
      <span>
        <i className="mr-1 inline-block h-2 w-2.5 bg-link" />
        model
      </span>
      <span>
        <i className="mr-1 inline-block h-2 w-2.5 bg-progress" />
        tools
      </span>
      <span>
        <i className="mr-1 inline-block h-2 w-2.5 bg-progress/30" />
        waiting
      </span>
      <span>
        <i className="mr-1 inline-block h-2 w-2.5" style={{ background: HATCH }} />
        not known if work or waiting
      </span>
    </div>
  );
}

export function ToolRows({
  max,
  tools,
}: {
  readonly max: number;
  readonly tools: Readonly<Record<string, ToolTime>>;
}): ReactNode {
  const entries = Object.entries(tools).sort((a, b) => b[1].ms - a[1].ms);
  const big = entries.filter(([, time]) => time.ms >= MINUTE);
  const small = entries.filter(([, time]) => time.ms < MINUTE);
  const calls = small.reduce((total, [, time]) => total + time.calls, 0);
  return (
    <>
      {big.map(([tool, time]) => (
        <div className={ROW} data-tool-row={tool} key={tool}>
          <div className="min-w-0 [grid-area:l]">
            <TruncatedText className="block" title={tool}>
              {tool}
            </TruncatedText>
          </div>
          <div aria-hidden="true" className="flex h-3 min-w-0 [grid-area:b]">
            <span
              className="block h-3 min-w-px bg-progress"
              style={{ width: `${(time.ms / max) * 100}%` }}
            />
          </div>
          <div className="min-w-0 text-xs text-ink-secondary tabular-nums [grid-area:t]">
            <b className="font-semibold text-ink-primary">{spanWords(time.ms)}</b> ·{" "}
            {figureWords(time.calls)} {time.calls === 1 ? "call" : "calls"}
          </div>
          <div className="[grid-area:c]" />
        </div>
      ))}
      {small.length === 0 ? null : (
        <div className={ROW} data-tool-row="more">
          <div className="[grid-area:l]">{small.length} more</div>
          <div className="[grid-area:b]" />
          <div className="min-w-0 text-xs text-ink-secondary [grid-area:t]">
            <TruncatedText className="block" title={small.map(([tool]) => tool).join(", ")}>
              each under 1 min · {small.map(([tool]) => tool).join(", ")} · {figureWords(calls)}{" "}
              {calls === 1 ? "call" : "calls"}
            </TruncatedText>
          </div>
          <div className="[grid-area:c]" />
        </div>
      )}
    </>
  );
}

export interface LongCall {
  readonly call: SessionToolCall;
  readonly who: string;
}

export function LongestCalls({ calls }: { readonly calls: readonly LongCall[] }): ReactNode {
  const shown = [...calls].sort((a, b) => b.call.duration_ms - a.call.duration_ms).slice(0, 8);
  const top = shown[0]?.call.duration_ms ?? 0;
  if (shown.length === 0 || top === 0) return null;
  return (
    <DetailCard title="Longest tool calls">
      {shown.map(({ call, who }) => (
        <div
          className="grid items-center gap-x-3 border-t border-surface-muted px-3 py-1 text-sm grid-cols-[minmax(0,1fr)_auto] [grid-template-areas:'tl_d''l_w'] min-[720px]:grid-cols-[150px_90px_130px_minmax(0,1fr)_60px] min-[720px]:[grid-template-areas:'l_tl_w_b_d']"
          data-call={call.call_id}
          key={call.call_id}
        >
          <span className="min-w-0 text-xs text-ink-secondary [grid-area:l] min-[720px]:text-sm min-[720px]:text-ink-primary">
            <TruncatedText className="block" title={who}>
              {who}
            </TruncatedText>
          </span>
          <span
            className={`min-w-0 font-semibold [grid-area:tl] min-[720px]:font-normal ${call.is_error ? "text-danger" : ""}`}
          >
            <TruncatedText className="block" title={call.tool}>
              {call.tool}
            </TruncatedText>
          </span>
          <span className="text-right text-xs text-ink-muted [grid-area:w] min-[720px]:text-left">
            {utcDayClock(call.started_at)}
          </span>
          <span aria-hidden="true" className="hidden [grid-area:b] min-[720px]:block">
            <span
              className="block h-2.5 min-w-px rounded-xs bg-link"
              style={{ width: `${(call.duration_ms / top) * 100}%` }}
            />
          </span>
          <span className="text-right text-xs tabular-nums [grid-area:d]">
            {spanWords(call.duration_ms)}
          </span>
        </div>
      ))}
    </DetailCard>
  );
}
