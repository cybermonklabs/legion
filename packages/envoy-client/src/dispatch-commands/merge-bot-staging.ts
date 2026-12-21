import type { MergeBotStagingsV2 } from "@legion/contracts/generated/dispatch-api-v2";
import type { CommandContext, DispatchToolResult } from "./context";
import { optionalBoolean, stringArg } from "./context";
import { refusalWithCode } from "./failures";

function stagingText(repo: string, day: string, report: MergeBotStagingsV2): string {
  const lines = [`Merge bot staging: ${repo} on ${day}`];
  if (report.stagings.length === 0) lines.push("No staging started on this day.");
  for (const staging of report.stagings) {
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

/** Read a staging day through its authenticated, read-only v2 report route. */
export async function mergeBotStagingCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client } = context;
  const repo = stringArg(args, "repo");
  const day = stringArg(args, "day");
  let report: MergeBotStagingsV2;
  try {
    report = await client.mergeBotStaging(repo, day);
  } catch (error) {
    throw refusalWithCode(error);
  }
  return {
    text:
      optionalBoolean(args, "json") === true
        ? JSON.stringify(report, null, 2)
        : stagingText(repo, day, report),
    details: { repo, day, stagings: report.stagings.length },
  };
}
