import { useQuery } from "@tanstack/react-query";
import type { Selection } from "../../../../shared/contract";
import { issueTimeSchema } from "../../../../shared/issue-time";
import { isStaleGeneration, readActivity } from "../../api";
import { CoverageNotice, LoadError } from "../../receipt";

const decimal = new Intl.NumberFormat(undefined, { maximumFractionDigits: 1 });

function hours(ms: number) {
  return ms > 0 && ms < 360_000 ? "<0.1 h" : `${decimal.format(ms / 3_600_000)} h`;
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
  const storeCoverage = result?.receipt.coverage.find(
    ({ source, host }) => source === "issue time" && host === null
  );
  const state = query.isPending ? "pending" : query.isError ? "error" : result?.time.state;
  return (
    <section aria-label="Issue hours" data-state={state} className="grid gap-2 p-3">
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
            <p role="status">
              {result.time.reason === "before_observed_days"
                ? "Issue hours not yet available."
                : "Issue hours are not available."}{" "}
              {result.time.detail}
            </p>
          ) : (
            <>
              <p>
                {hours(result.time.breakdown.classifiedMs)} of classified time in{" "}
                {result.time.sessions} {result.time.sessions === 1 ? "session" : "sessions"}. Each
                session’s total matches its certified intervals.
              </p>
              <table className="w-full max-w-md text-sm">
                <caption className="sr-only">Classified hours by attribution</caption>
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
                      {hours(result.time.breakdown.directUniqueMs)}
                    </td>
                    <td className="text-right tabular-nums">
                      {hours(result.time.breakdown.directSharedMs)}
                    </td>
                  </tr>
                  <tr>
                    <th scope="row" className="text-left font-normal">
                      Inherited
                    </th>
                    <td className="text-right tabular-nums">
                      {hours(result.time.breakdown.inheritedUniqueMs)}
                    </td>
                    <td className="text-right tabular-nums">
                      {hours(result.time.breakdown.inheritedSharedMs)}
                    </td>
                  </tr>
                </tbody>
              </table>
              {result.time.shared.length > 0 && (
                <details>
                  <summary>Shared time by candidate issue</summary>
                  <ul>
                    {result.time.shared.map(({ attribution, issues, classifiedMs }) => (
                      <li key={JSON.stringify([attribution, issues])} className="break-words">
                        {attribution === "direct" ? "Direct" : "Inherited"} · {hours(classifiedMs)}{" "}
                        · {issues.length > 0 ? issues.join(", ") : "Candidate issues unavailable"}
                      </li>
                    ))}
                  </ul>
                </details>
              )}
              <dl className="grid max-w-md grid-cols-[1fr_auto] gap-x-4 text-sm tabular-nums">
                <dt>Unassigned</dt>
                <dd className="text-right">{hours(result.time.breakdown.unassignedMs)}</dd>
                <dt>Time linked to other issues</dt>
                <dd className="text-right">{hours(result.time.breakdown.otherIssuesMs)}</dd>
                <dt>Outside classified intervals</dt>
                <dd className="text-right">{hours(result.time.breakdown.outsideClassifierMs)}</dd>
              </dl>
            </>
          )}
          {storeCoverage?.detail && <p>{storeCoverage.detail}</p>}
          <CoverageNotice receipt={result.receipt} />
        </>
      )}
    </section>
  );
}
