import { useQuery } from "@tanstack/react-query";
import { Fragment, type ReactNode } from "react";

import { issueStepsQuery } from "../../api/queries";
import { EmptyState } from "../../components/EmptyState";
import { QueryError } from "../../components/QueryError";
import {
  TableBody,
  TableCell,
  TableHead,
  TableHeadCell,
  TableRow,
  TableShell,
} from "../../components/TableShell";
import { shortCommit } from "../../lib/commits";
import {
  badgeMed,
  successText,
  textMutedOnCanvas,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  card,
  dangerText,
  textMutedOnSurface,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { useStepsCatchUp } from "./steps-catch-up";
import {
  type PlannedStep,
  type ShownState,
  type StepCommits,
  type StepRow,
  type StepTaskRows,
  stepTasks,
  stepVariant,
} from "./steps-model";

const COLUMNS = [
  "Step",
  "Role",
  "Type",
  "Agent",
  "Last model",
  "Attempt",
  "Started",
  "Ended",
  "Result",
  "Set model",
  "Answered by",
  "Commits",
] as const;

const NONE = "—";

const day = new Intl.DateTimeFormat(undefined, { day: "numeric", month: "short" });
const dayOfAnotherYear = new Intl.DateTimeFormat(undefined, {
  day: "numeric",
  month: "short",
  year: "numeric",
});
const timeOfDay = new Intl.DateTimeFormat(undefined, { hour: "numeric", minute: "2-digit" });

export function Time({ at }: { at: string | null }): ReactNode {
  if (at === null) return NONE;
  const date = new Date(at);
  if (Number.isNaN(date.getTime())) return <time>{at}</time>;
  const dayFormat = date.getFullYear() === new Date().getFullYear() ? day : dayOfAnotherYear;
  return (
    <time dateTime={at} title={date.toLocaleString()}>
      <span className="whitespace-nowrap">{dayFormat.format(date)}</span>{" "}
      <span className="whitespace-nowrap">{timeOfDay.format(date)}</span>
    </time>
  );
}

const CLINGS = /^(?:[\d.]+|.)$/u;

function HyphenGroups({ piece }: { piece: string }): ReactNode {
  const groups: { at: number; parts: string[] }[] = [];
  for (const [at, part] of piece.split("-").entries()) {
    const last = groups.at(-1);
    if (last !== undefined && CLINGS.test(part)) last.parts.push(part);
    else groups.push({ at, parts: [part] });
  }
  return groups.map(({ at, parts }, index) => (
    <Fragment key={at}>
      {index === 0 ? null : "-"}
      {parts.length === 1 ? parts[0] : <span className="whitespace-nowrap">{parts.join("-")}</span>}
    </Fragment>
  ));
}

export function Identifier({ value }: { value: string }): ReactNode {
  if (value === "") return NONE;
  const pieces = value.split("/");
  return pieces.map((piece, index) => {
    const through = pieces.slice(0, index + 1).join("/");
    return (
      <Fragment key={through}>
        {index === 0 ? null : (
          <>
            <wbr />/
          </>
        )}
        <HyphenGroups piece={piece} />
      </Fragment>
    );
  });
}

function Answered({ text }: { text: string }): ReactNode {
  const parts = text.split(",");
  return parts.map((part, index) => (
    <Fragment key={parts.slice(0, index + 1).join(",")}>
      {index === 0 ? null : (
        <>
          ,<wbr />
        </>
      )}
      <span className="whitespace-nowrap">{part}</span>
    </Fragment>
  ));
}

function StateLabel({ shown }: { shown: ShownState }): ReactNode {
  switch (shown.state) {
    case "running":
      return (
        <span
          className={`rounded-sm px-1.5 py-0.5 text-xs font-medium ${badgeMed.bg} ${badgeMed.text}`}
        >
          running
        </span>
      );
    case "passed":
      return <span className={`font-medium ${successText}`}>passed</span>;
    case "failed":
      return <span className={`font-medium ${dangerText}`}>failed</span>;
    case "stopped":
      return <span className="font-medium">stopped</span>;
    case "other":
      return shown.result;
  }
  return shown satisfies never;
}

function Result({ row }: { row: StepRow }): ReactNode {
  switch (row.state) {
    case "running":
    case "passed":
    case "other":
      return <StateLabel shown={row} />;
    case "failed":
    case "stopped":
      return (
        <>
          <StateLabel shown={row} />
          {row.returnedTo === null ? null : (
            <span className={textMutedOnSurface}>
              , returned to <span className="whitespace-nowrap">{row.returnedTo}</span>
            </span>
          )}
        </>
      );
  }
  return row satisfies never;
}

function PlannedState({ step }: { step: PlannedStep }): ReactNode {
  if (step.state === "not started") {
    return <span className={textMutedOnSurface}>not started</span>;
  }
  return <StateLabel shown={step} />;
}

export function taskNeedsLine({
  needs,
  planned,
}: Pick<StepTaskRows, "needs" | "planned">): string | null {
  return needs === null
    ? planned.length === 0
      ? null
      : "Needs not recorded"
    : needs.length === 0
      ? null
      : `Needs ${needs.join(", ")}`;
}

export function plannedStepsName(task: string): string {
  return `Planned steps of task ${task}`;
}

export function noRunLine(task: string): string {
  return `No step of task ${task} has run yet.`;
}

function TaskSection({
  first,
  task: { needs, planned, rows, task },
}: {
  first: boolean;
  task: StepTaskRows;
}): ReactNode {
  const needsLine = taskNeedsLine({ needs, planned });
  return (
    <section aria-label={`Task ${task}`} className="min-w-0 space-y-2">
      <h2
        className={`text-sm font-semibold ${textSecondaryOnCanvas}`}
        {...{ elementtiming: first ? "issue-panel-content" : undefined }}
      >
        Task {task}
      </h2>
      {needsLine === null ? null : (
        <p className={`text-xs ${textSecondaryOnCanvas}`}>{needsLine}</p>
      )}
      {planned.length === 0 ? null : (
        <ol aria-label={plannedStepsName(task)} className="flex flex-wrap gap-2 text-xs">
          {planned.map((step) => (
            <li className={`rounded-md border px-2 py-1 ${card}`} key={step.step}>
              <span className={`tabular-nums ${textMutedOnSurface}`}>{step.step}</span>{" "}
              <span className={`font-medium ${textPrimaryOnSurface}`}>{step.name}</span>{" "}
              <PlannedState step={step} />
            </li>
          ))}
        </ol>
      )}
      {rows.length === 0 ? (
        <p className={`text-xs ${textMutedOnCanvas}`}>{noRunLine(task)}</p>
      ) : (
        <RunsTable rows={rows} task={task} />
      )}
    </section>
  );
}

function Commits({ commits }: { commits: StepCommits | null }): ReactNode {
  if (commits === null) return NONE;
  return (
    <span title={`${commits.start ?? NONE}..${commits.end ?? NONE}`}>
      <span className="whitespace-nowrap">
        {commits.start === null ? NONE : shortCommit(commits.start)}..
      </span>
      <wbr />
      <span className="whitespace-nowrap">
        {commits.end === null ? NONE : shortCommit(commits.end)}
      </span>
    </span>
  );
}

function RunsTable({ rows, task }: { rows: readonly StepRow[]; task: string }): ReactNode {
  return (
    <div className={`overflow-hidden rounded-xl border ${card}`}>
      <TableShell fadeTrailing label={`Steps of task ${task}`} size="dense">
        <TableHead>
          {COLUMNS.map((column) => (
            <TableHeadCell key={column}>{column}</TableHeadCell>
          ))}
        </TableHead>
        <TableBody>
          {rows.map((row) => (
            <TableRow key={row.id}>
              <TableCell tone="primary" top weight="medium" wrap="nowrap">
                {row.label}
                {row.fixOf === null ? null : (
                  <span
                    className={`mt-0.5 block w-fit rounded-sm px-1.5 py-0.5 text-xs font-medium ${badgeMed.bg} ${badgeMed.text}`}
                  >
                    Fix of {row.fixOf}
                  </span>
                )}
              </TableCell>
              <TableCell tone="primary" top wrap="nowrap">
                {row.role}
              </TableCell>
              <TableCell tone="secondary" top wrap="nowrap">
                {row.type === "" ? NONE : row.type}
              </TableCell>
              <TableCell mono tone="secondary" top wrap="words">
                <Identifier value={row.agent} />
              </TableCell>
              <TableCell mono tone="secondary" top wrap="words">
                <Identifier value={row.model} />
              </TableCell>
              <TableCell tabular tone="secondary" top>
                {row.attempt}
              </TableCell>
              <TableCell tone="muted" top>
                <Time at={row.started} />
              </TableCell>
              <TableCell tone="muted" top>
                <Time at={row.ended} />
              </TableCell>
              <TableCell tone="primary" top>
                <Result row={row} />
              </TableCell>
              <TableCell mono tone="secondary" top wrap="words">
                <Identifier value={row.setModel} />
              </TableCell>
              <TableCell mono tone="secondary" top>
                <Answered text={row.answered} />
              </TableCell>
              <TableCell mono tone="secondary" top>
                <Commits commits={row.commits} />
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </TableShell>
    </div>
  );
}

/**
 * The steps of the issue (`GET /issues/{key}/steps`): one section per task, in the server's order
 * - the tasks of the issue's plan first, then each other task that ran - each with the tasks it
 * needs, each step the plan gives it and where that step stands, and one row per run of a step:
 * its role, type, agent, last model, attempt, start, end and result, the model its role was set
 * to and the models that answered. Where the records of the issue's newest run name an
 * experiment, the tab shows `Experiment <experiment>: variant <variant>` once above its tasks. The
 * records are the Legion daemon's; this tab only reads them, and only through its catch-up
 * (`steps-catch-up.ts`' `useStepsCatchUp`, started at each start: the tab shown, the page shown
 * again, and each refresh that reaches the read) and Retry, so the query fetches nothing on its
 * own: it is never enabled, and a read that failed is asked again by the catch-up's next read, not
 * by the app's retry policy, whose retries no cleanup of the tab could stop. A failed read shows
 * alone only while the tab has drawn nothing; after a read that answered, the failure and its
 * Retry stand above the rows that read drew, since nothing may read again until the next start or
 * Retry.
 */
export function StepsTab({ active, issueKey }: { active: boolean; issueKey: string }): ReactNode {
  const query = useQuery({ ...issueStepsQuery(issueKey), enabled: false, retry: false });
  useStepsCatchUp(issueKey, active, "catch-up");
  const failure = query.isError ? (
    <QueryError
      message={`Couldn't load the steps of ${issueKey}: ${query.error.message}`}
      onRetry={() => void query.refetch()}
      retrying={query.isFetching}
    />
  ) : null;
  if (query.data === undefined) {
    return failure ?? <p className={textMutedOnCanvas}>Loading steps…</p>;
  }
  const tasks = stepTasks(query.data);
  const variant = stepVariant(query.data);
  return (
    <div className="min-w-0 space-y-6">
      {failure}
      {variant === null ? null : <p className={`text-sm ${textSecondaryOnCanvas}`}>{variant}</p>}
      {tasks.length === 0 ? (
        <EmptyState
          elementTiming="issue-panel-empty"
          label="Steps empty state"
          message="No step of this issue has run in Legion."
        />
      ) : (
        tasks.map((task, index) => <TaskSection first={index === 0} key={task.task} task={task} />)
      )}
    </div>
  );
}
