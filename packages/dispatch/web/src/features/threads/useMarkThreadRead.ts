import { fault } from "../../lib/listpane-fault";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useCallback, useContext, useMemo, useRef, useState } from "react";

import { threadReadRequest } from "../../api/client";
import { myRepliesKey, myRepliesOwnerQuery } from "../../api/queries";
import type { Ask, MyRepliesResponse, MyReplyRow } from "../../api/types";
import { type EventFreshness, useIsHuman } from "../../hooks/useIsHuman";
import { compareTimestamps } from "../../lib/timestamps";
import { ReferenceReadsHeld } from "../refs/reference-reads-held";
import { type DwellRef, useDwell } from "../shell/useDwell";
import { useSendMarkOnce } from "../writes/useSendMarkOnce";
import { unreadWrites } from "./thread-layout";

export type RepliesOwner = { readonly issue: string } | { readonly artifact: string };

export function askRepliesOwner(
  ask: Pick<Ask, "artifact_id" | "issue_key">
): RepliesOwner | undefined {
  if (ask.issue_key !== null) return { issue: ask.issue_key };
  return ask.artifact_id === null || ask.artifact_id === undefined
    ? undefined
    : { artifact: ask.artifact_id };
}

export function newestAskWrite(
  ask: Pick<Ask, "answer" | "state"> | null,
  replies: readonly { readonly created_at: string }[]
): { readonly at: string; readonly kind: "answer" | "reply" } | undefined {
  const answer = ask?.state === "answered" ? ask.answer : null;
  const reply = replies.at(-1);
  if (
    answer !== null &&
    (reply === undefined || compareTimestamps(answer.at, reply.created_at) > 0)
  ) {
    return { at: answer.at, kind: "answer" };
  }
  return reply === undefined ? undefined : { at: reply.created_at, kind: "reply" };
}

const NO_OWNER: RepliesOwner = { issue: "" };

interface ThreadInSet {
  readonly listed: boolean;
  readonly row: MyReplyRow | undefined;
}

function threadInSet(set: MyRepliesResponse, threadId: string): ThreadInSet {
  const rows = set.rows ?? [];
  const row = rows.find((candidate) => candidate.thread_id === threadId);
  return { listed: set.total > rows.length || row !== undefined, row };
}

export interface MarkThreadReadOptions {
  readonly enabled: boolean;
  readonly owner: RepliesOwner | undefined;
  readonly threadId: string;
  readonly newestShownAt: string | undefined;
  readonly writes?: readonly { readonly id: string; readonly created_at: string }[];
  readonly freshness?: EventFreshness;
}

export interface ThreadRead {
  readonly ref: DwellRef;
  readonly unread: ReadonlySet<string>;
}

export function useMarkThreadRead({
  enabled,
  freshness,
  newestShownAt,
  owner,
  threadId,
  writes,
}: MarkThreadReadOptions): ThreadRead {
  const queryClient = useQueryClient();
  const subscribed = !useContext(ReferenceReadsHeld);
  const human = useIsHuman({ freshness, subscribed });
  const watching = enabled && human && owner !== undefined && newestShownAt !== undefined;
  const unreadSetQuery = { ...myRepliesOwnerQuery(owner ?? NO_OWNER), ...freshness };
  const selectThread = useCallback(
    (set: MyRepliesResponse) => threadInSet(set, threadId),
    [threadId]
  );
  const markWaits = useRef(false);
  const unreadSet = useQuery({
    ...unreadSetQuery,
    enabled: watching,
    notifyOnChangeProps: () => (markWaits.current ? ["data", "dataUpdatedAt"] : ["data"]),
    select: selectThread,
    subscribed,
  });
  const thread = watching ? unreadSet.data : undefined;
  const row = thread?.row;
  const watched = thread?.listed === true;
  const [seen, setSeen] = useState<{ readonly at: string; readonly threadId: string }>();
  markWaits.current = watched && seen?.threadId === threadId;
  const ref = useDwell({
    enabled: watched && !fault("nomark"),
    onDwell: () => {
      if (newestShownAt !== undefined) setSeen({ at: newestShownAt, threadId });
    },
    resetKey: `${threadId} ${newestShownAt ?? ""}`,
  });
  useSendMarkOnce({
    mark:
      seen === undefined || seen.threadId !== threadId
        ? undefined
        : { key: `${threadId} ${seen.at}`, value: seen.at },
    onSuccess: () => void queryClient.invalidateQueries({ queryKey: myRepliesKey }),
    request: (readThrough: string) => threadReadRequest(threadId, readThrough),
    shouldSend: watched,
    target: `read:thread:${threadId}`,
    wake: unreadSet.dataUpdatedAt,
  });
  const unread = useMemo(() => unreadWrites(row, writes), [row, writes]);
  return { ref, unread };
}
