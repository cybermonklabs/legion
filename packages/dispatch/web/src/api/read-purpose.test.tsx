import { expect, test } from "bun:test";
import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { Link, MemoryRouter, Route, Routes } from "react-router-dom";

import { createApiClient } from "./client";
import { DispatchQueryClient } from "./query-client";
import { readerOf, useNavigationReadScope } from "./read-purpose";

// The rows of what each read is for that need no page drawn are `query-client.test.ts`'s and
// `query-refresh.test.ts`'s. This one draws one, in a file of its own: a React page drawn in a
// file changes how Bun's held clock then runs the promises a timer releases, and
// `query-client.test.ts`'s rows that count a retry's start to the millisecond on that clock read
// one more after it (measured on Bun 1.4.4 with that file's `--seed=2309068813`). `test:web` runs
// each file in a global of its own (`--parallel` implies `--isolate`).

/** Lets every promise chain the reads started run to its end. */
async function settle(): Promise<void> {
  for (let index = 0; index < 20; index += 1) {
    await Promise.resolve();
  }
}

// A navigation - the router's location changing (`useNavigationReadScope`, which the app renders
// inside its router) - opens an interactive scope in the commit that draws the new address, before
// that commit's mounts read: the page the reader goes to reads `interactive`, where the page drawn
// at first, with no scope open, read `background`. No press is watched here (`watchReadGestures`),
// so the link's click opens nothing of its own.
test("a navigation's mounts read interactive", async () => {
  const named: string[] = [];
  const queryClient = new DispatchQueryClient({
    api: createApiClient(async (_path, init) => {
      named.push(new Headers(init?.headers).get("Dispatch-Web-Read") ?? "none");
      return Response.json({ event_head: "0", kind: "user", login: "alice" });
    }),
    defaultOptions: { queries: { retry: false } },
  });
  function Read({ name }: { name: string }): ReactNode {
    const { data } = useQuery({
      queryFn: (context) => readerOf(context).whoAmI(),
      queryKey: ["read", name],
    });
    return <p>{data === undefined ? `${name} reading` : `${name} read`}</p>;
  }
  function NavigationReadScope(): null {
    useNavigationReadScope();
    return null;
  }
  const view = render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>
        <NavigationReadScope />
        <Routes>
          <Route
            element={
              <>
                <Link to="/thread">Open the thread</Link>
                <Read name="list" />
              </>
            }
            path="/"
          />
          <Route element={<Read name="thread" />} path="/thread" />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>
  );
  try {
    // Each read answers in microtasks, inside `act`, which draws its answer: no polling wait.
    await act(settle);
    expect(screen.getByText("list read")).toBeInTheDocument();
    await userEvent.setup().click(screen.getByText("Open the thread"));
    await act(settle);
    expect(screen.getByText("thread read")).toBeInTheDocument();
    expect(named).toEqual(["background", "interactive"]);
  } finally {
    view.unmount();
    queryClient.clear();
  }
});
