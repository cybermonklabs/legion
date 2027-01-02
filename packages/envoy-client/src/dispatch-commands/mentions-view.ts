import { READ_MENTIONS_PAGE_LIMIT } from "@legion/contracts";
import type { PageOfReferenceRowV2 } from "@legion/contracts/dispatch-api-v2";
import { type DispatchClient, refusedForGood, signInNotAccepted } from "../dispatch-http";
import { messageFor } from "../errors";
import type { DispatchToolResult } from "./context";
import type { EdgeDirection } from "./render-graph";
import { mentionsCommand, outgoingLine, referenceLinkLine } from "./render-issue";

function mentionsPageText(
  page: PageOfReferenceRowV2,
  issueKey: string,
  direction: EdgeDirection
): string {
  const section = direction === "in" ? "Referenced by" : "References";
  const items = page.items ?? [];
  if (items.length === 0) {
    return `${section}, mentions after ${page.offset} of ${page.total}, newest first:\n- none`;
  }
  const next = page.offset + items.length;
  return [
    `${section}, mentions ${page.offset + 1} to ${next} of ${page.total}, newest first:`,
    ...items.map((row) => (direction === "in" ? referenceLinkLine(row, "to") : outgoingLine(row))),
    ...(next < page.total ? [`- the rest: ${mentionsCommand(issueKey, direction, next)}`] : []),
  ].join("\n");
}

export async function mentionsViewRead(
  client: DispatchClient,
  issueKey: string,
  direction: EdgeDirection,
  offset: number
): Promise<DispatchToolResult> {
  const details = { issue: issueKey };
  try {
    const page = await client.getIssueMentions(issueKey, {
      relation: `mentions_${direction}`,
      limit: READ_MENTIONS_PAGE_LIMIT,
      offset,
    });
    return { text: mentionsPageText(page, issueKey, direction), details };
  } catch (error) {
    if (refusedForGood(error) || signInNotAccepted(error)) throw error;
    return {
      text: `- mentions: not read (unavailable: ${messageFor(error)}). Try again: ${mentionsCommand(issueKey, direction, offset)}`,
      refused: true,
      details,
    };
  }
}
