import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import { issueStateRequest } from "../../api/client";
import { userStateQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type { Marks } from "../../api/types";
import { type DwellRef, useDwell } from "../shell/useDwell";
import { useSendMarkOnce } from "../writes/useSendMarkOnce";

/** How far a dwell read an issue: through its event `seq`. */
interface ReadThrough {
  readonly issueKey: string;
  readonly seq: number;
}

/**
 * The issue's read mark (`last_read_seq`), as the two places that write it make it - main's
 * Conversation tab and the end of the issue page's outline: the element the answered ref is put on
 * read for a second (`useDwell`, watching while `enabled`, afresh at each `resetKey`) reads the
 * issue through `headSeq`, and that mark is sent once while it is ahead of the stored
 * `lastReadSeq` (`useSendMarkOnce`), a quiet write ordered on the issue's marks that a reload
 * keeps. The mark names its issue, so an answer that lands after the reader moved on is put where
 * it belongs, and it goes over any read of the marks still out, which was asked before it and
 * would put back the issue's unread mark (`replaceQueryData`).
 */
export function useIssueReadMark({
  enabled,
  headSeq,
  issueKey,
  lastReadSeq,
  resetKey,
}: {
  enabled: boolean;
  headSeq: number;
  issueKey: string;
  lastReadSeq: number;
  resetKey: string;
}): DwellRef {
  const queryClient = useQueryClient();
  const [readThrough, setReadThrough] = useState<ReadThrough>();
  const read = readThrough?.issueKey === issueKey ? readThrough : undefined;
  const register = useDwell({
    enabled,
    onDwell: () => setReadThrough({ issueKey, seq: headSeq }),
    resetKey,
    shouldDwell: () => headSeq > Math.max(lastReadSeq, read?.seq ?? 0),
  });
  useSendMarkOnce({
    mark: read === undefined ? undefined : { key: `${read.issueKey} ${read.seq}`, value: read },
    onSuccess: (next, mark) =>
      replaceQueryData<Marks>(queryClient, userStateQuery().queryKey, (current) => ({
        ...current,
        [mark.issueKey]: next,
      })),
    request: (mark: ReadThrough) => issueStateRequest(mark.issueKey, { last_read_seq: mark.seq }),
    shouldSend: read !== undefined && read.seq > lastReadSeq,
    target: `read:issue:${issueKey}`,
    wake: lastReadSeq,
  });
  return register;
}
