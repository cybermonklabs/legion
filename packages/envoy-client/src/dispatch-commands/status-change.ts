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
  DispatchWriteLandedError,
  DispatchWriteUnsettledError,
} from "../dispatch-http";
import { dispatchChildRef, dispatchIssueRef, issueTopic } from "../dispatch-owner";
import { messageFor } from "../errors";
import {
  type CommandContext,
  type DispatchToolResult,
  defined,
  optionalNumber,
  stringArg,
} from "./context";
import {
  afterWrittenChanges,
  closeAccount,
  dispatchAnswered,
  issueAlreadyClosed,
  refusalWithCode,
  unsettledWithAccount,
  type WrittenChanges,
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

function statusChangeInput({ args, actor }: CommandContext): StatusChangeInput {
  return {
    status: stringArg(args, "status"),
    ...defined("expected_sequence", optionalNumber(args, "expected_sequence")),
    actor,
  };
}

function issueStatusOption(
  options: readonly IssueStatusOption[]
): { readonly include_children: true } | { readonly unlink_children: true } {
  return options.includes("include_children")
    ? { include_children: true }
    : { unlink_children: true };
}

export async function checkStatusChange(
  context: CommandContext,
  options: readonly IssueStatusOption[],
  basis: Pick<StatusChangeInput, "external_links" | "repo" | "parent">,
  writesOtherChanges: boolean
): Promise<void> {
  try {
    await context.client.dryRunStatusChange(context.issue(), {
      ...statusChangeInput(context),
      ...(options.length === 0 ? {} : issueStatusOption(options)),
      ...basis,
    });
  } catch (error) {
    if (
      !writesOtherChanges &&
      dispatchAnswered(error, 409) &&
      error.code === "PARENT_STATUS_CONFLICT"
    ) {
      return;
    }
    const told =
      "the status change's dry run did not pass, so the close was not sent and this call stored no reason";
    if (error instanceof DispatchServiceError) throw refusalWithCode(error, told);
    throw withAccount(error, told);
  }
}

function changeOf(
  entry: StatusChangeEntry,
  named: string,
  issuesBefore: ReadonlyMap<string, IssueBefore>
): string {
  const was = issuesBefore.get(entry.key);
  if (entry.key !== named && entry.parent === null && was?.parent === named) {
    return `unlinked from ${named}`;
  }
  return was === undefined
    ? `status -> ${entry.status}`
    : `status ${was.status} -> ${entry.status}`;
}

function statusChangeDetails(issue: string, answer: StatusChangeAnswer): Record<string, unknown> {
  return {
    issue,
    status: answer.issue.status,
    external_links: (answer.issue.external_links ?? []).map((link) => link.url),
    changed: (answer.changed ?? []).map(({ key, status, parent }) => ({ key, status, parent })),
  };
}

async function storedReason(
  client: DispatchClient,
  closed: StatusChangeEntry,
  lastSeq: number
): Promise<{ readonly told: string; readonly comment?: string }> {
  let why = "Dispatch lists no comment of this close";
  try {
    for (const event of await client.getIssueEvents(closed.key, closed.previous_last_seq)) {
      if (
        event.type === "comment.created" &&
        event.seq <= lastSeq &&
        event.payload.author.kind !== "system"
      ) {
        const { id } = event.payload;
        const ref = dispatchChildRef(dispatchIssueRef(closed.key), "comment", id);
        return { told: `reason posted as comment ${id} (${ref})`, comment: id };
      }
    }
  } catch (error) {
    why = messageFor(error);
  }
  return {
    told: `reason stored with the close, but this command cannot name its comment (${why})`,
  };
}

export async function closeWithReason(
  context: CommandContext,
  before: IssueDetails,
  reason: string,
  options: readonly IssueStatusOption[],
  issuesBefore: ReadonlyMap<string, IssueBefore>,
  written?: WrittenChanges
): Promise<DispatchToolResult> {
  const { client, input, actor } = context;
  let answer: StatusChangeAnswer;
  try {
    answer = await client.setIssueState(before.key, {
      state: "done",
      reason,
      ...(options.length === 0 ? {} : issueStatusOption(options)),
      actor,
    });
  } catch (error) {
    if (error instanceof DispatchWriteLandedError) throw error;
    const account = closeAccount(error, before.key, written);
    if (error instanceof DispatchServiceError) throw refusalWithCode(error, account);
    if (error instanceof DispatchWriteUnsettledError) throw unsettledWithAccount(error, account);
    throw withAccount(error, account);
  }
  const changed = answer.changed ?? [];
  const closed = changed.find((entry) => entry.key === before.key);
  if (closed === undefined) {
    throw issueAlreadyClosed(
      afterWrittenChanges(
        `${before.key} was closed before this close reached Dispatch, so this close changed nothing and this call stored no reason: read the issue's comments for the reason of the earlier close`,
        written
      )
    );
  }
  const { told, comment } = await storedReason(client, closed, answer.issue.last_seq);
  const suffix = await notSubscribed(issueTopic(before.key), input.subscriptions);
  const named = [told, `status ${before.status} -> ${closed.status}`, ...(written?.changes ?? [])];
  return withWriteRecipients(
    {
      text: changed
        .map((entry) =>
          entry === closed
            ? `${before.key}: ${named.join("; ")}${suffix}`
            : `${entry.key}: ${changeOf(entry, before.key, issuesBefore)}`
        )
        .join("\n"),
      details: { ...statusChangeDetails(before.key, answer), ...defined("comment", comment) },
    },
    answer,
    { additional: written === undefined ? [] : [written.answer] }
  );
}

export async function statusChangeCommand(
  context: CommandContext,
  before: IssueDetails,
  options: readonly IssueStatusOption[],
  issuesBefore: ReadonlyMap<string, IssueBefore>
): Promise<DispatchToolResult> {
  const { client, input, issue } = context;
  let answer: StatusChangeAnswer;
  try {
    answer = await client.changeIssueStatus(issue(), {
      ...statusChangeInput(context),
      ...issueStatusOption(options),
    });
  } catch (error) {
    if (error instanceof DispatchWriteLandedError) throw error;
    const answered = error instanceof DispatchWriteUnsettledError ? error.last : error;
    const committed = answered instanceof DispatchServiceError ? (answered.changed ?? []) : [];
    const changed =
      committed.length === 0
        ? ""
        : `the steps before the refusal changed ${committed.map((entry) => `${entry.key} (${changeOf(entry, before.key, issuesBefore)})`).join(", ")}`;
    if (error instanceof DispatchWriteUnsettledError && changed !== "") {
      throw withAccount(error, changed);
    }
    throw refusalWithCode(error, changed);
  }
  const suffix = await notSubscribed(issueTopic(before.key), input.subscriptions);
  const namedLine = (after: string): string =>
    `${before.key}: status ${before.status} -> ${after}${suffix}`;
  const changed = answer.changed ?? [];
  const lines = changed.map((entry) =>
    entry.key === before.key
      ? namedLine(entry.status)
      : `${entry.key}: ${changeOf(entry, before.key, issuesBefore)}`
  );
  if (!changed.some((entry) => entry.key === before.key))
    lines.push(namedLine(answer.issue.status));
  return withWriteRecipients(
    { text: lines.join("\n"), details: statusChangeDetails(before.key, answer) },
    answer
  );
}
