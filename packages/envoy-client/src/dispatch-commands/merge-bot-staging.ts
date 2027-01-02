import type { MergeBotStagingV2 } from "@legion/contracts/dispatch-api-internal";
import type { CommandContext, DispatchToolResult } from "./context";
import { optionalBoolean, stringArg } from "./context";
import { refusalWithCode } from "./failures";

function stagingText(repo: string, day: string, stagings: readonly MergeBotStagingV2[]): string {
  const lines = [`Merge bot staging: ${repo} on ${day}`];
  if (stagings.length === 0) lines.push("No staging started on this day.");
  for (const staging of stagings) {
    lines.push(`staging ${staging.id}: ${staging.verdict || "in flight"}`);
    lines.push(`  commit: ${staging.sha.slice(0, 12) || "not built"}`);
    lines.push(
      `  members: ${staging.members.map((member) => `#${member.number}@${member.head.slice(0, 12)}`).join(", ") || "none"}`
    );
    for (const push of staging.pushes) {
      lines.push(
        `  ${push.n} ${push.reason} ${push.sent_at === null ? "intended" : "sent"}${push.run_url === "" ? "" : ` ${push.run_url}`}`
      );
    }
    for (const cancel of staging.cancels) lines.push(`  cancel ${cancel.work}: ${cancel.count}`);
    for (const left of staging.left) {
      lines.push(
        `  left #${left.number} ${left.reason}${left.test === "" ? "" : `; ${left.test}`}${left.comment === "" ? "" : `; ${left.comment}`}`
      );
    }
  }
  return lines.join("\n");
}

export async function mergeBotStagingCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client } = context;
  const repo = stringArg(args, "repo");
  const day = stringArg(args, "day");
  let stagings: MergeBotStagingV2[];
  try {
    stagings = await client.mergeBotStaging(repo, day);
  } catch (error) {
    throw refusalWithCode(error);
  }
  return {
    text:
      optionalBoolean(args, "json") === true
        ? JSON.stringify({ stagings }, null, 2)
        : stagingText(repo, day, stagings),
    details: { repo, day, stagings: stagings.length },
  };
}
