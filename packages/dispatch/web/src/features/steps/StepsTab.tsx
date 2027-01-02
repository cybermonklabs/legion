import type { IssueSteps } from "@legion/contracts";
import { isSessionId } from "@legion/contracts/dispatch-text-rules";
import { type UseQueryResult, useQuery } from "@tanstack/react-query";
import { Fragment, type ReactNode } from "react";
import { issueStepsQuery } from "../../api/queries";
import { EmptyState } from "../../components/EmptyState";
import { LoadingLine } from "../../components/LoadingLine";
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
import { AgentName } from "../refs/AgentName";
import { ReferenceReadsHeld } from "../refs/reference-reads-held";
import { type StepsCatchUpStart, useStepsCatchUp } from "./steps-catch-up";
import type {
  ClaimStep,
  PlannedStep,
  ShownState,
  StepCommits,
  StepRow,
  StepTaskRows,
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
          className={`-my-1 inline-flex min-h-5 items-center rounded-full px-2 text-xs font-medium ${badgeMed.bg} ${badgeMed.text}`}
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

function ClaimStepState({ step }: { step: ClaimStep }): ReactNode {
  const label =
    step.state === "running" ? (
      <StateLabel shown={{ state: step.state }} />
    ) : (
      <span className={step.state === "done" ? `font-medium ${successText}` : textMutedOnSurface}>
        {step.state}
      </span>
    );
  return (
    <>
      {label}
      {step.started_at === null ? null : (
        <span className={`ml-2 ${textMutedOnSurface}`}>
          Started <Time at={step.started_at} />
        </span>
      )}
      {step.ended_at === null ? null : (
        <span className={`ml-2 ${textMutedOnSurface}`}>
          Ended <Time at={step.ended_at} />
        </span>
      )}
    </>
  );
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

export function RunAgent({
  agent,
  conversationAvailable,
  session,
  inline = false,
}: Pick<StepRow, "agent" | "conversationAvailable" | "session"> & { inline?: boolean }): ReactNode {
  if (conversationAvailable && isSessionId(session) && session !== "." && session !== "..") {
    return (
      <ReferenceReadsHeld.Provider value={true}>
        <AgentName inline={inline} sessionId={session} storedTitle={agent || undefined} />
      </ReferenceReadsHeld.Provider>
    );
  }
  return (
    <span title={session || undefined}>
      <Identifier value={agent || session} />
    </span>
  );
}

function PlannedSteps({
  claimSteps,
  planned,
  task,
}: Pick<StepTaskRows, "claimSteps" | "planned" | "task">): ReactNode {
  const steps = claimSteps ?? planned;
  return steps.length === 0 ? null : (
    <ol aria-label={plannedStepsName(task)} className="flex flex-wrap gap-2 text-xs">
      {steps.map((step) => (
        <li className={`rounded-md border px-2 py-1 ${card}`} key={step.step}>
          {claimSteps?.length !== 1 || step.name !== task ? (
            <>
              <span className={`tabular-nums ${textMutedOnSurface}`}>{step.step}</span>{" "}
              <span className={`font-medium ${textPrimaryOnSurface}`}>{step.name}</span>{" "}
            </>
          ) : null}
          {"started_at" in step ? <ClaimStepState step={step} /> : <PlannedState step={step} />}
        </li>
      ))}
    </ol>
  );
}

export function ClaimPlanOutline({ tasks }: { tasks: readonly StepTaskRows[] }): ReactNode {
  if (tasks.length === 0) return null;
  return (
    <section aria-label="Claim plan" className="space-y-3">
      <h2 className="text-sm font-semibold">Claim plan</h2>
      <ol className="space-y-2">
        {tasks.map((row) => (
          <li className={`space-y-1 rounded-lg p-3 ${card}`} key={row.task}>
            <h3 className="text-sm font-medium">{row.task}</h3>
            {row.needs !== null && row.needs.length > 0 ? (
              <p className={`text-xs ${textSecondaryOnCanvas}`}>Needs {row.needs.join(", ")}</p>
            ) : null}
            <PlannedSteps {...row} />
          </li>
        ))}
      </ol>
    </section>
  );
}

export function TaskSection({
  standalone = false,
  task: { needs, planned, planVersions, rows, runsInHistory, task },
}: {
  standalone?: boolean;
  task: StepTaskRows;
}): ReactNode {
  const needsLine = taskNeedsLine({ needs, planned });
  return (
    <section
      aria-label={`Task ${task}`}
      // biome-ignore lint/plugin/literal-style: INFRA-8370: room for the lines above a task's runs when the page lands here
      className="min-w-0 scroll-mt-20 space-y-2"
      data-step-task={task}
    >
      {standalone ? (
        <h2 className={`text-sm font-semibold ${textSecondaryOnCanvas}`}>Task {task}</h2>
      ) : null}
      {needsLine === null ? null : (
        <p className={`text-xs ${textSecondaryOnCanvas}`}>{needsLine}</p>
      )}
      <PlannedSteps planned={planned} task={task} />
      {rows.length === 0 ? (
        <p className={`text-xs ${textMutedOnCanvas}`}>
          {runsInHistory === true ? "See this task’s runs under Other task runs." : noRunLine(task)}
        </p>
      ) : (
        <RunsTable planVersions={planVersions} rows={rows} task={task} />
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

function RunsTable({
  planVersions,
  rows,
  task,
}: {
  planVersions: StepTaskRows["planVersions"];
  rows: readonly StepRow[];
  task: string;
}): ReactNode {
  return (
    <div className={`overflow-hidden rounded-lg border ${card}`}>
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
                {planVersions?.has(row.id) === true ? (
                  <span className={`block text-xs ${textMutedOnSurface}`}>
                    {planVersions.get(row.id)}
                  </span>
                ) : null}
                {row.fixOf === null ? null : (
                  <span
                    className={`mt-1 flex min-h-5 w-fit items-center rounded-full px-2 text-xs font-medium ${badgeMed.bg} ${badgeMed.text}`}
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
                <RunAgent {...row} />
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

export function useStepRecords(
  issueKey: string,
  active: boolean,
  onStart: StepsCatchUpStart = "catch-up"
): UseQueryResult<IssueSteps> {
  const query = useQuery({ ...issueStepsQuery(issueKey), enabled: false, retry: false });
  useStepsCatchUp(issueKey, active, onStart);
  return query;
}

export function StepReadNotice({
  issueKey,
  query,
}: {
  issueKey: string;
  query: UseQueryResult<IssueSteps>;
}): ReactNode {
  if (query.isError) {
    return (
      <QueryError
        error={query.error}
        message={`Couldn't load the steps of ${issueKey}: ${query.error.message}`}
        onRetry={() => query.refetch()}
        retrying={query.isFetching}
      />
    );
  }
  return query.data === undefined ? <LoadingLine>Loading steps…</LoadingLine> : null;
}

export function StepHistory({
  hasPlan = false,
  tasks,
}: {
  hasPlan?: boolean;
  tasks: readonly StepTaskRows[];
}): ReactNode {
  return tasks.length === 0 ? (
    <EmptyState
      label="Other task runs empty state"
      message={hasPlan ? "No other task runs." : "No runs for tasks without a Plan card."}
    />
  ) : (
    <div className="min-w-0 space-y-4">
      {tasks.map((task) => (
        <TaskSection key={task.task} standalone task={task} />
      ))}
    </div>
  );
}
