import type {
  MergeBotGroupV2,
  MergeBotLeftOutV2,
  MergeBotRankV2,
  MergeBotShadowRunV2,
  MergeBotShadowV2,
} from "@legion/contracts/dispatch-api-v2";
import type { CommandContext, DispatchToolResult } from "./context";
import { optionalBoolean, stringArg } from "./context";
import { refusalWithCode } from "./failures";

/** A member's rank as the report prints it: its issue, resolved priority and board rank where the
 *  caller sees the issue, that it holds an issue the caller does not see, no issue, or the rank
 *  Dispatch could not read. */
function rankText(rank: MergeBotRankV2): string {
  if (!rank.known)
    return rank.unread === "" ? "rank unknown" : `rank unknown: ${rank.unread} not read`;
  if (!rank.has_issue) return "no issue";
  if (rank.issue_key === "") return "an issue you do not see";
  const priority = rank.resolved_priority === null ? "no priority" : `P${rank.resolved_priority}`;
  return `${rank.issue_key}, ${priority}, board rank ${rank.board_rank}`;
}

/** A left-out pull request by its reason's code, with the lower pull request it waits for or the
 *  fact not read where the code has one. The check a check_not_passed names is no part of the line:
 *  the report shows codes, never free text. */
function leftOutText(left: MergeBotLeftOutV2): string {
  if (left.reason === "waits_for_layer" && left.behind !== 0)
    return `#${left.number} ${left.reason} #${left.behind}`;
  if (left.reason === "fact_not_read" && left.fact !== "")
    return `#${left.number} ${left.reason} ${left.fact}`;
  return `#${left.number} ${left.reason}`;
}

function groupLines(group: MergeBotGroupV2): string[] {
  const members =
    group.members.length === 0
      ? "no member"
      : group.members.map((member) => `#${member.number} (${rankText(member.rank)})`).join(", ");
  const lines = [
    `- group ${group.id} at ${group.pass_at} on ${group.base_sha.slice(0, 12)}, ${group.mode}: N=${group.size}, ` +
      `p=${group.failure_rate} over ${group.sample} heads; ${members}`,
  ];
  if (group.left_out.length > 0)
    lines.push(`  left out: ${group.left_out.map(leftOutText).join(", ")}`);
  return lines;
}

function runLines(run: MergeBotShadowRunV2): string[] {
  const state = run.conclusion ?? run.status;
  const lines = [
    `- run ${run.id} at ${run.created_at}, ${state}, merge group ${run.head_sha.slice(0, 12)}: ${run.url}`,
  ];
  if (run.members === null) {
    lines.push("  members unknown: no queue read holds its merge group");
  } else {
    const members = run.members.map((member) => {
      const outcome = member.outcome === null ? "not ended" : member.outcome.kind;
      return `#${member.number} (${outcome})`;
    });
    lines.push(`  members, read at ${run.members_read_at}: ${members.join(", ") || "none"}`);
  }
  lines.push(
    run.bot_group === null
      ? "  beside no group of the bot's"
      : `  beside the bot's group ${run.bot_group}`
  );
  if (run.cause !== null) {
    lines.push(
      !run.cause.known
        ? "  cause unknown: no outcome names this run"
        : run.cause.named.length === 0
          ? "  cause: names no member of the group"
          : `  cause: ${run.cause.named.map((named) => `#${named.number} ${named.test}`).join(", ")}`
    );
  }
  return lines;
}

function shadowText(repo: string, day: string, report: MergeBotShadowV2): string {
  const lines = [`Merge bot print-only day of ${repo} on ${day} (UTC).`, ""];
  lines.push(`Groups the bot recorded: ${report.groups.length}`);
  for (const group of report.groups) lines.push(...groupLines(group));
  lines.push("", `GitHub's merge-group runs: ${report.runs.length}`);
  for (const run of report.runs) lines.push(...runLines(run));
  lines.push("", `CI runs the bot started: ${report.bot_runs.length}`);
  for (const run of report.bot_runs)
    lines.push(`- run ${run.id} on ${run.head_branch} at ${run.created_at}: ${run.url}`);
  lines.push("");
  if (report.failures.length === 0) {
    lines.push("The day stands as a print-only day.");
  } else {
    lines.push("The day fails as a print-only day:");
    for (const failure of report.failures) lines.push(`- ${failure.kind}: ${failure.detail}`);
  }
  return lines.join("\n");
}

/** `dispatch merge-bot-shadow`: the merge bot's print-only day of a repository beside GitHub's
 *  merge-group runs of it (`GET /api/v2/merge-bot/shadow`). */
export async function mergeBotShadowCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client } = context;
  const repo = stringArg(args, "repo");
  const day = stringArg(args, "day");
  let report: MergeBotShadowV2;
  try {
    report = await client.mergeBotShadow(repo, day);
  } catch (error) {
    throw refusalWithCode(error);
  }
  return {
    text:
      optionalBoolean(args, "json") === true
        ? JSON.stringify(report, null, 2)
        : shadowText(repo, day, report),
    details: {
      repo,
      day,
      groups: report.groups.length,
      runs: report.runs.length,
      failures: report.failures.map((failure) => failure.kind),
    },
  };
}
