import { useQuery } from "@tanstack/react-query";
import type { Selection } from "../../../../shared/contract";
import { type IssueTime, issueTimeSchema } from "../../../../shared/issue-time";
import { isStaleGeneration, readActivity } from "../../api";
import { cellHours, hours } from "../../format-hours";
import { CoverageNotice, LoadError } from "../../receipt";

const whole = new Intl.NumberFormat();

function omittedSessions(sessions: number, reconciled: number) {
  const omitted = sessions - reconciled;
  return `${whole.format(omitted)} of ${whole.format(sessions)} ${sessions === 1 ? "session" : "sessions"} ${omitted === 1 ? "is" : "are"} omitted.`;
}

function omittedHours(time: Extract<IssueTime, { state: "available" }>) {
  const { omittedActiveMs } = time;
  if (omittedActiveMs === null || time.reconciledSessions === time.sessions) return null;
  if (
    omittedActiveMs === 0 &&
    time.omissions.some(
      ({ reason }) => reason === "pending_certification" || reason === "unsupported_classifier"
    )
  ) {
    return "Hours left out of the split are unknown.";
  }
  return `${cellHours(omittedActiveMs)} left out of the split.`;
}

export default function TimelineRoles({
  selection,
  issue,
  generation,
}: {
  selection: Selection;
  issue: string;
  generation: string;
}) {
  const path = "/api/timeline/issue-time";
  const query = useQuery({
    queryKey: [path, selection, issue, generation],
    queryFn: ({ signal }) =>
      readActivity(path, issueTimeSchema, selection, signal, { issue, generation }),
  });
  const result = query.data;
  const time = result?.time;
  const storeCoverage = result?.receipt.coverage.find(
    ({ source, host }) => source === "issue time" && host === null
  );
  const state = query.isPending ? "pending" : query.isError ? "error" : result?.time.state;
  return (
    <section aria-label="Issue hours" data-state={state} className="issue-hours grid gap-2 p-3">
      <h3 className="font-semibold">Issue hours</h3>
      {query.isPending && <p role="status">Loading issue hours…</p>}
      {query.isError &&
        (isStaleGeneration(query.error) ? (
          <p role="status">The data changed. Reload Timeline to read issue hours.</p>
        ) : (
          <LoadError error={query.error} reload={() => void query.refetch()} />
        ))}
      {result && !query.isError && (
        <>
          {result.time.state === "unavailable" ? (
            <>
              <p role="status">
                {result.time.reason === "before_observed_days" && storeCoverage?.state === "unknown"
                  ? "Issue hours not yet available."
                  : "Issue hours are not available."}{" "}
                {result.time.detail}
              </p>
              {result.time.reason === "no_reconciled_sessions" && (
                <p>{omittedSessions(result.time.sessions, 0)}</p>
              )}
            </>
          ) : (
            <p>
              {result.time.totalActiveMs === null
                ? "Split: Active effort is unknown."
                : `Split: ${cellHours(result.time.splitActiveMs)} of ${cellHours(result.time.totalActiveMs)} measured active effort.`}{" "}
              {omittedSessions(result.time.sessions, result.time.reconciledSessions)}{" "}
              {omittedHours(result.time)}
            </p>
          )}
          {time?.state === "available" && time.totalActiveMs !== null && (
            <>
              <table className="w-full max-w-md text-sm">
                <caption className="sr-only">Active effort by attribution</caption>
                <thead>
                  <tr>
                    <th scope="col" className="text-left">
                      Attribution
                    </th>
                    <th scope="col" className="text-right">
                      Unique
                    </th>
                    <th scope="col" className="text-right">
                      Shared
                    </th>
                  </tr>
                </thead>
                <tbody>
                  <tr>
                    <th scope="row" className="text-left font-normal">
                      Direct
                    </th>
                    <td className="text-right tabular-nums">
                      {hours(time.breakdown.directUniqueMs)}
                    </td>
                    <td className="text-right tabular-nums">
                      {hours(time.breakdown.directSharedMs)}
                    </td>
                  </tr>
                  <tr>
                    <th scope="row" className="text-left font-normal">
                      Inherited
                    </th>
                    <td className="text-right tabular-nums">
                      {hours(time.breakdown.inheritedUniqueMs)}
                    </td>
                    <td className="text-right tabular-nums">
                      {hours(time.breakdown.inheritedSharedMs)}
                    </td>
                  </tr>
                </tbody>
              </table>
              {time.shared.length > 0 && (
                <details>
                  <summary>Shared time by candidate issue</summary>
                  <ul>
                    {time.shared.map(({ attribution, issues, activeMs }) => (
                      <li key={JSON.stringify([attribution, issues])} className="break-words">
                        {attribution === "direct" ? "Direct" : "Inherited"} · {hours(activeMs)} ·{" "}
                        {issues.length > 0 ? issues.join(", ") : "Candidate issues unavailable"}
                      </li>
                    ))}
                  </ul>
                </details>
              )}
              <dl className="grid max-w-md grid-cols-[1fr_auto] gap-x-4 text-sm tabular-nums">
                <dt>Unassigned</dt>
                <dd className="text-right">{hours(time.breakdown.unassignedMs)}</dd>
                <dt>Time linked to other issues</dt>
                <dd className="text-right">{hours(time.breakdown.otherIssuesMs)}</dd>
                <dt>Outside classified intervals</dt>
                <dd className="text-right">{hours(time.breakdown.outsideClassifierMs)}</dd>
              </dl>
            </>
          )}
          {time?.state === "available" && <p>Waiting in split sessions: {hours(time.waitingMs)}</p>}
          {storeCoverage?.detail && <p>{storeCoverage.detail}</p>}
          <CoverageNotice receipt={result.receipt} />
        </>
      )}
    </section>
  );
}
