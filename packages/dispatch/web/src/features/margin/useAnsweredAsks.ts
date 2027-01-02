import type { AskWithTrees } from "@legion/contracts";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo } from "react";
import { api } from "../../api/client";
import { usePageRead } from "../../api/page-error";
import { issueAsksQuery, issueDocumentAsksQuery, issueOpenAsksQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { useNewIssuePageFreshness } from "../refs/reference-target";
import type { MarginOwner } from "./useMarginItems";

export interface MarginAsksRead {
  readonly everyAskAtOnce: boolean;
  readonly issueRead: boolean;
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
  const query = useQuery<AskWithTrees[]>({
    enabled: scoped !== undefined && (owner?.kind === "document" || read.issueRead),
    queryFn: scoped?.queryFn ?? (() => Promise.resolve(NO_ASKS)),
    queryKey: scoped?.queryKey ?? ["asks", undefined],
    ...freshness,
    notifyOnChangeProps: "all",
  });
  const every = useQuery<AskWithTrees[]>({
    enabled: pinnedRead !== undefined,
    queryFn: pinnedRead?.queryFn ?? (() => Promise.resolve(NO_ASKS)),
    queryKey: pinnedRead?.queryKey ?? ["asks", undefined],
    ...freshness,
    notifyOnChangeProps: "all",
  });
  const scopedState = usePageRead(scoped?.queryKey ?? ["asks", undefined], query);
  const everyState = usePageRead(pinnedRead?.queryKey ?? ["asks", undefined], every);
  const scopedData = scopedState.replaced ? undefined : query.data;
  const scopedAsks = scopedData ?? NO_ASKS;
  const everyAsk = pinnedRead === undefined || everyState.replaced ? undefined : every.data;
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
  const preferEvery = everyAsk !== undefined && (scopedData === undefined || everyStartedLater);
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
  const [hidden, hiddenState] = preferEvery ? [query, scopedState] : [every, everyState];
  const refused = overlapping && hiddenState.replaced ? hidden.data : undefined;
  const { all, listed, listedReadAt, listedAnswered } = useMemo(() => {
    const answeredInRefused = new Set(
      refused?.flatMap((ask) => (ask.state === "answered" && ask.answer !== null ? [ask.id] : []))
    );
    const unanswered = (asks: readonly AskWithTrees[]) =>
      asks.filter(({ id }) => !answeredInRefused.has(id));
    if (alternate === undefined) {
      return {
        all: preferred,
        listed: unanswered(preferred),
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
      listed: unanswered(overlapping ? all : preferred),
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
    refused,
  ]);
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
    listed,
    listedAnswered,
    listedReadAt,
    pending: query.isPending,
    pinned:
      pinnedRead !== undefined
        ? everyState
        : pinned && issueKey !== undefined
          ? scopedState
          : undefined,
    reads: pinnedRead === undefined ? [scopedState] : [scopedState, everyState],
  };
}
