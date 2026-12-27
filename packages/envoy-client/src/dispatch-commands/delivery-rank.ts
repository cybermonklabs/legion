import type { DeliveryRankOrderRequest, DeliveryRankRequest } from "@legion/contracts";
import { type DispatchToolResult, defined, optionalString, type SessionContext } from "./context";

export async function deliveryRankCommand(context: SessionContext): Promise<DispatchToolResult> {
  const { args } = context;
  const { body } = args;
  const project = optionalString(args, "project");
  const client = context.newClient();
  const answer =
    project === undefined
      ? await client.deliveryRankAcross(body as DeliveryRankOrderRequest)
      : await client.deliveryRank(project, body as DeliveryRankRequest);
  return {
    text: JSON.stringify(answer, null, 2),
    details: { ...defined("project", project), answer },
  };
}
