import { afterEach, beforeEach, expect, jest, test } from "bun:test";
import { onlineManager, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, cleanup, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";

import { realClock, tick } from "../../__tests__/fake-clock";
import { noAnswer } from "../../__tests__/kept-page";
import { seeded } from "../../__tests__/seeded";
import { ApiError, REQUEST_DEADLINE_MS } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import { useKeyedWrite } from "./useKeyedWrite";

const KEY = ["things"];

type Request = ReturnType<typeof Promise.withResolvers<string>>;

const STEPS = [
  "its read answers",
  "its read gets no answer",
  "its read is refused",
  "another write cancels its read and rolls back",
  "a live event reads again",
  "the network goes",
  "the network comes back",
  "8 s pass",
  "its query is removed",
] as const;

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  onlineManager.setOnline(true);
  cleanup();
  realClock();
});

async function wrongAfter(seed: number): Promise<string | undefined> {
  const { pick } = seeded(seed);
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(KEY, "before");
  const out: Request[] = [];
  const queryFn = () => {
    const request = Promise.withResolvers<string>();
    out.push(request);
    return request.promise;
  };
  const hook = renderHook(
    () => {
      useQuery({ queryFn, queryKey: KEY });
      return useKeyedWrite({
        inline: true,
        label: () => "A thing",
        method: "POST",
        onSuccess: () => client.invalidateQueries({ queryKey: KEY }),
        write: async () => "done",
      });
    },
    {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    }
  );
  const settle = async (end: (request: Request) => void) => {
    const request = out.pop();
    if (request === undefined || client.getQueryState(KEY)?.fetchStatus !== "fetching")
      return false;
    await act(async () => end(request));
    return true;
  };
  await act(async () => hook.result.current.mutate());
  await tick(20, 20);
  const landedAt = Date.now();
  const taken: string[] = [];
  let answered = false;
  const wrong = (): string | undefined => {
    const waited = Date.now() - landedAt;
    const busy = !answered && waited < REQUEST_DEADLINE_MS - 1_000;
    const settled = answered || waited > REQUEST_DEADLINE_MS;
    const { isPending } = hook.result.current;
    if ((busy && !isPending) || (settled && isPending)) {
      return `seed ${seed}: ${taken.join(", ")}: ${isPending ? "still busy" : "no longer busy"} after ${waited} ms`;
    }
    return undefined;
  };
  try {
    for (let count = 0; count < 8; count += 1) {
      const step = pick(STEPS);
      if (step === "its read answers") {
        if (!(await settle((request) => request.resolve("after")))) continue;
        answered = true;
      } else if (step === "its read gets no answer") {
        if (!(await settle((request) => request.reject(noAnswer())))) continue;
      } else if (step === "its read is refused") {
        if (!(await settle((request) => request.reject(new ApiError(403, { error: "no" }))))) {
          continue;
        }
        answered = true;
      } else if (step === "another write cancels its read and rolls back") {
        await act(async () => {
          await client.cancelQueries({ queryKey: KEY });
          client.setQueryData(KEY, "rolled back");
        });
      } else if (step === "a live event reads again") {
        await act(async () => refreshQueries(client, [{ queryKey: KEY }]));
      } else if (step === "the network goes" || step === "the network comes back") {
        await act(async () => onlineManager.setOnline(step === "the network comes back"));
      } else if (step === "8 s pass") {
        await tick(8_000, 1_000);
      } else {
        await act(async () => client.removeQueries({ queryKey: KEY }));
        taken.push(step);
        break;
      }
      taken.push(step);
      await tick(20, 20);
      const found = wrong();
      if (found !== undefined) return found;
    }
    await tick(REQUEST_DEADLINE_MS, 5_000);
    return hook.result.current.isPending
      ? `seed ${seed}: ${taken.join(", ")}: still busy ${REQUEST_DEADLINE_MS} ms later`
      : undefined;
  } finally {
    hook.unmount();
    client.clear();
    onlineManager.setOnline(true);
  }
}

test("a write is busy until its read answers, and at most as long as a request, in any order of events", async () => {
  const wrong: string[] = [];
  for (let seed = 1; seed <= 100; seed += 1) {
    const found = await wrongAfter(seed);
    if (found !== undefined) wrong.push(found);
  }
  expect(wrong).toEqual([]);
});

test("a write that Dispatch refused says so at once, though an earlier read of what it reads again is paused", async () => {
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: 1, retryDelay: 1_000, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(KEY, "before");
  const hook = renderHook(
    () => {
      useQuery({ queryFn: () => Promise.reject(noAnswer()), queryKey: KEY });
      return useKeyedWrite({
        inline: true,
        label: () => "A thing",
        method: "POST",
        onSettled: () => client.invalidateQueries({ queryKey: KEY }),
        write: () => Promise.reject(new ApiError(403, { error: "no" })),
      });
    },
    {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    }
  );
  try {
    await act(async () => void client.invalidateQueries({ queryKey: KEY }));
    await act(async () => onlineManager.setOnline(false));
    await tick(1_500, 100);
    expect(client.getQueryState(KEY)?.fetchStatus).toBe("paused");
    await act(async () => hook.result.current.mutate());
    await tick(100, 20);
    expect(hook.result.current.isPending).toBe(false);
    expect(hook.result.current.error).toMatchObject({ status: 403 });
  } finally {
    hook.unmount();
    client.clear();
  }
});
