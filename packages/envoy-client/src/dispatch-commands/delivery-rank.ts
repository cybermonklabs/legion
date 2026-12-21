import type { DeliveryRankOrderRequest, DeliveryRankRequest } from "@legion/contracts/dispatch-api";
import { type DispatchToolResult, defined, optionalString, type SessionContext } from "./context";

/** Reads delivery rank from Dispatch without resolving git or tmux origin. */
export async function deliveryRankCommand(context: SessionContext): Promise<DispatchToolResult> {
  const { args } = context;
  const { body } = args;
  const project = optionalString(args, "project");
  const client = context.newClient();
  // The contract checked the route's object shape before this command runs.
  const answer =
    project === undefined
      ? await client.deliveryRankAcross(body as DeliveryRankOrderRequest)
      : await client.deliveryRank(project, body as DeliveryRankRequest);
  return {
    text: JSON.stringify(answer, null, 2),
    details: { ...defined("project", project), answer },
  };
}
