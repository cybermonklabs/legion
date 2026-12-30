import type {
  ISSUE_STATUS_OPTIONS,
  IssueDetails,
  StatusChangeAnswer,
  StatusChangeEntry,
  StatusChangeInput,
} from "@legion/contracts";
import {
  type DispatchClient,
  DispatchServiceError,
  DispatchWriteUnsettledError,
} from "../dispatch-http";
import { issueTopic } from "../dispatch-owner";
import { dispatchReadBack } from "../dispatch-read-back";
import {
  type CommandContext,
  type DispatchToolResult,
  defined,
  optionalNumber,
  stringArg,
} from "./context";
import {
  type ClosingNote,
  closeAccount,
  dispatchAnswered,
  refusalWithCode,
  unsettledWithAccount,
  withAccount,
} from "./failures";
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

export async function checkStatusChange(
  context: CommandContext,
  options: readonly IssueStatusOption[]
): Promise<void> {
  try {
    await context.client.dryRunStatusChange(context.issue(), statusChangeInput(context, options));
  } catch (error) {
    if (dispatchAnswered(error, 409) && error.code === "PARENT_STATUS_CONFLICT") return;
    const told =
      "the status change's dry run did not pass, so the reason was not posted and the close was not sent";
    if (error instanceof DispatchServiceError) throw refusalWithCode(error, told);
    throw withAccount(error, told);
  }
}

export async function statusChangeCommand(
  context: CommandContext,
  before: IssueDetails,
  options: readonly IssueStatusOption[],
  issuesBefore: ReadonlyMap<string, IssueBefore>,
  closingNote: ClosingNote | undefined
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
  try {
    answer = await client.changeIssueStatus(issue(), statusChangeInput(context, options));
  } catch (error) {
    const path = `/api/v1/issues/${encodeURIComponent(before.key)}`;
    const answered = error instanceof DispatchWriteUnsettledError ? error.last : error;
    const reported = answered instanceof DispatchServiceError ? (answered.changed ?? []) : [];
    const changed =
      reported.length === 0
        ? ""
        : `the response reports changes to ${reported.map((entry) => `${entry.key} (${change(entry)})`).join(", ")}`;
    const keys = new Set([
      ...reported.map(({ key }) => key),
      ...(answered instanceof DispatchServiceError
        ? (answered.issues ?? []).map(({ key }) => key)
        : []),
    ]);
    keys.delete(before.key);
    const children = [...keys].map((key) =>
      dispatchReadBack(`/api/v1/issues/${encodeURIComponent(key)}`)
    );
    if (closingNote === undefined) {
      if (!(error instanceof DispatchWriteUnsettledError)) throw refusalWithCode(error, changed);
      const read = `The status change may have taken effect. Read the issue with ${dispatchReadBack(path)} and its affected children before another write.`;
      throw unsettledWithAccount(error, changed, read, ...children);
    }
    const option = options.includes("include_children") ? "include_children" : "unlink_children";
    const landed = closeAccount(error, before.key, closingNote, option);
    if (error instanceof DispatchServiceError) throw refusalWithCode(error, changed, landed);
    if (error instanceof DispatchWriteUnsettledError) {
      throw unsettledWithAccount(error, changed, landed, ...children.map((read) => `\`${read}\``));
    }
    throw withAccount(error, landed);
  }
  const suffix = await notSubscribed(issueTopic(before.key), input.subscriptions);
  const namedLine = (after: string): string =>
    `${before.key}: ${[
      ...(closingNote === undefined
        ? []
        : [`reason posted as message ${closingNote.id} (${closingNote.ref})`]),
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
        ...(closingNote === undefined ? {} : { message: closingNote.id }),
      },
    },
    answer,
    { additional: closingNote === undefined ? [] : [closingNote.answer] }
  );
}
