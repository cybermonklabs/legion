import type { MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { ToolInputError } from "../tool-input-errors";
import { type CommandContext, type DispatchToolResult, optionalString, stringArg } from "./context";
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
  if (row.due_date !== null) parts.push(`due ${row.due_date}`);
  if (row.due_date !== null && row.due_date_by !== null)
    parts.push(`deadline set by ${row.due_date_by.id} at ${row.due_date_set_at}`);
  return parts.join(" · ");
}

export async function milestoneCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, issue } = context;
  const action = stringArg(args, "action");
  const id = optionalString(args, "id");
  const setFields = ["name", "order", "tasks"].filter((field) => args[field] !== undefined);
  const dueDate = optionalString(args, "due_date");
  if ((action === "list") === (id !== undefined)) {
    throw new ToolInputError("dispatch_milestone", [
      action === "list" ? "list takes only --issue" : `${action} needs --id`,
    ]);
  }
  const hasSetFields = setFields.length > 0;
  if ((action === "set") !== hasSetFields) {
    throw new ToolInputError("dispatch_milestone", [
      action === "set"
        ? "Give at least one of --name, --order, --task or --clear-tasks."
        : "Give --name, --order, --task or --clear-tasks for set only.",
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
      ...(action === "done" || action === "reopen" ? { done: action === "done" } : {}),
      ...(dueDate === undefined ? {} : { due_date: dueDate === "" ? null : dueDate }),
    });
    const verb = action === "set" ? (payload.created ? "Created " : "Updated ") : "";
    const stored = `${verb}${showMilestone(payload)}`;
    const dropped = payload.dropped_tasks ?? [];
    return withWriteRecipients(
      {
        text: dropped.length > 0 ? `${stored} · dropped: ${dropped.join(", ")}` : stored,
        details: payload,
      },
      payload
    );
  } catch (error) {
    throw refusalWithCode(error);
  }
}
