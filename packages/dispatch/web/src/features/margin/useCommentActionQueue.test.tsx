import { afterEach, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, cleanup, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";

import { realClock, tick } from "../../__tests__/fake-clock";
import { noAnswer } from "../../__tests__/kept-page";
import { api, REQUEST_DEADLINE_MS } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import type { Comment } from "../../api/types";
import { useCommentActionQueue } from "./useCommentActionQueue";

const KEY = ["comments", "CORE-1"];

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  cleanup();
  realClock();
});

test("a second Resolve is sent once the first has waited as long as a request may take for a read with no answer", async () => {
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(KEY, []);
  const resolve = spyOn(api, "resolveComment").mockResolvedValue({} as Comment);
  const hook = renderHook(
    () => {
      useQuery({ queryFn: () => Promise.reject(noAnswer()), queryKey: KEY });
      return useCommentActionQueue({
        issue: "CORE-1",
        onSuccess: () => client.invalidateQueries({ queryKey: KEY }),
      });
    },
    {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    }
  );
  const sent = () => resolve.mock.calls.map(([id]) => id);
  try {
    await act(async () => hook.result.current.mutateItem({ id: "first", kind: "resolve" }));
    await tick(1_000, 100);
    await act(async () => hook.result.current.mutateItem({ id: "second", kind: "resolve" }));
    await tick(1_000, 100);
    expect(sent()).toEqual(["first"]);
    await tick(REQUEST_DEADLINE_MS, 1_000);
    expect(sent()).toEqual(["first", "second"]);
  } finally {
    hook.unmount();
    client.clear();
    resolve.mockRestore();
  }
});
