import type { AskWithTrees } from "@legion/contracts";
import { type QueryKey, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo } from "react";
import { api } from "../../api/client";
import { issueAsksQuery, issueDocumentAsksQuery, issueOpenAsksQuery } from "../../api/queries";
import { DispatchQueryClient, useFailedRead } from "../../api/query-client";
import { useNewIssuePageFreshness } from "../refs/reference-target";
import type { MarginOwner } from "./useMarginItems";

export interface MarginAsksRead {
  readonly everyAskAtOnce: boolean;
  readonly issueRead: boolean;
}

export interface PinnedAsksStatus {
  readonly error: Error | undefined;
  readonly pending: boolean;
  readonly retry: (() => void) | undefined;
  readonly retrying: boolean;
}

export interface AnsweredAsksFailure {
  readonly error: Error;
  readonly retry: () => Promise<unknown>;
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
  read: MarginAsksRead,
  pinned: boolean
) {
  const freshness = useNewIssuePageFreshness();
  const client = useQueryClient();
  const scoped = scopedRead(owner, artifactID, read.everyAskAtOnce);
  const issueKey = owner?.kind === "issue" ? owner.key : undefined;
  const pinnedRead =
    issueKey === undefined || read.everyAskAtOnce || !pinned ? undefined : everyAskRead(issueKey);
  const scopedKey = scoped?.queryKey ?? ["asks", undefined];
  const everyKey = pinnedRead?.queryKey ?? ["asks", undefined];
  const query = useQuery<AskWithTrees[]>({
    enabled: scoped !== undefined && (owner?.kind === "document" || read.issueRead),
    queryFn: scoped?.queryFn ?? (() => Promise.resolve(NO_ASKS)),
    queryKey: scopedKey,
    ...freshness,
    notifyOnChangeProps: "all",
  });
  const every = useQuery<AskWithTrees[]>({
    enabled: pinnedRead !== undefined,
    queryFn: pinnedRead?.queryFn ?? (() => Promise.resolve(NO_ASKS)),
    queryKey: everyKey,
    ...freshness,
    notifyOnChangeProps: "all",
  });
  const scopedFailed = useFailedRead(scopedKey);
  const everyFailed = useFailedRead(everyKey);
  const scopedAsks = query.data ?? NO_ASKS;
  const everyAsk = pinnedRead === undefined ? undefined : every.data;
  const readTime = (read: AsksRead | undefined) =>
    client instanceof DispatchQueryClient && read !== undefined
      ? client.askListReadTime(read.queryKey)
      : undefined;
  const answers = (read: AsksRead | undefined) =>
    client instanceof DispatchQueryClient && read !== undefined
      ? client.askListAnswers(read.queryKey)
      : undefined;
  const scopedTime = readTime(scoped);
  const everyTime = readTime(pinnedRead);
  const scopedAt = scopedTime?.startedAt ?? query.dataUpdatedAt;
  const everyAt = everyTime?.startedAt ?? every.dataUpdatedAt;
  const everyStartedLater =
    everyTime !== undefined && scopedTime !== undefined
      ? everyTime.startedOrder > scopedTime.startedOrder
      : everyAt > scopedAt;
  const preferEvery = everyAsk !== undefined && (query.data === undefined || everyStartedLater);
  const preferred = preferEvery ? everyAsk : scopedAsks;
  const alternate = preferEvery ? scopedAsks : everyAsk;
  const preferredAt = preferEvery ? everyAt : scopedAt;
  const alternateAt = preferEvery ? scopedAt : everyAt;
  const preferredTime = preferEvery ? everyTime : scopedTime;
  const alternateTime = preferEvery ? scopedTime : everyTime;
  const alternateLandedAt =
    alternateTime?.landedAt ?? (preferEvery ? query.dataUpdatedAt : every.dataUpdatedAt);
  const overlapping =
    preferredTime !== undefined && alternateTime !== undefined
      ? preferredTime.startedOrder < alternateTime.landedOrder
      : preferredAt <= alternateLandedAt;
  const preferredAnswers = answers(preferEvery ? pinnedRead : scoped);
  const alternateAnswers = answers(preferEvery ? scoped : pinnedRead);
  const { all, fromAlternate, listed, listedReadAt, listedAnswered } = useMemo(() => {
    if (alternate === undefined) {
      return {
        all: preferred,
        fromAlternate: new Set<string>(),
        listed: preferred,
        listedReadAt: () => preferredAt,
        listedAnswered: (id: string) => preferredAnswers?.has(id) === true,
      };
    }
    const byId = new Map(preferred.map((ask) => [ask.id, ask]));
    const fromAlternate = new Set<string>();
    for (const ask of alternate) {
      const current = byId.get(ask.id);
      if (
        current === undefined ||
        (overlapping && current.state === "open" && ask.state === "answered" && ask.answer !== null)
      ) {
        byId.set(ask.id, ask);
        fromAlternate.add(ask.id);
      }
    }
    const all = fromAlternate.size === 0 ? preferred : [...byId.values()];
    return {
      all,
      fromAlternate,
      listed: overlapping ? all : preferred,
      listedReadAt: (id: string) => (fromAlternate.has(id) ? alternateAt : preferredAt),
      listedAnswered: (id: string) =>
        (fromAlternate.has(id) ? alternateAnswers : preferredAnswers)?.has(id) === true,
    };
  }, [
    alternate,
    alternateAnswers,
    alternateAt,
    overlapping,
    preferred,
    preferredAnswers,
    preferredAt,
  ]);
  const preferredKey = preferEvery ? everyKey : scopedKey;
  const alternateKey = preferEvery ? scopedKey : everyKey;
  const allReadKey = (id: string): QueryKey | undefined =>
    fromAlternate.has(id)
      ? alternateKey
      : all.some((ask) => ask.id === id)
        ? preferredKey
        : undefined;
  const asks = useMemo(
    () =>
      owner?.kind === "document"
        ? all
        : all.filter((ask) => ask.anchor?.artifact_id === artifactID),
    [all, artifactID, owner?.kind]
  );

  const pinnedQuery =
    pinnedRead !== undefined
      ? every
      : pinned && issueKey !== undefined && read.everyAskAtOnce
        ? query
        : undefined;
  const pinnedFailed = pinnedRead === undefined ? scopedFailed : everyFailed;
  const pinnedAsksStatus: PinnedAsksStatus | undefined =
    pinnedQuery === undefined
      ? undefined
      : {
          error: pinnedFailed?.error,
          pending: pinnedQuery.isPending,
          retry: pinnedFailed !== undefined ? () => void pinnedQuery.refetch() : undefined,
          retrying: pinnedQuery.fetchStatus !== "idle",
        };

  return {
    all,
    allReadKey,
    asks,
    failure:
      scopedFailed === undefined
        ? undefined
        : { error: scopedFailed.error, retry: () => query.refetch() },
    listed,
    listedAnswered,
    listedReadAt,
    pending: query.isPending,
    pinnedAsksStatus,
  };
}
