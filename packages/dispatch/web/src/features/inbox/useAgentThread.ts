import type { MyReplyAgentRow } from "@legion/contracts";
import { DISPATCH_TIMING_GET_ROUTES } from "@legion/contracts/dispatch-api-limits";
import { type QueryKey, useQuery } from "@tanstack/react-query";
import { useRef } from "react";

import { api } from "../../api/client";
import { agentCommentsQuery } from "../../api/queries";
import { useFailedRead } from "../../api/query-client";
import type { AgentCommentRow } from "../../api/read-shapes";
import { commentQuery } from "../refs/reference-target";
import { type FirstRead, firstRead, firstReadOfItem } from "./first-read";
import { useInboxOpenRead, useInboxOpenResult } from "./inbox-open-timing";

interface AgentThread {
  readonly gone: boolean;
  readonly opening: FirstRead | undefined;
  readonly read: AgentCommentRow | undefined;
  readonly reads: readonly QueryKey[];
}

export function useAgentThread({ session, thread_id: id }: MyReplyAgentRow): AgentThread {
  const list = agentCommentsQuery(session.id);
  const listTiming = useInboxOpenRead(list.queryKey, DISPATCH_TIMING_GET_ROUTES.live);
  const conversations = useQuery({
    ...list,
    queryFn: () => listTiming.read((press) => api.listAgentComments(session.id, press)),
  });
  const listed = conversations.data?.find((row) => row.id === id);
  const listOpening = firstReadOfItem(conversations, listed !== undefined);
  const lacked = conversations.data !== undefined && listed === undefined;
  const readsOwn = lacked && listOpening === undefined;

  const ownKey = commentQuery(id).queryKey;
  const ownTiming = useInboxOpenRead(
    readsOwn ? ownKey : list.queryKey,
    readsOwn ? DISPATCH_TIMING_GET_ROUTES.comment : DISPATCH_TIMING_GET_ROUTES.live
  );
  const own = useQuery({
    enabled: readsOwn,
    queryFn: ({ signal }) => ownTiming.read((press) => api.getComment(id, press, signal)),
    queryKey: ownKey,
  });
  const failed = useFailedRead(ownKey);
  const refusal = lacked && failed?.gone === true ? failed : undefined;
  const alone = lacked && refusal === undefined ? own.data : undefined;

  const answered: AgentCommentRow | undefined =
    alone === undefined ? listed : { ...alone.comment, replies: alone.replies, unread: false };
  const drawn = useRef<AgentCommentRow | undefined>(undefined);
  if (refusal !== undefined) drawn.current = undefined;
  else if (answered !== undefined) drawn.current = answered;
  const read = answered ?? (drawn.current?.id === id ? drawn.current : undefined);

  const listedAnswer =
    listed !== undefined && conversations.isSuccess ? conversations.data : undefined;
  useInboxOpenResult(listTiming.open, alone ?? listedAnswer, id);
  const listGone = useFailedRead(list.queryKey)?.gone === true;
  const ownOpening =
    refusal === undefined
      ? firstRead(own)
      : {
          error: refusal.error,
          failed: true,
          retry: () => own.refetch(),
          retrying: own.isFetching,
        };
  return {
    gone: listGone || refusal !== undefined,
    opening: read === undefined ? (listOpening ?? ownOpening) : undefined,
    read,
    reads: [list.queryKey, ownKey],
  };
}
