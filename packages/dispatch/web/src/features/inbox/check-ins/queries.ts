import { type QueryClient, queryOptions } from "@tanstack/react-query";

import { checkInThreadsKey } from "../../../api/check-ins";
import { api } from "../../../api/client";
import { inboxThreadsOf } from "../../../api/inbox-one-read";
import { myInboxCountQuery } from "../../../api/queries";

async function readCheckInThreads(client: QueryClient) {
  const countKey = myInboxCountQuery().queryKey;
  const sentAt = Date.now();
  const read = await api.getMyInbox({ check_ins: true });
  if ((client.getQueryState(countKey)?.dataUpdatedAt ?? 0) <= sentAt) {
    client.setQueryData(countKey, read.answer.counts);
  }
  return inboxThreadsOf(read);
}

export const checkInThreadsQuery = () =>
  queryOptions({
    queryKey: checkInThreadsKey,
    queryFn: ({ client }) => readCheckInThreads(client),
    refetchOnWindowFocus: false,
    meta: { inboxListHalf: true },
  });
