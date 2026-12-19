import type { DeliveryRankRequest } from "@legion/contracts/dispatch-api";
import { type CommandContext, type DispatchToolResult, stringArg } from "./context";

export async function deliveryRankCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client } = context;
  const project = stringArg(args, "project");
  // The contract checked the route's object shape before this command runs.
  const answer = await client.deliveryRank(project, args["body"] as DeliveryRankRequest);
  return { text: JSON.stringify(answer, null, 2), details: { project, answer } };
}
