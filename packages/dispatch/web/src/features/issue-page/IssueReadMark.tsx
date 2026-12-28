import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";

import { api, issueStateRequest } from "../../api/client";
import { issueAsksQuery, userStateQuery } from "../../api/queries";
import type { UserState } from "../../api/types";
import { stateForIssue } from "../issue/pins";
import { useDwell } from "../shell/useDwell";
import { useSendMarkOnce } from "../writes/useSendMarkOnce";
import { issueCommentsQuery, issueMessagesQuery } from "./useIssueTree";

export function IssueReadMark({ issueKey }: { issueKey: string }): ReactNode {
  const queryClient = useQueryClient();
  const state = useQuery(userStateQuery());
  const lastReadSeq = stateForIssue(state.data, issueKey).last_read_seq;
  const head = useQuery({
    queryFn: () => api.getIssueEvents(issueKey, { limit: 1, order: "desc" }),
    queryKey: ["events", issueKey, "head"],
  });
  const headSeq = head.data?.[0]?.seq ?? 0;
  const asks = useQuery({ ...issueAsksQuery(issueKey), refetchOnMount: false });
  const comments = useQuery({ ...issueCommentsQuery(issueKey), refetchOnMount: false });
  const messages = useQuery({ ...issueMessagesQuery(issueKey), refetchOnMount: false });
  const outlineHeld =
    asks.data !== undefined && comments.data !== undefined && messages.data !== undefined;
  const [readThrough, setReadThrough] = useState<{
    readonly issueKey: string;
    readonly seq: number;
  }>();
  const read = readThrough?.issueKey === issueKey ? readThrough : undefined;
  const register = useDwell({
    enabled: headSeq > 0 && outlineHeld,
    onDwell: () => setReadThrough({ issueKey, seq: headSeq }),
    resetKey: `${issueKey} ${headSeq}`,
    shouldDwell: () => headSeq > Math.max(lastReadSeq, read?.seq ?? 0),
  });
  useSendMarkOnce({
    mark: read === undefined ? undefined : { key: `${read.issueKey} ${read.seq}`, value: read },
    onSuccess: (next, mark) =>
      queryClient.setQueryData<UserState>(userStateQuery().queryKey, (current) => ({
        ...current,
        [mark.issueKey]: next,
      })),
    request: (mark: { issueKey: string; seq: number }) =>
      issueStateRequest(mark.issueKey, { last_read_seq: mark.seq }),
    shouldSend: read !== undefined && read.seq > lastReadSeq,
    target: `read:issue:${issueKey}`,
    wake: lastReadSeq,
  });
  return <div aria-hidden="true" className="h-px" data-outline-end="" ref={register} />;
}
