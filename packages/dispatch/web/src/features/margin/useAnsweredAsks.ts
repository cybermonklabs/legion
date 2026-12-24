import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { api } from "../../api/client";
import { issueAsksQuery, issueDocumentAsksQuery, issueOpenAsksQuery } from "../../api/queries";
import type { AskWithTrees } from "../../api/types";
import { useNewIssuePageFreshness } from "../refs/reference-target";
import type { MarginOwner } from "./useMarginItems";

export interface MarginAsksRead {
  readonly issueRead: boolean;
  readonly outline: boolean;
  readonly reached: boolean;
}

const NO_ASKS: AskWithTrees[] = [];

function scopedRead(
  owner: MarginOwner | undefined,
  artifactID: string | undefined,
  outline: boolean
) {
  if (owner === undefined) return undefined;
  if (owner.kind === "document") {
    return {
      queryFn: () => api.listArtifactAsks(owner.artifactId, "all"),
      queryKey: ["artifact", owner.artifactId, "asks"],
    };
  }
  if (outline) return issueAsksQuery(owner.key);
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
  const scoped = scopedRead(owner, artifactID, read.outline);
  const issueKey = owner?.kind === "issue" ? owner.key : undefined;
  const query = useQuery<AskWithTrees[]>({
    enabled: scoped !== undefined && (owner?.kind === "document" || read.issueRead),
    queryFn: scoped?.queryFn ?? (() => Promise.reject(new Error("Asks need a margin owner."))),
    queryKey: scoped?.queryKey ?? ["asks", undefined],
    ...freshness,
  });
  const every = useQuery<AskWithTrees[]>({
    ...issueAsksQuery(issueKey ?? ""),
    enabled: issueKey !== undefined && read.reached && !read.outline,
    ...freshness,
  });
  const scopedAsks = query.data ?? NO_ASKS;
  const everyAsk = every.data;
  const all = useMemo(() => {
    if (everyAsk === undefined || everyAsk === scopedAsks) return scopedAsks;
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
