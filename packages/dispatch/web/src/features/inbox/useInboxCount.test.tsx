import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render } from "@testing-library/react";
import { useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { useInboxCount } from "./useInboxCount";

let rerender: (() => void) | undefined;

/** A read no Inbox rule reads, with an inline option, so each of its renders hands TanStack
 *  options that are not equal to the last and sends `observerOptionsUpdated` for it. It holds the
 *  state that draws it again, so its renders draw nothing else. */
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

// Whether the Inbox's list is drawn is read from four reads alone (`useInboxListDrawn`), so a
// render of any other read - and a read with an inline option sends `observerOptionsUpdated` on
// each one, across the whole app - looks none of them up again.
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
  // The mount's own effects subscribe the number's reads, which sends events of theirs; those
  // settle first, and only the unrelated read's renders are counted.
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
