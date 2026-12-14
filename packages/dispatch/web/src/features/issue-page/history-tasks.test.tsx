import { expect, test } from "bun:test";
import { focusManager, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import { type ReactNode, useRef } from "react";

import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { userOnFakeClock } from "../../__tests__/user";
import { createApiClient, type ReadAdmission } from "../../api/client";
import { handoffsQuery, issueStepsQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { openPageLoadScope, watchReadGestures } from "../../api/read-purpose";
import { HistoryTasks } from "./history-tasks";
import { ANSWER_LINES } from "./page-words";

function Tasks(): ReactNode {
  const heading = useRef<HTMLHeadingElement>(null);
  const runs = useQuery({ ...issueStepsQuery("CORE-1"), enabled: false });
  const handoffs = useQuery(handoffsQuery("CORE-1"));
  return (
    <>
      <h2 ref={heading}>History</h2>
      <HistoryTasks
        handoffId={undefined}
        handoffs={handoffs}
        heading={heading}
        issueKey="CORE-1"
        runs={runs}
      />
    </>
  );
}

test("a failed handoffs read keeps a free Retry through a focus refetch waiting for the budget, and the press promotes that fetch", async () => {
  await onFakeClock(async () => {
    const sent: (string | null)[] = [];
    let waited = 0;
    const answer = Promise.withResolvers<Response>();
    const admission: ReadAdmission = {
      admit: ({ signal }) => {
        waited += 1;
        const { promise, reject } = Promise.withResolvers<never>();
        signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
        return promise;
      },
    };
    const client = new DispatchQueryClient({
      api: createApiClient(
        async (_path, init) => {
          sent.push(new Headers(init?.headers).get("Dispatch-Web-Read"));
          return sent.length === 1
            ? Response.json({ code: "DATABASE_BUSY", error: "busy" }, { status: 503 })
            : answer.promise;
        },
        undefined,
        undefined,
        "initial",
        admission
      ),
      defaultOptions: { queries: { retry: false } },
    });
    client.setQueryData(issueStepsQuery("CORE-1").queryKey, { issue: "CORE-1", tasks: [] });
    openPageLoadScope(client);
    const stopGestures = watchReadGestures(client, window);
    const view = render(
      <QueryClientProvider client={client}>
        <Tasks />
      </QueryClientProvider>
    );
    try {
      await tick(0);
      expect(screen.getByRole("alert")).toHaveTextContent(ANSWER_LINES.handoffs_unreadable);
      await tick(1_000);
      act(() => {
        focusManager.setFocused(false);
        focusManager.setFocused(true);
      });
      await tick(0);
      const query = client
        .getQueryCache()
        .find({ exact: true, queryKey: handoffsQuery("CORE-1").queryKey });
      const out = query?.promise;
      expect({ sent, waited }).toEqual({ sent: ["initial"], waited: 1 });
      expect(screen.getByRole("alert")).toHaveTextContent(ANSWER_LINES.handoffs_unreadable);
      const retry = screen.getByRole("button", { name: "Retry" });
      expect(retry).not.toHaveAttribute("aria-disabled");
      expect(retry).not.toHaveAttribute("aria-busy");
      await userOnFakeClock().click(retry);
      await tick(0);
      expect(query?.promise).toBe(out);
      expect({ sent, waited }).toEqual({ sent: ["initial", "interactive"], waited: 1 });
      expect(retry).toHaveAttribute("aria-busy", "true");
      await act(async () => answer.resolve(Response.json([])));
      await tick(0);
      expect(screen.queryByRole("alert")).toBeNull();
    } finally {
      answer.resolve(Response.json([]));
      view.unmount();
      stopGestures();
      client.clear();
      focusManager.setFocused(undefined);
    }
  });
});

test("a failed refresh over held handoffs adds no standing-failure line", async () => {
  await onFakeClock(async () => {
    const client = new DispatchQueryClient({
      api: createApiClient(async () =>
        Response.json({ code: "DATABASE_BUSY", error: "busy" }, { status: 503 })
      ),
      defaultOptions: { queries: { retry: false } },
    });
    client.setQueryData(issueStepsQuery("CORE-1").queryKey, { issue: "CORE-1", tasks: [] });
    client.setQueryData(handoffsQuery("CORE-1").queryKey, []);
    const view = render(
      <QueryClientProvider client={client}>
        <Tasks />
      </QueryClientProvider>
    );
    try {
      await act(() => client.refetchQueries({ type: "all" }));
      await tick(0);
      expect(client.getQueryState(handoffsQuery("CORE-1").queryKey)?.status).toBe("error");
      expect(screen.queryByRole("alert")).toBeNull();
      expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
    } finally {
      view.unmount();
      client.clear();
    }
  });
});
