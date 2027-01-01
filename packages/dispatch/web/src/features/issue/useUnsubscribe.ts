import type { Subscriber } from "@legion/contracts";
import {
  api,
  unsubscribeArtifactRequest,
  unsubscribeIssueRequest,
  type WriteBounds,
  type WriteRequest,
} from "../../api/client";
import { useCachedAgentText } from "../refs/AgentName";
import {
  type ListedWrite,
  type ListedWriteOptions,
  useListedWrite,
} from "../writes/useListedWrite";
import { unsubscribeWriteName } from "./unsubscribe-words";
import { subscribersOf, unsubscribeWrite } from "./unsubscribe-write";

export interface Subscribed {
  readonly id: string;
  readonly label: string;
  readonly remove: (sessionId: string, bounds: WriteBounds) => Promise<void>;
  readonly request: (sessionId: string) => WriteRequest<void>;
}

export function subscribedIssue(key: string): Subscribed {
  return {
    id: key,
    label: key,
    remove: (sessionId, bounds) => api.unsubscribeIssueSession(key, sessionId, bounds),
    request: (sessionId) => unsubscribeIssueRequest(key, sessionId),
  };
}

export function subscribedDocument(id: string, label: string): Subscribed {
  return {
    id,
    label,
    remove: (sessionId, bounds) => api.unsubscribeArtifactSession(id, sessionId, bounds),
    request: (sessionId) => unsubscribeArtifactRequest(id, sessionId),
  };
}

export function useUnsubscribe(
  list: Subscribed | undefined,
  subscribers: readonly Subscriber[] | undefined,
  holdThrough?: ListedWriteOptions<Subscribed, null, null>["holdThrough"]
): ListedWrite {
  const agentText = useCachedAgentText();
  return useListedWrite<Subscribed>({
    ...unsubscribeWrite,
    holdThrough,
    label: ({ list: { label }, sessionId }) =>
      unsubscribeWriteName(
        agentText.sessionText(
          sessionId,
          subscribers?.find((row) => row.session_id === sessionId)?.title
        ),
        label
      ),
    list,
    readOf: ({ id }) => ["subscribers", id],
    request: ({ list: { request }, sessionId }) => request(sessionId),
    subjectOf: ({ id }) => subscribersOf(id),
    write: ({ list: { remove }, sessionId }, bounds) => remove(sessionId, bounds),
  });
}
