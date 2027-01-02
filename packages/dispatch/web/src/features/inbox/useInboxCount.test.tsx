import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render } from "@testing-library/react";
import { useLayoutEffect, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { useInboxCount } from "./useInboxCount";

let rerender: (() => void) | undefined;

function UnrelatedRead() {
  const [renders, setRenders] = useState(0);
  useLayoutEffect(() => {
    rerender = () => setRenders((count) => count + 1);
  }, []);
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
