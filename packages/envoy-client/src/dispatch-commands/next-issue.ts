import { printsJson } from "./as-of";
import { type CommandContext, type DispatchToolResult, stringArg } from "./context";

export async function nextIssueCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client } = context;
  const project = stringArg(args, "project");
  const issues = await client.listAllIssues({ project, status: "todo" });
  const asks = await client.openAsksForProject(project);
  const waitingOnAsk = new Set<string>();
  for (const ask of asks.asks ?? []) {
    const key = ask.owner.issue?.key;
    if (key !== undefined) waitingOnAsk.add(key);
  }
  const statuses = new Map(issues.map((issue) => [issue.key, issue.status]));
  const candidates: string[] = [];
  for (const issue of issues) {
    if (waitingOnAsk.has(issue.key)) continue;
    let blocked = false;
    for (const blocker of issue.blocked_by ?? []) {
      let status = statuses.get(blocker);
      if (status === undefined) {
        status = (await client.getIssue(blocker)).status;
        statuses.set(blocker, status);
      }
      if (status !== "done") {
        blocked = true;
        break;
      }
    }
    if (!blocked) candidates.push(issue.key);
  }
  if (candidates.length === 0) {
    const notice = `No todo issue in ${project} is free of open asks and unfinished blockers.`;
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
