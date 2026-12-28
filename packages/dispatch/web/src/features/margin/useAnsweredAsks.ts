import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo } from "react";

import { api } from "../../api/client";
import { issueAsksQuery, issueDocumentAsksQuery, issueOpenAsksQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type { AskWithTrees } from "../../api/types";
import { useNewIssuePageFreshness } from "../refs/reference-target";
import type { MarginOwner } from "./useMarginItems";

export interface MarginAsksRead {
  readonly everyAskAtOnce: boolean;
  readonly issueRead: boolean;
  readonly reached: boolean;
}

interface AsksRead {
  readonly queryKey: readonly unknown[];
  readonly queryFn: () => Promise<AskWithTrees[]>;
}

const NO_ASKS: AskWithTrees[] = [];

function everyAskRead(key: string): AsksRead {
  return { queryKey: issueAsksQuery(key).queryKey, queryFn: () => api.listIssueAsks(key, "all") };
}

function scopedRead(
  owner: MarginOwner | undefined,
  artifactID: string | undefined,
  everyAskAtOnce: boolean
): AsksRead | undefined {
  if (owner === undefined) return undefined;
  if (owner.kind === "document") {
    return {
      queryFn: () => api.listArtifactAsks(owner.artifactId, "all"),
      queryKey: ["artifact", owner.artifactId, "asks"],
    };
  }
  if (everyAskAtOnce) return everyAskRead(owner.key);
  return artifactID === undefined
    ? issueOpenAsksQuery(owner.key)
    : issueDocumentAsksQuery(owner.key, artifactID);
}

export function useAnsweredAsks(
  owner: MarginOwner | undefined,
  artifactID: string | undefined,
  read: MarginAsksRead
) {
  const freshness = useNewIssuePageFreshness();
  const client = useQueryClient();
  const scoped = scopedRead(owner, artifactID, read.everyAskAtOnce);
  const issueKey = owner?.kind === "issue" ? owner.key : undefined;
  const reachedEvery =
    issueKey === undefined || read.everyAskAtOnce || !read.reached
      ? undefined
      : everyAskRead(issueKey);
  const query = useQuery<AskWithTrees[]>({
    enabled: scoped !== undefined && (owner?.kind === "document" || read.issueRead),
    queryFn: scoped?.queryFn ?? (() => Promise.resolve(NO_ASKS)),
    queryKey: scoped?.queryKey ?? ["asks", undefined],
    ...freshness,
  });
  const every = useQuery<AskWithTrees[]>({
    enabled: reachedEvery !== undefined,
    queryFn: reachedEvery?.queryFn ?? (() => Promise.resolve(NO_ASKS)),
    queryKey: reachedEvery?.queryKey ?? ["asks", undefined],
    ...freshness,
  });
  const scopedAsks = query.data ?? NO_ASKS;
  const everyAsk = reachedEvery === undefined ? undefined : every.data;
  const readAt = (key: readonly unknown[] | undefined, updatedAt: number) =>
    client instanceof DispatchQueryClient && key !== undefined
      ? (client.issueAskDataReadAt(key) ?? updatedAt)
      : updatedAt;
  const scopedAt = readAt(scoped?.queryKey, query.dataUpdatedAt);
  const everyAt = readAt(reachedEvery?.queryKey, every.dataUpdatedAt);
  const preferEvery = everyAsk !== undefined && (query.data === undefined || everyAt > scopedAt);
  const listed = preferEvery ? everyAsk : scopedAsks;
  const older = preferEvery ? scopedAsks : everyAsk;
  const all = useMemo(() => {
    if (older === undefined) return listed;
    const ids = new Set(listed.map((ask) => ask.id));
    const beyond = older.filter((ask) => !ids.has(ask.id));
    return beyond.length === 0 ? listed : [...listed, ...beyond];
  }, [listed, older]);
  const asks = useMemo(
    () =>
      owner?.kind === "document"
        ? all
        : all.filter((ask) => ask.anchor?.artifact_id === artifactID),
    [all, artifactID, owner?.kind]
  );

  return {
    all,
    asks,
    error: query.isError ? query : every.isError ? every : undefined,
    listed,
    listedAt: preferEvery ? everyAt : scopedAt,
    pending: query.isPending,
  };
}
