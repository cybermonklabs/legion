import { useQuery } from "@tanstack/react-query";
import { issueTimeSchema } from "../../../../server/surfaces/issue-time/contract";
import type { Selection } from "../../../../shared/contract";
import { isStaleGeneration, readActivity } from "../../api";
import { CoverageNotice, LoadError } from "../../receipt";
import { hours } from "../timeline/present";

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
            <p role="status">Issue hours not yet available. {result.time.detail}</p>
          ) : (
            <>
              <p>
                {hours(result.time.breakdown.classifiedMs)} classified across {result.time.sessions}{" "}
                {result.time.sessions === 1 ? "session" : "sessions"} that matched the certified
                intervals.
              </p>
              {storeCoverage?.state === "partial" && <p>Overall store coverage is partial.</p>}
              {storeCoverage?.state === "unknown" && <p>Overall store coverage is unknown.</p>}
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
                <dt>Outside the classifier</dt>
                <dd className="text-right">{hours(result.time.breakdown.outsideClassifierMs)}</dd>
              </dl>
            </>
          )}
          <CoverageNotice receipt={result.receipt} />
        </>
      )}
    </section>
  );
}
