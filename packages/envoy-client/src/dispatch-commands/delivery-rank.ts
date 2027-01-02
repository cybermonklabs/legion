import {
  type DeliveryRankOrderRequest,
  type DeliveryRankRequest,
  ISSUE_KEY_PATTERN,
} from "@legion/contracts";
import { DispatchServiceError } from "../dispatch-http";
import { type DispatchToolResult, defined, optionalString, type SessionContext } from "./context";

function checkKeys({ issues }: DeliveryRankOrderRequest): void {
  const refused = (reason: string) => new DispatchServiceError("INVALID_BODY", 400, reason);
  const seen = new Set<string>();
  for (const key of issues) {
    if (!ISSUE_KEY_PATTERN.test(key)) {
      throw refused(`${JSON.stringify(key)} is not an issue key`);
    }
    if (seen.has(key)) throw refused("an issue key occurs more than once in issues");
    seen.add(key);
  }
}

/**
 * Prints the delivery rank. Without a project it checks the keys itself: the list that ranks them
 * leaves out a text that is no key and takes a key that is named twice as one.
 */
export async function deliveryRankCommand(context: SessionContext): Promise<DispatchToolResult> {
  const { args } = context;
  const { body } = args;
  const project = optionalString(args, "project");
  if (project === undefined) checkKeys(body as DeliveryRankOrderRequest);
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
