import type { MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { ToolInputError } from "../tool-input-errors";
import {
  type CommandContext,
  type DispatchToolResult,
  optionalNumber,
  optionalString,
  optionalStringArray,
  stringArg,
} from "./context";
import { refusalWithCode } from "./failures";
import { withWriteRecipients } from "./results";

function showMilestone(row: MilestoneRead): string {
  const tasks = row.tasks.map((key) =>
    row.missing_tasks.includes(key) ? `${key} (left the plan)` : key
  );
  const parts = [
    `${row.id} ${row.name} (order ${row.order})`,
    row.done_at ? `done at ${row.done_at}` : "open",
  ];
  if (tasks.length > 0) parts.push(`tasks ${tasks.join(", ")}`);
  const issues = row.issues ?? [];
  if (issues.length > 0) parts.push(`issues ${issues.join(", ")}`);
  if (row.omitted_issues > 0) parts.push(`${row.omitted_issues} member issues omitted`);
  const waits = row.waits_for;
  if (waits) {
    if (waits.milestones.length > 0)
      parts.push(`waits for milestones ${waits.milestones.join(", ")}`);
    if (waits.issues.length > 0) parts.push(`waits for issues ${waits.issues.join(", ")}`);
    if (waits.omitted_issues > 0) parts.push(`${waits.omitted_issues} waiting issues omitted`);
  }
  if (row.hours_left) {
    parts.push(`${row.hours_left.from}–${row.hours_left.to} hours left`);
    if (row.hours_left_at) parts.push(`estimated at ${row.hours_left_at}`);
  }
  if (row.due_date !== null) parts.push(`due ${row.due_date}`);
  if (row.due_date !== null && row.due_date_by !== null)
    parts.push(`deadline set by ${row.due_date_by.id} at ${row.due_date_set_at}`);
  return parts.join(" · ");
}

export async function milestoneCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, issue } = context;
  const action = stringArg(args, "action");
  const id = optionalString(args, "id");
  const setFields = ["name", "order", "tasks", "issues"].filter(
    (field) => args[field] !== undefined
  );
  const waitForMilestones = optionalStringArray(args, "wait_for_milestones");
  const waitForIssues = optionalStringArray(args, "wait_for_issues");
  const clearWaits = args["clear_waits"] === true;
  const hasWaits = waitForMilestones !== undefined || waitForIssues !== undefined;
  const from = optionalNumber(args, "hours_left_from");
  const to = optionalNumber(args, "hours_left_to");
  const clearHours = args["clear_hours_left"] === true;
  const hasHours = from !== undefined || to !== undefined;
  const dueDate = optionalString(args, "due_date");
  if ((action === "list") === (id !== undefined)) {
    throw new ToolInputError("dispatch_milestone", [
      action === "list" ? "list takes only --issue" : `${action} needs --id`,
    ]);
  }
  const hasSetFields = setFields.length > 0 || hasWaits || clearWaits || hasHours || clearHours;
  if ((action === "set") !== hasSetFields) {
    throw new ToolInputError("dispatch_milestone", [
      action === "set"
        ? "Give a field to change. Run dispatch milestone --help for the set flags."
        : "Give milestone fields for set only. Run dispatch milestone --help for the set flags.",
    ]);
  }
  if (clearWaits && hasWaits) {
    throw new ToolInputError("dispatch_milestone", [
      "Use --clear-waits on its own or give the waits to keep with --wait-for-milestone or --wait-for-issue.",
    ]);
  }
  if (
    (clearHours && hasHours) ||
    (hasHours && (from === undefined || to === undefined || from > to))
  ) {
    throw new ToolInputError("dispatch_milestone", [
      "Give both --hours-left-from and --hours-left-to in ascending order, or use --clear-hours-left.",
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
        ? { waits_for: { milestones: waitForMilestones ?? [], issues: waitForIssues ?? [] } }
        : {}),
      ...(clearHours
        ? { hours_left: null }
        : from !== undefined && to !== undefined
          ? { hours_left: { from, to } }
          : {}),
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
