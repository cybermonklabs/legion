import type { AgentStreamBackgroundJob } from "@legion/contracts/agent-stream";
import { type ReactNode, useId, useState } from "react";

import { ChevronIcon } from "../../components/DisclosureToggle";
import { successText } from "../../theme/classes";
import {
  dangerText,
  disclosureButtonText,
  focusVisibleRing,
  surfaceMutedBg,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { MarkdownBody } from "../refs/MarkdownBody";
import { ReferenceHostIs } from "../refs/reference-host";
import { WHOLE_TEXT } from "../refs/task-comments";
import type { BackgroundCommand } from "./conversation";

const JOB_STATUS_CLASS = {
  cancelled: textSecondaryOnCanvas,
  completed: successText,
  failed: dangerText,
} as const;

function jobSummary({ durationMs, jobId, status, toolName }: AgentStreamBackgroundJob): string {
  return [
    `Background job ${status ?? "result"}`,
    toolName === undefined ? undefined : `[${toolName}]`,
    jobId,
    durationMs === undefined ? undefined : `(${(durationMs / 1_000).toFixed(1)}s)`,
  ]
    .filter((part) => part !== undefined)
    .join(" ");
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
  return (
    <>
      <button
        aria-controls={bodyId}
        aria-expanded={expanded}
        className={`flex min-h-11 w-full min-w-0 items-center justify-between gap-2 rounded py-1 text-left text-xs focus-visible:outline-none focus-visible:ring-2 md:min-h-6 md:items-start ${focusVisibleRing}`}
        data-testid="agent-event-toggle"
        onClick={() => setExpanded((open) => !open)}
        type="button"
      >
        <span className="flex min-w-0 flex-wrap items-baseline gap-x-2 [overflow-wrap:anywhere]">
          {jobs.length === 0 ? (
            <span>Background job result</span>
          ) : (
            <span className="min-w-0">
              {jobs.map((job, index) => (
                <span
                  className={`block ${job.status === undefined ? textSecondaryOnCanvas : JOB_STATUS_CLASS[job.status]}`}
                  key={job.jobId ?? index}
                >
                  {job.status === "completed" ? (
                    <span
                      aria-hidden="true"
                      className="mb-px mr-1.5 inline-block size-1.5 rounded-full bg-current"
                    />
                  ) : null}
                  {job.status === "failed" ? (
                    <span aria-hidden="true" className="mr-1.5 font-bold">
                      ×
                    </span>
                  ) : null}
                  {jobSummary(job)}
                </span>
              ))}
            </span>
          )}
          <span aria-hidden="true" className={`font-medium ${textSecondaryOnCanvas}`}>
            Oh My Pi
          </span>
          <span className="sr-only" data-testid="agent-event-source">
            {source}
          </span>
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
