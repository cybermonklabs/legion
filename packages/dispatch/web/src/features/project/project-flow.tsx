// The parts the project page's Delivery and Pipeline tabs share. Every number they draw is one
// Dispatch served from its telemetry views (`GET /api/v2/projects/{key}/delivery` and
// `/pipeline`), drawn as served: this module rounds and formats it, and computes none. Rows keep
// the order Dispatch served them in; a table only puts a group's whole-window row before its day
// rows.
import type {
  ProjectCIRun,
  ProjectLeadTime,
  TelemetryStatus,
} from "@legion/contracts/dispatch-api-v2";
import type { ReactNode } from "react";

import {
  TableBody,
  TableCell,
  TableEmpty,
  TableHead,
  TableHeadCell,
  TableRow,
  TableShell,
} from "../../components/TableShell";
import { textMutedOnCanvas } from "../../theme/classes";
import { dangerText, textPrimaryOnCanvas } from "../../theme/shell-classes";

/** What a table cell shows where the view gave no number. */
const NO_NUMBER = "—";

/** The period of a served row that covers the whole window or the whole seven days. */
const WINDOW_PERIOD = "window";

const RATE = new Intl.NumberFormat("en-US", { maximumFractionDigits: 1, style: "percent" });

/** A served number of minutes to one decimal, or the em dash where the view gave none. */
export function minutesText(minutes: number | null): string {
  return minutes === null ? NO_NUMBER : minutes.toFixed(1);
}

/** A served success rate (0 to 1) as a percentage, or the em dash where the view gave none. */
export function rateText(rate: number | null): string {
  return rate === null ? NO_NUMBER : RATE.format(rate);
}

/** A served instant in the reader's locale, or the em dash where there is none. */
export function instantText(at: string | null): string {
  return at === null ? NO_NUMBER : new Date(at).toLocaleString();
}

/** What a tab shows in place of its numbers when Dispatch did not read its telemetry store:
 *  "telemetry not configured" on a deployment with no telemetry store, and the read's failure as
 *  Dispatch worded it when the read failed. */
export function TelemetryUnread({ telemetry }: { telemetry: TelemetryStatus }): ReactNode {
  if (telemetry.state === "not_configured") {
    return (
      <p className={`text-sm ${textMutedOnCanvas}`} role="status">
        telemetry not configured
      </p>
    );
  }
  return (
    <p className={`text-sm ${dangerText}`} role="alert">
      {telemetry.note ?? "telemetry read failed"}
    </p>
  );
}

/** A tab's section: its heading, then its table. */
export function FlowSection({
  children,
  title,
}: {
  children: ReactNode;
  title: string;
}): ReactNode {
  return (
    <section aria-label={title} className="flex flex-col gap-1">
      <h2 className={`text-sm font-semibold ${textPrimaryOnCanvas}`}>{title}</h2>
      {children}
    </section>
  );
}

/** A row's period as the tables name it: `windowLabel` for the whole-window row, else its day. */
function periodText(row: { period: string; period_start: string }, windowLabel: string): string {
  return row.period === WINDOW_PERIOD ? windowLabel : row.period_start;
}

/** The whole-window rows of `rows` first, then the rest, each part in served order. */
function windowFirst<T extends { period: string }>(rows: readonly T[]): T[] {
  return [
    ...rows.filter((row) => row.period === WINDOW_PERIOD),
    ...rows.filter((row) => row.period !== WINDOW_PERIOD),
  ];
}

/** The pull requests merged in the window, opened to merged: the whole-window row, then a row
 *  for each merge day. */
export function LeadTimesTable({
  rows,
  windowLabel,
}: {
  rows: readonly ProjectLeadTime[];
  windowLabel: string;
}): ReactNode {
  return (
    <TableShell label="Lead times" size="compact">
      <TableHead>
        <TableHeadCell>Period</TableHeadCell>
        <TableHeadCell align="right">Merged</TableHeadCell>
        <TableHeadCell align="right">p50 (min)</TableHeadCell>
        <TableHeadCell align="right">p90 (min)</TableHeadCell>
        <TableHeadCell align="right">Max (min)</TableHeadCell>
      </TableHead>
      <TableBody>
        {rows.length === 0 ? (
          <TableEmpty colSpan={5}>No pull request merged.</TableEmpty>
        ) : (
          windowFirst(rows).map((row) => (
            <TableRow key={`${row.period}|${row.period_start}`}>
              <TableCell weight={row.period === WINDOW_PERIOD ? "semibold" : "normal"}>
                {periodText(row, windowLabel)}
              </TableCell>
              <TableCell align="right">{row.merged}</TableCell>
              <TableCell align="right">{minutesText(row.p50_minutes)}</TableCell>
              <TableCell align="right">{minutesText(row.p90_minutes)}</TableCell>
              <TableCell align="right">{minutesText(row.max_minutes)}</TableCell>
            </TableRow>
          ))
        )}
      </TableBody>
    </TableShell>
  );
}

/** The figures of one served CI run row, from its run count to its p90. */
function CIRunFigures({ run }: { run: ProjectCIRun }): ReactNode {
  return (
    <>
      <TableCell align="right">{run.runs}</TableCell>
      <TableCell align="right">{run.success}</TableCell>
      <TableCell align="right" tone={run.failure > 0 ? "danger" : "default"}>
        {run.failure}
      </TableCell>
      <TableCell align="right">{run.cancelled}</TableCell>
      <TableCell align="right">{rateText(run.success_rate)}</TableCell>
      <TableCell align="right">{minutesText(run.p50_minutes)}</TableCell>
      <TableCell align="right">{minutesText(run.p90_minutes)}</TableCell>
    </>
  );
}

const CI_RUN_FIGURE_HEADS = [
  "Runs",
  "Success",
  "Failure",
  "Cancelled",
  "Success rate",
  "p50 (min)",
  "p90 (min)",
] as const;

/** The workflow runs of the project's repositories, a row for each repository, workflow and
 *  event. With `windowLabel` the table has a Period column, and each repository, workflow and
 *  event names its whole-window row and then its day rows, under one Repository, Workflow and
 *  Event cell; without, it lists the rows as served, one each. */
export function CIRunsTable({
  runs,
  windowLabel,
}: {
  runs: readonly ProjectCIRun[];
  windowLabel?: string;
}): ReactNode {
  const columns = 3 + (windowLabel === undefined ? 0 : 1) + CI_RUN_FIGURE_HEADS.length;
  return (
    <TableShell label="CI runs" size="compact">
      <TableHead>
        <TableHeadCell>Repository</TableHeadCell>
        <TableHeadCell>Workflow</TableHeadCell>
        <TableHeadCell>Event</TableHeadCell>
        {windowLabel === undefined ? null : <TableHeadCell>Period</TableHeadCell>}
        {CI_RUN_FIGURE_HEADS.map((head) => (
          <TableHeadCell align="right" key={head}>
            {head}
          </TableHeadCell>
        ))}
      </TableHead>
      <TableBody>
        {runs.length === 0 ? (
          <TableEmpty colSpan={columns}>No workflow run.</TableEmpty>
        ) : windowLabel === undefined ? (
          runs.map((run) => (
            <TableRow key={`${run.repository}|${run.workflow}|${run.event}|${run.period_start}`}>
              <TableCell wrap="words">{run.repository}</TableCell>
              <TableCell wrap="words">{run.workflow}</TableCell>
              <TableCell>{run.event}</TableCell>
              <CIRunFigures run={run} />
            </TableRow>
          ))
        ) : (
          groupedRuns(runs).flatMap((group) =>
            group.rows.map((run, index) => (
              <TableRow key={`${group.key}|${run.period}|${run.period_start}`}>
                {index === 0 ? (
                  <>
                    <TableCell rowSpan={group.rows.length} top wrap="words">
                      {run.repository}
                    </TableCell>
                    <TableCell rowSpan={group.rows.length} top wrap="words">
                      {run.workflow}
                    </TableCell>
                    <TableCell rowSpan={group.rows.length} top>
                      {run.event}
                    </TableCell>
                  </>
                ) : null}
                <TableCell weight={run.period === WINDOW_PERIOD ? "semibold" : "normal"}>
                  {periodText(run, windowLabel)}
                </TableCell>
                <CIRunFigures run={run} />
              </TableRow>
            ))
          )
        )}
      </TableBody>
    </TableShell>
  );
}

/** `runs` by repository, workflow and event, in the order each first appears, each group's
 *  whole-window row first. */
function groupedRuns(
  runs: readonly ProjectCIRun[]
): { readonly key: string; readonly rows: ProjectCIRun[] }[] {
  const groups = new Map<string, ProjectCIRun[]>();
  for (const run of runs) {
    const key = `${run.repository}|${run.workflow}|${run.event}`;
    const rows = groups.get(key);
    if (rows === undefined) groups.set(key, [run]);
    else rows.push(run);
  }
  return [...groups].map(([key, rows]) => ({ key, rows: windowFirst(rows) }));
}
