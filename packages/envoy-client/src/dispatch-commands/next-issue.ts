import { printsJson } from "./as-of";
import { type CommandContext, type DispatchToolResult, stringArg } from "./context";

export async function nextIssueCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client } = context;
  const project = stringArg(args, "project");
  const issues = await client.projectIssues(project, "todo");
  const asks = await client.openAsksForProject(project);
  const waitingOnAsk = new Set<string>();
  for (const ask of asks.asks ?? []) {
    const key = ask.owner.issue?.key;
    if (key !== undefined) waitingOnAsk.add(key);
  }
  const candidates = issues
    .filter((issue) => issue.eligible && !waitingOnAsk.has(issue.key))
    .map((issue) => issue.key);
  if (candidates.length === 0) {
    const notice = `No todo issue in ${project} is ready. An issue is ready when it has no open ask and each issue it needs is done.`;
    return printsJson(args)
      ? {
          text: JSON.stringify({ order: [] }, null, 2),
          details: { project, order: [] },
          warnings: [notice],
        }
      : { text: notice, details: { project, order: [] } };
  }
  const answer = await client.deliveryRankAcross({ issues: candidates });
  return {
    text: printsJson(args)
      ? JSON.stringify(answer, null, 2)
      : "unread" in answer
        ? `${answer.unread.code}: ${answer.unread.reason}`
        : answer.order.map((entry) => entry.issue).join("\n"),
    details: { project, answer },
    refused: "unread" in answer,
  };
}
