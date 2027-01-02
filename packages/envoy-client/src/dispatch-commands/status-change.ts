import type {
  ISSUE_STATUS_OPTIONS,
  StatusChangeAnswer,
  StatusChangeEntry,
  StatusChangeInput,
} from "@legion/contracts";
import {
  type DispatchClient,
  DispatchServiceError,
  DispatchWriteLandedError,
  DispatchWriteUnsettledError,
  type IssueWith,
  type StatusChangeOfTree,
} from "../dispatch-http";
import { issueTopic } from "../dispatch-owner";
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
  withAccount,
} from "./failures";
import { notSubscribed, withWriteRecipients } from "./results";

type IssueStatusOption = (typeof ISSUE_STATUS_OPTIONS)[number];

interface IssueBefore {
  readonly status: string;
  readonly parent: string | null;
}

interface ChildrenChange {
  readonly option: IssueStatusOption;
  readonly issuesBefore: ReadonlyMap<string, IssueBefore>;
}

export async function issuesBeforeStatusChange(
  client: DispatchClient,
  before: IssueWith & Partial<IssueWith<"children">>,
  option: IssueStatusOption
): Promise<ReadonlyMap<string, IssueBefore>> {
  const issues = new Map<string, IssueBefore>([
    [before.key, { status: before.status, parent: before.parent ?? null }],
  ]);
  for (const child of before.children ?? []) {
    issues.set(child.key, { status: child.status, parent: before.key });
  }
  if (option === "include_children") {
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

function statusChangeInput({ args, actor }: CommandContext): StatusChangeInput {
  return {
    status: stringArg(args, "status"),
    ...defined("expected_sequence", optionalNumber(args, "expected_sequence")),
    actor,
  };
}

function statusChangeOfTree(
  context: CommandContext,
  option: IssueStatusOption
): StatusChangeOfTree {
  const change = statusChangeInput(context);
  return option === "include_children"
    ? { ...change, include_children: true }
    : { ...change, unlink_children: true };
}

export async function checkStatusChange(
  context: CommandContext,
  option: IssueStatusOption | undefined,
  basis: Pick<StatusChangeInput, "external_links" | "repo" | "parent">
): Promise<void> {
  try {
    await context.client.dryRunStatusChange(context.issue(), {
      ...(option === undefined ? statusChangeInput(context) : statusChangeOfTree(context, option)),
      ...basis,
    });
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
  before: IssueWith,
  { option, issuesBefore }: ChildrenChange,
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
    answer = await client.changeIssueStatus(issue(), statusChangeOfTree(context, option));
  } catch (error) {
    if (error instanceof DispatchWriteLandedError) throw error;
    // The write commits steps before Dispatch decides the named issue's close, so a 503 close
    // refusal keeps its attempts under one login and can end it unsettled. Dispatch's last answer
    // still names the steps it committed.
    const answered = error instanceof DispatchWriteUnsettledError ? error.last : error;
    const committed = answered instanceof DispatchServiceError ? (answered.changed ?? []) : [];
    const changed =
      committed.length === 0
        ? ""
        : `the steps before the refusal changed ${committed.map((entry) => `${entry.key} (${change(entry)})`).join(", ")}`;
    const landed =
      closingNote === undefined ? "" : closeAccount(error, closingNote, { stepsFirst: true });
    if (error instanceof DispatchWriteUnsettledError && changed !== "") {
      throw withAccount(error, [changed, landed].filter((clause) => clause !== "").join("; "));
    }
    if (closingNote === undefined) throw refusalWithCode(error, changed);
    if (error instanceof DispatchServiceError) throw refusalWithCode(error, changed, landed);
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
