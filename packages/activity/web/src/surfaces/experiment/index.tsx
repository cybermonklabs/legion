import { useQuery } from "@tanstack/react-query";
import { useEffect } from "react";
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
  type MergeKind,
} from "../../../../server/surfaces/experiment/contract";
import { type Selection, selectionParams } from "../../../../shared/contract";
import { hours, type TimeParts } from "../../../../shared/timeline";
import { readActivity } from "../../api";
import { CoverageNotice, receiptTime as clock, LoadError, useNow } from "../../receipt";
import type { SurfaceDescriptor, SurfaceProps } from "../../surface";
import { sourceAge } from "./source-age";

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
const dollars = new Intl.NumberFormat("en-US", {
  style: "currency",
  currency: "USD",
  maximumFractionDigits: 0,
});
const panel = `min-w-0 rounded-lg border ${card} p-4`;
const heading = "mb-3 text-sm font-semibold";
const mergesHeading = "Merges by day";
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

const sourceLabels: Record<keyof Experiment["sources"], string> = {
  sessions: "Sessions",
  calls: "Tool and model calls",
  merges: "Merges",
  grades: "Grades",
};

const kindLabels: Record<MergeKind, string> = {
  proof: "Adds a proof",
  proofChange: "Changes a proof",
  other: "Other",
  unknown: "Files unknown",
};

function Stat({
  label,
  value,
  detail,
  notes,
}: {
  label: string;
  value: string;
  detail: string;
  notes: readonly string[];
}) {
  return (
    <div>
      <dt className={`text-xs font-medium ${textMutedOnSurface}`}>{label}</dt>
      <dd className="text-2xl font-semibold tabular-nums">{value}</dd>
      <dd className={`text-xs ${textSecondaryOnSurface}`}>{detail}</dd>
      {notes.map((text) => (
        <dd key={text} className={`text-xs ${textMutedOnSurface}`}>
          {text}
        </dd>
      ))}
    </div>
  );
}

function Notes({ texts }: { texts: readonly string[] }) {
  return texts.map((text) => (
    <p key={text} className={`mb-3 text-xs ${textMutedOnSurface}`}>
      {text}
    </p>
  ));
}

function timelineHref(issueKey: string, window: Selection["window"]) {
  return `/timeline?${selectionParams({ scope: { kind: "roots", roots: [issueKey] }, window })}`;
}

function ToolTable({
  tools,
  roles,
}: {
  tools: Extract<Experiment["tools"], { state: "costed" }>;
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

export function ExperimentPage({ experiment }: { experiment: Experiment }) {
  const { delivered, graded, total, roles, receipt, perProof, cost, tools } = experiment;
  const waiting = timeOf(total.parts, "waiting");
  const work = timeOf(total.parts, "work");
  const now = useNow(30_000);
  const ages = (...names: (keyof Experiment["sources"])[]) =>
    names.flatMap((name) => {
      const text = sourceAge(
        experiment.sources[name],
        receipt.ageLimitSeconds,
        now,
        sourceLabels[name]
      );
      return text === null ? [] : [text];
    });
  const costedHours =
    tools.state === "costed"
      ? `${clock.format(new Date(tools.from))} to ${clock.format(new Date(tools.through))} UTC`
      : null;
  const notCosted =
    tools.state === "noWholeHour" ? "The window holds no whole UTC hour" : "Not read yet";
  const unmeasured =
    total.unmeasured === null
      ? ["Sessions not measured: unknown for this data set, so some work may not be counted."]
      : total.unmeasured === 0
        ? []
        : [
            `${count.format(total.unmeasured)} session${total.unmeasured === 1 ? "" : "s"} not measured; their work is not counted.`,
          ];
  const pending =
    delivered.pending === null || delivered.pending === 0
      ? []
      : [
          delivered.pending === 1
            ? "1 credited pull request is not loaded yet or behind; a merge of it is not counted."
            : `${count.format(delivered.pending)} credited pull requests are not loaded yet or behind; a merge among them is not counted.`,
        ];
  const why = (reason: string | null) => (reason === null ? [] : [`Unknown: ${reason}.`]);
  return (
    <main className="@container grid min-w-0 gap-4">
      <CoverageNotice receipt={receipt} />
      <section className={panel} aria-label="Summary">
        <dl className="grid grid-cols-2 gap-4 @min-[40rem]:grid-cols-3 @min-[64rem]:grid-cols-5">
          <Stat
            label="Delivered proofs"
            value={delivered.proofs === null ? "Unknown" : count.format(delivered.proofs)}
            detail={
              delivered.merges === null
                ? `Merges unknown; see ${mergesHeading}`
                : delivered.proofChanges === null
                  ? `${count.format(delivered.merges)} merges; kinds unknown, see ${mergesHeading}`
                  : `${count.format(delivered.merges)} merges, ${count.format(delivered.proofChanges)} change a proof`
            }
            notes={[...ages("merges"), ...pending]}
          />
          <Stat
            label="Agent work"
            value={work === null ? "Unknown" : hours(work)}
            detail={`${count.format(total.sessions)} sessions; ${waiting === null ? "waiting unknown" : `${hours(waiting)} waiting`}`}
            notes={[...ages("sessions"), ...unmeasured]}
          />
          <Stat
            label="Work per delivered proof"
            value={
              perProof.workMs !== null
                ? hours(perProof.workMs)
                : perProof.proofs === 0
                  ? "No delivered proof"
                  : "Unknown"
            }
            detail={
              perProof.proofs === null
                ? "Agent work divided by delivered proofs"
                : perProof.proofs === 0
                  ? "No delivered proof merged in the window"
                  : `Agent work in the window divided by the ${count.format(perProof.proofs)} delivered proof${perProof.proofs === 1 ? "" : "s"} merged in the window`
            }
            notes={[...ages("sessions", "merges"), ...unmeasured, ...why(perProof.proofsReason)]}
          />
          <Stat
            label="Model cost"
            value={cost?.usd == null ? "Unknown" : dollars.format(cost.usd)}
            detail={costedHours ?? notCosted}
            notes={ages("calls")}
          />
          <Stat
            label="Cost per delivered proof"
            value={
              perProof.usd !== null
                ? dollars.format(perProof.usd)
                : perProof.costedProofs === 0
                  ? "No delivered proof"
                  : "Unknown"
            }
            detail={
              costedHours === null
                ? notCosted
                : perProof.costedProofs === 0
                  ? `No delivered proof merged from ${costedHours}`
                  : `Model cost from ${costedHours} divided by the ${perProof.costedProofs === null ? "" : `${count.format(perProof.costedProofs)} `}delivered proofs merged in those hours`
            }
            notes={[...ages("calls", "merges"), ...why(perProof.costedProofsReason)]}
          />
        </dl>
      </section>

      <section className={panel} aria-labelledby="experiment-roles">
        <h3 id="experiment-roles" className={heading}>
          Where the agents' time goes, by role
        </h3>
        <Notes texts={[...ages("sessions", "calls"), ...unmeasured]} />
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

      {tools.state === "costed" && (
        <section className={panel} aria-labelledby="experiment-tools">
          <h3 id="experiment-tools" className={heading}>
            Tool time by kind of call
          </h3>
          <Notes texts={ages("calls")} />
          <p className={`mb-3 text-xs ${textSecondaryOnSurface}`}>
            The hours that tool calls ran, by the telemetry pipeline's kind of call, from{" "}
            {clock.format(new Date(tools.from))} to {clock.format(new Date(tools.through))} UTC, in
            whole hours.
          </p>
          <ToolTable tools={tools} roles={roles.map((role) => role.role)} />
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

      <section className={panel} aria-labelledby="experiment-delivered">
        <h3 id="experiment-delivered" className={heading}>
          {mergesHeading}
        </h3>
        <Notes texts={[...ages("merges"), ...pending]} />
        {delivered.reason !== null && (
          <p className={`mb-3 text-xs ${textSecondaryOnSurface}`}>
            {delivered.merges === null ? "Merges unknown" : "Kinds unknown"}: {delivered.reason}.
          </p>
        )}
        {delivered.merges !== null &&
          (delivered.days.length === 0 ? (
            <p className={textSecondaryOnSurface}>No pull request merged in this window.</p>
          ) : (
            <table className="w-full text-sm tabular-nums">
              <thead>
                <tr className={`text-xs ${textMutedOnSurface}`}>
                  <th className="text-start font-medium">Day (UTC)</th>
                  <th className="text-end font-medium">Merges</th>
                  <th className="text-end font-medium">Delivered proofs</th>
                  <th className="text-end font-medium">Change a proof</th>
                </tr>
              </thead>
              <tbody>
                {delivered.days.map((row) => (
                  <tr key={row.day}>
                    <td>{day.format(new Date(row.day))}</td>
                    <td className="text-end">{count.format(row.merges)}</td>
                    <td className="text-end">
                      {row.proofs === null ? "Unknown" : count.format(row.proofs)}
                    </td>
                    <td className="text-end">
                      {row.proofChanges === null ? "Unknown" : count.format(row.proofChanges)}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          ))}
        {delivered.merges !== null && (
          <details className="mt-3">
            <summary className={`cursor-pointer text-sm ${linkText}`}>
              The {count.format(delivered.pulls.length)} merged pull requests
            </summary>
            <ol className="mt-2 grid gap-1 text-sm">
              {delivered.pulls.map((pull) => (
                <li
                  key={`${pull.repo}#${pull.number}`}
                  className="grid grid-cols-[8rem_minmax(0,1fr)] gap-x-3"
                >
                  <span className={`text-xs ${textMutedOnSurface}`}>{kindLabels[pull.kind]}</span>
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
        )}
      </section>

      {graded.repositories.length > 0 && (
        <section className={panel} aria-labelledby="experiment-graded">
          <h3 id="experiment-graded" className={heading}>
            Graded output of main
          </h3>
          <Notes texts={[...ages("grades"), ...why(graded.reason)]} />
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
                  : `: ${
                      [
                        repository.added.functions === null
                          ? null
                          : `+${count.format(repository.added.functions)} functions`,
                        repository.added.points === null
                          ? null
                          : `+${count.format(repository.added.points)} points`,
                      ]
                        .filter((part) => part !== null)
                        .join(", ") || "change unknown"
                    }, ${clock.format(new Date(repository.added.from))} to ${clock.format(new Date(repository.added.through))} UTC`}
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
                      {grade.reason === null ? (
                        <>
                          <td className="text-end">
                            {grade.functions === null ? "Unknown" : count.format(grade.functions)}
                          </td>
                          <td className="text-end">
                            {grade.points === null ? "Unknown" : count.format(grade.points)}
                          </td>
                        </>
                      ) : (
                        <td colSpan={2} className={`text-end ${textMutedOnSurface}`}>
                          Unknown: {grade.reason}
                        </td>
                      )}
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ))}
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
    </main>
  );
}

function ExperimentChooser({
  selection,
  setSelection,
}: Pick<SurfaceProps, "selection" | "setSelection">) {
  const query = useQuery({
    queryKey: ["experiment-list", selection.window],
    queryFn: ({ signal }) =>
      readActivity(
        "/api/experiment/list",
        experimentListSchema,
        { scope: { kind: "all" }, window: selection.window },
        signal
      ),
    retry: false,
  });
  if (!query.data)
    return query.error ? (
      <LoadError error={query.error} reload={() => query.refetch()} />
    ) : (
      <p role="status" className="loading">
        Loading experiments…
      </p>
    );
  return (
    <section className={`@container ${panel}`} aria-labelledby="experiment-choose">
      <h3 id="experiment-choose" className={heading}>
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
  );
}

function ExperimentSurface({ selection, setSelection, onWindowRead }: SurfaceProps) {
  const chosen = selection.scope.kind === "experiments";
  const query = useQuery({
    queryKey: ["experiment", selection],
    queryFn: ({ signal }) => readActivity("/api/experiment", experimentSchema, selection, signal),
    enabled: chosen,
    retry: false,
  });
  const windowRead = query.data?.receipt.window;
  useEffect(() => {
    if (windowRead) onWindowRead({ selection, window: windowRead });
  }, [windowRead, onWindowRead, selection]);
  if (!chosen) return <ExperimentChooser selection={selection} setSelection={setSelection} />;
  if (!query.data)
    return (
      <main>
        {query.error ? (
          <LoadError error={query.error} reload={() => query.refetch()} />
        ) : (
          <p role="status" className="loading">
            Loading the experiment…
          </p>
        )}
      </main>
    );
  return <ExperimentPage experiment={query.data} />;
}

const surface: SurfaceDescriptor = {
  path: "/experiment",
  label: "Experiment",
  order: 5,
  Component: ExperimentSurface,
};
export default surface;
