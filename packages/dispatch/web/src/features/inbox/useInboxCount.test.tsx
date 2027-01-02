import { expect, spyOn, test } from "bun:test";
import type { MeInboxCounts } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render } from "@testing-library/react";
import { useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { ApiError } from "../../api/client";
import { credentialPendingQuery } from "../../api/credential-pending";
import { myInboxCountQuery, whoAmIQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { useInboxCount } from "./useInboxCount";

let rerender: (() => void) | undefined;

function UnrelatedRead() {
  const [renders, setRenders] = useState(0);
  rerender = () => setRenders((count) => count + 1);
  useQuery({
    queryFn: async () => renders,
    queryKey: ["unrelated"],
    select: (data: number) => data,
  });
  return null;
}

function NumberReader() {
  useInboxCount();
  return null;
}

test("a render of a read the Inbox number does not read looks up none of the Inbox's reads", async () => {
  const client = new QueryClient({
    defaultOptions: { queries: { enabled: false, retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={["/projects"]}>
        <NumberReader />
        <UnrelatedRead />
      </MemoryRouter>
    </QueryClientProvider>
  );
  await act(async () => {});
  const find = spyOn(client.getQueryCache(), "find");
  try {
    for (let index = 0; index < 20; index++) {
      await act(async () => rerender?.());
    }
    expect(find.mock.calls.map(([filters]) => filters.queryKey)).toEqual([]);
  } finally {
    find.mockRestore();
  }
});

test("the number stays when a later read of it gets no answer or is refused, until an answer brings a new one", async () => {
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { enabled: false, retry: false } },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(credentialPendingQuery().queryKey, null);
  const { queryKey } = myInboxCountQuery();
  const counts = (needs_you: number) => async (): Promise<MeInboxCounts> => ({
    asks_waiting: needs_you,
    by_type: null,
    needs_you,
    threads_unread: 0,
  });
  const answer = async (read: () => Promise<MeInboxCounts>) => {
    await act(async () => {
      await client.fetchQuery({ queryFn: read, queryKey, staleTime: 0 }).catch(() => undefined);
    });
  };
  await answer(counts(3));
  function Drawn() {
    return <output>{useInboxCount() ?? "none"}</output>;
  }
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={["/projects"]}>
        <Drawn />
      </MemoryRouter>
    </QueryClientProvider>
  );
  expect(view.getByRole("status")).toHaveTextContent("3");
  await answer(() => Promise.reject(new ApiError(503, { error: "down" })));
  expect(view.getByRole("status")).toHaveTextContent("3");
  await answer(() => Promise.reject(new ApiError(403, { error: "no" })));
  expect(view.getByRole("status")).toHaveTextContent("3");
  await answer(counts(2));
  expect(view.getByRole("status")).toHaveTextContent("2");
});
