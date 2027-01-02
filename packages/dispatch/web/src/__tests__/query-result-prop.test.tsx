import { expect, test } from "bun:test";
import {
  QueryClient,
  QueryClientProvider,
  type UseQueryResult,
  useQuery,
} from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";

test("a component handed a query's result is drawn again only for what it reads of it, as in the built page", async () => {
  const queryKey = ["rows"];
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(queryKey, "first");
  let refused = false;
  let draws = 0;

  function Rows({ read }: { read: UseQueryResult<string> }): ReactNode {
    draws += 1;
    return <p>{read.data}</p>;
  }
  function Page(): ReactNode {
    const read = useQuery({
      queryFn: async () => {
        if (refused) throw new Error("the read is down");
        return "second";
      },
      queryKey,
      staleTime: Number.POSITIVE_INFINITY,
    });
    return <Rows read={read} />;
  }

  render(
    <QueryClientProvider client={client}>
      <Page />
    </QueryClientProvider>
  );
  await act(() => client.invalidateQueries({ queryKey }));
  expect(screen.getByText("second")).toBeDefined();
  const drawn = draws;

  refused = true;
  await act(() => client.invalidateQueries({ queryKey }));
  expect(client.getQueryState(queryKey)?.status).toBe("error");
  expect(draws).toBe(drawn);
});
