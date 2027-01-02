import { type QueryClient, useQuery } from "@tanstack/react-query";

import { userStateQuery } from "../../api/queries";
import { writePin } from "../issue/pin-write";
import { conversationItemId, isPinnedConversation, stateForIssue } from "../issue/pins";

interface PinnedNode {
  readonly id: string;
  readonly kind: string;
}

function nodePinId({ id, kind }: PinnedNode): string | undefined {
  return kind === "ask" || kind === "comment" ? conversationItemId(kind, id) : undefined;
}

export function useNodePinned(issueKey: string): (node: PinnedNode) => boolean | undefined {
  const marks = stateForIssue(useQuery(userStateQuery()).data, issueKey).dismissed ?? [];
  return (node) => {
    const pinId = nodePinId(node);
    return pinId === undefined ? undefined : isPinnedConversation(marks, pinId);
  };
}

export function toggleNodePin(client: QueryClient, issueKey: string, node: PinnedNode): void {
  const pinId = nodePinId(node);
  if (pinId === undefined) return;
  writePin(client, issueKey, (now) => ({
    id: pinId,
    op: isPinnedConversation(now, pinId) ? "unpin" : "pin",
  }));
}
