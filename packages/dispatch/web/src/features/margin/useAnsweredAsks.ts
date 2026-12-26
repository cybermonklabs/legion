import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { api } from "../../api/client";
import { issueAsksQuery, issueDocumentAsksQuery, issueOpenAsksQuery } from "../../api/queries";
import type { AskWithTrees } from "../../api/types";
import { useNewIssuePageFreshness } from "../refs/reference-target";
import type { MarginOwner } from "./useMarginItems";

export interface MarginAsksRead {
  readonly everyAskAtOnce: boolean;
  // A surface that draws the conversation holds every ask with its thread already, and that answer
  // carries each field the document-scoped read carries.
  readonly fromConversation?: boolean;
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
  everyAskAtOnce: boolean,
  fromConversation: boolean
): AsksRead | undefined {
  if (owner === undefined) return undefined;
  if (owner.kind === "document") {
    return {
      queryFn: () => api.listArtifactAsks(owner.artifactId, "all"),
      queryKey: ["artifact", owner.artifactId, "asks"],
    };
  }
  if (fromConversation) {
    return {
      queryFn: () => api.listIssueAskThreads(owner.key, "all"),
      queryKey: ["asks", owner.key, "thread"],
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
  const fromConversation = read.fromConversation === true && owner?.kind === "issue";
  const scoped = scopedRead(owner, artifactID, read.everyAskAtOnce, fromConversation);
  const issueKey = owner?.kind === "issue" ? owner.key : undefined;
  // Reaching for every ask stands wherever the reader reaches: the conversation's read answers the
  // margin's own list, not the issue's asks that no document anchors and no thread names.
  const reachedEvery =
    issueKey === undefined || read.everyAskAtOnce || !read.reached
      ? undefined
      : everyAskRead(issueKey);
  const query = useQuery<AskWithTrees[]>({
    enabled: scoped !== undefined && (owner?.kind === "document" || read.issueRead),
    // A move between an issue's tabs changes which read answers the margin; its cards stay drawn
    // while the next answer arrives. A move to another issue draws none of them: a kept answer of
    // the issue the reader left would read as this issue's.
    placeholderData: (previous: AskWithTrees[] | undefined, previousQuery) =>
      issueKey !== undefined && previousQuery?.queryKey[1] === issueKey ? previous : undefined,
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
