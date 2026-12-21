import { useQuery, type UseQueryResult } from "@tanstack/react-query";
import { type ReactNode, useId, useState } from "react";

import type { OwnerState, PlanWait, TaskState } from "../../api/plan-items";
import { DisclosureToggle } from "../../components/DisclosureToggle";
import { QueryError } from "../../components/QueryError";
import { safeExternalHref } from "../../lib/external-href";
import { pageStateText, textMutedOnCanvas } from "../../theme/classes";
import { AgentName } from "../refs/AgentName";
import { askQuery, EVENT_FRESH } from "../refs/reference-target";
import { ReferenceLink } from "../refs/ReferenceLink";
import { Timestamp } from "../refs/Timestamp";
import { TaskRuns, taskNeedsLine } from "../steps/StepsTab";
import type { StepTaskRows } from "../steps/steps-model";
import type { JoinedPlanWork, PlanWorkRow } from "./plan-work";

export const ownerStateWords: Record<OwnerState, string> = {
  done: "Done",
  dropped: "Dropped",
  open: "Open",
  waiting: "Waiting",
};

const taskStateWords: Record<TaskState, string> = {
  done: "Done",
  held: "Held",
  left: "Left",
  passed: "Awaiting attestation",
  running: "Running",
  stopped: "Stopped",
  waiting: "Waiting",
};

export function PlanRecordLink({
  label,
  reference,
}: {
  label: string;
  reference: string;
}): ReactNode {
  const url = safeExternalHref(reference);
  return url === null ? (
    <ReferenceLink label={label} reference={reference} />
  ) : (
    <a className="underline" href={url} rel="noreferrer" target="_blank">
      {label}
    </a>
  );
}

function AskWait({ id }: { id: string }): ReactNode {
  const { data } = useQuery({ ...askQuery(id), ...EVENT_FRESH });
  const ask = data?.ask;
  return ask?.issue_key ? (
    <ReferenceLink
      label={`Ask: ${ask.question}`}
      reference={`dispatch://${ask.issue_key}/ask/${id}`}
    />
  ) : (
    `Ask ${id}`
  );
}

export function WaitValue({ wait }: { wait: PlanWait }): ReactNode {
  if (wait.kind === "time") return "check time";
  if (!wait.ref) return null;
  switch (wait.kind) {
    case "ask":
      return <AskWait id={wait.ref} />;
    case "issue":
      return <ReferenceLink label={wait.ref} reference={`dispatch://${wait.ref}`} />;
    case "pull_request": {
      const pull = /^([\w.-]+\/[\w.-]+)#([0-9]+)$/u.exec(wait.ref);
      return pull === null ? (
        wait.ref
      ) : (
        <PlanRecordLink
          label={wait.ref}
          reference={`https://github.com/${pull[1]}/pull/${pull[2]}`}
        />
      );
    }
  }
}

function RecordedRuns({ runs }: { runs: StepTaskRows }): ReactNode {
  const [open, setOpen] = useState(false);
  const id = useId();
  return (
    <>
      <DisclosureToggle
        controls={id}
        expanded={open}
        label={`Runs of ${runs.task} (${runs.rows.length})`}
        onToggle={() => setOpen(!open)}
      />
      <div className="min-w-0 space-y-2" hidden={!open} id={id}>
        {open ? <TaskRuns {...runs} /> : null}
      </div>
    </>
  );
}

export function PlanItemDetails({ row }: { row: PlanWorkRow }): ReactNode {
  const { item, runs } = row;
  return (
    <div className={`min-w-0 text-xs [overflow-wrap:anywhere] ${textMutedOnCanvas}`}>
      {item?.kind === "owner" ? (
        <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1">
          {item.state ? (
            <span
              className={item.state === "waiting" ? pageStateText.waiting : "font-semibold"}
              data-plan-item-state={item.state}
            >
              {ownerStateWords[item.state]}
            </span>
          ) : null}
          {item.removed_at ? <span>Removed from plan</span> : null}
          <span>
            Holder:{" "}
            {item.holder_session ? (
              <AgentName sessionId={item.holder_session} storedTitle={undefined} />
            ) : (
              "Unassigned"
            )}
          </span>
          {item.waits_on ? (
            <span>
              Waiting on <WaitValue wait={item.waits_on} />
            </span>
          ) : null}
          {item.check_at ? (
            <span>
              Check again <Timestamp at={item.check_at} />
            </span>
          ) : null}
          {item.evidence_url ? (
            <PlanRecordLink label="Evidence" reference={item.evidence_url} />
          ) : null}
          {item.reason ? <span>{item.reason}</span> : null}
          {item.decided_by ? (
            <PlanRecordLink
              label={`Decided by ${item.decided_by.person}`}
              reference={item.decided_by.link}
            />
          ) : null}
          {item.requested_by ? (
            <PlanRecordLink
              label={`Requested by ${item.requested_by.person}`}
              reference={item.requested_by.link}
            />
          ) : null}
        </div>
      ) : item?.task_state ? (
        <span className="font-semibold" data-plan-item-state={item.task_state}>
          {taskStateWords[item.task_state]}
        </span>
      ) : null}
      {runs ? <RecordedRuns runs={runs} /> : null}
    </div>
  );
}

export function AdditionalPlanWork({
  extra,
  unmatched,
}: Pick<JoinedPlanWork, "extra" | "unmatched">): ReactNode {
  return (
    <>
      {extra.length === 0 ? null : (
        <ul aria-label="Items without a plan block" className="mt-2 space-y-2">
          {extra.map((row) => (
            <li
              className="min-w-0 space-y-1 border-b border-page-line p-2 [overflow-wrap:anywhere]"
              key={row.key}
            >
              <p className="text-sm">{row.title}</p>
              <PlanItemDetails row={row} />
            </li>
          ))}
        </ul>
      )}
      {unmatched.length === 0 ? null : (
        <section aria-label="Runs without a matching plan task" className="mt-4 min-w-0 space-y-2">
          <h2 className="text-sm font-semibold">Runs without a matching plan task</h2>
          {unmatched.map((runs) => (
            <div className="min-w-0" key={runs.task}>
              {taskNeedsLine(runs) ? <p className="text-xs">{taskNeedsLine(runs)}</p> : null}
              <RecordedRuns runs={runs} />
            </div>
          ))}
        </section>
      )}
    </>
  );
}

export function PlanRunsStatus({
  steps,
  variant,
}: {
  steps: UseQueryResult;
  variant: string | null;
}): ReactNode {
  return (
    <>
      {steps.isError ? (
        <QueryError
          message={`Could not load Legion runs: ${steps.error.message}`}
          onRetry={() => void steps.refetch()}
          retrying={steps.isFetching}
        />
      ) : null}
      {variant === null ? null : <p className={`text-sm ${textMutedOnCanvas}`}>{variant}</p>}
    </>
  );
}
