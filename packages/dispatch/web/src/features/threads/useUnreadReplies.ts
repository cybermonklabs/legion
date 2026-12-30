import { type QueryClient, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo, useState } from "react";

import { threadMarkQuery, whoAmIQuery } from "../../api/queries";
import type { Actor } from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import { isViewer } from "../refs/actor";
import { useDwell } from "../shell/useDwell";
import type { ThreadRead } from "./useMarkThreadRead";

interface Reply {
  readonly author: Actor;
  readonly created_at: string;
  readonly id: string;
}

const NOTHING_UNREAD: ReadonlySet<string> = new Set();

const readOnThisPage = new WeakMap<QueryClient, Map<string, string>>();

function readTimesOf(client: QueryClient): Map<string, string> {
  let times = readOnThisPage.get(client);
  if (times === undefined) {
    times = new Map();
    readOnThisPage.set(client, times);
  }
  return times;
}

function later(one: string, other: string | undefined): string {
  return other !== undefined && compareTimestamps(other, one) > 0 ? other : one;
}

export function useUnreadReplies({
  enabled,
  replies,
  threadId,
}: {
  enabled: boolean;
  replies: readonly Reply[] | undefined;
  threadId: string;
}): ThreadRead {
  const readTimes = readTimesOf(useQueryClient());
  const viewer = useQuery(whoAmIQuery()).data?.login;
  const waiting = useMemo(() => {
    if (!enabled || viewer === undefined || replies === undefined) return [];
    const mine = replies.map((reply) => isViewer(reply.author, viewer)).lastIndexOf(true);
    return replies.slice(mine + 1);
  }, [enabled, replies, viewer]);
  const newestAt = waiting.at(-1)?.created_at;
  const mark = useQuery({ ...threadMarkQuery(threadId), enabled: newestAt !== undefined }).data
    ?.read_through;
  const readHere = readTimes.get(threadId);
  const [, setReadHere] = useState(readHere);
  const unread = useMemo(() => {
    if (mark === undefined) return NOTHING_UNREAD;
    const through = later(mark, readHere);
    return new Set(
      waiting
        .filter((reply) => compareTimestamps(reply.created_at, through) > 0)
        .map((reply) => reply.id)
    );
  }, [mark, readHere, waiting]);
  const ref = useDwell({
    enabled: unread.size > 0,
    onDwell: () => {
      if (newestAt === undefined) return;
      readTimes.set(threadId, newestAt);
      setReadHere(newestAt);
    },
    resetKey: `${threadId} ${newestAt ?? ""}`,
  });
  return { ref, unread };
}
