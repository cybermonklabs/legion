import type { MilestoneRead, MilestoneWaitDetail } from "@legion/contracts/dispatch-api-v2";
import { ToolInputError } from "../tool-input-errors";
import {
  type CommandContext,
  type DispatchToolResult,
  optionalString,
  optionalStringArray,
  stringArg,
} from "./context";
import { refusalWithCode } from "./failures";
import { withWriteRecipients } from "./results";

function showMilestoneWait(wait: MilestoneWaitDetail): string {
  const state = wait.missing
    ? "removed"
    : wait.done_at
      ? "done"
      : wait.issue_closed_at || wait.issue_status === "done"
        ? "issue closed"
        : wait.status?.replaceAll("_", " ");
  const detail = [wait.name, state].filter(Boolean).join(", ");
  return detail ? `${wait.ref} (${detail})` : wait.ref;
}

function showMilestone(row: MilestoneRead): string {
  const tasks = row.tasks.map((key) =>
    row.missing_tasks.includes(key) ? `${key} (left the plan)` : key
  );
  const parts = [
    `${row.id} ${row.name} (order ${row.order})`,
    row.done_at ? `done at ${row.done_at}` : (row.status?.replaceAll("_", " ") ?? "open"),
  ];
  if (!row.done_at && row.status === "blocked" && row.status_note) {
    parts.push(row.status_note.replace(/\s+/g, " "));
  }
  if (tasks.length > 0) parts.push(`tasks ${tasks.join(", ")}`);
  const issues = row.issues ?? [];
  if (issues.length > 0) parts.push(`issues ${issues.join(", ")}`);
  if (row.omitted_issues > 0) parts.push(`${row.omitted_issues} member issues omitted`);
  const waits = row.waits_for;
  if (waits) {
    const details = new Map((waits.milestone_details ?? []).map((wait) => [wait.ref, wait]));
    const milestones = waits.milestones.map((ref) => {
      const wait = details.get(ref);
      return wait ? showMilestoneWait(wait) : ref;
    });
    if (milestones.length > 0) parts.push(`waits for milestones ${milestones.join(", ")}`);
    const omittedMilestones = waits.omitted_milestones ?? 0;
    if (omittedMilestones > 0) {
      parts.push(
        `${omittedMilestones} waiting ${omittedMilestones === 1 ? "milestone" : "milestones"} omitted`
      );
    }
    if (waits.issues.length > 0) parts.push(`waits for issues ${waits.issues.join(", ")}`);
    if (waits.omitted_issues > 0) parts.push(`${waits.omitted_issues} waiting issues omitted`);
    const asks = waits.asks ?? [];
    if (asks.length > 0) parts.push(`waits for asks ${asks.join(", ")}`);
    const omittedAsks = waits.omitted_asks ?? 0;
    if (omittedAsks > 0) parts.push(`${omittedAsks} waiting asks omitted`);
  }
  if (row.expected_at) {
    parts.push(`expected delivery ${row.expected_at}`);
    if (row.expected_first_at && row.expected_first_at !== row.expected_at)
      parts.push(`first estimate ${row.expected_first_at}`);
    const recordedBy = row.expected_set_by?.id;
    const recordedAt = row.expected_set_at;
    if (recordedBy || recordedAt)
      parts.push(
        `estimate set${recordedBy ? ` by ${recordedBy}` : ""}${recordedAt ? ` at ${recordedAt}` : ""}`
      );
  }
  if (row.waits_until) parts.push(`waits until ${row.waits_until}`);
  if (row.due_date !== null) parts.push(`due ${row.due_date}`);
  if (row.due_date !== null && row.due_date_by !== null)
    parts.push(`deadline set by ${row.due_date_by.id} at ${row.due_date_set_at}`);
  return parts.join(" · ");
}

export async function milestoneCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, issue } = context;
  const action = stringArg(args, "action");
  const id = optionalString(args, "id");
  const setFields = ["name", "order", "tasks", "issues", "status", "status_note"].filter(
    (field) => args[field] !== undefined
  );
  const waitForMilestones = optionalStringArray(args, "wait_for_milestones");
  const waitForIssues = optionalStringArray(args, "wait_for_issues");
  const waitForAsks = optionalStringArray(args, "wait_for_asks");
  const clearWaits = args["clear_waits"] === true;
  const hasWaits =
    waitForMilestones !== undefined || waitForIssues !== undefined || waitForAsks !== undefined;
  const expectedAt = optionalString(args, "expected_at");
  const clearExpected = args["clear_expected"] === true;
  const expectedChange = clearExpected ? null : expectedAt;
  const dueDate = optionalString(args, "due_date");
  if ((action === "list") === (id !== undefined)) {
    throw new ToolInputError("dispatch_milestone", [
      action === "list" ? "list takes only --issue" : `${action} needs --id`,
    ]);
  }
  const hasSetFields =
    setFields.length > 0 || hasWaits || clearWaits || expectedChange !== undefined;
  if ((action === "set") !== hasSetFields) {
    throw new ToolInputError("dispatch_milestone", [
      action === "set"
        ? "Give a field to change. Run dispatch milestone --help for the set flags."
        : "Give milestone fields for set only. Run dispatch milestone --help for the set flags.",
    ]);
  }
  if (clearWaits && hasWaits) {
    throw new ToolInputError("dispatch_milestone", [
      "Use --clear-waits on its own or give the waits to keep with --wait-for-milestone, --wait-for-issue or --wait-for-ask.",
    ]);
  }
  if (clearExpected && expectedAt !== undefined) {
    throw new ToolInputError("dispatch_milestone", [
      "Use --expected-at or --clear-expected, one at a time.",
    ]);
  }
  if ((action === "due") !== (dueDate !== undefined)) {
    throw new ToolInputError("dispatch_milestone", [
      action === "due"
        ? "due needs --due-date. Use --due-date '' to clear the deadline."
        : "Give --due-date for due only.",
    ]);
  }
  const key = issue();
  try {
    if (id === undefined) {
      const payload = await client.listMilestones(key);
      return {
        text: payload.milestones.map(showMilestone).join("\n") || "No milestones",
        details: payload,
      };
    }
    if (action === "remove") {
      const payload = await client.removeMilestone(key, id, { actor });
      return withWriteRecipients(
        { text: `Removed ${showMilestone(payload)}`, details: payload },
        payload
      );
    }
    const payload = await client.putMilestone(key, id, {
      actor,
      ...(action === "set"
        ? Object.fromEntries(setFields.map((field) => [field, args[field]]))
        : {}),
      ...(hasWaits || clearWaits
        ? {
            waits_for: {
              milestones: waitForMilestones ?? [],
              issues: waitForIssues ?? [],
              asks: waitForAsks ?? [],
            },
          }
        : {}),
      ...(expectedChange === undefined ? {} : { expected_at: expectedChange }),
      ...(action === "done" || action === "reopen" ? { done: action === "done" } : {}),
      ...(dueDate === undefined ? {} : { due_date: dueDate === "" ? null : dueDate }),
    });
    const verb = action === "set" ? (payload.created ? "Created " : "Updated ") : "";
    const stored = `${verb}${showMilestone(payload)}`;
    const dropped = payload.dropped_tasks ?? [];
    const droppedIssues = payload.dropped_issues ?? [];
    return withWriteRecipients(
      {
        text: [
          stored,
          ...(dropped.length > 0 ? [`dropped: ${dropped.join(", ")}`] : []),
          ...(droppedIssues.length > 0 ? [`dropped issues: ${droppedIssues.join(", ")}`] : []),
        ].join(" · "),
        details: payload,
      },
      payload
    );
  } catch (error) {
    throw refusalWithCode(error);
  }
}
