import { QueryObserver, queryOptions, useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import {
  card,
  linkText,
  secondaryButtonCompact,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../../../../dispatch/web/src/theme/shell-classes";
import {
  type Experiment,
  experimentListSchema,
  experimentSchema,
} from "../../../../server/surfaces/experiment/contract";
import { type Selection, selectionParams } from "../../../../shared/contract";
import {
  answerWindowAttribute,
  answerWindowKey,
  contentWindowAttribute,
  experimentChooserId,
  experimentRolesId,
  loadingClass,
  type ReadRole,
} from "../../../../shared/page-markers";
import { hours, type TimeParts } from "../../../../shared/timeline";
import { type ActivityAnswer, readActivity } from "../../api";
import { readTag, usePageReadRole } from "../../query-client";
import { LoadError } from "../../receipt";
import type { SurfaceDescriptor, SurfaceProps } from "../../surface";
import { previousWindow, useReadAhead, WindowPending } from "../../window-change";
import { experimentFirstRead } from "./first-read";

const parts: readonly { key: keyof TimeParts; label: string; fill: string }[] = [
  { key: "work", label: "Work", fill: "bg-primary" },
  { key: "waiting", label: "Waiting", fill: "bg-line-strong" },
  { key: "stalled", label: "Stalled", fill: "bg-dot-warning" },
  { key: "interrupted", label: "Interrupted", fill: "bg-badge-danger" },
  { key: "outsideClassifier", label: "Outside its records", fill: "bg-line" },
  { key: "residualGap", label: "Gaps", fill: "bg-surface-muted" },
  { key: "unknown", label: "Unknown", fill: "bg-dot-unknown" },
];
const count = new Intl.NumberFormat();
const day = new Intl.DateTimeFormat("en-GB", { month: "short", day: "numeric", timeZone: "UTC" });
const clock = new Intl.DateTimeFormat("en-GB", {
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  timeZone: "UTC",
});
const dollars = new Intl.NumberFormat("en-US", {
  style: "currency",
  currency: "USD",
  maximumFractionDigits: 0,
});
const panel = `min-w-0 rounded-lg border ${card} p-4`;
const heading = "mb-3 text-sm font-semibold";
/** The tool table lists this many classes and sums the rest. */
const tableClasses = 12;

function timeOf(value: TimeParts | null, key: keyof TimeParts) {
  return value === null ? null : value[key];
}

function TimeBar({ value }: { value: TimeParts | null }) {
  if (value === null) return <span className={textMutedOnSurface}>Unknown</span>;
  const total = parts.reduce((sum, { key }) => sum + value[key], 0);
  if (total === 0) return <span className={textMutedOnSurface}>No time</span>;
  return (
    <div
      className="flex h-2.5 w-full overflow-hidden rounded-sm"
      role="img"
      aria-label={parts
        .filter(({ key }) => value[key] > 0)
        .map(({ key, label }) => `${label} ${hours(value[key])}`)
        .join(", ")}
    >
      {parts.map(({ key, fill }) =>
        value[key] > 0 ? (
          <span key={key} className={fill} style={{ width: `${(100 * value[key]) / total}%` }} />
        ) : null
      )}
    </div>
  );
}

function Stat({ label, value, detail }: { label: string; value: string; detail: string }) {
  return (
    <div>
      <dt className={`text-xs font-medium ${textMutedOnSurface}`}>{label}</dt>
      <dd className="text-2xl font-semibold tabular-nums">{value}</dd>
      <dd className={`text-xs ${textSecondaryOnSurface}`}>{detail}</dd>
    </div>
  );
}

function timelineHref(issueKey: string, window: Selection["window"]) {
  return `/timeline?${selectionParams({ scope: { kind: "roots", roots: [issueKey] }, window })}`;
}

function ToolTable({
  tools,
  roles,
}: {
  tools: NonNullable<Experiment["tools"]>;
  roles: readonly string[];
}) {
  const shown = tools.classes.slice(0, tableClasses);
  const rest = tools.classes.slice(tableClasses);
  const restRow =
    rest.length === 0
      ? null
      : {
          class: `${rest.length} other kinds`,
          ms: rest.reduce((sum, row) => sum + row.ms, 0),
          calls: rest.reduce((sum, row) => sum + row.calls, 0),
          byRole: Object.fromEntries(
            roles.map((role) => [role, rest.reduce((sum, row) => sum + (row.byRole[role] ?? 0), 0)])
          ),
        };
  const cell = "px-2 py-1 text-end tabular-nums";
  return (
    <div className="overflow-x-auto">
      <table className="w-full min-w-[40rem] text-sm">
        <thead>
          <tr className={`text-xs ${textMutedOnSurface}`}>
            <th className="px-2 py-1 text-start font-medium">Kind of call</th>
            <th className={`${cell} font-medium`}>Hours</th>
            <th className={`${cell} font-medium`}>Calls</th>
            {roles.map((role) => (
              <th key={role} className={`${cell} font-medium capitalize`}>
                {role}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {[...shown, ...(restRow ? [restRow] : [])].map((row) => (
            <tr key={row.class} className="border-t border-line">
              <td className="px-2 py-1">{row.class}</td>
              <td className={`${cell} font-medium`}>{hours(row.ms)}</td>
              <td className={`${cell} ${textSecondaryOnSurface}`}>{count.format(row.calls)}</td>
              {roles.map((role) => (
                <td key={role} className={`${cell} ${textSecondaryOnSurface}`}>
                  {row.byRole[role] ? hours(row.byRole[role]) : ""}
                </td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

/**
 * One read of the chosen experiments. While a window change reads `pendingWindow`, the page shows
 * the old window's answer under its pending status.
 */
function ExperimentPage({
  experiment,
  pendingWindow,
}: {
  experiment: ActivityAnswer<Experiment>;
  pendingWindow?: Selection["window"];
}) {
  const { delivered, graded, total, roles, receipt } = experiment;
  const waiting = timeOf(total.parts, "waiting");
  const work = timeOf(total.parts, "work");
  const content = (
    <div className="grid min-w-0 gap-4" inert={pendingWindow !== undefined}>
      <section className={panel} aria-label="Summary">
        <dl className="grid grid-cols-2 gap-4 @min-[40rem]:grid-cols-4">
          <Stat
            label={
              graded.functionsAdded !== null
                ? "Graded functions added"
                : graded.pointsAdded !== null
                  ? "Boot points added"
                  : "Graded output added"
            }
            value={
              graded.functionsAdded !== null
                ? count.format(graded.functionsAdded)
                : graded.pointsAdded !== null
                  ? count.format(graded.pointsAdded)
                  : "Unknown"
            }
            detail={
              graded.reason !== null
                ? "See the notes below"
                : graded.coversWindow
                  ? "By the CI grades of main, over the window"
                  : `Since the first grade in the window, ${clock.format(new Date(graded.repositories[0]?.added?.from ?? receipt.window.from))} UTC`
            }
          />
          <Stat
            label="Agent work"
            value={work === null ? "Unknown" : hours(work)}
            detail={`${count.format(total.sessions)} sessions; ${waiting === null ? "waiting unknown" : `${hours(waiting)} waiting`}`}
          />
          <Stat
            label="Work per graded function"
            value={
              experiment.workPerFunctionMs === null
                ? "Unknown"
                : hours(experiment.workPerFunctionMs)
            }
            detail="Agent work divided by graded functions added"
          />
          <Stat
            label="Model cost"
            value={experiment.cost?.usd == null ? "Unknown" : dollars.format(experiment.cost.usd)}
            detail={
              experiment.cost === null
                ? "Not read yet"
                : experiment.cost.perFunctionUsd === null
                  ? "Cost per graded function not shown; see the notes below"
                  : `${dollars.format(experiment.cost.perFunctionUsd)} per graded function`
            }
          />
        </dl>
      </section>

      <section className={panel} aria-labelledby={experimentRolesId}>
        <h3 id={experimentRolesId} className={heading}>
          Where the agents' time goes, by role
        </h3>
        <div className="mb-3 flex flex-wrap gap-x-4 gap-y-1 text-xs">
          {parts.slice(0, 5).map(({ key, label, fill }) => (
            <span key={key} className="inline-flex items-center gap-1.5">
              <span className={`inline-block size-2.5 rounded-sm ${fill}`} />
              {label}
            </span>
          ))}
        </div>
        <ul className="grid gap-1">
          {roles.map((role) => (
            <li key={role.role}>
              <details className="group rounded-md open:bg-surface-muted">
                <summary className="grid cursor-pointer grid-cols-[minmax(6rem,9rem)_minmax(0,1fr)] items-center gap-x-3 gap-y-1 rounded-md px-2 py-2 hover:bg-surface-muted @min-[40rem]:grid-cols-[9rem_7rem_7rem_8rem_5rem_minmax(0,1fr)]">
                  <span className="font-medium capitalize">{role.role}</span>
                  <span
                    className={`text-xs tabular-nums ${textSecondaryOnSurface} @min-[40rem]:text-sm`}
                  >
                    {count.format(role.sessions)} sessions
                  </span>
                  <span className="tabular-nums">
                    {role.parts ? hours(role.parts.work) : "Unknown"} work
                  </span>
                  <span className={`tabular-nums ${textSecondaryOnSurface}`}>
                    {role.parts ? hours(role.parts.waiting) : "Unknown"} waiting
                  </span>
                  <span className="tabular-nums">
                    {role.usd === null ? "Cost unknown" : dollars.format(role.usd)}
                  </span>
                  <span className="col-span-2 @min-[40rem]:col-span-1">
                    <TimeBar value={role.parts} />
                  </span>
                </summary>
                <div className="px-2 pb-3">
                  <p className={`mb-2 text-xs ${textMutedOnSurface}`}>
                    The {role.top.length} sessions of this role with the most agent work. Open an
                    issue in the Timeline, then a session, to see its tool calls.
                  </p>
                  <ol className="grid gap-1 text-sm">
                    {role.top.map((session) => (
                      <li
                        key={`${session.host}/${session.sessionId}`}
                        className="grid grid-cols-[6rem_minmax(0,1fr)] gap-x-3 @min-[40rem]:grid-cols-[6rem_7rem_minmax(0,1fr)]"
                      >
                        <span className="tabular-nums">{hours(session.workMs)} work</span>
                        {session.issueKey ? (
                          <a
                            className={linkText}
                            href={timelineHref(session.issueKey, receipt.window)}
                          >
                            {session.issueKey}
                          </a>
                        ) : (
                          <span className={textMutedOnSurface}>No issue</span>
                        )}
                        <span
                          className={`col-span-2 truncate @min-[40rem]:col-span-1 ${textSecondaryOnSurface}`}
                        >
                          {session.title ?? (
                            <span className="font-mono text-xs">{session.sessionId}</span>
                          )}
                        </span>
                        <span
                          className={`col-span-2 text-xs tabular-nums @min-[40rem]:col-span-3 ${textMutedOnSurface}`}
                        >
                          {[
                            session.usd === null ? "cost unknown" : dollars.format(session.usd),
                            ...session.tools.map((tool) => `${tool.class} ${hours(tool.ms)}`),
                          ]
                            .filter((part) => part !== null)
                            .join(" · ")}
                        </span>
                      </li>
                    ))}
                  </ol>
                </div>
              </details>
            </li>
          ))}
        </ul>
      </section>

      {experiment.tools && (
        <section className={panel} aria-labelledby="experiment-tools">
          <h3 id="experiment-tools" className={heading}>
            Tool time by kind of call
          </h3>
          <p className={`mb-3 text-xs ${textSecondaryOnSurface}`}>
            The hours that tool calls ran, by the telemetry pipeline's kind of call, from{" "}
            {clock.format(new Date(experiment.tools.from))} to{" "}
            {clock.format(new Date(experiment.tools.through))} UTC, in whole hours.
          </p>
          <ToolTable tools={experiment.tools} roles={roles.map((role) => role.role)} />
          {experiment.others && experiment.others.sessions > 0 && (
            <div className={`mt-4 rounded-md bg-surface-muted p-3 text-sm`}>
              <p className="font-medium">
                {count.format(experiment.others.sessions)} other sessions on{" "}
                {experiment.others.hosts.join(" and ")} cost {dollars.format(experiment.others.usd)}{" "}
                in the same hours
              </p>
              <p className={`mt-1 text-xs ${textSecondaryOnSurface}`}>
                They belong to no experiment, for example a controller and its helpers, which work
                outside an experiment's workspace. Every experiment on these hosts shares them.
                Their most tool time:{" "}
                {experiment.others.tools
                  .map((tool) => `${tool.class} ${hours(tool.ms)}`)
                  .join(", ")}
                .
              </p>
            </div>
          )}
        </section>
      )}

      {graded.repositories.length > 0 && (
        <section className={panel} aria-labelledby="experiment-graded">
          <h3 id="experiment-graded" className={heading}>
            Graded output of main
          </h3>
          <p className={`mb-3 text-xs ${textSecondaryOnSurface}`}>
            Each CI grade of main: the functions whose proof and link both built, and the boot
            points. The push time is when the graded commit reached main; the grade time is when its
            grade ended.
          </p>
          {graded.repositories.map((repository) => (
            <div key={repository.repo} className="mb-4 overflow-x-auto">
              <p className="mb-1 text-sm font-medium">
                {repository.repo}
                {repository.added === null
                  ? ": no grade pushed in the window"
                  : `: ${[
                      repository.added.functions === null
                        ? null
                        : `+${count.format(repository.added.functions)} functions`,
                      repository.added.points === null
                        ? null
                        : `+${count.format(repository.added.points)} points`,
                    ]
                      .filter((part) => part !== null)
                      .join(
                        ", "
                      )}, ${clock.format(new Date(repository.added.from))} to ${clock.format(new Date(repository.added.through))} UTC`}
              </p>
              <table className="w-full min-w-[32rem] text-sm tabular-nums">
                <thead>
                  <tr className={`text-xs ${textMutedOnSurface}`}>
                    <th className="text-start font-medium">Commit</th>
                    <th className="text-start font-medium">Pushed (UTC)</th>
                    <th className="text-start font-medium">Graded (UTC)</th>
                    <th className="text-end font-medium">Functions</th>
                    <th className="text-end font-medium">Points</th>
                  </tr>
                </thead>
                <tbody>
                  {[
                    ...(repository.before ? [{ ...repository.before, label: "before" }] : []),
                    ...repository.grades.map((grade) => ({ ...grade, label: "" })),
                  ].map((grade) => (
                    <tr key={grade.commit + grade.pushedAt} className="border-t border-line">
                      <td className="font-mono text-xs">
                        {grade.commit.slice(0, 8)}
                        {grade.label ? ` (${grade.label} the window)` : ""}
                      </td>
                      <td>{clock.format(new Date(grade.pushedAt))}</td>
                      <td>{clock.format(new Date(grade.gradedAt))}</td>
                      <td className="text-end">
                        {grade.functions === null ? "-" : count.format(grade.functions)}
                      </td>
                      <td className="text-end">
                        {grade.points === null ? "-" : count.format(grade.points)}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ))}
        </section>
      )}

      {delivered.repositories.length > 0 && (
        <section className={panel} aria-labelledby="experiment-delivered">
          <h3 id="experiment-delivered" className={heading}>
            Merges by day, sorted by title
          </h3>
          {delivered.days.length === 0 ? (
            <p className={textSecondaryOnSurface}>No pull request merged in this window.</p>
          ) : (
            <table className="w-full text-sm tabular-nums">
              <thead>
                <tr className={`text-xs ${textMutedOnSurface}`}>
                  <th className="text-start font-medium">Day (UTC)</th>
                  <th className="text-end font-medium">"Prove"</th>
                  <th className="text-end font-medium">"Link"</th>
                  <th className="text-end font-medium">Other</th>
                </tr>
              </thead>
              <tbody>
                {delivered.days.map((row) => (
                  <tr key={row.day}>
                    <td>{day.format(new Date(row.day))}</td>
                    <td className="text-end">{row.proof}</td>
                    <td className="text-end">{row.link}</td>
                    <td className="text-end">{row.other}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
          <details className="mt-3">
            <summary className={`cursor-pointer text-sm ${linkText}`}>
              The {count.format(delivered.pulls.length)} merged pull requests
            </summary>
            <ol className="mt-2 grid gap-1 text-sm">
              {delivered.pulls.map((pull) => (
                <li
                  key={`${pull.repo}#${pull.number}`}
                  className="grid grid-cols-[4rem_minmax(0,1fr)] gap-x-3"
                >
                  <span className={`text-xs capitalize ${textMutedOnSurface}`}>{pull.kind}</span>
                  <a
                    className={`truncate ${linkText}`}
                    href={`https://github.com/${pull.repo}/pull/${pull.number}`}
                  >
                    #{pull.number} {pull.title ?? ""}
                  </a>
                </li>
              ))}
            </ol>
          </details>
        </section>
      )}

      <section
        className={`text-xs ${textSecondaryOnSurface}`}
        aria-label="How these numbers are made"
      >
        <p className="mb-1">{delivered.rule}</p>
        <ul className="list-disc ps-4">
          {experiment.notes.map((note) => (
            <li key={note}>{note}</li>
          ))}
        </ul>
      </section>
    </div>
  );
  return (
    <main
      className="@container grid min-w-0 gap-4"
      aria-busy={pendingWindow ? true : undefined}
      {...{
        [contentWindowAttribute]: experiment.readFor,
        [answerWindowAttribute]: answerWindowKey(receipt.window),
      }}
    >
      {pendingWindow && <WindowPending window={pendingWindow} />}
      {content}
    </main>
  );
}

/**
 * The experiments with sessions in the window, the page's first read when no experiment is chosen:
 * the chooser's query and its read ahead both take these options.
 */
function experimentListQuery(selection: Selection, readRole: ReadRole) {
  const read = experimentFirstRead.read(selection);
  return queryOptions({
    queryKey: ["experiment-list", read.selection],
    meta: { readRole },
    queryFn: (context) =>
      readActivity(
        read.path,
        experimentListSchema,
        read.selection,
        context.signal,
        read.query,
        readTag(context, read.selection)
      ),
    retry: false,
  });
}

/** The chosen experiments: the page's query and its read ahead both take these options. */
function experimentQuery(selection: Selection, readRole: ReadRole) {
  return queryOptions({
    queryKey: ["experiment", selection],
    meta: { readRole },
    queryFn: (context) => {
      const read = experimentFirstRead.read(selection);
      return readActivity(
        read.path,
        experimentSchema,
        read.selection,
        context.signal,
        read.query,
        readTag(context, read.selection)
      );
    },
    retry: false,
  });
}

function ExperimentChooser({
  selection,
  setSelection,
}: Pick<SurfaceProps, "selection" | "setSelection">) {
  // The page offers the list only when no experiment is chosen, which is when the first read is
  // the list.
  const [role, markDrawn] = usePageReadRole(selection);
  const list = experimentListQuery(selection, role);
  const query = useQuery({ ...list, placeholderData: previousWindow(list.queryKey) });
  const pending = query.isPlaceholderData;
  markDrawn(query.isSuccess && !pending);
  useReadAhead(selection, list.queryKey, query.isSuccess && !pending, (client, other) =>
    new QueryObserver(client, experimentListQuery(other, "ahead")).subscribe(() => undefined)
  );
  if (!query.data)
    return (
      <main>
        {query.error ? (
          <LoadError error={query.error} reload={() => query.refetch()} />
        ) : (
          <p role="status" className={loadingClass}>
            Loading experiments…
          </p>
        )}
      </main>
    );
  return (
    <main
      aria-busy={pending || undefined}
      {...{
        [contentWindowAttribute]: query.data.readFor,
        [answerWindowAttribute]: answerWindowKey(query.data.receipt.window),
      }}
    >
      {pending && <WindowPending window={selection.window} />}
      <section
        className={`@container ${panel}`}
        aria-labelledby={experimentChooserId}
        inert={pending}
      >
        <h3 id={experimentChooserId} className={heading}>
          Choose an experiment
        </h3>
        {query.data.experiments.length === 0 ? (
          <p className={textSecondaryOnSurface}>No experiment has sessions in this window.</p>
        ) : (
          <ul className="grid gap-1">
            {query.data.experiments.map((experiment) => (
              <li key={experiment.id} className="flex items-center gap-3">
                <button
                  type="button"
                  className={secondaryButtonCompact}
                  onClick={() =>
                    setSelection({
                      scope: { kind: "experiments", ids: [experiment.id] },
                      window: selection.window,
                    })
                  }
                >
                  {experiment.id}
                </button>
                <span className={`text-sm tabular-nums ${textSecondaryOnSurface}`}>
                  {count.format(experiment.sessions)} sessions
                  {experiment.repository ? "" : " · no repository"}
                </span>
              </li>
            ))}
          </ul>
        )}
      </section>
    </main>
  );
}

function ExperimentSurface({ selection, setSelection, onWindowRead }: SurfaceProps) {
  const chosen = selection.scope.kind === "experiments";
  const [choice, setChoice] = useState<string>();
  const [role, markDrawn] = usePageReadRole(selection);
  const fromChooser =
    selection.scope.kind === "experiments" && choice === JSON.stringify(selection.scope.ids);
  const options = experimentQuery(selection, fromChooser ? "press" : role);
  const query = useQuery({
    ...options,
    enabled: chosen,
    placeholderData: previousWindow(options.queryKey),
  });
  const pending = query.isPlaceholderData;
  markDrawn(chosen && query.isSuccess && !pending);
  // While the old window's answer stands in, the window read is not this selection's.
  const windowRead = pending ? undefined : query.data?.receipt.window;
  if (fromChooser && windowRead) setChoice(undefined);
  useEffect(() => {
    if (windowRead) onWindowRead({ selection, window: windowRead });
  }, [windowRead, onWindowRead, selection]);
  useReadAhead(
    selection,
    options.queryKey,
    chosen && query.isSuccess && !pending,
    (client, other) =>
      new QueryObserver(client, experimentQuery(other, "ahead")).subscribe(() => undefined)
  );
  if (!chosen) {
    return (
      <ExperimentChooser
        selection={selection}
        setSelection={(next) => {
          if (next.scope.kind === "experiments") setChoice(JSON.stringify(next.scope.ids));
          setSelection(next);
        }}
      />
    );
  }
  if (!query.data)
    return (
      <main>
        {query.error ? (
          <LoadError error={query.error} reload={() => query.refetch()} />
        ) : (
          <p role="status" className={loadingClass}>
            Loading the experiment…
          </p>
        )}
      </main>
    );
  return (
    <ExperimentPage
      experiment={query.data}
      pendingWindow={pending ? selection.window : undefined}
    />
  );
}

const surface: SurfaceDescriptor = {
  path: experimentFirstRead.path,
  label: "Experiment",
  order: 5,
  Component: ExperimentSurface,
};
export default surface;
