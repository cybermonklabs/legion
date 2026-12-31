import type {
  ISSUE_STATUS_OPTIONS,
  IssueDetails,
  StatusChangeAnswer,
  StatusChangeEntry,
  StatusChangeInput,
} from "@legion/contracts";
import {
  type DispatchClient,
  type CloseIssueAnswer,
  DispatchServiceError,
  DispatchWriteLandedError,
  DispatchWriteUnsettledError,
} from "../dispatch-http";
import { issueTopic } from "../dispatch-owner";
import {
  type CommandContext,
  type DispatchToolResult,
  defined,
  optionalNumber,
  stringArg,
} from "./context";
import { closingReasonLine, refuseClose, refusalWithCode, withAccount } from "./failures";
import { notSubscribed, withWriteRecipients } from "./results";

type IssueStatusOption = (typeof ISSUE_STATUS_OPTIONS)[number];

interface IssueBefore {
  readonly status: string;
  readonly parent: string | null;
}

export async function issuesBeforeStatusChange(
  client: DispatchClient,
  before: IssueDetails,
  options: readonly IssueStatusOption[]
): Promise<ReadonlyMap<string, IssueBefore>> {
  const issues = new Map<string, IssueBefore>([
    [before.key, { status: before.status, parent: before.parent ?? null }],
  ]);
  for (const child of before.children ?? []) {
    issues.set(child.key, { status: child.status, parent: before.key });
  }
  if (options.includes("include_children")) {
    try {
      for (const row of await client.listAllIssues({ project: before.project })) {
        issues.set(row.key, { status: row.status, parent: row.parent ?? null });
      }
    } catch (error) {
      throw refusalWithCode(error);
    }
  }
  return issues;
}

function statusChangeInput(
  context: CommandContext,
  options: readonly IssueStatusOption[]
): StatusChangeInput {
  const { args, actor } = context;
  return {
    status: stringArg(args, "status"),
    ...(options.includes("include_children") ? { include_children: true } : {}),
    ...(options.includes("unlink_children") ? { unlink_children: true } : {}),
    ...defined("expected_sequence", optionalNumber(args, "expected_sequence")),
    actor,
  };
}

export async function statusChangeCommand(
  context: CommandContext,
  before: IssueDetails,
  options: readonly IssueStatusOption[],
  issuesBefore: ReadonlyMap<string, IssueBefore>,
  reason: string | undefined
): Promise<DispatchToolResult> {
  const { client, input, issue } = context;
  const change = (entry: StatusChangeEntry): string => {
    const was = issuesBefore.get(entry.key);
    if (entry.key !== before.key && entry.parent === null && was?.parent === before.key) {
      return `unlinked from ${before.key}`;
    }
    return was === undefined
      ? `status -> ${entry.status}`
      : `status ${was.status} -> ${entry.status}`;
  };
  let answer: StatusChangeAnswer;
  let reasonMessage: string | undefined;
  try {
    const request = statusChangeInput(context, options);
    if (reason === undefined) {
      answer = await client.changeIssueStatus(issue(), request);
    } else {
      const { status: _status, ...change } = request;
      const closed: CloseIssueAnswer = await client.closeIssue(issue(), {
        ...change,
        reason,
        actor: context.actor,
      });
      answer = closed;
      reasonMessage = closed.reason_message_id;
    }
  } catch (error) {
    if (error instanceof DispatchWriteLandedError) throw error;
    if (reason !== undefined) throw refuseClose(error);
    // The write commits steps before Dispatch decides the named issue's close, so a 503 close
    // refusal keeps its attempts under one login and can end it unsettled. Dispatch's last answer
    // still names the steps it committed.
    const answered = error instanceof DispatchWriteUnsettledError ? error.last : error;
    const committed = answered instanceof DispatchServiceError ? (answered.changed ?? []) : [];
    const changed =
      committed.length === 0
        ? ""
        : `the steps before the refusal changed ${committed.map((entry) => `${entry.key} (${change(entry)})`).join(", ")}`;
    if (error instanceof DispatchWriteUnsettledError && changed !== "") {
      throw withAccount(error, changed);
    }
    throw refusalWithCode(error, changed);
  }
  const suffix = await notSubscribed(issueTopic(before.key), input.subscriptions);
  const namedLine = (after: string): string =>
    `${before.key}: ${[
      ...(reasonMessage === undefined ? [] : [closingReasonLine(before.key, reasonMessage)]),
      `status ${before.status} -> ${after}`,
    ].join("; ")}${suffix}`;
  const changed = answer.changed ?? [];
  const lines = changed.map((entry) =>
    entry.key === before.key ? namedLine(entry.status) : `${entry.key}: ${change(entry)}`
  );
  if (!changed.some((entry) => entry.key === before.key))
    lines.push(namedLine(answer.issue.status));
  return withWriteRecipients(
    {
      text: lines.join("\n"),
      details: {
        issue: before.key,
        status: answer.issue.status,
        external_links: (answer.issue.external_links ?? []).map((link) => link.url),
        changed: changed.map(({ key, status, parent }) => ({ key, status, parent })),
        ...defined("message", reasonMessage),
      },
    },
    answer
  );
}
