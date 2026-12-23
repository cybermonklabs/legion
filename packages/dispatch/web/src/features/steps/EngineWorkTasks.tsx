import type { EngineWorkRecord } from "@legion/contracts/dispatch-api-v2";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import { issueResultsQuery, issueWorkRecordQuery } from "../../api/queries";
import type { CheckBlock } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { card, linkHoverText, linkText, pageMutedText } from "../../theme/shell-classes";
import { NODE_STATE_WORDS } from "../issue-page/page-words";
import { checkStanding } from "../issue-page/statement-rules";
import { buildIssuePath } from "../refs/page-routes";

type WorkAttempt = {
  readonly id: string;
  readonly role: string;
  readonly state: string;
  readonly lateOutcome?: string;
};

function attemptsByTask(record: EngineWorkRecord): Map<string, Map<string, WorkAttempt>> {
  const taskOf = new Map(
    (record.session_requests ?? [])
      .filter(
        (request) => request.task_issue_key == null || request.task_issue_key === record.issue_key
      )
      .map((request) => [request.request_id, request.task_id] as const)
  );
  const reports = new Map((record.reports ?? []).map((report) => [report.session_attempt, report]));
  const tasks = new Map<string, Map<string, WorkAttempt>>();
  for (const fact of record.session_facts ?? []) {
    const task = fact.request_id == null ? undefined : taskOf.get(fact.request_id);
    if (task === undefined) continue;
    const report = reports.get(fact.session_attempt);
    let attempts = tasks.get(task);
    if (attempts === undefined) {
      attempts = new Map();
      tasks.set(task, attempts);
    }
    attempts.set(fact.session_attempt, {
      id: fact.session_attempt,
      role: fact.role,
      state: report === undefined || report.late ? fact.state : report.outcome,
      ...(report?.late ? { lateOutcome: report.outcome } : {}),
    });
  }
  return tasks;
}

function pendingProductionVerification(checks: readonly CheckBlock[]): ReactNode {
  const rows: ReactNode[] = [];
  for (const check of checks) {
    if (check.when !== "after_merge" && check.when !== "default_branch") continue;
    const { state } = checkStanding(check);
    if (state === "passed") continue;
    rows.push(
      <li key={check.block_id}>
        {check.text || check.block_id}: {NODE_STATE_WORDS.check[state]}
      </li>
    );
  }
  return rows.length === 0 ? null : <ul aria-label="Pending production verification">{rows}</ul>;
}

export function EngineWorkTasks({
  issueKey,
  followChildren = true,
}: {
  issueKey: string;
  followChildren?: boolean;
}): ReactNode {
  const work = useQuery(issueWorkRecordQuery(issueKey));
  const results = useQuery(issueResultsQuery(issueKey));
  if (work.data === undefined) {
    return work.isError ? (
      <QueryError
        error={work.error}
        message="Could not load the work record."
        onRetry={() => void work.refetch()}
        retrying={work.isFetching}
      />
    ) : (
      <p className={pageMutedText}>Loading work record…</p>
    );
  }
  const record = work.data;
  const tasks = record.tasks ?? [];
  const checks = record.checks ?? [];
  let verification: ReactNode;
  if (results.isError) {
    verification = (
      <QueryError
        error={results.error}
        message="Could not load verification checks."
        onRetry={() => void results.refetch()}
        retrying={results.isFetching}
      />
    );
  } else if (results.isPending) {
    verification = (
      <p className={pageMutedText} role="status">
        Loading verification checks…
      </p>
    );
  } else {
    verification = pendingProductionVerification(results.data.checks ?? []);
  }
  const attempts = attemptsByTask(record);
  return (
    <section aria-label={`${record.issue_key} work record`} className="space-y-3">
      {tasks.length === 0 ? (
        <p className={pageMutedText}>No recorded tasks.</p>
      ) : (
        <ul aria-label="Work tasks" className="space-y-3">
          {tasks.map((task) => (
            <li key={task.task_id} className={`space-y-2 rounded-lg p-3 ${card}`}>
              <div className="flex flex-wrap items-baseline justify-between gap-2">
                <span className="font-medium">{task.task_id}</span>
                <span className={pageMutedText}>{task.state}</span>
              </div>
              {Array.from(attempts.get(task.task_id)?.values() ?? [], (attempt) => (
                <div key={attempt.id} className="flex flex-wrap items-baseline gap-2 text-sm">
                  <span>{attempt.role}</span>
                  <code>{attempt.id}</code>
                  <span>{attempt.state}</span>
                  {attempt.lateOutcome === undefined ? null : (
                    <span className={pageMutedText}>Late report: {attempt.lateOutcome}</span>
                  )}
                </div>
              ))}
              {task.sub_owner == null ? null : (
                <>
                  <Link
                    className={`${linkText} ${linkHoverText}`}
                    to={buildIssuePath({ key: task.sub_owner.child_issue, kind: "steps" })}
                  >
                    {task.sub_owner.child_issue}
                  </Link>
                  {followChildren ? (
                    <EngineWorkTasks issueKey={task.sub_owner.child_issue} followChildren={false} />
                  ) : null}
                </>
              )}
            </li>
          ))}
        </ul>
      )}
      {checks.length === 0 ? (
        <p className={pageMutedText}>No verification result recorded</p>
      ) : (
        <ul aria-label="Recorded checks">
          {checks.map((check) => (
            <li key={check.evidence_id}>
              {check.check_id}: {check.standing}
            </li>
          ))}
        </ul>
      )}
      {verification}
    </section>
  );
}
