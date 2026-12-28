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
  const readTime = (key: readonly unknown[] | undefined, updatedAt: number) => {
    const read =
      client instanceof DispatchQueryClient && key !== undefined
        ? client.askListReadTime(key)
        : undefined;
    return read ?? { startedAt: updatedAt, landedAt: updatedAt };
  };
  const { startedAt: scopedAt, landedAt: scopedLandedAt } = readTime(
    scoped?.queryKey,
    query.dataUpdatedAt
  );
  const { startedAt: everyAt, landedAt: everyLandedAt } = readTime(
    reachedEvery?.queryKey,
    every.dataUpdatedAt
  );
  const preferEvery = everyAsk !== undefined && (query.data === undefined || everyAt > scopedAt);
  const preferred = preferEvery ? everyAsk : scopedAsks;
  const alternate = preferEvery ? scopedAsks : everyAsk;
  const preferredAt = preferEvery ? everyAt : scopedAt;
  const alternateAt = preferEvery ? scopedAt : everyAt;
  const alternateLandedAt = preferEvery ? scopedLandedAt : everyLandedAt;
  const overlapping = preferredAt <= alternateLandedAt;
  const { all, listed, listedReadAt } = useMemo(() => {
    if (alternate === undefined) {
      return { all: preferred, listed: preferred, listedReadAt: () => preferredAt };
    }
    const preferredIds = new Set(preferred.map((ask) => ask.id));
    const beyond = alternate.filter((ask) => !preferredIds.has(ask.id));
    const all = beyond.length === 0 ? preferred : [...preferred, ...beyond];
    return {
      all,
      listed: overlapping ? all : preferred,
      listedReadAt: (id: string) => (preferredIds.has(id) ? preferredAt : alternateAt),
    };
  }, [alternate, alternateAt, overlapping, preferred, preferredAt]);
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
    listedReadAt,
    pending: query.isPending,
  };
}
