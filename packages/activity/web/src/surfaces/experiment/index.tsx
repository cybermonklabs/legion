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
} from "../../../../server/surfaces/experiment/contract";
import { type Selection, selectionParams } from "../../../../shared/contract";
import { hours, type TimeParts } from "../../../../shared/timeline";
import { readActivity } from "../../api";
import { LoadError } from "../../receipt";
import type { SurfaceDescriptor, SurfaceProps } from "../../surface";

const parts: readonly { key: keyof TimeParts; label: string; fill: string }[] = [
  { key: "work", label: "Work", fill: "bg-primary" },
  { key: "waiting", label: "Waiting", fill: "bg-line-strong" },
  { key: "stalled", label: "Stalled", fill: "bg-dot-warning" },
  { key: "interrupted", label: "Interrupted", fill: "bg-badge-danger" },
  { key: "outsideClassifier", label: "Not classified", fill: "bg-line" },
  { key: "residualGap", label: "Gaps", fill: "bg-surface-muted" },
  { key: "unknown", label: "Unknown", fill: "bg-dot-unknown" },
];
const count = new Intl.NumberFormat();
const day = new Intl.DateTimeFormat("en-GB", { month: "short", day: "numeric", timeZone: "UTC" });
const panel = `rounded-lg border ${card} p-4`;
const heading = "mb-3 text-sm font-semibold";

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

function ExperimentPage({ experiment }: { experiment: Experiment }) {
  const { delivered, total, roles, receipt } = experiment;
  const waiting = timeOf(total.parts, "waiting");
  const work = timeOf(total.parts, "work");
  return (
    <main className="@container grid min-w-0 gap-4">
      <section className={panel} aria-label="Summary">
        <dl className="grid grid-cols-2 gap-4 @min-[40rem]:grid-cols-4">
          <Stat
            label="Delivered proofs"
            value={
              delivered.repositories.length === 0 ? "Unknown" : count.format(delivered.counts.proof)
            }
            detail={`${count.format(delivered.counts.link)} links and ${count.format(delivered.counts.other)} other merges`}
          />
          <Stat
            label="Agent work"
            value={work === null ? "Unknown" : hours(work)}
            detail={`${count.format(total.sessions)} sessions; ${waiting === null ? "waiting unknown" : `${hours(waiting)} waiting`}`}
          />
          <Stat
            label="Work per proof"
            value={experiment.workPerProofMs === null ? "None" : hours(experiment.workPerProofMs)}
            detail="Agent work divided by delivered proofs"
          />
          <Stat label="Model cost" value="Unknown" detail="Not in the read model yet" />
        </dl>
      </section>

      <section className={panel} aria-labelledby="experiment-roles">
        <h3 id="experiment-roles" className={heading}>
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
                <summary className="grid cursor-pointer grid-cols-[minmax(6rem,9rem)_minmax(0,1fr)] items-center gap-x-3 gap-y-1 rounded-md px-2 py-2 hover:bg-surface-muted @min-[40rem]:grid-cols-[9rem_7rem_7rem_8rem_minmax(0,1fr)]">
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
                      </li>
                    ))}
                  </ol>
                </div>
              </details>
            </li>
          ))}
        </ul>
      </section>

      {delivered.repositories.length > 0 && (
        <section className={panel} aria-labelledby="experiment-delivered">
          <h3 id="experiment-delivered" className={heading}>
            Delivered by day
          </h3>
          {delivered.days.length === 0 ? (
            <p className={textSecondaryOnSurface}>No pull request merged in this window.</p>
          ) : (
            <table className="w-full text-sm tabular-nums">
              <thead>
                <tr className={`text-xs ${textMutedOnSurface}`}>
                  <th className="text-start font-medium">Day (UTC)</th>
                  <th className="text-end font-medium">Proofs</th>
                  <th className="text-end font-medium">Links</th>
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
