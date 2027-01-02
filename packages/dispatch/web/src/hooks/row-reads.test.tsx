import { expect, test } from "bun:test";
import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";

import { noAnswer } from "../__tests__/kept-page";
import { usePageRead } from "../api/page-error";
import { DispatchQueryClient } from "../api/query-client";
import { KeptPanel } from "../components/KeptPanel";
import { RefreshFailed } from "../components/RefreshFailed";
import { PartRefreshFailed, RowReadsProvider, useShownRowReads } from "./row-reads";

const queryKey = ["part"];

function Part(): ReactNode {
  const read = usePageRead(
    queryKey,
    useQuery({
      queryFn: () => Promise.reject(noAnswer()),
      queryKey,
      staleTime: Number.POSITIVE_INFINITY,
    })
  );
  return <PartRefreshFailed reads={[read]} what="this part" />;
}

function Page({ shown }: { readonly shown: boolean }): ReactNode {
  return (
    <>
      <RefreshFailed reads={useShownRowReads()} what="this page" />
      <KeptPanel shown={shown}>
        <Part />
      </KeptPanel>
    </>
  );
}

test("a part's old answer is said once: in the page's line while the part's panel is shown, and in a line of its own where no page collects reads", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(queryKey, "loaded");
  const drawn = (page: ReactNode) => (
    <QueryClientProvider client={client}>{page}</QueryClientProvider>
  );
  const collected = (shown: boolean) =>
    drawn(
      <RowReadsProvider>
        <Page shown={shown} />
      </RowReadsProvider>
    );
  const lines = () => screen.queryAllByText(/^Could not refresh /).map((line) => line.textContent);
  const view = render(collected(true));
  try {
    await act(() => client.refetchQueries({ queryKey }));
    expect(lines()).toEqual(["Could not refresh this page. Showing what was last loaded."]);

    view.rerender(collected(false));
    expect(lines()).toEqual([]);

    view.rerender(drawn(<Part />));
    expect(lines()).toEqual(["Could not refresh this part. Showing what was last loaded."]);
  } finally {
    view.unmount();
    client.clear();
  }
});
