import type { LensRead } from "@legion/contracts/dispatch-api-v2";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import { useFailedRead } from "../../api/query-client";
import { conversationTreeKey } from "./conversation-tree-key";
import type { ConversationNode } from "./conversation-wire";
import {
  type GraphPages,
  type GraphPlace,
  graphNodesOf,
  placesLeft,
  readGraph,
  readGraphPage,
} from "./graph-pages";
import { treeRetry, useConversationTree } from "./useConversationTree";

export interface IssueGraphRead {
  readonly absent: boolean;
  readonly conversation: readonly ConversationNode[];
  readonly error: Error | null;
  readonly loading: boolean;
  readonly nodes: readonly ConversationNode[];
  readonly issueLenses?: readonly LensRead[] | undefined;
  readonly opening: string | null;
  readonly places: ReadonlyMap<string, GraphPlace>;
  readonly refreshError: Error | undefined;
  readonly retrying: boolean;
  open(place: string): Promise<ReadonlySet<string> | undefined>;
  retry(): void;
}

const NO_NODES: readonly ConversationNode[] = [];
const NO_PLACES: ReadonlyMap<string, GraphPlace> = new Map();

export function useIssueGraph(
  issueKey: string,
  target: string | null,
  visible: boolean
): IssueGraphRead {
  const client = useQueryClient();
  const conversation = useConversationTree(issueKey, visible);
  const { nodes: placed, retry: retryConversation } = conversation;
  const sought =
    conversation.first === undefined || placed.some((node) => node.id === target) ? null : target;
  const queryKey = useMemo(() => [...conversationTreeKey(issueKey), "graph"], [issueKey]);
  const presses = useRef<string[]>(undefined);
  const goesOn = useRef(false);
  const [opening, setOpening] = useState<string | null>(null);
  const read = useQuery({
    enabled: visible,
    queryFn: ({ signal }) => {
      const held = client.getQueryData<GraphPages>(queryKey);
      presses.current ??= [...(held?.pageParams ?? [])];
      const kept = goesOn.current ? held : undefined;
      goesOn.current = false;
      return readGraph({
        issueKey,
        kept,
        presses: presses.current,
        read: readGraphPage(issueKey, signal),
        target: sought,
      });
    },
    queryKey,
    retry: treeRetry,
  });
  const { data, refetch } = read;
  const failed = useFailedRead(queryKey)?.error;
  const nodes = useMemo(
    () => (data === undefined ? NO_NODES : graphNodesOf(issueKey, data.pages)),
    [data, issueKey]
  );
  const places = useMemo(
    () => (data === undefined ? NO_PLACES : placesLeft(issueKey, data.pages, placed)),
    [data, issueKey, placed]
  );
  const goOn = useCallback(() => {
    const state = client.getQueryState(queryKey);
    goesOn.current = state?.fetchStatus !== "fetching" && state?.isInvalidated !== true;
    return refetch();
  }, [client, queryKey, refetch]);
  const open = useCallback(
    async (place: string) => {
      const pagesOf = (held: GraphPages | undefined) =>
        held?.pages.filter((page) => page.place === place) ?? [];
      const before = pagesOf(data).length;
      presses.current = [...(presses.current ?? data?.pageParams ?? []), place];
      setOpening(place);
      const now = await goOn();
      setOpening(null);
      if (now.error !== null) {
        presses.current = undefined;
        return undefined;
      }
      const brought = pagesOf(now.data).slice(before);
      return new Set(brought.flatMap((page) => page.read.nodes.map((node) => node.id)));
    },
    [data, goOn]
  );
  const absent = sought !== null && data?.absent === sought;
  const wanted =
    visible &&
    sought !== null &&
    data !== undefined &&
    !absent &&
    !nodes.some((node) => node.id === sought);
  const fetching = read.isFetching;
  useEffect(() => {
    if (wanted && !fetching && failed === undefined) void goOn();
  }, [failed, fetching, goOn, wanted]);
  const retry = useCallback(() => {
    void refetch();
    retryConversation();
  }, [refetch, retryConversation]);
  const unread = read.error ?? (fetching ? (failed ?? null) : null);
  return {
    absent,
    conversation: placed,
    error:
      (data === undefined ? unread : null) ??
      (conversation.first === undefined ? conversation.error : null),
    issueLenses: conversation.issueLenses,
    loading: read.isPending || conversation.loading || (wanted && failed === undefined),
    nodes,
    open,
    opening,
    places,
    refreshError: (data === undefined ? undefined : failed) ?? conversation.refreshError,
    retry,
    retrying: fetching || conversation.retrying,
  };
}
