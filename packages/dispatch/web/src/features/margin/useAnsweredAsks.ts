import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { api } from "../../api/client";
import { useErrorReplaces } from "../../api/page-error";
import { issueAsksQuery, issueDocumentAsksQuery, issueOpenAsksQuery } from "../../api/queries";
import type { AskWithTrees } from "../../api/types";
import { useNewIssuePageFreshness } from "../refs/reference-target";
import type { MarginOwner } from "./useMarginItems";

export interface MarginAsksRead {
  readonly everyAskAtOnce: boolean;
  readonly issueRead: boolean;
  readonly ownerRefused?: boolean;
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
  const queryReplaced = useErrorReplaces(scoped?.queryKey ?? ["asks", undefined])(query);
  const everyReplaced = useErrorReplaces(reachedEvery?.queryKey ?? ["asks", undefined])(every);
  const scopedAsks =
    read.ownerRefused === true || queryReplaced ? NO_ASKS : (query.data ?? NO_ASKS);
  const everyAsk =
    reachedEvery === undefined || read.ownerRefused === true || everyReplaced
      ? undefined
      : every.data;
  const all = useMemo(() => {
    if (everyAsk === undefined) return scopedAsks;
    const listed = new Set(scopedAsks.map((ask) => ask.id));
    const beyond = everyAsk.filter((ask) => !listed.has(ask.id));
    return beyond.length === 0 ? scopedAsks : [...scopedAsks, ...beyond];
  }, [everyAsk, scopedAsks]);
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
    pending: query.isPending,
    updatedAt: query.dataUpdatedAt,
  };
}
