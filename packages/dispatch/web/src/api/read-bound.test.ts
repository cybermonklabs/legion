import { expect, jest, test } from "bun:test";
import {
  onlineManager,
  QueryClient,
  QueryClientProvider,
  QueryObserver,
} from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { onFakeClock, realClock, settle, tick } from "../__tests__/fake-clock";
import { REQUEST_DEADLINE_MS } from "./client";
import { DispatchQueryClient, waitingForPausedReads } from "./query-client";
import { readWithinBound, useListReadBound, useReadBound } from "./read-bound";

/** What `answer` holds so far: its value once it has settled, else `"waiting"`. */
function watch<T>(answer: Promise<T>): () => T | "waiting" {
  let value: T | "waiting" = "waiting";
  void answer.then((settled) => {
    value = settled;
  });
  return () => value;
}

// A read that settles before the bound is all the hold waits for: it answers at once, with no
// reason, and the clock need not move.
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

// A read that fails settles the wait too: the page shows that failure its own way.
test("a read that fails ends the wait at once with no reason", async () => {
  await onFakeClock(async () => {
    const read = Promise.withResolvers<void>();
    const answer = watch(readWithinBound(read.promise));
    read.reject(new Error("refused"));
    await settle();
    expect(answer()).toBeUndefined();
  });
});

/** Runs `body` on the fake clock with a client of its own whose issues list an observer reads
 *  (`listedIssues`), once that read has settled and the browser has gone offline. The client is
 *  cleared before the browser comes back online, so a read still paused goes with it and starts
 *  no request after the test. */
async function onOfflineIssues(
  body: (queryClient: DispatchQueryClient) => Promise<void>
): Promise<void> {
  const issues = listedIssues();
  try {
    await onFakeClock(async () => {
      await settle();
      onlineManager.setOnline(false);
      await body(issues.client);
    });
  } finally {
    issues.close();
    onlineManager.setOnline(true);
  }
}

/** Asks for the issues list again while the browser is offline, as the live feed does before a
 *  write's own read, and waits until the network has paused that fetch. */
async function pauseIssuesRead(queryClient: DispatchQueryClient): Promise<void> {
  void queryClient.invalidateQueries({ queryKey: ["issues"] });
  await settle();
  expect(queryClient.getQueryState(["issues"])?.fetchStatus).toBe("paused");
}

// `DispatchQueryClient` answers an invalidation of an idle query with the query's own fetch, which
// TanStack pauses while the browser is offline: that fetch does not settle until the network
// returns, and no request deadline runs while it is paused. The bound is the wait's own timer, so
// the wait ends at the request deadline (`REQUEST_DEADLINE_MS`) all the same, and says the network
// is why.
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

// A query whose own fetch the network has already paused is read again no sooner for a caller
// that waits on it (`waitingForPausedReads`): the invalidation after a write is answered when
// that fetch is, as for a query that was idle, so a hold through it waits out its bound rather
// than ending at once. The project List's offline Take out of epic ended its hold about 0.3 s
// after the press where the list's read was already paused, and the bar went with nothing said
// (INFRA-3135, round 24).
test("a read waiting on a paused fetch is let go at the request deadline, not at once", async () => {
  await onOfflineIssues(async (queryClient) => {
    await pauseIssuesRead(queryClient);
    // The action's own read of the list, asked while that fetch is still paused.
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

// Every other caller keeps TanStack's own answer for a query whose fetch is already paused: the
// invalidation resolves at once, so a hold with no bound of its own does not wait on that fetch.
// Only the call that asks waits (`waitingForPausedReads`).
test("an invalidation that does not ask to wait resolves at once for a query whose fetch is paused", async () => {
  await onOfflineIssues(async (queryClient) => {
    await pauseIssuesRead(queryClient);
    const invalidated = watch(queryClient.invalidateQueries({ queryKey: ["issues"] }));
    await settle();
    expect(invalidated()).toBeUndefined();
  });
});

// Online, a read can still be out at the bound - a Dispatch slow to answer, a read retried - and
// the wait ends there too, in the words of a read that timed out.
test("a read still out online at the bound is let go, saying Dispatch did not answer in time", async () => {
  await onFakeClock(async () => {
    const answer = watch(readWithinBound(Promise.withResolvers<void>().promise));
    await tick(REQUEST_DEADLINE_MS);
    expect(answer()).toBe(`Dispatch did not answer within ${REQUEST_DEADLINE_MS / 1000} seconds`);
  });
});

/** The read the hooks below hold through, by its query key. */
const ISSUES = ["issues"];

/** What draws a hook under `client`, whose holds through reads are the row's own: every hook a
 *  row draws with one wrapper reads the same holds, as every caller in one app does. */
function under(client = new QueryClient()): (props: { children: ReactNode }) => ReactNode {
  return ({ children }) => createElement(QueryClientProvider, { client }, children);
}

// The hook keeps why the read of a hold that ran out has not settled, for the page to show, and
// lets it go once that read settles. A hold whose read settles in time leaves nothing to show.
test("useReadBound shows why a hold's read has not settled until that read settles", async () => {
  const online = onlineManager.isOnline();
  jest.useFakeTimers();
  const hook = renderHook(() => useReadBound(ISSUES), { wrapper: under() });
  try {
    onlineManager.setOnline(false);
    const read = Promise.withResolvers<void>();
    let held = true;
    // No press of the reader's made the writes these holds are over (`null`).
    act(() => {
      void hook.result.current.holdThrough(read.promise, null).then(() => {
        held = false;
      });
    });
    await tick(REQUEST_DEADLINE_MS - 2);
    expect({ held, unsettled: hook.result.current.unsettled }).toEqual({
      held: true,
      unsettled: undefined,
    });

    await tick(1);
    expect({ held, unsettled: hook.result.current.unsettled }).toEqual({
      held: false,
      unsettled: "Dispatch could not be reached",
    });

    await act(async () => read.resolve());
    expect(hook.result.current.unsettled).toBeUndefined();

    let quick = true;
    act(() => {
      void hook.result.current.holdThrough(Promise.resolve(), null).then(() => {
        quick = false;
      });
    });
    // The hold's end is drawn, inside `act`: the hook reads it from the query client's holds.
    await act(settle);
    expect({ quick, unsettled: hook.result.current.unsettled }).toEqual({
      quick: false,
      unsettled: undefined,
    });
  } finally {
    onlineManager.setOnline(online);
    hook.unmount();
    realClock();
  }
});

/** Why a read still out online at the bound has not settled, as `readWithinBound` says it. */
const NOT_ANSWERED = `Dispatch did not answer within ${REQUEST_DEADLINE_MS / 1000} seconds`;

// The page shows why the latest hold's read has not settled, and nothing of an earlier hold's: a
// later hold forgets the earlier reason as it begins, though the earlier read never settles, and
// its own read answering in time leaves nothing to show.
test("useReadBound forgets an earlier hold's reason as a later hold begins", async () => {
  jest.useFakeTimers();
  const hook = renderHook(() => useReadBound(ISSUES), { wrapper: under() });
  try {
    // No press of the reader's made the writes these holds are over (`null`).
    act(() => {
      void hook.result.current.holdThrough(Promise.withResolvers<void>().promise, null);
    });
    await tick(REQUEST_DEADLINE_MS);
    expect(hook.result.current.unsettled).toBe(NOT_ANSWERED);

    const later = Promise.withResolvers<void>();
    let held = true;
    act(() => {
      void hook.result.current.holdThrough(later.promise, null).then(() => {
        held = false;
      });
    });
    expect(
      { held, unsettled: hook.result.current.unsettled },
      "the earlier hold's reason outlived the start of a later hold"
    ).toEqual({ held: true, unsettled: undefined });

    await act(async () => later.resolve());
    await settle();
    expect({ held, unsettled: hook.result.current.unsettled }).toEqual({
      held: false,
      unsettled: undefined,
    });
  } finally {
    hook.unmount();
    realClock();
  }
});

// An earlier hold whose bound ends after a later hold began puts no reason back: what is shown is
// the later hold's alone - nothing while its read is still within its own bound, why it has not
// settled once that bound ends, which the earlier read settling late leaves in place, and nothing
// once its own read settles.
test("useReadBound keeps the later hold's state when an earlier hold's bound ends after it began", async () => {
  jest.useFakeTimers();
  const hook = renderHook(() => useReadBound(ISSUES), { wrapper: under() });
  try {
    const earlier = Promise.withResolvers<void>();
    act(() => {
      void hook.result.current.holdThrough(earlier.promise, null);
    });
    await tick(REQUEST_DEADLINE_MS / 2);
    const later = Promise.withResolvers<void>();
    act(() => {
      void hook.result.current.holdThrough(later.promise, null);
    });

    await tick(REQUEST_DEADLINE_MS / 2);
    expect(
      hook.result.current.unsettled,
      "the earlier hold's bound put its reason over the later hold"
    ).toBeUndefined();

    await tick(REQUEST_DEADLINE_MS / 2);
    expect(hook.result.current.unsettled).toBe(NOT_ANSWERED);
    await act(async () => earlier.resolve());
    expect(hook.result.current.unsettled).toBe(NOT_ANSWERED);

    await act(async () => later.resolve());
    expect(hook.result.current.unsettled).toBeUndefined();
  } finally {
    hook.unmount();
    realClock();
  }
});

// An earlier hold whose bound ended before a later hold began still waits for its read to settle:
// that read settling once the later hold's bound has ended takes nothing away, and the later
// hold's reason goes only once the later read settles.
test("useReadBound keeps the later hold's reason when an earlier hold's read settles after it", async () => {
  jest.useFakeTimers();
  const hook = renderHook(() => useReadBound(ISSUES), { wrapper: under() });
  try {
    const earlier = Promise.withResolvers<void>();
    act(() => {
      void hook.result.current.holdThrough(earlier.promise, null);
    });
    await tick(REQUEST_DEADLINE_MS);
    const later = Promise.withResolvers<void>();
    act(() => {
      void hook.result.current.holdThrough(later.promise, null);
    });
    await tick(REQUEST_DEADLINE_MS);
    expect(hook.result.current.unsettled).toBe(NOT_ANSWERED);

    await act(async () => earlier.resolve());
    expect(
      hook.result.current.unsettled,
      "an earlier read settling took the later hold's reason"
    ).toBe(NOT_ANSWERED);

    await act(async () => later.resolve());
    expect(hook.result.current.unsettled).toBeUndefined();
  } finally {
    hook.unmount();
    realClock();
  }
});

// Every caller of one read draws its one hold: a hold one caller takes is the other's too, and the
// next hold, whichever caller takes it, forgets why the earlier read had not settled for both,
// though that read never settles. A hold of another read is that read's alone, and keeps its
// reason through both.
test("every caller of one read shows that read's one hold, and a hold of another read changes none of it", async () => {
  jest.useFakeTimers();
  const wrapper = under();
  const first = renderHook(() => useReadBound(ISSUES), { wrapper });
  const second = renderHook(() => useReadBound(ISSUES), { wrapper });
  const other = renderHook(() => useReadBound(["priorities"]), { wrapper });
  const shown = () => ({
    first: first.result.current.unsettled,
    other: other.result.current.unsettled,
    second: second.result.current.unsettled,
  });
  try {
    act(() => {
      void first.result.current.holdThrough(Promise.withResolvers<void>().promise, null);
      void other.result.current.holdThrough(Promise.withResolvers<void>().promise, null);
    });
    await tick(REQUEST_DEADLINE_MS);
    expect(shown(), "the second caller of the issues read did not show its hold").toEqual({
      first: NOT_ANSWERED,
      other: NOT_ANSWERED,
      second: NOT_ANSWERED,
    });

    const later = Promise.withResolvers<void>();
    act(() => {
      void second.result.current.holdThrough(later.promise, null);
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

// A caller drawn again while its read is out - its card's view closed and opened, its tab left
// and opened again - finds why the read has not settled, once the bound ends the hold the caller
// drawn before it took, until the read settles.
test("a caller drawn again while its read is out finds why the read has not settled, until it settles", async () => {
  jest.useFakeTimers();
  const wrapper = under();
  const drawn = renderHook(() => useReadBound(ISSUES), { wrapper });
  const read = Promise.withResolvers<void>();
  act(() => {
    void drawn.result.current.holdThrough(read.promise, null);
  });
  drawn.unmount();
  const again = renderHook(() => useReadBound(ISSUES), { wrapper });
  try {
    await tick(REQUEST_DEADLINE_MS);
    expect(again.result.current.unsettled, "the caller drawn again lost the read's reason").toBe(
      NOT_ANSWERED
    );
    await act(async () => read.resolve());
    expect(again.result.current.unsettled).toBeUndefined();
  } finally {
    again.unmount();
    realClock();
  }
});

// A list's one hold (`useListReadBound`) says why the latest read has not settled for the row
// whose press made it and for no other: another row's press forgets it as its hold begins, though
// that earlier read never settles, and the reason of its own read is said for that row alone.
// Each row of the list may draw the hook itself, as each document's Remove does
// (`RemoveDocument`): every row reads the list's one hold.
test("useListReadBound says why the latest read has not settled for the row whose press made it alone", async () => {
  jest.useFakeTimers();
  const wrapper = under();
  const firstRow = renderHook(() => useListReadBound(ISSUES, "first"), { wrapper });
  const secondRow = renderHook(() => useListReadBound(ISSUES, "second"), { wrapper });
  const shown = () => ({
    first: firstRow.result.current.unsettled,
    second: secondRow.result.current.unsettled,
  });
  try {
    act(() => {
      void firstRow.result.current.holdThrough(
        "first",
        Promise.withResolvers<void>().promise,
        null
      );
    });
    await tick(REQUEST_DEADLINE_MS);
    expect(shown()).toEqual({ first: NOT_ANSWERED, second: undefined });

    const later = Promise.withResolvers<void>();
    act(() => {
      void secondRow.result.current.holdThrough("second", later.promise, null);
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

// A row of a list whose press made no hold is not drawn again as another row's hold begins, runs
// out and lets its reason go: it reads that hold as none, the same `undefined` each time
// (`useListReadBound`), while the row whose press made it is drawn at each change.
test("useListReadBound draws a row again for its own hold alone", async () => {
  jest.useFakeTimers();
  const wrapper = under();
  const drawn = { first: 0, second: 0 };
  const firstRow = renderHook(
    () => {
      drawn.first += 1;
      return useListReadBound(ISSUES, "first");
    },
    { wrapper }
  );
  const secondRow = renderHook(
    () => {
      drawn.second += 1;
      return useListReadBound(ISSUES, "second");
    },
    { wrapper }
  );
  try {
    const before = { ...drawn };
    const read = Promise.withResolvers<void>();
    act(() => {
      void firstRow.result.current.holdThrough("first", read.promise, null);
    });
    await tick(REQUEST_DEADLINE_MS);
    expect(firstRow.result.current.unsettled).toBe(NOT_ANSWERED);
    await act(async () => read.resolve());
    expect(firstRow.result.current.unsettled).toBeUndefined();
    expect(drawn.first).toBeGreaterThan(before.first);
    expect(drawn.second, "another row's hold drew the second row again").toBe(before.second);
  } finally {
    firstRow.unmount();
    secondRow.unmount();
    realClock();
  }
});

/** A query client of its own, mounted, whose issues list an observer reads and Dispatch answers
 *  at once whenever the browser can send the read: the read a hold waits on and a Retry makes
 *  again (`readAgain`). `close` clears the client before the browser comes back online, so a read
 *  still paused goes with it and starts no request after the test. */
function listedIssues(): { client: DispatchQueryClient; close: () => void } {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.mount();
  const observer = new QueryObserver(client, {
    queryFn: () => Promise.resolve("listed"),
    queryKey: ISSUES,
  });
  const unsubscribe = observer.subscribe(() => {});
  return {
    client,
    close: () => {
      unsubscribe();
      client.clear();
      client.unmount();
    },
  };
}

/** The network's reason, as `readWithinBound` gives it while the browser is offline. */
const NOT_REACHED = "Dispatch could not be reached";

// The Retry of a read whose hold ran out (`readAgain`) reads it again under a hold of its own,
// and the line that says why stays from the press on, its Retry held (`retrying`), rather than
// going at the press with the focused Retry in it (INFRA-5613). Offline, that read is a fetch the
// network pauses: the bound lets the Retry go again and says why anew, here the network rather
// than the timeout the line said before. Back online, the read lands and the line goes.
test("readAgain keeps why the read has not settled while its read is out, says it anew at its bound, and lets it go once the read lands", async () => {
  const online = onlineManager.isOnline();
  jest.useFakeTimers();
  const issues = listedIssues();
  const hook = renderHook(() => useReadBound(ISSUES), { wrapper: under(issues.client) });
  const shown = () => ({
    retrying: hook.result.current.retrying,
    unsettled: hook.result.current.unsettled,
  });
  try {
    await settle();
    // No press of the reader's made the write this hold is over (`null`).
    act(() => {
      void hook.result.current.holdThrough(Promise.withResolvers<void>().promise, null);
    });
    await tick(REQUEST_DEADLINE_MS);
    expect(shown()).toEqual({ retrying: false, unsettled: NOT_ANSWERED });

    act(() => onlineManager.setOnline(false));
    act(() => hook.result.current.readAgain());
    expect(shown(), "the Retry's press took away the line it is in").toEqual({
      retrying: true,
      unsettled: NOT_ANSWERED,
    });
    await tick(REQUEST_DEADLINE_MS - 2);
    expect(shown()).toEqual({ retrying: true, unsettled: NOT_ANSWERED });
    await tick(1);
    expect(shown(), "the bound did not let the Retry go again").toEqual({
      retrying: false,
      unsettled: NOT_REACHED,
    });

    act(() => hook.result.current.readAgain());
    expect(shown()).toEqual({ retrying: true, unsettled: NOT_REACHED });
    // The paused fetch is sent as the browser comes back, and the read again follows it
    // (`DispatchQueryClient`): both answer at once.
    await act(async () => {
      onlineManager.setOnline(true);
      await settle();
    });
    expect(shown(), "the read landed and the line stayed").toEqual({
      retrying: false,
      unsettled: undefined,
    });
  } finally {
    hook.unmount();
    issues.close();
    onlineManager.setOnline(online);
    realClock();
  }
});

// The reason a read again keeps is still forgotten as a later hold begins - a write's, whose
// read the page shows by its own hold - and that read again's bound ending afterwards puts no
// reason back: what is shown is the later hold's alone.
test("a hold begun while a read again is out forgets the reason the read again keeps", async () => {
  const online = onlineManager.isOnline();
  jest.useFakeTimers();
  const issues = listedIssues();
  const hook = renderHook(() => useReadBound(ISSUES), { wrapper: under(issues.client) });
  try {
    await settle();
    act(() => {
      void hook.result.current.holdThrough(Promise.withResolvers<void>().promise, null);
    });
    await tick(REQUEST_DEADLINE_MS);
    act(() => onlineManager.setOnline(false));
    act(() => hook.result.current.readAgain());
    expect(hook.result.current.unsettled).toBe(NOT_ANSWERED);

    const later = Promise.withResolvers<void>();
    act(() => {
      void hook.result.current.holdThrough(later.promise, null);
    });
    expect(
      hook.result.current.unsettled,
      "the read again's reason outlived a later hold"
    ).toBeUndefined();
    await tick(REQUEST_DEADLINE_MS / 2);
    await act(async () => later.resolve());
    await tick(REQUEST_DEADLINE_MS);
    const { retrying, unsettled } = hook.result.current;
    expect({ retrying, unsettled }).toEqual({
      retrying: false,
      unsettled: undefined,
    });
  } finally {
    hook.unmount();
    issues.close();
    onlineManager.setOnline(online);
    realClock();
  }
});

// A list's read again keeps the reason on the row whose press made the read whose hold ran out,
// whichever row's caller makes it, and says it on no other row (`useListReadBound`).
test("useListReadBound's read again keeps the reason on the row whose press made the read", async () => {
  const online = onlineManager.isOnline();
  jest.useFakeTimers();
  const issues = listedIssues();
  const wrapper = under(issues.client);
  const firstRow = renderHook(() => useListReadBound(ISSUES, "first"), { wrapper });
  const secondRow = renderHook(() => useListReadBound(ISSUES, "second"), { wrapper });
  const shown = () => ({
    first: firstRow.result.current.unsettled,
    retrying: firstRow.result.current.retrying,
    second: secondRow.result.current.unsettled,
  });
  try {
    await settle();
    act(() => {
      void firstRow.result.current.holdThrough(
        "first",
        Promise.withResolvers<void>().promise,
        null
      );
    });
    await tick(REQUEST_DEADLINE_MS);
    act(() => onlineManager.setOnline(false));
    act(() => secondRow.result.current.readAgain());
    expect(shown(), "the read again moved the reason off the first row").toEqual({
      first: NOT_ANSWERED,
      retrying: true,
      second: undefined,
    });

    await tick(REQUEST_DEADLINE_MS);
    expect(shown()).toEqual({ first: NOT_REACHED, retrying: false, second: undefined });
  } finally {
    firstRow.unmount();
    secondRow.unmount();
    issues.close();
    onlineManager.setOnline(online);
    realClock();
  }
});
