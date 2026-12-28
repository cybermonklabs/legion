import type { AgentStreamBackgroundJob } from "@legion/contracts/agent-stream";
import { type ReactNode, useId, useState } from "react";

import { ChevronIcon } from "../../components/DisclosureToggle";
import { successText } from "../../theme/classes";
import {
  dangerText,
  disclosureButtonText,
  focusVisibleRing,
  linkText,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { MarkdownBody } from "../refs/MarkdownBody";
import { ReferenceHostIs } from "../refs/reference-host";
import { WHOLE_TEXT } from "../refs/task-comments";
import { type Held, heldLines, XS_LINE_PX } from "./turn-frames";

const JOB_STATUS = {
  cancelled: { label: "Cancelled", tone: textSecondaryOnCanvas },
  completed: { label: "Completed", mark: "✓", tone: successText },
  failed: { label: "Failed", mark: "×", tone: dangerText },
  result: { label: "Result", tone: textSecondaryOnCanvas },
};
const PRODUCER = "Oh My Pi";
const FALLBACK_JOBS: readonly AgentStreamBackgroundJob[] = [{}];
const RESULT_ROW =
  "flex min-h-11 w-full min-w-0 items-center justify-between gap-2 rounded-md py-1 text-left text-xs md:min-h-6 md:items-start";

function jobDuration(durationMs: number | undefined): string | undefined {
  return durationMs === undefined ? undefined : `${(durationMs / 1_000).toFixed(1)}s`;
}

function fullStatus(status: AgentStreamBackgroundJob["status"]): string {
  return `Background job ${status ?? "result"}`;
}

function jobSummary(
  { durationMs, jobId, status, toolName }: AgentStreamBackgroundJob,
  compact = false
): string {
  const duration = jobDuration(durationMs);
  return [
    compact ? JOB_STATUS[status ?? "result"].label : fullStatus(status),
    toolName === undefined ? undefined : `[${toolName}]`,
    jobId,
    duration === undefined || compact ? duration : `(${duration})`,
  ]
    .filter((part) => part !== undefined)
    .join(" ");
}

function JobSummary({
  job,
  showSource,
}: {
  job: AgentStreamBackgroundJob;
  showSource: boolean;
}): ReactNode {
  const { durationMs, jobId, status = "result", toolName } = job;
  const presentation = JOB_STATUS[status];
  const duration = jobDuration(durationMs);
  return (
    <span
      className="flex min-w-0 flex-wrap items-baseline gap-x-1 [overflow-wrap:anywhere]"
      data-testid="agent-background-job-summary"
    >
      <span className={`font-medium whitespace-nowrap ${presentation.tone}`}>
        {"mark" in presentation ? <span className="mr-1">{presentation.mark}</span> : null}
        <span className="md:hidden">{presentation.label}</span>
        <span className="hidden md:inline">Background job {status}</span>
      </span>
      <span className="inline-flex min-w-0 flex-wrap items-baseline gap-x-1">
        {toolName === undefined ? null : (
          <span className={`min-w-0 font-mono ${textSecondaryOnCanvas}`}>[{toolName}]</span>
        )}
        {jobId === undefined ? null : (
          <span className={`min-w-0 font-mono ${linkText}`}>{jobId}</span>
        )}
        {duration === undefined ? null : (
          <span className={`whitespace-nowrap tabular-nums ${textSecondaryOnCanvas}`}>
            <span className="hidden md:inline">(</span>
            {duration}
            <span className="hidden md:inline">)</span>
          </span>
        )}
      </span>
      {showSource ? (
        <span
          className={`order-first font-medium whitespace-nowrap md:order-last ${textSecondaryOnCanvas}`}
        >
          {PRODUCER}
        </span>
      ) : null}
    </span>
  );
}

function JobSummaries({ jobs }: { jobs: readonly AgentStreamBackgroundJob[] }): ReactNode {
  return jobs.map((job, index) => (
    <JobSummary job={job} key={job.jobId ?? index} showSource={index === 0} />
  ));
}

export function heldBackgroundResult(
  jobs: readonly AgentStreamBackgroundJob[],
  width: number | null
): Held {
  const summaries = jobs.length === 0 ? FALLBACK_JOBS : jobs;
  const lines = summaries.reduce((count, job, index) => {
    const summary = jobSummary(job);
    return count + heldLines(index === 0 ? `${summary} ${PRODUCER}` : summary, width);
  }, 0);
  return {
    height: lines * XS_LINE_PX + 8,
    children: (
      <div className={RESULT_ROW}>
        <span className="min-w-0 flex-1">
          <JobSummaries jobs={summaries} />
        </span>
      </div>
    ),
  };
}

/** The jobs and provenance label, then the disclosure chevron. */
export function BackgroundResult({
  body,
  jobs,
  jobsTruncated,
  source,
}: {
  body: string;
  jobs: readonly AgentStreamBackgroundJob[];
  jobsTruncated?: boolean;
  source: string;
}): ReactNode {
  const [expanded, setExpanded] = useState(false);
  const bodyId = useId();
  const nameId = useId();
  const sourceId = useId();
  const summaries = jobs.length === 0 ? FALLBACK_JOBS : jobs;
  const [first, ...rest] = summaries.map((job) => jobSummary(job));
  const desktopName =
    rest.length === 0 && source.startsWith(PRODUCER) ? first : [first, PRODUCER, ...rest].join(" ");
  const phoneName = [
    PRODUCER,
    ...summaries.map((job) => jobSummary(job, true)),
    ...new Set(summaries.map((job) => fullStatus(job.status))),
  ].join(" ");
  return (
    <>
      {/* biome-ignore lint/plugin/native-control: the design's buttons take only a string child, so none can draw this row of job summaries as one control */}
      <button
        aria-controls={bodyId}
        aria-expanded={expanded}
        aria-labelledby={`${nameId} ${sourceId}`}
        className={`${RESULT_ROW} focus-visible:outline-none focus-visible:ring-2 ${focusVisibleRing}`}
        data-testid="agent-event-toggle"
        onClick={() => setExpanded((open) => !open)}
        type="button"
      >
        <span aria-hidden="true" className="min-w-0 flex-1">
          <JobSummaries jobs={summaries} />
        </span>
        <span className="sr-only" id={nameId}>
          <span className="md:hidden">{phoneName}</span>
          <span className="hidden md:inline">{desktopName}</span>
        </span>
        <span className="sr-only" data-testid="agent-event-source" id={sourceId}>
          {source}
        </span>
        <span className={disclosureButtonText}>
          <ChevronIcon expanded={expanded} />
        </span>
      </button>
      <div hidden={!expanded} id={bodyId}>
        <div
          className="mt-2 whitespace-pre-wrap [overflow-wrap:anywhere]"
          data-testid="agent-event-body"
        >
          {expanded ? (
            <ReferenceHostIs host="diff">
              <MarkdownBody
                markdown={body}
                surface="agent-event-words"
                taskComments={WHOLE_TEXT}
                variant="inline"
              />
            </ReferenceHostIs>
          ) : null}
        </div>
        {expanded && jobsTruncated ? (
          <p className={`mt-2 text-xs ${textSecondaryOnCanvas}`}>
            Some background job details were truncated.
          </p>
        ) : null}
      </div>
    </>
  );
}
