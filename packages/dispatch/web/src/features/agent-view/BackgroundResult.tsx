import type { AgentStreamBackgroundJob } from "@legion/contracts/agent-stream";
import { type ReactNode, useId, useState } from "react";

import { ChevronIcon } from "../../components/DisclosureToggle";
import { successText } from "../../theme/classes";
import {
  dangerText,
  disclosureButtonText,
  focusVisibleRing,
  linkText,
  surfaceMutedBg,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { MarkdownBody } from "../refs/MarkdownBody";
import { ReferenceHostIs } from "../refs/reference-host";
import { WHOLE_TEXT } from "../refs/task-comments";
import type { BackgroundCommand } from "./conversation";

const JOB_STATUS = {
  cancelled: { label: "Cancelled", tone: textSecondaryOnCanvas },
  completed: { label: "Completed", mark: "✓", tone: successText },
  failed: { label: "Failed", mark: "×", tone: dangerText },
  result: { label: "Result", tone: textSecondaryOnCanvas },
};
const PRODUCER = "Oh My Pi";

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

/** The jobs and provenance label, then the disclosure chevron. */
export function BackgroundResult({
  body,
  commands,
  jobs,
  source,
}: {
  body: string;
  commands: readonly BackgroundCommand[];
  jobs: readonly AgentStreamBackgroundJob[];
  source: string;
}): ReactNode {
  const [expanded, setExpanded] = useState(false);
  const bodyId = useId();
  const nameId = useId();
  const sourceId = useId();
  const summaries: readonly AgentStreamBackgroundJob[] = jobs.length === 0 ? [{}] : jobs;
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
      <button
        aria-controls={bodyId}
        aria-expanded={expanded}
        aria-labelledby={`${nameId} ${sourceId}`}
        className={`flex min-h-11 w-full min-w-0 items-center justify-between gap-2 rounded py-1 text-left text-xs focus-visible:outline-none focus-visible:ring-2 md:min-h-6 md:items-start ${focusVisibleRing}`}
        data-testid="agent-event-toggle"
        onClick={() => setExpanded((open) => !open)}
        type="button"
      >
        <span aria-hidden="true" className="min-w-0 flex-1">
          {summaries.map((job, index) => (
            <JobSummary job={job} key={job.jobId ?? index} showSource={index === 0} />
          ))}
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
        {expanded
          ? commands.map(({ command, jobId }) => (
              <div className="mt-2" key={jobId}>
                <p className={`text-xs font-semibold ${textSecondaryOnCanvas}`}>
                  Bash tool call {jobId}
                </p>
                <pre
                  className={`overflow-auto rounded-md p-2 text-xs whitespace-pre-wrap [overflow-wrap:anywhere] ${surfaceMutedBg}`}
                >
                  {command}
                </pre>
              </div>
            ))
          : null}
      </div>
    </>
  );
}
