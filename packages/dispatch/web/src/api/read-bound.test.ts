import { expect, jest, test } from "bun:test";
import {
  onlineManager,
  QueryClient,
  QueryClientProvider,
  QueryObserver,
  useQuery,
} from "@tanstack/react-query";
import { act, render, renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { onFakeClock, realClock, settle, tick } from "../__tests__/fake-clock";
import { userOnFakeClock } from "../__tests__/user";
import { holdHandOff, pressOfWrite } from "../components/focus-place";
import { heldPress } from "../components/held-press";
import { emulateChromiumFocusFixup } from "../features/issue-page/chromium-focus-fixup";
import { ApiError, REQUEST_DEADLINE_MS } from "./client";
import { DispatchQueryClient, waitingForPausedReads } from "./query-client";
import { readWithinBound, useListReadBound, useReadBound } from "./read-bound";

function watch<T>(answer: Promise<T>): () => T | "waiting" {
  let value: T | "waiting" = "waiting";
  void answer.then((settled) => {
    value = settled;
  });
  return () => value;
}

test("a read that settles before the bound ends the wait at once with no reason", async () => {
  await onFakeClock(async () => {
    const read = Promise.withResolvers<void>();
    const answer = watch(readWithinBound(read.promise));
    await settle();
    expect(answer()).toBe("waiting");

    read.resolve();
    await settle();
    expect(answer()).toBeUndefined();
  });
});

test("a read that fails ends the wait at once with no reason", async () => {
  await onFakeClock(async () => {
    const read = Promise.withResolvers<void>();
    const answer = watch(readWithinBound(read.promise));
    read.reject(new Error("refused"));
    await settle();
    expect(answer()).toBeUndefined();
  });
});

async function onOfflineIssues(
  body: (queryClient: DispatchQueryClient) => Promise<void>
): Promise<void> {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.mount();
  const observer = new QueryObserver(queryClient, {
    queryFn: () => Promise.resolve("listed"),
    queryKey: ["issues"],
  });
  const unsubscribe = observer.subscribe(() => {});
  try {
    await onFakeClock(async () => {
      await settle();
      onlineManager.setOnline(false);
      await body(queryClient);
    });
  } finally {
    unsubscribe();
    queryClient.clear();
    queryClient.unmount();
    onlineManager.setOnline(true);
  }
}

async function pauseIssuesRead(queryClient: DispatchQueryClient): Promise<void> {
  void queryClient.invalidateQueries({ queryKey: ["issues"] });
  await settle();
  expect(queryClient.getQueryState(["issues"])?.fetchStatus).toBe("paused");
}

test("an invalidation paused offline is let go at the request deadline, saying Dispatch could not be reached", async () => {
  await onOfflineIssues(async (queryClient) => {
    const invalidation = queryClient.invalidateQueries({ queryKey: ["issues"] });
    const invalidated = watch(invalidation);
    const answer = watch(readWithinBound(invalidation));
    await tick(REQUEST_DEADLINE_MS - 2);
    expect({
      answer: answer(),
      fetch: queryClient.getQueryState(["issues"])?.fetchStatus,
      invalidation: invalidated(),
    }).toEqual({ answer: "waiting", fetch: "paused", invalidation: "waiting" });

    await tick(1);
    expect({ answer: answer(), invalidation: invalidated() }).toEqual({
      answer: "Dispatch could not be reached",
      invalidation: "waiting",
    });
  });
});

test("a read waiting on a paused fetch is let go at the request deadline, not at once", async () => {
  await onOfflineIssues(async (queryClient) => {
    await pauseIssuesRead(queryClient);
    const invalidation = waitingForPausedReads(queryClient, () =>
      queryClient.invalidateQueries({ queryKey: ["issues"] })
    );
    const answer = watch(readWithinBound(invalidation));
    await tick(REQUEST_DEADLINE_MS - 2);
    expect(answer()).toBe("waiting");

    await tick(1);
    expect(answer()).toBe("Dispatch could not be reached");
  });
});

test("an invalidation that does not ask to wait resolves at once for a query whose fetch is paused", async () => {
  await onOfflineIssues(async (queryClient) => {
    await pauseIssuesRead(queryClient);
    const invalidated = watch(queryClient.invalidateQueries({ queryKey: ["issues"] }));
    await settle();
    expect(invalidated()).toBeUndefined();
  });
});

test("a read still out online at the bound is let go, saying Dispatch did not answer in time", async () => {
  await onFakeClock(async () => {
    const answer = watch(readWithinBound(Promise.withResolvers<void>().promise));
    await tick(REQUEST_DEADLINE_MS);
    expect(answer()).toBe(`Dispatch did not answer within ${REQUEST_DEADLINE_MS / 1000} seconds`);
  });
});

const ISSUES = ["issues"];

function under(client = new QueryClient()): (props: { children: ReactNode }) => ReactNode {
  return ({ children }) => createElement(QueryClientProvider, { client }, children);
}

test("useReadBound shows why a hold's read has not settled until that read settles", async () => {
  const online = onlineManager.isOnline();
  jest.useFakeTimers();
  const hook = renderHook(() => useReadBound(ISSUES), { wrapper: under() });
  try {
    onlineManager.setOnline(false);
    const read = Promise.withResolvers<void>();
    let held = true;
    act(() => {
      void hook.result.current[1](read.promise, null).then(() => {
        held = false;
      });
    });
    await tick(REQUEST_DEADLINE_MS - 2);
    expect({ held, unsettled: hook.result.current[0] }).toEqual({
      held: true,
      unsettled: undefined,
    });

    await tick(1);
    expect({ held, unsettled: hook.result.current[0] }).toEqual({
      held: false,
      unsettled: "Dispatch could not be reached",
    });

    await act(async () => read.resolve());
    expect(hook.result.current[0]).toBeUndefined();

    let quick = true;
    act(() => {
      void hook.result.current[1](Promise.resolve(), null).then(() => {
        quick = false;
      });
    });
    await act(settle);
    expect({ quick, unsettled: hook.result.current[0] }).toEqual({
      quick: false,
      unsettled: undefined,
    });
  } finally {
    onlineManager.setOnline(online);
    hook.unmount();
    realClock();
  }
});

const NOT_ANSWERED = `Dispatch did not answer within ${REQUEST_DEADLINE_MS / 1000} seconds`;

test("useReadBound forgets an earlier hold's reason as a later hold begins", async () => {
  jest.useFakeTimers();
  const hook = renderHook(() => useReadBound(ISSUES), { wrapper: under() });
  try {
    act(() => {
      void hook.result.current[1](Promise.withResolvers<void>().promise, null);
    });
    await tick(REQUEST_DEADLINE_MS);
    expect(hook.result.current[0]).toBe(NOT_ANSWERED);

    const later = Promise.withResolvers<void>();
    let held = true;
    act(() => {
      void hook.result.current[1](later.promise, null).then(() => {
        held = false;
      });
    });
    expect(
      { held, unsettled: hook.result.current[0] },
      "the earlier hold's reason outlived the start of a later hold"
    ).toEqual({ held: true, unsettled: undefined });

    await act(async () => later.resolve());
    await settle();
    expect({ held, unsettled: hook.result.current[0] }).toEqual({
      held: false,
      unsettled: undefined,
    });
  } finally {
    hook.unmount();
    realClock();
  }
});

test("useReadBound keeps the later hold's state when an earlier hold's bound ends after it began", async () => {
  jest.useFakeTimers();
  const hook = renderHook(() => useReadBound(ISSUES), { wrapper: under() });
  try {
    const earlier = Promise.withResolvers<void>();
    act(() => {
      void hook.result.current[1](earlier.promise, null);
    });
    await tick(REQUEST_DEADLINE_MS / 2);
    const later = Promise.withResolvers<void>();
    act(() => {
      void hook.result.current[1](later.promise, null);
    });

    await tick(REQUEST_DEADLINE_MS / 2);
    expect(
      hook.result.current[0],
      "the earlier hold's bound put its reason over the later hold"
    ).toBeUndefined();

    await tick(REQUEST_DEADLINE_MS / 2);
    expect(hook.result.current[0]).toBe(NOT_ANSWERED);
    await act(async () => earlier.resolve());
    expect(hook.result.current[0]).toBe(NOT_ANSWERED);

    await act(async () => later.resolve());
    expect(hook.result.current[0]).toBeUndefined();
  } finally {
    hook.unmount();
    realClock();
  }
});

test("useReadBound keeps the later hold's reason when an earlier hold's read settles after it", async () => {
  jest.useFakeTimers();
  const hook = renderHook(() => useReadBound(ISSUES), { wrapper: under() });
  try {
    const earlier = Promise.withResolvers<void>();
    act(() => {
      void hook.result.current[1](earlier.promise, null);
    });
    await tick(REQUEST_DEADLINE_MS);
    const later = Promise.withResolvers<void>();
    act(() => {
      void hook.result.current[1](later.promise, null);
    });
    await tick(REQUEST_DEADLINE_MS);
    expect(hook.result.current[0]).toBe(NOT_ANSWERED);

    await act(async () => earlier.resolve());
    expect(hook.result.current[0], "an earlier read settling took the later hold's reason").toBe(
      NOT_ANSWERED
    );

    await act(async () => later.resolve());
    expect(hook.result.current[0]).toBeUndefined();
  } finally {
    hook.unmount();
    realClock();
  }
});

test("every caller of one read shows that read's one hold, and a hold of another read changes none of it", async () => {
  jest.useFakeTimers();
  const wrapper = under();
  const first = renderHook(() => useReadBound(ISSUES), { wrapper });
  const second = renderHook(() => useReadBound(ISSUES), { wrapper });
  const other = renderHook(() => useReadBound(["priorities"]), { wrapper });
  const shown = () => ({
    first: first.result.current[0],
    other: other.result.current[0],
    second: second.result.current[0],
  });
  try {
    act(() => {
      void first.result.current[1](Promise.withResolvers<void>().promise, null);
      void other.result.current[1](Promise.withResolvers<void>().promise, null);
    });
    await tick(REQUEST_DEADLINE_MS);
    expect(shown(), "the second caller of the issues read did not show its hold").toEqual({
      first: NOT_ANSWERED,
      other: NOT_ANSWERED,
      second: NOT_ANSWERED,
    });

    const later = Promise.withResolvers<void>();
    act(() => {
      void second.result.current[1](later.promise, null);
    });
    expect(shown(), "the first caller's reason outlived the second caller's hold").toEqual({
      first: undefined,
      other: NOT_ANSWERED,
      second: undefined,
    });

    await act(async () => later.resolve());
    expect(shown()).toEqual({ first: undefined, other: NOT_ANSWERED, second: undefined });
  } finally {
    first.unmount();
    second.unmount();
    other.unmount();
    realClock();
  }
});

test("a caller drawn again while its read is out finds why the read has not settled, until it settles", async () => {
  jest.useFakeTimers();
  const wrapper = under();
  const drawn = renderHook(() => useReadBound(ISSUES), { wrapper });
  const read = Promise.withResolvers<void>();
  act(() => {
    void drawn.result.current[1](read.promise, null);
  });
  drawn.unmount();
  const again = renderHook(() => useReadBound(ISSUES), { wrapper });
  try {
    await tick(REQUEST_DEADLINE_MS);
    expect(again.result.current[0], "the caller drawn again lost the read's reason").toBe(
      NOT_ANSWERED
    );
    await act(async () => read.resolve());
    expect(again.result.current[0]).toBeUndefined();
  } finally {
    again.unmount();
    realClock();
  }
});

test("useListReadBound says why the latest read has not settled for the row whose press made it alone", async () => {
  jest.useFakeTimers();
  const wrapper = under();
  const firstRow = renderHook(() => useListReadBound(ISSUES), { wrapper });
  const secondRow = renderHook(() => useListReadBound(ISSUES), { wrapper });
  const shown = () => ({
    first: firstRow.result.current[0]("first"),
    second: secondRow.result.current[0]("second"),
  });
  try {
    act(() => {
      void firstRow.result.current[1]("first", Promise.withResolvers<void>().promise, null);
    });
    await tick(REQUEST_DEADLINE_MS);
    expect(shown()).toEqual({ first: NOT_ANSWERED, second: undefined });

    const later = Promise.withResolvers<void>();
    act(() => {
      void secondRow.result.current[1]("second", later.promise, null);
    });
    expect(shown(), "the first row's reason outlived the second row's hold").toEqual({
      first: undefined,
      second: undefined,
    });

    await tick(REQUEST_DEADLINE_MS);
    expect(shown()).toEqual({ first: undefined, second: NOT_ANSWERED });
    await act(async () => later.resolve());
    expect(shown()).toEqual({ first: undefined, second: undefined });
  } finally {
    firstRow.unmount();
    secondRow.unmount();
    realClock();
  }
});

test.each([
  ["the list it names", ["rows"]],
  ["another list under its key", ["rows", "everyone"]],
])(
  "a hold whose read got no answer lets its control go, and its press hands the focus on at the next answer of %s",
  async (_, queryKey) => {
    await onFakeClock(async () => {
      const user = userOnFakeClock();
      let answer: () => Promise<string> = () =>
        Promise.reject(new ApiError(503, { error: "down" }));
      const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
      client.setQueryData(queryKey, "before");
      function Rows(): ReactNode {
        const rows = useQuery({
          queryFn: () => answer(),
          queryKey,
          staleTime: Number.POSITIVE_INFINITY,
        });
        const [, holdThrough] = useReadBound(["rows"]);
        const move = heldPress(false, () => {
          const press = pressOfWrite();
          const held = holdHandOff(press);
          void Promise.resolve().then(async () => {
            await holdThrough(client.invalidateQueries({ queryKey: ["rows"] }), press);
            held();
          });
        });
        const row = createElement("button", { key: "move", type: "button", ...move }, "Move");
        const next = createElement("button", { key: "next", type: "button" }, "Next");
        return createElement("main", null, rows.data === "after" ? [next] : [row, next]);
      }
      const stopFixup = emulateChromiumFocusFixup();
      const view = render(createElement(QueryClientProvider, { client }, createElement(Rows)));
      try {
        const move = view.getByRole("button", { name: "Move" });
        act(() => move.focus());
        await user.keyboard("{Enter}");
        await tick(90_000, 5_000);
        expect(client.getQueryState(queryKey)?.status).toBe("error");
        expect(move).toHaveFocus();

        answer = async () => "after";
        await act(async () => client.invalidateQueries({ queryKey: ["rows"] }));
        await tick(1_000, 100);
        expect(move).not.toBeInTheDocument();
        expect(view.getByRole("button", { name: "Next" })).toHaveFocus();
      } finally {
        view.unmount();
        client.clear();
        stopFixup();
      }
    });
  }
);
