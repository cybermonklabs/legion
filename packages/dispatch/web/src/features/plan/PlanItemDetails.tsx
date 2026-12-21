import { type UseQueryResult, useQuery } from "@tanstack/react-query";
import {
  type KeyboardEvent,
  type ReactNode,
  type RefCallback,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { api } from "../../api/client";
import type { OwnerState, PlanItem, PlanWait, TaskState } from "../../api/plan-items";
import type { IssueSteps } from "../../api/types";
import { CONTROL, controlIn } from "../../components/control-names";
import { DisclosureToggle } from "../../components/DisclosureToggle";
import { EmptyState } from "../../components/EmptyState";
import { QueryError } from "../../components/QueryError";
import { safeExternalHref } from "../../lib/external-href";
import { pageStateText, textMutedOnCanvas } from "../../theme/classes";
import { AgentName } from "../refs/AgentName";
import { PlainText } from "../refs/plain-text";
import { ReferenceLink } from "../refs/ReferenceLink";
import { EVENT_FRESH } from "../refs/reference-target";
import { Timestamp } from "../refs/Timestamp";
import { WHOLE_TEXT } from "../refs/task-comments";
import { TaskRuns } from "../steps/StepRuns";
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

export function PlanDropDecisionLink({
  decision,
}: {
  decision: NonNullable<PlanItem["decided_by"]>;
}): ReactNode {
  return (
    <PlanRecordLink
      label={
        decision.confirmed
          ? `Decided by ${decision.person}`
          : `Decision attributed to ${decision.person} (unconfirmed)`
      }
      reference={decision.link}
    />
  );
}

function AskWait({ id }: { id: string }): ReactNode {
  const { data: ask } = useQuery({
    ...EVENT_FRESH,
    queryKey: ["ask", id, "plan-wait"],
    queryFn: () => api.getAskV2(id),
  });
  if (!ask?.ref) return `Ask ${id}`;
  return (
    <PlainText
      markdown={ask.question}
      source={{
        document: ask.scope_artifact_id,
        id: ask.id,
        issue: ask.issue?.key ?? ask.issue_key ?? undefined,
        kind: "ask",
      }}
      surface="plan-wait-question"
      taskComments={WHOLE_TEXT}
      tree={ask.question_tree}
    >
      {(text) => <ReferenceLink label={text ? `Ask: ${text}` : `Ask ${id}`} reference={ask.ref} />}
    </PlainText>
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

const landingHooks = { "data-stage-landing": "" };

function RecordedRuns({
  landing,
  runs,
}: {
  landing?: boolean;
  runs: NonNullable<PlanWorkRow["runs"]>;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const id = useId();
  const panel = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    if (!open || runs.rows.length === 0 || panel.current === null) return;
    // A browser may make an overflowing table box a Tab stop without a tabindex attribute.
    const box = controlIn(panel.current, CONTROL.tableShell);
    if (box?.closest('[role="tree"]') != null) box.tabIndex = -1;
  }, [open, runs.rows.length]);
  const scrollRuns = (event: KeyboardEvent<HTMLDivElement>): void => {
    if (
      event.altKey ||
      event.ctrlKey ||
      event.metaKey ||
      event.shiftKey ||
      (event.key !== "ArrowLeft" && event.key !== "ArrowRight") ||
      !(event.target instanceof Element) ||
      !event.target.matches('button[aria-expanded="true"]') ||
      panel.current === null
    ) {
      return;
    }
    const box = controlIn(panel.current, CONTROL.tableShell);
    if (box == null || box.closest('[role="tree"]') === null) return;
    const width = box.clientWidth;
    if (box.scrollWidth <= width) return;
    // The table is out of the tree's Tab order. Its open disclosure scrolls it horizontally.
    event.preventDefault();
    box.scrollLeft += (event.key === "ArrowLeft" ? -1 : 1) * width;
  };
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: the open disclosure owns the horizontal keys.
    <div onKeyDown={scrollRuns}>
      <DisclosureToggle
        controls={id}
        expanded={open}
        hooks={landing ? landingHooks : undefined}
        label={`Runs of ${runs.task} (${runs.rows.length})`}
        onToggle={() => setOpen(!open)}
      />
      <div className="min-w-0 space-y-2" hidden={!open} id={id} ref={panel}>
        {open ? (
          <TaskRuns
            planned={runs.planned}
            recordedTask={runs.recordedTask}
            rows={runs.rows}
            task={runs.task}
          />
        ) : null}
      </div>
    </div>
  );
}

export function PlanItemDetails({
  landing,
  row,
}: {
  landing?: boolean;
  row: PlanWorkRow;
}): ReactNode {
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
          {item.reason ? (
            <span>
              {/* plan-drop-reason */}
              {item.reason}
            </span>
          ) : null}
          {item.decided_by ? <PlanDropDecisionLink decision={item.decided_by} /> : null}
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
      {runs ? <RecordedRuns landing={landing} runs={runs} /> : null}
    </div>
  );
}

export function AdditionalPlanWork({
  extra,
  landOnRun,
  refOnLeaving,
  unmatched,
}: Pick<JoinedPlanWork, "extra" | "unmatched"> & {
  landOnRun?: boolean;
  refOnLeaving?: RefCallback<HTMLElement>;
}): ReactNode {
  const firstExtra = landOnRun ? extra.find((row) => row.runs !== undefined) : undefined;
  return (
    <>
      {extra.length === 0 ? null : (
        <ul aria-label="Items without a plan block" className="mt-2 space-y-2">
          {extra.map((row) => (
            <li
              className="min-w-0 space-y-1 border-b border-page-line p-2 [overflow-wrap:anywhere]"
              key={row.key}
              ref={refOnLeaving}
            >
              <p className="text-sm">{row.title}</p>
              <PlanItemDetails landing={row === firstExtra} row={row} />
            </li>
          ))}
        </ul>
      )}
      {unmatched.length === 0 ? null : (
        <section aria-label="Runs without a matching plan task" className="mt-4 min-w-0 space-y-2">
          <h2 className="text-sm font-semibold">Runs without a matching plan task</h2>
          {unmatched.map((runs, index) => (
            <div className="min-w-0" key={runs.key} ref={refOnLeaving}>
              <p className="text-xs">
                {runs.document
                  ? `Plan version ${runs.document.version}`
                  : "No recorded plan document"}
              </p>
              <RecordedRuns
                landing={landOnRun && firstExtra === undefined && index === 0}
                runs={runs}
              />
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
  steps: UseQueryResult<IssueSteps>;
  variant: string | null;
}): ReactNode {
  const failure = steps.isError ? (
    <QueryError
      message={`Could not load Legion runs: ${steps.error.message}`}
      onRetry={() => void steps.refetch()}
      retrying={steps.isFetching}
    />
  ) : null;
  if (steps.data === undefined) {
    return failure ?? <p className={textMutedOnCanvas}>Loading steps…</p>;
  }
  return (
    <>
      {failure}
      {variant === null ? null : <p className={`text-sm ${textMutedOnCanvas}`}>{variant}</p>}
      {(steps.data.tasks?.length ?? 0) === 0 ? (
        <EmptyState
          label="Legion runs empty state"
          message="No step of this issue has run in Legion."
        />
      ) : null}
    </>
  );
}
