import {
  type IssuePlanningView,
  LEGION_PLAN_RATING_MOST,
  planningCustodyLabel,
} from "@legion/contracts";
import type { ReactNode } from "react";
import type { IssueSteps } from "../../api/types";
import { Timestamp } from "../../components/list/age";
import { shortCommit } from "../../lib/commits";
import { safeExternalHref } from "../../lib/external-href";
import { textPrimaryOnSurface } from "../../theme/classes";
import { card, dangerText, textMutedOnSurface } from "../../theme/shell-classes";
import { AgentName } from "../refs/AgentName";
import { buildIssuePath } from "../refs/page-routes";
import { PendingVerification } from "./VerifiedClose";

type Workflow = NonNullable<IssueSteps["task_workflow"]>;
type Attempt = Workflow["attempts"][number];
type Slot = Workflow["tasks"][number];
type Child = NonNullable<Workflow["children"]>[number];
type Receipt = Attempt["reports"][number];
type CheckLog = { failure: Workflow["ci_failures"][number]; href: string | null };

function checkLogsByFix(failures: readonly CheckLog["failure"][]) {
  const logsByFix = new Map<string, CheckLog[]>();
  for (const failure of failures) {
    const href = failure.log_url == null ? null : safeExternalHref(failure.log_url);
    const log = { failure, href };
    const logs = logsByFix.get(failure.fix);
    if (logs === undefined) logsByFix.set(failure.fix, [log]);
    else logs.push(log);
  }
  return logsByFix;
}

function repositoryURL(repository: string): string {
  return `https://github.com/${repository.split("/").map(encodeURIComponent).join("/")}`;
}

function Revision({
  repository,
  revision,
}: {
  repository?: string | undefined;
  revision: string;
}): ReactNode {
  const label = shortCommit(revision);
  return repository ? (
    <a
      className="underline"
      href={`${repositoryURL(repository)}/commit/${encodeURIComponent(revision)}`}
      title={revision}
    >
      {label}
    </a>
  ) : (
    <code title={revision}>{label}</code>
  );
}

function PullRequest({ repository, number }: { repository: string; number: number }): ReactNode {
  return (
    <a className="underline" href={`${repositoryURL(repository)}/pull/${number}`}>
      {repository}#{number}
    </a>
  );
}

function Report({
  receipt,
  repository,
}: {
  receipt: Receipt;
  repository?: string | undefined;
}): ReactNode {
  const label = receipt.status === "historical" ? "Historical" : receipt.status;
  return (
    <article
      aria-label={`Report ${receipt.id}`}
      className="min-w-0 space-y-1 border-l pl-3 break-words"
    >
      <p className="text-sm">
        <span className="font-semibold capitalize">{label}</span>
        {" · "}
        <span>{receipt.summary}</span>
      </p>
      <p className={`text-xs ${textMutedOnSurface}`}>
        <AgentName kind="static" inline sessionId={receipt.session} storedTitle={undefined} />
        {receipt.recorded_at && (
          <>
            {" "}
            · <Timestamp at={receipt.recorded_at} exact />
          </>
        )}
      </p>
      <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1 text-xs">
        {receipt.verdict && <span>Verdict {receipt.verdict}</span>}
        {receipt.rating != null && (
          <span>
            Rating {receipt.rating}/{LEGION_PLAN_RATING_MOST}
            {receipt.rating_reason && ` · ${receipt.rating_reason}`}
          </span>
        )}
        {receipt.commit && (
          <span>
            Revision{" "}
            <Revision
              repository={receipt.pull_request?.repository ?? repository}
              revision={receipt.commit}
            />
          </span>
        )}
        {receipt.pull_request && <PullRequest {...receipt.pull_request} />}
        {receipt.reason && <span>{receipt.reason}</span>}
        {receipt.failed_tasks?.length ? (
          <span>Failed tasks {receipt.failed_tasks.join(", ")}</span>
        ) : null}
        {receipt.handoff_id && (
          <a
            className="underline"
            href={buildIssuePath({
              key: receipt.issue,
              kind: "handoff",
              handoffId: receipt.handoff_id,
            })}
          >
            Handoff{receipt.handoff_version ? ` version ${receipt.handoff_version}` : ""}
          </a>
        )}
      </div>
      {receipt.body && (
        <details className="text-xs">
          <summary className="cursor-pointer">Evidence</summary>
          <pre className="max-w-full whitespace-pre-wrap break-words">{receipt.body}</pre>
        </details>
      )}
    </article>
  );
}

function AttemptRecord({
  attempt,
  replaced,
  checkLogs,
}: {
  attempt: Attempt;
  replaced: boolean;
  checkLogs: readonly CheckLog[];
}): ReactNode {
  const status = attempt.current ? "Current" : replaced ? "Replaced" : "Earlier";
  return (
    <article
      aria-label={`Attempt ${attempt.id}`}
      data-attempt-id={attempt.id}
      className={`min-w-0 space-y-2 rounded-xl border p-3 break-words ${card}`}
    >
      <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1 text-sm">
        <span className="font-semibold">{status} attempt</span>
        {attempt.pass_stands && <span>Pass stands</span>}
        {attempt.delivered && <span>Delivered</span>}
        {attempt.decision === "waiting" && <span>Awaiting verification</span>}
        {attempt.decision === "fail" && <span className={dangerText}>Failed</span>}
      </div>
      <dl className={`flex flex-wrap gap-x-3 gap-y-1 text-xs ${textMutedOnSurface}`}>
        <div>
          <dt className="inline">Attempt </dt>
          <dd className="inline font-mono">{attempt.id}</dd>
        </div>
        {attempt.definition.role && (
          <div>
            <dt className="inline">Role </dt>
            <dd className="inline">{attempt.definition.role}</dd>
          </div>
        )}
        {attempt.definition.type && (
          <div>
            <dt className="inline">Type </dt>
            <dd className="inline">{attempt.definition.type}</dd>
          </div>
        )}
        {attempt.definition.model && (
          <div>
            <dt className="inline">Plan model </dt>
            <dd className="inline">{attempt.definition.model}</dd>
          </div>
        )}
        {attempt.plan_id && (
          <div>
            <dt className="inline">Plan </dt>
            <dd className="inline">
              {attempt.plan_source ?? attempt.plan_id}
              {attempt.plan_version === undefined ? "" : ` version ${attempt.plan_version}`}
            </dd>
          </div>
        )}
        {attempt.started_at && (
          <div>
            <dt className="inline">Started </dt>
            <dd className="inline">
              <Timestamp at={attempt.started_at} exact />
            </dd>
          </div>
        )}
        {attempt.fix_check && (
          <div>
            <dt className="inline">Fix of check </dt>
            <dd className="inline">{attempt.fix_check}</dd>
          </div>
        )}
      </dl>
      {checkLogs.length > 0 && (
        <ul className="space-y-1 text-xs">
          {checkLogs.map(({ failure, href }) => (
            <li
              key={`${failure.round}/${failure.repository}/${failure.head}/${failure.check}/${failure.serial}`}
            >
              {href === null ? (
                <span>{failure.check}</span>
              ) : (
                <a className="underline" href={href} rel="noreferrer" target="_blank">
                  Log for {failure.check}
                </a>
              )}{" "}
              at {failure.repository}{" "}
              <Revision repository={failure.repository} revision={failure.head} />
            </li>
          ))}
        </ul>
      )}
      {attempt.inputs.length > 0 && (
        <ul className={`space-y-1 text-xs ${textMutedOnSurface}`}>
          {attempt.inputs.map((input) => (
            <li key={input.attempt}>
              {input.attests ? "Attests" : "Needs"} attempt {input.attempt}
            </li>
          ))}
        </ul>
      )}
      {attempt.launches.length > 0 && (
        <ul className="space-y-1 text-xs">
          {attempt.launches.map((launch) => (
            <li key={launch.number} className="flex flex-wrap items-baseline gap-x-2 gap-y-1">
              <span>
                Launch {launch.number}
                {launch.retired ? " · Retired" : ""}
              </span>
              {launch.session && (
                <AgentName
                  kind="static"
                  inline
                  sessionId={launch.session}
                  storedTitle={undefined}
                />
              )}
              {launch.agent_key && <span className={textMutedOnSurface}>{launch.agent_key}</span>}
              {launch.placement?.revision && (
                <Revision
                  repository={launch.placement.repository}
                  revision={launch.placement.revision}
                />
              )}
              {launch.placement?.repository && launch.placement.pull_request ? (
                <PullRequest
                  repository={launch.placement.repository}
                  number={launch.placement.pull_request}
                />
              ) : null}
              {launch.execution_model && <span>Execution model {launch.execution_model}</span>}
              {launch.ended_at ? (
                <span>
                  Ended <Timestamp at={launch.ended_at} exact />
                </span>
              ) : (
                launch.session && <span className={textMutedOnSurface}>End time unavailable</span>
              )}
            </li>
          ))}
        </ul>
      )}
      {attempt.reports.map((receipt) => (
        <Report
          key={receipt.id}
          receipt={receipt}
          repository={
            attempt.launches.find((launch) => launch.number === receipt.launch)?.placement
              ?.repository
          }
        />
      ))}
    </article>
  );
}

export function PlanningCustody({
  planning,
  ciFailures = [],
}: {
  planning: IssuePlanningView;
  ciFailures?: readonly CheckLog["failure"][] | undefined;
}): ReactNode {
  const replaced = new Set(planning.attempts.map((attempt) => attempt.previous_attempt));
  const logsByFix = checkLogsByFix(ciFailures);
  return (
    <section aria-label="Planning custody" className="space-y-2">
      <h3 className="font-semibold">Planning {planning.slot.key}</h3>
      <p>{planningCustodyLabel(planning)}</p>
      {planning.attempts.length > 0 && (
        <ul aria-label="Planning attempts" className="space-y-2">
          {planning.attempts.map((attempt) => (
            <li key={attempt.id}>
              <AttemptRecord
                attempt={attempt}
                replaced={replaced.has(attempt.id)}
                checkLogs={logsByFix.get(attempt.id) ?? []}
              />
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

function WorkTask({
  task,
  attempts,
  logsByFix,
  child,
  active,
}: {
  task: Slot;
  attempts: readonly Attempt[];
  logsByFix: ReadonlyMap<string, readonly CheckLog[]>;
  child: Child | undefined;
  active: boolean;
}): ReactNode {
  const replaced = new Set(attempts.map((attempt) => attempt.previous_attempt));
  const childWorkflow = child?.workflow;
  const childIssue = child?.issue ?? childWorkflow?.issue;
  const held =
    !task.cancelled &&
    !task.closed_at &&
    attempts.some((attempt) => attempt.id === task.attempt && attempt.current);
  const holdingState = held ? "Held" : "Unheld";
  const holder =
    held && task.team_run ? `Team ${task.team_project ?? ""} ${task.team_run}` : holdingState;
  return (
    <section aria-label={`Task ${task.id}`} className="min-w-0 space-y-2">
      <h3 className={`text-sm font-semibold ${textPrimaryOnSurface}`}>Task {task.id}</h3>
      <div
        className={`flex flex-wrap items-baseline gap-x-3 gap-y-1 break-words text-xs ${textMutedOnSurface}`}
      >
        <span>{holder}</span>
        {task.cancelled && <span>Cancelled</span>}
        {task.cancelled && task.cancel_reason && <span>{task.cancel_reason}</span>}
        {task.archive && (
          <span>
            Retained {task.archive.tag} ·{" "}
            <Revision repository={task.archive.repository} revision={task.archive.commit} />
          </span>
        )}
        {task.closed_at && (
          <span>
            Release closed <Timestamp at={task.closed_at} exact />
          </span>
        )}
        {task.ready && <span>Ready to take</span>}
        {task.launch_ready && <span>Ready to launch</span>}
        {task.work_ready === true && <span>Work ready</span>}
        {task.awaiting_delivery === true && <span>Awaiting delivery</span>}
        {task.delegated_result && <span>Verified child close · {task.delegated_result.issue}</span>}
      </div>
      {attempts.map((attempt) => (
        <AttemptRecord
          key={attempt.id}
          attempt={attempt}
          replaced={replaced.has(attempt.id)}
          checkLogs={logsByFix.get(attempt.id) ?? []}
        />
      ))}
      {childIssue !== undefined && (
        <div className="min-w-0 space-y-2 border-l pl-3">
          <a
            href={buildIssuePath({ key: childIssue, kind: "steps" })}
            className="text-sm underline"
          >
            Open {childIssue} Steps
          </a>
          {child?.planning != null && (
            <PlanningCustody planning={child.planning} ciFailures={childWorkflow?.ci_failures} />
          )}
          {childWorkflow != null && (
            <TaskWorkflow workflow={childWorkflow} active={active} nested />
          )}
        </div>
      )}
    </section>
  );
}

export function TaskWorkflow({
  workflow,
  active,
  nested = false,
}: {
  workflow: Workflow;
  active: boolean;
  nested?: boolean;
}): ReactNode {
  const byTask = new Map<string, Attempt[]>();
  for (const attempt of workflow.attempts) {
    const list = byTask.get(attempt.task_key);
    if (list === undefined) byTask.set(attempt.task_key, [attempt]);
    else list.push(attempt);
  }
  const logsByFix = checkLogsByFix(workflow.ci_failures);
  const children = new Map(workflow.children?.map((entry) => [entry.task_key, entry]));
  return (
    <section
      aria-label={`Workflow ${workflow.issue}`}
      data-workflow-issue={workflow.issue}
      className="min-w-0 space-y-4"
    >
      <h2 className={`text-sm font-semibold ${textPrimaryOnSurface}`}>
        {workflow.issue} · {workflow.plan.source === "owner" ? "Owner plan" : "Default plan"}
        {workflow.plan.version === null ? "" : ` · Version ${workflow.plan.version}`}
      </h2>
      {active && nested && workflow.open && <PendingVerification issueKey={workflow.issue} />}
      {!nested && workflow.parent != null && (
        <a
          href={buildIssuePath({ key: workflow.parent.issue, kind: "steps" })}
          className="text-sm underline"
        >
          Open parent {workflow.parent.issue} Steps
        </a>
      )}
      {workflow.tasks.map((task) => (
        <WorkTask
          key={task.key}
          task={task}
          attempts={byTask.get(task.key) ?? []}
          logsByFix={logsByFix}
          child={children.get(task.key)}
          active={active}
        />
      ))}
      {(workflow.checks.length > 0 || workflow.pull_requests.length > 0) && (
        <details className="text-xs">
          <summary className="cursor-pointer">Checks and delivery</summary>
          <ul className="mt-2 space-y-1 break-words">
            {workflow.checks.flatMap((set) =>
              set.checks.map((check) => (
                <li key={`${set.repository}/${set.head}/${check.id}`}>
                  {check.id} · <Revision repository={set.repository} revision={set.head} /> ·{" "}
                  {set.current ? check.state : "Earlier evidence"}
                  {check.reason ? ` (${check.reason})` : ""}
                </li>
              ))
            )}
            {workflow.pull_requests.map((pull) => (
              <li key={`${pull.repository}#${pull.number}`}>
                <PullRequest {...pull} /> · {pull.state} ·{" "}
                <Revision repository={pull.repository} revision={pull.head} />
                {pull.merge && (
                  <>
                    {" "}
                    · Merge <Revision repository={pull.repository} revision={pull.merge} />
                  </>
                )}
              </li>
            ))}
          </ul>
        </details>
      )}
      {workflow.grants?.length ? (
        <details className="text-xs">
          <summary className="cursor-pointer">Recorded takes</summary>
          <ul className="mt-2 space-y-1 break-words">
            {workflow.grants.map((grant) => (
              <li key={grant.request_id || grant.attempt}>
                {grant.team_run
                  ? `Take ${grant.request_id} granted attempt ${grant.attempt} to team ${grant.team_run}`
                  : `Granted attempt ${grant.attempt}`}
              </li>
            ))}
          </ul>
        </details>
      ) : null}
    </section>
  );
}
