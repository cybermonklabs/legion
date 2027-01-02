import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { api, issueStateRequest } from "../../api/client";
import { userStateQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type { UserState } from "../../api/types";
import { stateForIssue, withIssueState } from "../issue/pins";
import { type DwellRef, useDwell } from "../shell/useDwell";
import { useSendMarkOnce } from "../writes/useSendMarkOnce";

export function useIssueReadMark(issueKey: string, ready: boolean): DwellRef {
  const queryClient = useQueryClient();
  const state = useQuery(userStateQuery());
  const lastReadSeq = stateForIssue(state.data, issueKey).last_read_seq;
  const head = useQuery({
    queryFn: () => api.getIssueEvents(issueKey, { limit: 1, order: "desc" }),
    queryKey: ["events", issueKey, "head"],
  });
  const headSeq = head.data?.[0]?.seq ?? 0;
  const [readThrough, setReadThrough] = useState<{
    readonly issueKey: string;
    readonly seq: number;
  }>();
  const read = readThrough?.issueKey === issueKey ? readThrough : undefined;
  const register = useDwell({
    enabled: headSeq > 0 && ready,
    onDwell: () => setReadThrough({ issueKey, seq: headSeq }),
    resetKey: `${issueKey} ${headSeq}`,
    shouldDwell: () => headSeq > Math.max(lastReadSeq, read?.seq ?? 0),
  });
  useSendMarkOnce({
    mark: read === undefined ? undefined : { key: `${read.issueKey} ${read.seq}`, value: read },
    onSuccess: (_updated, mark) =>
      replaceQueryData<UserState>(queryClient, userStateQuery().queryKey, (current) =>
        withIssueState(current, mark.issueKey, { last_read_seq: mark.seq })
      ),
    request: (mark: { issueKey: string; seq: number }) =>
      issueStateRequest(mark.issueKey, { last_read_seq: mark.seq }),
    shouldSend: read !== undefined && read.seq > lastReadSeq,
    target: `read:issue:${issueKey}`,
    wake: lastReadSeq,
  });
  return register;
}
