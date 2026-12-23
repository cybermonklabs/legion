import type { ProjectCIJob } from "@legion/contracts/dispatch-api-v2";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { projectPipelineQuery } from "../../api/queries";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { QueryError } from "../../components/QueryError";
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
import { linkText } from "../../theme/shell-classes";
import { githubRunUrl } from "../delivery/lib/links";
import {
  CIRunsTable,
  FlowSection,
  instantText,
  LeadTimesTable,
  minutesText,
  TelemetryUnread,
} from "./project-flow";

/** What the tables name a row that covers all seven days. */
const SEVEN_DAYS = "7 days";

/**
 * The project page's Pipeline tab: the project's CI runs, its slowest jobs, the jobs that failed in
 * the last 24 hours and its lead times over the seven UTC days ending today, each number as
 * Dispatch's telemetry views served it. Its header is one line: the seven days Dispatch read and
 * when it computed the answer. A read that fails after one answered keeps that answer under the
 * failure.
 */
export function ProjectPipelineTab({ project }: { project: string }): ReactNode {
  const query = useQuery(projectPipelineQuery(project));
  const pipeline = query.data;
  return (
    <section aria-label="Project pipeline" className="flex flex-col gap-3">
      {pipeline === undefined ? null : (
        <p className={`text-xs ${textMutedOnCanvas}`}>
          Days (UTC): {pipeline.days.join(", ")} · computed {instantText(pipeline.computed_at)}
        </p>
      )}
      {query.isError ? (
        <QueryError
          message="Could not load this project's pipeline numbers."
          onRetry={() => void query.refetch()}
          retrying={query.isFetching}
        />
      ) : null}
      {pipeline === undefined ? (
        query.isError ? null : (
          <LoadingSkeleton label="Loading project pipeline" />
        )
      ) : pipeline.telemetry.state !== "configured" ? (
        <TelemetryUnread telemetry={pipeline.telemetry} />
      ) : (
        <>
          <FlowSection title="CI runs">
            <CIRunsTable runs={pipeline.ci_runs} windowLabel={SEVEN_DAYS} />
          </FlowSection>
          <FlowSection title="Slowest jobs">
            <SlowestJobsTable jobs={pipeline.slowest_jobs} />
          </FlowSection>
          <FlowSection title="Jobs that failed in the last 24 hours">
            <FailingJobsTable jobs={pipeline.failing_jobs} />
          </FlowSection>
          <FlowSection title="Lead times">
            <LeadTimesTable rows={pipeline.lead_times} windowLabel={SEVEN_DAYS} />
          </FlowSection>
        </>
      )}
    </section>
  );
}

/** The jobs of the seven days with the longest median, longest first, as served. */
function SlowestJobsTable({ jobs }: { jobs: readonly ProjectCIJob[] }): ReactNode {
  return (
    <TableShell label="Slowest jobs" size="compact">
      <TableHead>
        <TableHeadCell>Repository</TableHeadCell>
        <TableHeadCell>Workflow</TableHeadCell>
        <TableHeadCell>Job</TableHeadCell>
        <TableHeadCell align="right">Results</TableHeadCell>
        <TableHeadCell align="right">Success</TableHeadCell>
        <TableHeadCell align="right">Failure</TableHeadCell>
        <TableHeadCell align="right">Cancelled</TableHeadCell>
        <TableHeadCell align="right">p50 (min)</TableHeadCell>
        <TableHeadCell align="right">p90 (min)</TableHeadCell>
      </TableHead>
      <TableBody>
        <JobRows
          cells={(job) => (
            <>
              <TableCell wrap="words">{job.job}</TableCell>
              <TableCell align="right">{job.results}</TableCell>
              <TableCell align="right">{job.success}</TableCell>
              <TableCell align="right">{job.failure}</TableCell>
              <TableCell align="right">{job.cancelled}</TableCell>
              <TableCell align="right" weight="semibold">
                {minutesText(job.p50_minutes)}
              </TableCell>
              <TableCell align="right">{minutesText(job.p90_minutes)}</TableCell>
            </>
          )}
          columns={9}
          empty="No timed job."
          jobs={jobs}
        />
      </TableBody>
    </TableShell>
  );
}

/** The jobs with a failure in the 24 hours before the read, most failures first, as served. A
 *  job whose last failed run Dispatch names links that run on GitHub. */
function FailingJobsTable({ jobs }: { jobs: readonly ProjectCIJob[] }): ReactNode {
  return (
    <TableShell
      holdsControls={jobs.some((job) => job.last_failed_run_id !== null)}
      label="Jobs that failed in the last 24 hours"
      size="compact"
    >
      <TableHead>
        <TableHeadCell>Repository</TableHeadCell>
        <TableHeadCell>Workflow</TableHeadCell>
        <TableHeadCell>Job</TableHeadCell>
        <TableHeadCell align="right">Failures</TableHeadCell>
        <TableHeadCell align="right">Results</TableHeadCell>
        <TableHeadCell>Last failed</TableHeadCell>
      </TableHead>
      <TableBody>
        <JobRows
          cells={(job) => (
            <>
              <TableCell wrap="words">
                {job.last_failed_run_id === null ? (
                  job.job
                ) : (
                  <a
                    className={`hover:underline ${linkText}`}
                    href={githubRunUrl(job.repository, job.last_failed_run_id)}
                    rel="noreferrer"
                    target="_blank"
                  >
                    {job.job}
                  </a>
                )}
              </TableCell>
              <TableCell align="right" tone="danger" weight="semibold">
                {job.failure}
              </TableCell>
              <TableCell align="right">{job.results}</TableCell>
              <TableCell>{instantText(job.last_failed_at)}</TableCell>
            </>
          )}
          columns={6}
          empty="No job failed in the last 24 hours."
          jobs={jobs}
        />
      </TableBody>
    </TableShell>
  );
}

/** Each job's row, its repository and workflow first and then the cells `cells` gives it, or one
 *  row with `empty` across the table's `columns` where there is no job. */
function JobRows({
  cells,
  columns,
  empty,
  jobs,
}: {
  cells: (job: ProjectCIJob) => ReactNode;
  columns: number;
  empty: string;
  jobs: readonly ProjectCIJob[];
}): ReactNode {
  if (jobs.length === 0) return <TableEmpty colSpan={columns}>{empty}</TableEmpty>;
  return jobs.map((job) => (
    <TableRow key={`${job.repository}|${job.workflow}|${job.job}`}>
      <TableCell wrap="words">{job.repository}</TableCell>
      <TableCell wrap="words">{job.workflow}</TableCell>
      {cells(job)}
    </TableRow>
  ));
}
