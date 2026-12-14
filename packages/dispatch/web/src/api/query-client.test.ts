import { expect, jest, spyOn, test } from "bun:test";
import { IDEMPOTENCY_KEY_TTL_MS, sleep } from "@legion/contracts";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import {
  focusManager,
  InfiniteQueryObserver,
  onlineManager,
  QueryClient,
  type QueryFunctionContext,
  QueryObserver,
  skipToken,
} from "@tanstack/react-query";

import { SEND_DEADLINE_MS } from "../features/writes/keyed-write";
import type { Admission } from "./background-admission";
import { ApiError, createApiClient, isRetryableQueryError, type ReadAdmission } from "./client";
import {
  askSignInAgain,
  DispatchQueryClient,
  hearLiveEvent,
  holdBackReads,
  invalidateWaitingForPaused,
  QUERY_RETRY_DELAY_MS,
  queryRetry,
  queryRetryDelay,
  replaceQueryData,
} from "./query-client";
import { MIN_REFETCH_INTERVAL_MS, refreshQueries, trackQueryFetches } from "./query-refresh";
import {
  INTERACTIVE_READ,
  openInteractiveScope,
  openPageLoadScope,
  promoteFetchOut,
  READ_SCOPE_QUIET_MS,
  readContextOf,
  readerOf,
  readInBackground,
  readingAs,
  requestQueryRead,
  watchReadGestures,
} from "./read-purpose";
import type { DispatchEvent, IssueDetails } from "./types";
import { snoozeWritten } from "./write-events";

/**
 * A server for one read whose every request is answered by the test: `answer()` lands the oldest
 * request still out with the value the server held when that request reached it.
 */
function heldServer(initial: string) {
  let value = initial;
  let inFlight = 0;
  let mostInFlight = 0;
  let requests = 0;
  const out: (() => void)[] = [];
  return {
    answer: () => out.shift()?.(),
    mostInFlight: () => mostInFlight,
    queryFn: () => {
      requests += 1;
      inFlight += 1;
      mostInFlight = Math.max(mostInFlight, inFlight);
      const read = value;
      const { promise, resolve } = Promise.withResolvers<string>();
      out.push(() => {
        inFlight -= 1;
        resolve(read);
      });
      return promise;
    },
    requests: () => requests,
    write: (next: string) => {
      value = next;
    },
  };
}

async function settle(): Promise<void> {
  for (let index = 0; index < 20; index += 1) {
    await Promise.resolve();
  }
}

test("a mutation's invalidation during a fetch ends on the answer after the write, with never two requests in flight", async () => {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const server = heldServer("before");
  const observer = new QueryObserver(queryClient, {
    queryFn: server.queryFn,
    queryKey: ["issues", "pinned"],
  });
  const unsubscribe = observer.subscribe(() => {});
  try {
    await settle();
    expect(server.requests()).toBe(1);

    // The write lands while the read is out, and the mutation invalidates the read - twice, as
    // two mutations settling together would.
    server.write("after");
    let invalidated = false;
    void queryClient.invalidateQueries({ queryKey: ["issues"] }).then(() => {
      invalidated = true;
    });
    void queryClient.invalidateQueries({ queryKey: ["issues", "pinned"] });
    await settle();
    // Nothing cancelled the read already out, and nothing went out beside it.
    expect(server.requests()).toBe(1);

    server.answer();
    await settle();
    expect(queryClient.getQueryData<string>(["issues", "pinned"])).toBe("before");
    // One more request, sent once the first settled, which reads the write.
    expect(server.requests()).toBe(2);
    expect(invalidated).toBe(false);

    server.answer();
    await settle();
    expect(queryClient.getQueryData<string>(["issues", "pinned"])).toBe("after");
    // The mutation's own wait ends on the answer composed after its write.
    expect(invalidated).toBe(true);
    expect(server.requests()).toBe(2);
    expect(server.mostInFlight()).toBe(1);
  } finally {
    unsubscribe();
  }
});

// A write's answer put into a query over its reads: the read already out was asked before the
// write, and its answer must not put back what the write replaced, nor may the refetch an
// invalidation left waiting behind it. The write is there in the step it was made, for a reader
// of that same step.
test("a value put over a query's reads is there at once and stays over a read asked before it", async () => {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const server = heldServer("before");
  const observer = new QueryObserver(queryClient, {
    queryFn: server.queryFn,
    queryKey: ["user-agent-state"],
  });
  const unsubscribe = observer.subscribe(() => {});
  try {
    await settle();
    expect(server.requests()).toBe(1);
    // An invalidation while that read is out leaves a refetch waiting behind it.
    void queryClient.invalidateQueries({ queryKey: ["user-agent-state"] });
    await settle();
    expect(server.requests()).toBe(1);

    server.write("after");
    replaceQueryData<string>(queryClient, ["user-agent-state"], "after");
    expect(queryClient.getQueryData<string>(["user-agent-state"])).toBe("after");

    // The read asked before the write answers what the server held then.
    server.answer();
    await settle();
    expect(queryClient.getQueryData<string>(["user-agent-state"])).toBe("after");
    // The waiting refetch went out once that read had settled, after the write.
    expect(server.requests()).toBe(2);
    server.answer();
    await settle();
    expect(queryClient.getQueryData<string>(["user-agent-state"])).toBe("after");
  } finally {
    unsubscribe();
  }
});

// A read the write cancels was asked for a reason - here another issue's change, which the
// server holds by the time of the write. Its answer would have brought that news beside the old
// value of the written entry; once the write is in, the query is read again, and the read asked
// then answers both.
test("a read a value is put over is asked again once the value is in, and brings what it was asked for", async () => {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const server = heldServer("before");
  const observer = new QueryObserver(queryClient, {
    queryFn: server.queryFn,
    queryKey: ["user-state"],
  });
  const unsubscribe = observer.subscribe(() => {});
  try {
    await settle();
    expect(server.requests()).toBe(1);

    server.write("the write and the other issue's news");
    replaceQueryData<string>(queryClient, ["user-state"], "the write");
    expect(queryClient.getQueryData<string>(["user-state"])).toBe("the write");
    await settle();
    expect(server.requests()).toBe(2);

    // The cancelled read lands with what the server held before the write, and is dropped.
    server.answer();
    await settle();
    expect(queryClient.getQueryData<string>(["user-state"])).toBe("the write");
    server.answer();
    await settle();
    expect(queryClient.getQueryData<string>(["user-state"])).toBe(
      "the write and the other issue's news"
    );
  } finally {
    unsubscribe();
  }
});

// A write put over the read an invalidation of an idle query started, as a comment edit's own
// event is put over the comments its save reads again (`markCorrectedPost`): the write gives that
// read up and reads the query again. That read is asked after the write for what the first was
// asked for, so the invalidation answers once it has, and a hold through the invalidation
// (`api/read-bound.ts`) ends on an answer rather than at the cancel.
test("an invalidation whose read a value is put over answers once the read asked again has", async () => {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const server = heldServer("before");
  const observer = new QueryObserver(queryClient, {
    queryFn: server.queryFn,
    queryKey: ["comments", "CORE-1"],
  });
  const unsubscribe = observer.subscribe(() => {});
  try {
    await settle();
    server.answer();
    await settle();

    let invalidated = false;
    void queryClient.invalidateQueries({ queryKey: ["comments", "CORE-1"] }).then(() => {
      invalidated = true;
    });
    await settle();
    expect(server.requests()).toBe(2);

    server.write("the edit and the other comment's news");
    replaceQueryData<string>(queryClient, ["comments", "CORE-1"], "the edit");
    await settle();
    // The invalidation's read is given up and the query asked again, and the invalidation waits.
    expect({ invalidated, requests: server.requests() }).toEqual({
      invalidated: false,
      requests: 3,
    });

    // The read given up lands what the server held before the write, and is dropped.
    server.answer();
    await settle();
    expect({
      data: queryClient.getQueryData<string>(["comments", "CORE-1"]),
      invalidated,
    }).toEqual({ data: "the edit", invalidated: false });

    server.answer();
    await settle();
    expect({
      data: queryClient.getQueryData<string>(["comments", "CORE-1"]),
      invalidated,
    }).toEqual({ data: "the edit and the other comment's news", invalidated: true });
    expect(server.requests()).toBe(3);
  } finally {
    unsubscribe();
  }
});

// A bare cancel - a board move's, an optimistic write's in its `onMutate` - asks nothing of its
// own, so an invalidation whose read it gives up has no newer read to wait for. One made by a
// caller with no bound of its own answers at the cancel, as TanStack's does, and nothing reads the
// query again.
test("an invalidation whose read a bare cancel gives up answers at the cancel, and reads nothing more", async () => {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const server = heldServer("before");
  const observer = new QueryObserver(queryClient, {
    queryFn: server.queryFn,
    queryKey: ["issues", "CORE"],
  });
  const unsubscribe = observer.subscribe(() => {});
  try {
    await settle();
    server.answer();
    await settle();

    let invalidated = false;
    void queryClient.invalidateQueries({ queryKey: ["issues", "CORE"] }).then(() => {
      invalidated = true;
    });
    await settle();
    expect(server.requests()).toBe(2);

    void queryClient.cancelQueries({ exact: true, queryKey: ["issues", "CORE"] });
    await settle();
    expect({
      fetchStatus: queryClient.getQueryState(["issues", "CORE"])?.fetchStatus,
      invalidated,
      requests: server.requests(),
    }).toEqual({ fetchStatus: "idle", invalidated: true, requests: 2 });

    // The read given up lands, and is dropped; nothing is asked after it.
    server.answer();
    await settle();
    expect({
      data: queryClient.getQueryData<string>(["issues", "CORE"]),
      requests: server.requests(),
    }).toEqual({ data: "before", requests: 2 });
  } finally {
    unsubscribe();
  }
});

// A caller whose hold over a read has a bound of its own reads again waiting for paused reads
// (`invalidateWaitingForPaused`), and for it a cancel is no answer: a bare cancel - another
// press's optimistic write in its `onMutate` - gives its read up and asks nothing, so it waits
// on for a later fetch of the query to settle. A value put into the query is no answer either, nor
// is a later fetch given up in its turn; the first later fetch that answers answers it.
test("an invalidation waiting for paused reads whose read a bare cancel gives up answers once a later fetch answers", async () => {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const server = heldServer("before");
  const key = ["me", "replies"];
  const observer = new QueryObserver(queryClient, { queryFn: server.queryFn, queryKey: key });
  const unsubscribe = observer.subscribe(() => {});
  try {
    await settle();
    server.answer();
    await settle();

    let invalidated = false;
    void invalidateWaitingForPaused(queryClient, key).then(() => {
      invalidated = true;
    });
    await settle();
    expect(server.requests()).toBe(2);

    // Another press's optimistic write gives the read up and puts its own value in.
    void queryClient.cancelQueries({ exact: true, queryKey: key });
    queryClient.setQueryData(key, "the other press");
    await settle();
    expect({
      fetchStatus: queryClient.getQueryState(key)?.fetchStatus,
      invalidated,
    }).toEqual({ fetchStatus: "idle", invalidated: false });

    // A later read, given up in its turn, answers nothing either.
    void queryClient.invalidateQueries({ queryKey: key });
    await settle();
    expect(server.requests()).toBe(3);
    void queryClient.cancelQueries({ exact: true, queryKey: key });
    await settle();
    expect(invalidated).toBe(false);

    // The next later read answers it, once the server answers that read: the two reads given up
    // land first, and are dropped.
    server.write("after");
    void queryClient.invalidateQueries({ queryKey: key });
    await settle();
    expect(server.requests()).toBe(4);
    server.answer();
    server.answer();
    await settle();
    expect({ data: queryClient.getQueryData(key), invalidated }).toEqual({
      data: "the other press",
      invalidated: false,
    });
    server.answer();
    await settle();
    expect({ data: queryClient.getQueryData(key), invalidated }).toEqual({
      data: "after",
      invalidated: true,
    });
  } finally {
    unsubscribe();
  }
});

// An optimistic write stands in its query until its answer is in. A read asked after the write
// but answered before the server took it would put back the state the write replaced, so the read
// waits: it asks once the hold ends, and reads what the write left.
test("a read asked while a write holds its query asks only once the hold ends", async () => {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const server = heldServer("before");
  const observer = new QueryObserver(queryClient, {
    queryFn: server.queryFn,
    queryKey: ["issues", "pinned"],
  });
  const unsubscribe = observer.subscribe(() => {});
  try {
    await settle();
    server.answer();
    await settle();
    expect(queryClient.getQueryData<string>(["issues", "pinned"])).toBe("before");

    // The hold names the query by its exact key.
    const release = holdBackReads(queryClient, { keys: [["issues", "pinned"]] });
    queryClient.setQueryData(["issues", "pinned"], "optimistic");
    void queryClient.invalidateQueries({ queryKey: ["issues", "pinned"] });
    await settle();
    expect(server.requests()).toBe(1);
    expect(queryClient.getQueryData<string>(["issues", "pinned"])).toBe("optimistic");

    server.write("after");
    release();
    // Ended once; a second call ends nothing more.
    release();
    await settle();
    expect(server.requests()).toBe(2);
    server.answer();
    await settle();
    expect(queryClient.getQueryData<string>(["issues", "pinned"])).toBe("after");
  } finally {
    unsubscribe();
  }
});

// A hold is on the queries it names alone, and on each until its own end: a read of another query
// goes at once, and one of a query two writes hold asks once both have ended.
test("a hold keeps back only the reads it names, and each until the last hold on it ends", async () => {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const inbox = heldServer("rows");
  const state = heldServer("pins");
  const unsubscribe = [
    new QueryObserver(queryClient, { queryFn: inbox.queryFn, queryKey: ["inbox"] }).subscribe(
      () => {}
    ),
    new QueryObserver(queryClient, { queryFn: state.queryFn, queryKey: ["user-state"] }).subscribe(
      () => {}
    ),
  ];
  try {
    await settle();
    inbox.answer();
    state.answer();
    await settle();

    const first = holdBackReads(queryClient, { keys: [["user-state"]] });
    const second = holdBackReads(queryClient, { keys: [["user-state"], ["inbox", "elsewhere"]] });
    void queryClient.invalidateQueries({ queryKey: ["inbox"] });
    void queryClient.invalidateQueries({ queryKey: ["user-state"] });
    await settle();
    expect(inbox.requests()).toBe(2);
    expect(state.requests()).toBe(1);

    first();
    await settle();
    expect(state.requests()).toBe(1);
    second();
    await settle();
    expect(state.requests()).toBe(2);
  } finally {
    for (const stop of unsubscribe) stop();
  }
});

// A hold names its queries by their exact keys: a read under a held key - an issue's coverage
// under the issue a components save writes - is none of the write's, and goes at once.
test("a hold keeps back the queries it names exactly, and no query under their keys", async () => {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const issue = heldServer("CORE-1");
  const coverage = heldServer("coverage");
  const unsubscribe = [
    new QueryObserver(queryClient, { queryFn: issue.queryFn, queryKey: ["issue", "CORE-1"] }),
    new QueryObserver(queryClient, {
      queryFn: coverage.queryFn,
      queryKey: ["issue", "CORE-1", "coverage"],
    }),
  ].map((observer) => observer.subscribe(() => {}));
  try {
    await settle();
    issue.answer();
    coverage.answer();
    await settle();

    const release = holdBackReads(queryClient, { keys: [["issue", "CORE-1"]] });
    void queryClient.invalidateQueries({ queryKey: ["issue", "CORE-1"] });
    await settle();
    expect(issue.requests()).toBe(1);
    expect(coverage.requests()).toBe(2);
    release();
    await settle();
    expect(issue.requests()).toBe(2);
  } finally {
    for (const stop of unsubscribe) stop();
  }
});

// A write that goes late may not reach Dispatch for a long while, and its hold would keep back,
// for as long, every change anybody else makes to its queries. So no hold outlasts the time after
// which its write is late: the read it held then asks.
test("a hold ends once its write is late, and the read it held asks", async () => {
  jest.useFakeTimers();
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const server = heldServer("before");
  const observer = new QueryObserver(queryClient, {
    queryFn: server.queryFn,
    queryKey: ["inbox"],
  });
  const unsubscribe = observer.subscribe(() => {});
  try {
    await settle();
    server.answer();
    await settle();

    const release = holdBackReads(queryClient, { keys: [["inbox"]] });
    void queryClient.invalidateQueries({ queryKey: ["inbox"] });
    await settle();
    jest.advanceTimersByTime(SEND_DEADLINE_MS - 1);
    await settle();
    expect(server.requests()).toBe(1);
    server.write("somebody's new ask");
    jest.advanceTimersByTime(1);
    await settle();
    expect(server.requests()).toBe(2);
    server.answer();
    await settle();
    expect(queryClient.getQueryData<string>(["inbox"])).toBe("somebody's new ask");
    // The write's own end, after, ends nothing more.
    release();
    await settle();
    expect(server.requests()).toBe(2);
  } finally {
    unsubscribe();
    jest.useRealTimers();
  }
});

// Dispatch publishes a write's event once the write has committed, so a read asked after it
// answers the write: the hold ends on its write's own event, and the read it held asks then, with
// whatever anybody else changed meanwhile. Another event on the same query leaves the hold.
test("a hold ends on its write's own live event, and on no other", async () => {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const server = heldServer("before");
  const observer = new QueryObserver(queryClient, {
    queryFn: server.queryFn,
    queryKey: ["user-agent-state"],
  });
  const unsubscribe = observer.subscribe(() => {});
  const event = (sessionId: string) =>
    ({
      actor: { id: "alice", kind: "user" },
      created_at: "2026-11-19T00:00:00Z",
      id: 1,
      issue_key: null,
      notify: false,
      payload: { login: "alice", session_id: sessionId },
      seq: 1,
      type: "user_agent_state.updated",
    }) as DispatchEvent;
  try {
    await settle();
    server.answer();
    await settle();

    const release = holdBackReads(queryClient, {
      endsOn: (heard, viewer) =>
        heard.type === "user_agent_state.updated" &&
        heard.payload.session_id === "planner" &&
        heard.payload.login === viewer,
      keys: [["user-agent-state"]],
    });
    void queryClient.invalidateQueries({ queryKey: ["user-agent-state"] });
    await settle();
    hearLiveEvent(queryClient, event("reviewer"), "alice");
    hearLiveEvent(queryClient, event("planner"), "bob");
    await settle();
    expect(server.requests()).toBe(1);

    server.write("the pin and another session's reply");
    hearLiveEvent(queryClient, event("planner"), "alice");
    await settle();
    expect(server.requests()).toBe(2);
    server.answer();
    await settle();
    expect(queryClient.getQueryData<string>(["user-agent-state"])).toBe(
      "the pin and another session's reply"
    );
    release();
  } finally {
    unsubscribe();
  }
});

/** The `user_state.updated` naming `snoozed` that a snooze of alice's publishes (`snoozeWritten`):
 *  it names no ask, so it matches every snooze of hers still out. */
function snoozeEvent(): DispatchEvent {
  return {
    actor: { id: "alice", kind: "user" },
    created_at: "2026-11-20T00:00:00Z",
    id: 1,
    issue_key: null,
    notify: false,
    payload: { changed: ["snoozed"], login: "alice" },
    seq: 1,
    type: "user_state.updated",
  } as DispatchEvent;
}

// A bulk snooze of two asks goes past its deadline still out, and Dispatch then answers it; one of
// its asks moved nothing, so one of its two events never comes. The live feed can bring a write's
// event seconds after its answer, so the hold takes the snooze events that come within
// `SEND_DEADLINE_MS` of its answer, ahead of a snooze pressed after the answer, and then waits for
// none: the event after that ends the later snooze's hold.
test("a hold past its deadline takes its write's events until SEND_DEADLINE_MS after its answer, and none after", async () => {
  jest.useFakeTimers();
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const server = heldServer("rows");
  const observer = new QueryObserver(queryClient, { queryFn: server.queryFn, queryKey: ["inbox"] });
  const unsubscribe = observer.subscribe(() => {});
  try {
    await settle();
    server.answer();
    await settle();

    const bulk = holdBackReads(queryClient, {
      endsOn: snoozeWritten,
      events: 2,
      keys: [["inbox"]],
    });
    jest.advanceTimersByTime(SEND_DEADLINE_MS);
    bulk();
    // Pressed halfway through the bulk snooze's wait, so its own deadline is after that wait.
    jest.advanceTimersByTime(SEND_DEADLINE_MS / 2);
    const later = holdBackReads(queryClient, { endsOn: snoozeWritten, keys: [["inbox"]] });
    void queryClient.invalidateQueries({ queryKey: ["inbox"] });
    await settle();
    expect(server.requests()).toBe(1);

    // An event just within the wait is the bulk snooze's, and the read waits for the later's.
    jest.advanceTimersByTime(SEND_DEADLINE_MS / 2 - 1);
    hearLiveEvent(queryClient, snoozeEvent(), "alice");
    await settle();
    expect(server.requests()).toBe(1);

    // Past it, the bulk snooze waits for no event: the next is the later snooze's, and the read
    // asks.
    jest.advanceTimersByTime(1);
    hearLiveEvent(queryClient, snoozeEvent(), "alice");
    await settle();
    expect(server.requests()).toBe(2);
    later();
  } finally {
    unsubscribe();
    jest.useRealTimers();
  }
});

// A bulk snooze answered before its deadline, at 20 s, lets its reads go at its answer and still
// waits for its write's events until `SEND_DEADLINE_MS` after that answer, past its deadline: an
// event at 35 s is its own, ahead of a snooze pressed after its answer, and once that wait has run
// at 50 s it waits for none, so the next event ends the later snooze's hold.
test("a hold answered before its deadline takes its write's events until SEND_DEADLINE_MS after its answer, and none after", async () => {
  jest.useFakeTimers();
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const server = heldServer("rows");
  const observer = new QueryObserver(queryClient, { queryFn: server.queryFn, queryKey: ["inbox"] });
  const unsubscribe = observer.subscribe(() => {});
  try {
    await settle();
    server.answer();
    await settle();

    const bulk = holdBackReads(queryClient, {
      endsOn: snoozeWritten,
      events: 2,
      keys: [["inbox"]],
    });
    jest.advanceTimersByTime(20_000);
    bulk();
    // Pressed 5 s after that answer, so its own deadline, at 55 s, is after the bulk's wait.
    jest.advanceTimersByTime(5_000);
    const later = holdBackReads(queryClient, { endsOn: snoozeWritten, keys: [["inbox"]] });
    void queryClient.invalidateQueries({ queryKey: ["inbox"] });
    await settle();
    expect(server.requests()).toBe(1);

    // At 35 s, past the bulk snooze's deadline and within its wait: the event is its own, and the
    // read waits for the later's.
    jest.advanceTimersByTime(10_000);
    hearLiveEvent(queryClient, snoozeEvent(), "alice");
    await settle();
    expect(server.requests()).toBe(1);

    // At 50 s the bulk snooze's wait has run, and it waits for no event: the next is the later
    // snooze's, and the read asks.
    jest.advanceTimersByTime(15_000);
    hearLiveEvent(queryClient, snoozeEvent(), "alice");
    await settle();
    expect(server.requests()).toBe(2);
    later();
  } finally {
    unsubscribe();
    jest.useRealTimers();
  }
});

// A snooze the page tries for as long as the reader leaves it may never be answered. Past its
// deadline its hold holds no read and still waits for its write's events, for no longer than
// `IDEMPOTENCY_KEY_TTL_MS` after it began: an event just within that is its own, and the one
// after ends the hold of a snooze pressed after it.
test("a hold whose write is never answered takes its write's events until IDEMPOTENCY_KEY_TTL_MS after it began, and none after", async () => {
  jest.useFakeTimers();
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const server = heldServer("rows");
  const observer = new QueryObserver(queryClient, { queryFn: server.queryFn, queryKey: ["inbox"] });
  const unsubscribe = observer.subscribe(() => {});
  try {
    await settle();
    server.answer();
    await settle();

    const unanswered = holdBackReads(queryClient, {
      endsOn: snoozeWritten,
      events: 2,
      keys: [["inbox"]],
    });
    jest.advanceTimersByTime(IDEMPOTENCY_KEY_TTL_MS - SEND_DEADLINE_MS / 2);
    const later = holdBackReads(queryClient, { endsOn: snoozeWritten, keys: [["inbox"]] });
    void queryClient.invalidateQueries({ queryKey: ["inbox"] });
    await settle();
    expect(server.requests()).toBe(1);

    // An event just within the key's lifetime is the unanswered snooze's, and the read waits.
    jest.advanceTimersByTime(SEND_DEADLINE_MS / 2 - 1);
    hearLiveEvent(queryClient, snoozeEvent(), "alice");
    await settle();
    expect(server.requests()).toBe(1);

    // Past it, the unanswered snooze waits for no event: the next is the later snooze's, and the
    // read asks.
    jest.advanceTimersByTime(1);
    hearLiveEvent(queryClient, snoozeEvent(), "alice");
    await settle();
    expect(server.requests()).toBe(2);
    later();
    unanswered();
  } finally {
    unsubscribe();
    jest.useRealTimers();
  }
});

// The write's own answer lands while the read it holds is still waiting: `replaceQueryData`
// cancels that read, which has asked nothing, and the answer stays. What the read was asked for -
// news of another change, here the other issue's - is not lost: the query is read again once the
// hold ends, after the answer, and the read asked then has both.
test("a held read the write's answer gives up is asked again once the hold ends", async () => {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const server = heldServer("before");
  const observer = new QueryObserver(queryClient, {
    queryFn: server.queryFn,
    queryKey: ["user-state"],
  });
  const unsubscribe = observer.subscribe(() => {});
  try {
    await settle();
    server.answer();
    await settle();

    const release = holdBackReads(queryClient, { keys: [["user-state"]] });
    void queryClient.invalidateQueries({ queryKey: ["user-state"] });
    await settle();
    server.write("answer and the other issue's news");
    replaceQueryData<string>(queryClient, ["user-state"], "answer");
    await settle();
    expect(server.requests()).toBe(1);
    expect(queryClient.getQueryData<string>(["user-state"])).toBe("answer");

    release();
    await settle();
    expect(server.requests()).toBe(2);
    server.answer();
    await settle();
    expect(queryClient.getQueryData<string>(["user-state"])).toBe(
      "answer and the other issue's news"
    );
  } finally {
    unsubscribe();
  }
});

// Holding reads back is the Dispatch client's: a plain TanStack client, as most unit tests build,
// lets a held read go.
test("a plain query client lets a held read ask at once", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const server = heldServer("before");
  const observer = new QueryObserver(queryClient, {
    queryFn: server.queryFn,
    queryKey: ["user-state"],
  });
  const release = holdBackReads(queryClient, { keys: [["user-state"]] });
  const unsubscribe = observer.subscribe(() => {});
  try {
    await settle();
    expect(server.requests()).toBe(1);
  } finally {
    unsubscribe();
    release();
  }
});

test("an invalidation of an idle read fetches it at once", async () => {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const server = heldServer("before");
  const observer = new QueryObserver(queryClient, {
    queryFn: server.queryFn,
    queryKey: ["projects"],
  });
  const unsubscribe = observer.subscribe(() => {});
  try {
    await settle();
    server.answer();
    await settle();

    server.write("after");
    const invalidation = queryClient.invalidateQueries({ queryKey: ["projects"] });
    await settle();
    expect(server.requests()).toBe(2);
    server.answer();
    await invalidation;
    expect(queryClient.getQueryData<string>(["projects"])).toBe("after");
  } finally {
    unsubscribe();
  }
});

// Two asks of the sign-in check while the browser is offline, as two writes answered 401 at once
// make them: the second cancels the check the first started, which ends the first's invalidation
// with no answer, and starts its own, which the network holds paused. A paused check has not
// answered, so neither ask is over until the network returns and that check answers.
test("an ask of the sign-in check waits through a check paused offline for the newest answer", async () => {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  // Mounted, as the page's provider mounts it, so its queries hear the network come back.
  queryClient.mount();
  const server = heldServer("alice");
  const observer = new QueryObserver(queryClient, {
    queryFn: server.queryFn,
    queryKey: ["whoami"],
  });
  const unsubscribe = observer.subscribe(() => {});
  const answered: string[] = [];
  try {
    await settle();
    server.answer();
    await settle();

    onlineManager.setOnline(false);
    const first = askSignInAgain(queryClient).then(() => answered.push("first"));
    await settle();
    const second = askSignInAgain(queryClient).then(() => answered.push("second"));
    await settle();
    expect({
      answered,
      check: queryClient.getQueryState(["whoami"])?.fetchStatus,
      requests: server.requests(),
    }).toEqual({ answered: [], check: "paused", requests: 1 });

    server.write("bob");
    onlineManager.setOnline(true);
    await settle();
    expect({ answered, requests: server.requests() }).toEqual({ answered: [], requests: 2 });
    server.answer();
    await Promise.all([first, second]);
    expect({
      answered: answered.length,
      login: queryClient.getQueryData<string>(["whoami"]),
    }).toEqual({ answered: 2, login: "bob" });
  } finally {
    onlineManager.setOnline(true);
    unsubscribe();
    queryClient.unmount();
  }
});

test("each attempt of a read tells the attempt listeners its query's hash once, and the read answers what its function returned", async () => {
  const queryClient = new DispatchQueryClient({
    defaultOptions: { queries: { retry: 1, retryDelay: QUERY_RETRY_DELAY_MS } },
  });
  const told: string[] = [];
  const stop = queryClient.onAttempt((queryHash) => told.push(queryHash));
  const answer = { projects: ["CORE"] };
  const asked: unknown[] = [];
  // The first attempt is refused, and the retry answers.
  const observer = new QueryObserver(queryClient, {
    queryFn: async ({ queryKey }) => {
      asked.push(queryKey);
      if (asked.length === 1) throw new ApiError(503, { error: "service unavailable" });
      return answer;
    },
    queryKey: ["projects"],
  });
  jest.useFakeTimers();
  const unsubscribe = observer.subscribe(() => {});
  try {
    await settle();
    const hash = '["projects"]';
    expect(queryClient.getQueryCache().find({ queryKey: ["projects"] })?.queryHash).toBe(hash);
    expect(told).toEqual([hash]);
    expect(observer.getCurrentResult().failureCount).toBe(1);

    jest.advanceTimersByTime(QUERY_RETRY_DELAY_MS);
    await settle();
    expect(asked).toEqual([["projects"], ["projects"]]);
    expect(told).toEqual([hash, hash]);
    expect(observer.getCurrentResult().data).toBe(answer);

    // A query that does not run, and one with no function of its own, are left as they are.
    const skipped = queryClient.defaultQueryOptions({ queryFn: skipToken, queryKey: ["skipped"] });
    expect(skipped.queryFn).toBe(skipToken);
    expect(skipped.enabled).toBe(false);
    expect(queryClient.defaultQueryOptions({ queryKey: ["bare"] }).queryFn).toBeUndefined();
  } finally {
    jest.useRealTimers();
    unsubscribe();
    stop();
    queryClient.clear();
  }
});

test("an attempt listener that throws fails no read: the read answers, and the other listeners are told", async () => {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const told: string[] = [];
  const thrown: unknown[] = [];
  const failure = new Error("listener");
  const stopFirst = queryClient.onAttempt(() => {
    throw failure;
  });
  const stopSecond = queryClient.onAttempt((queryHash) => told.push(queryHash));
  const microtask = spyOn(globalThis, "queueMicrotask").mockImplementation((callback) => {
    try {
      callback();
    } catch (error) {
      thrown.push(error);
    }
  });
  try {
    const answer = await queryClient.fetchQuery({
      queryFn: async () => "answered",
      queryKey: ["projects"],
    });
    expect(answer).toBe("answered");
    expect(told).toEqual(['["projects"]']);
    expect(thrown).toEqual([failure]);
  } finally {
    microtask.mockRestore();
    stopFirst();
    stopSecond();
    queryClient.clear();
  }
});

/** Dispatch's refusal of a search whose statement ran past its bound, and of one its database was
 *  too busy to take. */
const searchTimedOut = new ApiError(503, {
  code: "SEARCH_TIMEOUT",
  error:
    "the search did not finish within its 15s bound, so its result is unknown: this is not an empty result",
});
const databaseBusy = new ApiError(503, { code: "DATABASE_BUSY", error: "the database is busy" });

// A search that ran past the server's bound is never sent again on its own, at an interval
// either: polled every second, a search answered `503 SEARCH_TIMEOUT` asks once, and one refused
// for any other reason asks at every interval, as every polled read does.
test("a polled search answered 503 SEARCH_TIMEOUT asks once, and one answered 503 DATABASE_BUSY at every interval", async () => {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const asked = { busy: 0, timedOut: 0 };
  const polled = (queryKey: string[], ask: () => void, refusal: ApiError) =>
    new QueryObserver(queryClient, {
      queryFn: async () => {
        ask();
        throw refusal;
      },
      queryKey,
      refetchInterval: 1_000,
      refetchIntervalInBackground: true,
    });
  const observers = [
    polled(["search", "astrolabe"], () => (asked.timedOut += 1), searchTimedOut),
    polled(["search", "sextant"], () => (asked.busy += 1), databaseBusy),
  ];
  jest.useFakeTimers();
  const unsubscribes = observers.map((observer) => observer.subscribe(() => {}));
  try {
    await settle();
    expect(asked).toEqual({ busy: 1, timedOut: 1 });
    for (let interval = 0; interval < 5; interval += 1) {
      jest.advanceTimersByTime(1_000);
      await settle();
    }
    expect(asked).toEqual({ busy: 6, timedOut: 1 });
  } finally {
    jest.useRealTimers();
    for (const unsubscribe of unsubscribes) unsubscribe();
    queryClient.clear();
  }
});

// Neither refetch nor invalidation repeats a timed-out search, including when no observer
// renders it. Both a 503 SEARCH_TIMEOUT and a marked keyword answer hold the search.
// A busy error does not hold it.
test("refetch and invalidation skip searches that timed out even if keyword fallback found hits", async () => {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const asked = { busy: 0, fallback: 0, timedOut: 0 };
  try {
    await queryClient
      .fetchQuery({
        queryFn: async () => {
          asked.timedOut += 1;
          throw searchTimedOut;
        },
        queryKey: ["search", "astrolabe"],
      })
      .catch(() => undefined);
    await queryClient
      .fetchQuery({
        queryFn: async () => {
          asked.busy += 1;
          throw databaseBusy;
        },
        queryKey: ["search", "sextant"],
      })
      .catch(() => undefined);
    await queryClient.fetchQuery({
      queryFn: async () => {
        asked.fallback += 1;
        return { degraded: "meaning_timeout", results: [{ id: "ACME-1" }], total: 1 };
      },
      queryKey: ["search", "navigation"],
    });
    expect(asked).toEqual({ busy: 1, fallback: 1, timedOut: 1 });

    await queryClient.refetchQueries();
    expect(asked).toEqual({ busy: 2, fallback: 1, timedOut: 1 });

    await queryClient.invalidateQueries({ refetchType: "all" });
    expect(asked).toEqual({ busy: 3, fallback: 1, timedOut: 1 });
  } finally {
    queryClient.clear();
  }
});

// An invalidation made while a read is out asks once more when that read settles (`#refetch`),
// but not once a search's read answers that it ran past the server's bound.
test("an invalidation made while a search is out asks again once it settles, but not once it answered 503 SEARCH_TIMEOUT", async () => {
  const asked = { busy: 0, timedOut: 0 };
  for (const [name, refusal] of [
    ["busy", databaseBusy],
    ["timedOut", searchTimedOut],
  ] as const) {
    const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    const out: ((error: ApiError) => void)[] = [];
    const observer = new QueryObserver(queryClient, {
      queryFn: () => {
        const { promise, reject } = Promise.withResolvers<string>();
        out.push(reject);
        return promise;
      },
      queryKey: ["search", "astrolabe"],
    });
    const unsubscribe = observer.subscribe(() => {});
    try {
      await settle();
      void queryClient.invalidateQueries({ queryKey: ["search"] });
      await settle();
      out[0]?.(refusal);
      await settle();
      asked[name] = out.length;
    } finally {
      for (const reject of out.slice(1)) reject(databaseBusy);
      unsubscribe();
      queryClient.clear();
    }
  }
  expect(asked).toEqual({ busy: 2, timedOut: 1 });
});

// A search whose refetch answered `503 SEARCH_TIMEOUT` over its hits is held
// (`heldAfterSearchTimeout`) until the reader asks again. A post's correction put over the
// reader's read (`replaceQueryData`) cancels it, and the cancel puts the timeout back with the
// state from before that read; the reader asked all the same, so the search is asked once more,
// and its answer lands.
test("a search the reader asks again after 503 SEARCH_TIMEOUT is asked once more when a value is put over that read, and its answer lands", async () => {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const out: { resolve: (hits: string) => void; reject: (error: ApiError) => void }[] = [];
  const observer = new QueryObserver(queryClient, {
    queryFn: () => {
      const read = Promise.withResolvers<string>();
      out.push(read);
      return read.promise;
    },
    queryKey: ["search", "astrolabe"],
  });
  const unsubscribe = observer.subscribe(() => {});
  try {
    await settle();
    out[0]?.resolve("hits");
    await settle();
    void queryClient.invalidateQueries({ queryKey: ["search"] });
    await settle();
    out[1]?.reject(searchTimedOut);
    await settle();
    expect(queryClient.getQueryState(["search", "astrolabe"])?.fetchFailureReason).toBe(
      searchTimedOut
    );

    // The reader asks again, and a post in the hits is edited while that read is out.
    void observer.refetch();
    await settle();
    expect(out).toHaveLength(3);
    replaceQueryData<string>(queryClient, ["search", "astrolabe"], "hits, one edited");
    expect(queryClient.getQueryData<string>(["search", "astrolabe"])).toBe("hits, one edited");
    await settle();
    expect(out).toHaveLength(4);

    // The cancelled read's answer is dropped, and the one asked after the edit lands.
    out[2]?.resolve("hits before the edit");
    out[3]?.resolve("hits after the edit");
    await settle();
    expect(queryClient.getQueryData<string>(["search", "astrolabe"])).toBe("hits after the edit");
    expect(out).toHaveLength(4);
  } finally {
    unsubscribe();
    queryClient.clear();
  }
});

// A local correction cancels a read that started after marked hits. Restart the reader's
// request once so the answer includes changes that arrived before the correction.
test("a post correction restarts a manual search that followed marked keyword hits", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const queryKey = ["search", "astrolabe"];
  type Result = { degraded?: string; text: string };
  const pending: ((data: Result) => void)[] = [];
  const observer = new QueryObserver(client, {
    queryFn: () => {
      const { promise, resolve } = Promise.withResolvers<Result>();
      pending.push(resolve);
      return promise;
    },
    queryKey,
  });
  const unsubscribe = observer.subscribe(() => {});
  try {
    await settle();
    const marked = { degraded: "meaning_timeout", text: "keyword hit" };
    pending[0]?.(marked);
    await settle();
    void observer.refetch();
    await settle();
    expect(pending).toHaveLength(2);
    replaceQueryData(client, queryKey, { ...marked, text: "edited keyword hit" });
    await settle();
    expect(pending).toHaveLength(3);
    pending[1]?.({ text: "old hit" });
    pending[2]?.({ text: "new hit" });
    await settle();
    expect(client.getQueryData<Result>(queryKey)).toEqual({ text: "new hit" });
    expect(pending).toHaveLength(3);
  } finally {
    unsubscribe();
    client.clear();
  }
});

// A post's correction that lands on a search held after `503 SEARCH_TIMEOUT` while no read of it
// is out is a write by hand (`replaceQueryData`), which keeps the timeout but marks the query
// fresh for the app's 30 s `staleTime`. The write marks it stale again, so the reader who opens
// the bar again and types the words, or types the same words again, straight after the
// correction, asks for the search once. A letter typed and deleted is a search of other words, so
// the row counts the requests by the words they ask for.
test("a search held after 503 SEARCH_TIMEOUT that a value is put into with no read out is asked once when the bar is opened again and its words typed, and once when they are typed again", async () => {
  const asked: Record<string, Record<string, number>> = {};
  for (const act of ["reopened", "retyped"] as const) {
    const queryClient = new DispatchQueryClient({
      defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
    });
    const sent: Record<string, number> = {};
    const out: { resolve: (hits: string) => void; reject: (error: ApiError) => void }[] = [];
    const search = (words: string) => ({
      queryFn: () => {
        sent[words] = (sent[words] ?? 0) + 1;
        const read = Promise.withResolvers<string>();
        out.push(read);
        return read.promise;
      },
      queryKey: ["search", words],
    });
    const observer = new QueryObserver(queryClient, search("astrolabe"));
    const unsubscribes = [observer.subscribe(() => {})];
    try {
      await settle();
      out[0]?.resolve("hits");
      await settle();
      void queryClient.invalidateQueries({ queryKey: ["search"] });
      await settle();
      out[1]?.reject(searchTimedOut);
      await settle();

      // A post in the hits is edited while no read of them is out: the hits take the edit, and
      // the search stays held.
      replaceQueryData<string>(queryClient, ["search", "astrolabe"], "hits, one edited");
      expect(queryClient.getQueryData<string>(["search", "astrolabe"])).toBe("hits, one edited");
      expect(queryClient.getQueryState(["search", "astrolabe"])?.fetchFailureReason).toBe(
        searchTimedOut
      );

      if (act === "reopened") {
        // The bar is closed, and opened again with the words typed: a new observer of the query.
        unsubscribes.shift()?.();
        unsubscribes.push(new QueryObserver(queryClient, search("astrolabe")).subscribe(() => {}));
      } else {
        // A letter typed and deleted brings the observer back to the query.
        observer.setOptions(search("astrolabes"));
        observer.setOptions(search("astrolabe"));
      }
      await settle();
      asked[act] = { ...sent };
    } finally {
      for (const unsubscribe of unsubscribes) unsubscribe();
      queryClient.clear();
    }
  }
  expect(asked).toEqual({
    reopened: { astrolabe: 3 },
    retyped: { astrolabe: 3, astrolabes: 1 },
  });
});

// The stale mark that write leaves sends nothing on its own: with no act of the reader's after
// the correction, neither the tab's focus, the network's return, `refetchQueries` nor an
// invalidation of every query sends the held search, while a search refused for another reason,
// stale since its refusal, is sent by each.
test("a search held after 503 SEARCH_TIMEOUT that a value is put into with no read out is sent again by neither focus, reconnect, refetchQueries nor an invalidation of every query", async () => {
  const queryClient = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  // Mounted, as the page's provider mounts it, so its queries hear the tab's focus and the network.
  queryClient.mount();
  const asked = { busy: 0, timedOut: 0 };
  const out: { resolve: (hits: string) => void; reject: (error: ApiError) => void }[] = [];
  const observers = [
    new QueryObserver(queryClient, {
      queryFn: () => {
        asked.timedOut += 1;
        const read = Promise.withResolvers<string>();
        out.push(read);
        return read.promise;
      },
      queryKey: ["search", "astrolabe"],
    }),
    new QueryObserver(queryClient, {
      queryFn: async (): Promise<string> => {
        asked.busy += 1;
        throw databaseBusy;
      },
      queryKey: ["search", "sextant"],
    }),
  ];
  const unsubscribes = observers.map((observer) => observer.subscribe(() => {}));
  try {
    await settle();
    out[0]?.resolve("hits");
    await settle();
    void queryClient.invalidateQueries({ queryKey: ["search", "astrolabe"] });
    await settle();
    out[1]?.reject(searchTimedOut);
    await settle();
    replaceQueryData<string>(queryClient, ["search", "astrolabe"], "hits, one edited");
    expect(asked).toEqual({ busy: 1, timedOut: 2 });

    focusManager.setFocused(false);
    focusManager.setFocused(true);
    await settle();
    expect(asked).toEqual({ busy: 2, timedOut: 2 });

    onlineManager.setOnline(false);
    onlineManager.setOnline(true);
    await settle();
    expect(asked).toEqual({ busy: 3, timedOut: 2 });

    await queryClient.refetchQueries();
    expect(asked).toEqual({ busy: 4, timedOut: 2 });

    await queryClient.invalidateQueries();
    expect(asked).toEqual({ busy: 5, timedOut: 2 });
  } finally {
    focusManager.setFocused(undefined);
    onlineManager.setOnline(true);
    for (const unsubscribe of unsubscribes) unsubscribe();
    queryClient.unmount();
    queryClient.clear();
  }
});

/**
 * When each request of one read went out, in ms after the first, through main.tsx's retry options
 * and the real API client, with every response a 503 refusal carrying `headers`. The clock is
 * fake and stops at each timer until the observation window ends.
 */
async function refusedReadStarts(
  headers: Record<string, string>,
  ms: number,
  code = "OVERLOADED"
): Promise<number[]> {
  const starts: number[] = [];
  const client = createApiClient(async () => {
    starts.push(Date.now());
    return Response.json({ code, error: "busy" }, { headers, status: 503 });
  });
  const queryClient = new DispatchQueryClient({
    defaultOptions: {
      queries: {
        retry: (failureCount, error) => failureCount < 2 && isRetryableQueryError(error),
        retryDelay: queryRetryDelay,
      },
    },
  });
  let windowTimer: ReturnType<typeof setTimeout> | undefined;
  jest.useFakeTimers();
  try {
    void queryClient
      .fetchQuery({
        queryFn: () => client.search("navigation"),
        queryKey: ["search", "navigation"],
      })
      .catch(() => undefined);
    let windowEnded = false;
    windowTimer = setTimeout(() => {
      windowEnded = true;
    }, ms);
    while (!windowEnded) {
      await settle();
      jest.advanceTimersToNextTimer();
    }
    await settle();
  } finally {
    clearTimeout(windowTimer);
    jest.useRealTimers();
    queryClient.clear();
  }
  return starts.map((start) => start - (starts[0] ?? start));
}

test("a read refused with Retry-After: 2 is retried no sooner than 2 s later and before 4 s", async () => {
  for (const draw of [0, 0.9999]) {
    const random = spyOn(Math, "random").mockReturnValue(draw);
    try {
      const starts = await refusedReadStarts({ "Retry-After": "2" }, 4_100);
      expect(starts[1]).toBeGreaterThanOrEqual(2_000);
      expect(starts[1]).toBeLessThan(4_000);
    } finally {
      random.mockRestore();
    }
  }
});

test("a busy search honors Retry-After and stops after two retries", async () => {
  const random = spyOn(Math, "random").mockReturnValue(0);
  try {
    expect(await refusedReadStarts({ "Retry-After": "1" }, 4_100, "SEARCH_BUSY")).toEqual([
      0, 1_000, 2_000,
    ]);
  } finally {
    random.mockRestore();
  }
});

test("a read refused without Retry-After is retried at 500 ms", async () => {
  const starts = await refusedReadStarts({}, 700);
  expect(starts[1]).toBeGreaterThanOrEqual(500);
  expect(starts[1]).toBeLessThan(510);
});

test("a read refused with a Retry-After longer than a minute still retries within a minute", () => {
  // A proxy in front of Dispatch may answer a day, or more than setTimeout can hold, with a 503 that
  // carries no Dispatch code; a page read that waits that long shows its spinner with no error and
  // no Retry for days.
  for (const seconds of [86_400, 4_294_968]) {
    const refusal = new ApiError(503, { error: "service unavailable" }, seconds * 1_000);
    for (const draw of [0, 0.9999]) {
      const wait = queryRetryDelay(0, refusal, () => draw);
      expect(wait).toBeGreaterThan(0);
      expect(wait).toBeLessThanOrEqual(60_000);
    }
  }
});

test("the sign-in check's EVENT_HEAD_UNAVAILABLE is asked again without limit, every other 503 twice", () => {
  // EVENT_HEAD_UNAVAILABLE ends on its own once the event write holding it does; a failed read of
  // Dispatch's database (EVENT_HEAD_READ_FAILED) may not, so it ends at the page's error and Retry.
  const unproven = new ApiError(503, { code: "EVENT_HEAD_UNAVAILABLE", error: "ask again" });
  const readFailed = new ApiError(503, { code: "EVENT_HEAD_READ_FAILED", error: "unreadable" });
  for (const failures of [0, 2, 3, 50]) {
    expect(queryRetry(failures, unproven)).toBe(true);
  }
  for (const refusal of [readFailed, new ApiError(503, { error: "service unavailable" })]) {
    expect(queryRetry(0, refusal)).toBe(true);
    expect(queryRetry(1, refusal)).toBe(true);
    expect(queryRetry(2, refusal)).toBe(false);
  }
  expect(queryRetryDelay(0, unproven)).toBe(500);
  expect(queryRetryDelay(4, unproven)).toBe(5_000);
  expect(queryRetryDelay(4, readFailed)).toBe(500);
});

/**
 * A Dispatch that answers every read with the sign-in check's body, its `login` naming how many
 * requests it had been sent by then, and keeps the read purpose each request names
 * (`Dispatch-Web-Read`): the client a `DispatchQueryClient` built over it hands each fetch's
 * query function, bound to that fetch's read (`readerOf`). `refuse(n)` answers the next `n`
 * requests `503`; while `hold(true)` holds, each request waits until `release()` answers the
 * oldest one held.
 */
function purposeServer() {
  const named: string[] = [];
  const held: (() => void)[] = [];
  let holding = false;
  let refusing = 0;
  const api = createApiClient(async (_path, init) => {
    named.push(new Headers(init?.headers).get("Dispatch-Web-Read") ?? "none");
    const request = named.length;
    const refused = refusing > 0;
    if (refused) refusing -= 1;
    if (holding) {
      const { promise, resolve } = Promise.withResolvers<void>();
      held.push(resolve);
      await promise;
    }
    return refused
      ? Response.json({ error: "service unavailable" }, { status: 503 })
      : Response.json({ event_head: "0", kind: "user", login: `alice-${request}` });
  });
  return {
    api,
    hold: (on: boolean) => {
      holding = on;
    },
    named,
    refuse: (count: number) => {
      refusing = count;
    },
    release: () => held.shift()?.(),
  };
}

/** A query function that reads the sign-in check through the client its fetch is bound to. */
function readsWhoAmI(context: QueryFunctionContext) {
  return readerOf(context).whoAmI();
}

/** Subscribes an observer of `queryKey` that reads through its bound client, as a mounted
 *  component's `useQuery` does, and answers its unsubscribe. */
function mounted(queryClient: QueryClient, queryKey: readonly unknown[]): () => void {
  return new QueryObserver(queryClient, { queryFn: readsWhoAmI, queryKey }).subscribe(() => {});
}

// A fetch's purpose is decided once, as its query function is first called, and kept for that
// fetch: its retry, which TanStack makes later within the same fetch, and every page an infinite
// query reads in one fetch, the second and third after the first has answered, name the purpose
// its first attempt named. Here that is a person's (`prefetchQuery`, `fetchInfiniteQuery`), whose
// call is over long before the retry and the later pages go out, so a purpose decided again at
// each of them would be the page's own.
test("a fetch's retries and every page of an infinite query name the purpose of its first attempt", async () => {
  jest.useFakeTimers();
  const server = purposeServer();
  const queryClient = new DispatchQueryClient({
    api: server.api,
    defaultOptions: { queries: { retry: 1, retryDelay: QUERY_RETRY_DELAY_MS } },
  });
  try {
    server.refuse(1);
    void queryClient.prefetchQuery({ queryFn: readsWhoAmI, queryKey: ["whoami"] });
    await settle();
    expect(server.named).toEqual(["interactive"]);
    jest.advanceTimersByTime(QUERY_RETRY_DELAY_MS);
    await settle();
    expect(server.named).toEqual(["interactive", "interactive"]);
    expect(queryClient.getQueryData(["whoami"])).toMatchObject({ login: "alice-2" });

    const pages = await queryClient.fetchInfiniteQuery({
      getNextPageParam: (last: number) => (last < 3 ? last + 1 : undefined),
      initialPageParam: 1,
      pages: 3,
      queryFn: (context) =>
        readerOf(context)
          .whoAmI()
          .then(() => context.pageParam),
      queryKey: ["pages"],
    });
    expect(pages).toEqual({ pageParams: [1, 2, 3], pages: [1, 2, 3] });
    expect(server.named).toEqual(Array(5).fill("interactive"));
  } finally {
    jest.useRealTimers();
    queryClient.clear();
  }
});

// A fetch that names no purpose of its own - a mount, TanStack's focus and reconnect refetches -
// reads `initial` while the page's first load lasts, and `background` after it. The
// page-load scope opens as the page loads (`main.tsx`) and closes once every read it took has
// answered and none has joined them for `READ_SCOPE_QUIET_MS`: a read still out holds it open
// however long it takes, and a mount inside the quiet wait joins it. Once closed it stays closed:
// an event's refresh after the load is the scheduler's background read, and asking to open the
// scope again opens nothing.
test("a fetch that names no purpose reads initial while the page-load scope is open and background once it has closed, and nothing opens it again", async () => {
  jest.useFakeTimers();
  const server = purposeServer();
  const queryClient = new DispatchQueryClient({
    api: server.api,
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  const observers: (() => void)[] = [];
  try {
    openPageLoadScope(queryClient);
    observers.push(mounted(queryClient, ["whoami"]), mounted(queryClient, ["user-agent-state"]));
    await settle();
    jest.advanceTimersByTime(READ_SCOPE_QUIET_MS - 1);
    observers.push(mounted(queryClient, ["issue", "CORE-1"]));
    await settle();
    expect(server.named).toEqual(["initial", "initial", "initial"]);

    // A read that takes longer than the quiet wait holds the scope open until it answers.
    server.hold(true);
    jest.advanceTimersByTime(READ_SCOPE_QUIET_MS - 1);
    observers.push(mounted(queryClient, ["issue-comments", "CORE-1"]));
    await settle();
    jest.advanceTimersByTime(READ_SCOPE_QUIET_MS * 3);
    observers.push(mounted(queryClient, ["issue-asks", "CORE-1"]));
    await settle();
    expect(server.named.slice(3)).toEqual(["initial", "initial"]);
    server.hold(false);
    server.release();
    server.release();
    await settle();

    jest.advanceTimersByTime(READ_SCOPE_QUIET_MS);
    observers.push(mounted(queryClient, ["issue-history", "CORE-1"]));
    await settle();
    jest.advanceTimersByTime(MIN_REFETCH_INTERVAL_MS);
    refreshQueries(queryClient, [{ exact: true, queryKey: ["issue", "CORE-1"] }]);
    await settle();
    openPageLoadScope(queryClient);
    observers.push(mounted(queryClient, ["issue-pins", "CORE-1"]));
    await settle();
    expect(server.named.slice(5)).toEqual(["background", "background", "background"]);
  } finally {
    jest.useRealTimers();
    for (const unsubscribe of observers) unsubscribe();
    queryClient.clear();
  }
});

// A person's click or key opens an interactive scope (`watchReadGestures`, which `main.tsx`
// installs on the page) by the closing rule of the page's load: the reads its press mounts - the
// thread a click opens, the drawer Shift+M opens - read `interactive`, and a mount once it has
// closed reads `background`. A key typed into a field opens none, so a read that typing leads to
// is the page's own unless its component says otherwise. Visibility and online events close an
// unowned scope at once, as these settled reads leave it, but not one a fetch or component holds.
// TanStack's automatic refetches declare background at the query cache even while a scope is open.
test("a person's click or key mounts reads that read interactive, and typing into a field, the page shown again or the network back leaves no scope open", async () => {
  jest.useFakeTimers();
  const server = purposeServer();
  const queryClient = new DispatchQueryClient({
    api: server.api,
    defaultOptions: { queries: { retry: false } },
  });
  const stop = watchReadGestures(queryClient, window);
  const field = document.body.appendChild(document.createElement("textarea"));
  const observers: (() => void)[] = [];
  try {
    observers.push(mounted(queryClient, ["issues", "pinned"]));
    await settle();
    field.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "a" }));
    observers.push(mounted(queryClient, ["related", "a"]));
    await settle();
    document.body.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    observers.push(mounted(queryClient, ["thread", "CORE-1"]));
    await settle();
    jest.advanceTimersByTime(READ_SCOPE_QUIET_MS);
    observers.push(mounted(queryClient, ["issue", "CORE-2"]));
    await settle();
    document.body.dispatchEvent(
      new KeyboardEvent("keydown", { bubbles: true, key: "M", shiftKey: true })
    );
    observers.push(mounted(queryClient, ["issue-history", "CORE-1"]));
    await settle();
    window.dispatchEvent(new Event("online"));
    observers.push(mounted(queryClient, ["issue-pins", "CORE-1"]));
    await settle();
    document.body.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
    observers.push(mounted(queryClient, ["issue-asks", "CORE-1"]));
    await settle();

    expect(server.named).toEqual([
      "background",
      "background",
      "interactive",
      "background",
      "interactive",
      "background",
      "background",
    ]);
  } finally {
    jest.useRealTimers();
    stop();
    field.remove();
    for (const unsubscribe of observers) unsubscribe();
    queryClient.clear();
  }
});

// A person's press reads `interactive`: Show more (`fetchNextPage`, which names the page it
// fetches more of), the refetch their own write makes (`invalidateQueries`, as every imperative
// refetch the app makes reads unless its caller says otherwise), including the one
// `DispatchQueryClient` makes once a read already out settles, and a Retry (`refetch`, inside the
// press's scope). An automatic caller of the same refetch says `background` (`readInBackground`).
test("Show more, an own write's refetch, its refetch after a running read included, and a Retry read interactive, and an automatic refetch reads background", async () => {
  const server = purposeServer();
  const queryClient = new DispatchQueryClient({
    api: server.api,
    defaultOptions: { queries: { retry: false } },
  });
  const history = new InfiniteQueryObserver(queryClient, {
    getNextPageParam: (last: number) => last + 1,
    initialPageParam: 1,
    queryFn: (context) =>
      readerOf(context)
        .whoAmI()
        .then(() => context.pageParam),
    queryKey: ["issue-history", "CORE-1"],
  });
  const observers = [history.subscribe(() => {})];
  const stop = watchReadGestures(queryClient, window);
  try {
    await settle();
    await history.fetchNextPage();
    expect(server.named.splice(0)).toEqual(["background", "interactive"]);

    observers.push(mounted(queryClient, ["inbox"]));
    await settle();
    await queryClient.invalidateQueries({ queryKey: ["inbox"] });
    await readInBackground(queryClient, () =>
      queryClient.invalidateQueries({ queryKey: ["inbox"] })
    );
    expect(server.named.splice(0)).toEqual(["background", "interactive", "background"]);

    server.hold(true);
    observers.push(mounted(queryClient, ["issues", "pinned"]));
    await settle();
    const invalidated = queryClient.invalidateQueries({ queryKey: ["issues", "pinned"] });
    await settle();
    server.hold(false);
    server.release();
    await invalidated;
    expect(server.named.splice(0)).toEqual(["background", "interactive"]);

    server.refuse(1);
    const failing = new QueryObserver(queryClient, {
      queryFn: readsWhoAmI,
      queryKey: ["projects"],
    });
    observers.push(failing.subscribe(() => {}));
    await settle();
    expect(failing.getCurrentResult().isError).toBe(true);
    document.body.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    await failing.refetch();
    expect(server.named.splice(0)).toEqual(["background", "interactive"]);
  } finally {
    stop();
    for (const unsubscribe of observers) unsubscribe();
    queryClient.clear();
  }
});

// A person who opens a thread the page already holds, and hovers over a reference it already
// holds, starts no read: each finds the cache fresh. Nothing of either outlives it - no purpose
// of a person's is left behind for a later fetch to take - so when an event then refreshes both,
// both reads are the page's own and read `background`.
test("opening a cached thread and hovering over a cached reference leave nothing behind, and an event's refetch of each reads background", async () => {
  const server = purposeServer();
  const queryClient = new DispatchQueryClient({
    api: server.api,
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  const user = { event_head: "0", kind: "user", login: "alice" };
  queryClient.setQueryData(["thread", "CORE-1"], user);
  queryClient.setQueryData(["issue-summary", "CORE-2"], user);
  // The reference, drawn on the page; the thread, drawn by the click that opens it.
  const observers = [mounted(queryClient, ["issue-summary", "CORE-2"])];
  const stop = watchReadGestures(queryClient, window);
  try {
    document.body.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    observers.push(mounted(queryClient, ["thread", "CORE-1"]));
    await queryClient.prefetchQuery({
      queryFn: readsWhoAmI,
      queryKey: ["issue-summary", "CORE-2"],
    });
    await settle();
    expect(server.named).toEqual([]);

    refreshQueries(queryClient, [
      { exact: true, queryKey: ["thread", "CORE-1"] },
      { exact: true, queryKey: ["issue-summary", "CORE-2"] },
    ]);
    await settle();
    expect(server.named).toEqual(["background", "background"]);
  } finally {
    stop();
    for (const unsubscribe of observers) unsubscribe();
    queryClient.clear();
  }
});

// The wrapper adds the bound client to the very context TanStack made, and reads nothing else of
// it: TanStack counts a read of its `signal` as the query function taking charge of cancelling
// its own request, and then cancels the fetch, and puts back the state from before it, once its
// last observer leaves. A query function that never reads its signal - and Dispatch's read it
// only to pass it on - keeps its fetch running: an event's refresh whose observer leaves while it
// is out still lands its answer.
test("a query function is handed TanStack's own context with its signal unread, and a refresh whose last observer leaves lands its answer", async () => {
  jest.useFakeTimers();
  const server = purposeServer();
  const queryClient = new DispatchQueryClient({
    api: server.api,
    defaultOptions: { queries: { retry: false } },
  });
  let signalReads = 0;
  let handed: unknown;
  const { queryFn } = queryClient.defaultQueryOptions({
    queryFn: (context: QueryFunctionContext) => {
      handed = context;
      return readerOf(context).whoAmI();
    },
    queryKey: ["projects"],
  });
  // Made as TanStack makes it (`addSignalProperty` in query-core's `query.ts`): its signal an
  // enumerable getter, here one that counts its reads.
  const made: Omit<QueryFunctionContext<string[]>, "signal"> = {
    client: queryClient,
    meta: undefined,
    queryKey: ["projects"],
  };
  Object.defineProperty(made, "signal", {
    enumerable: true,
    get: () => {
      signalReads += 1;
      return new AbortController().signal;
    },
  });
  const context = made as QueryFunctionContext<string[]>;
  const unsubscribe = mounted(queryClient, ["issue", "CORE-1"]);
  try {
    if (typeof queryFn !== "function") throw new Error("the query has no function of its own");
    await queryFn(context);
    expect({ handed: handed === context, signalReads }).toEqual({ handed: true, signalReads: 0 });

    await settle();
    jest.advanceTimersByTime(MIN_REFETCH_INTERVAL_MS);
    server.hold(true);
    refreshQueries(queryClient, [{ exact: true, queryKey: ["issue", "CORE-1"] }]);
    await settle();
    unsubscribe();
    server.hold(false);
    server.release();
    await settle();
    expect(server.named).toEqual(["background", "background", "background"]);
    expect(queryClient.getQueryState(["issue", "CORE-1"])).toMatchObject({
      data: { login: "alice-3" },
      fetchStatus: "idle",
      status: "success",
    });
  } finally {
    jest.useRealTimers();
    unsubscribe();
    queryClient.clear();
  }
});

// A background read waiting for admission (task T5 builds that wait; here the query function holds
// on a promise of the test's before it reads) is promoted by a person's read of the same query,
// which meets it rather than starting another: the hook the wait listens to fires
// (`ReadOwner.promoted`), once however often a person asks, and the read, once it goes out, names
// `interactive`. A background read no person asked for still names `background`.
test("an interactive read that meets a background read still waiting promotes it: the hook fires and the attempt names interactive", async () => {
  const server = purposeServer();
  const queryClient = new DispatchQueryClient({
    api: server.api,
    defaultOptions: { queries: { retry: false } },
  });
  const admission = Promise.withResolvers<void>();
  const promoted: unknown[] = [];
  const purposes: string[] = [];
  const waitsForAdmission = async (context: QueryFunctionContext) => {
    const reader = readerOf(context);
    const read = readContextOf(context);
    purposes.push(read.purpose);
    read.query?.promoted.addEventListener("abort", () => promoted.push(context.queryKey[1]));
    await admission.promise;
    return reader.whoAmI();
  };
  const observers = [
    new QueryObserver(queryClient, {
      queryFn: waitsForAdmission,
      queryKey: ["issue", "CORE-1"],
    }).subscribe(() => {}),
    new QueryObserver(queryClient, {
      queryFn: waitsForAdmission,
      queryKey: ["issue", "CORE-2"],
    }).subscribe(() => {}),
  ];
  try {
    await settle();
    expect({ promoted, purposes }).toEqual({
      promoted: [],
      purposes: ["background", "background"],
    });
    void queryClient.prefetchQuery({ queryFn: waitsForAdmission, queryKey: ["issue", "CORE-1"] });
    void queryClient.prefetchQuery({ queryFn: waitsForAdmission, queryKey: ["issue", "CORE-1"] });
    await settle();
    expect({ promoted, purposes }).toEqual({
      promoted: ["CORE-1"],
      purposes: ["background", "background"],
    });

    admission.resolve();
    await settle();
    expect(server.named).toEqual(["interactive", "background"]);
  } finally {
    for (const unsubscribe of observers) unsubscribe();
    queryClient.clear();
  }
});

// A read waiting for admission whose query leaves the cache - removed, or every query removed at a
// sign-out - is released (`ReadOwner.released`), so the wait listening to it ends without sending;
// a read of a query still held is not.
test("a waiting read is released when its query leaves the cache", async () => {
  const server = purposeServer();
  const queryClient = new DispatchQueryClient({
    api: server.api,
    defaultOptions: { queries: { retry: false } },
  });
  const owners = new Map<unknown, AbortSignal | undefined>();
  const waits = async (context: QueryFunctionContext) => {
    owners.set(context.queryKey[1], readContextOf(context).query?.released);
    return new Promise<never>(() => {});
  };
  const observers = ["CORE-1", "CORE-2"].map((key) =>
    new QueryObserver(queryClient, { queryFn: waits, queryKey: ["issue", key] }).subscribe(() => {})
  );
  try {
    await settle();
    queryClient.removeQueries({ exact: true, queryKey: ["issue", "CORE-1"] });
    expect({
      held: owners.get("CORE-2")?.aborted,
      removed: owners.get("CORE-1")?.aborted,
    }).toEqual({ held: false, removed: true });
    expect(server.named).toEqual([]);
  } finally {
    for (const unsubscribe of observers) unsubscribe();
    queryClient.clear();
  }
});

// The sign-in check is read again for news no one asked for at that moment - a refused socket,
// another tab's sign-in (`askSignInAgain`'s callers that name no read) - so it reads in the
// background.
test("asking for the sign-in check again reads it in the background", async () => {
  const server = purposeServer();
  const queryClient = new DispatchQueryClient({
    api: server.api,
    defaultOptions: { queries: { retry: false } },
  });
  const unsubscribe = mounted(queryClient, ["whoami"]);
  try {
    await settle();
    await askSignInAgain(queryClient);
    expect(server.named).toEqual(["background", "background"]);
  } finally {
    unsubscribe();
    queryClient.clear();
  }
});

// A person's ask of the sign-in check - a write answered 401 holds its next attempt on it - that a
// background ask replaces while its check is out (a refused socket, another tab's sign-in) waits on
// the newer check, a background read. Here the budget admits nothing: the person's ask promotes
// that check (`promoteFetchOut`), which goes at once and names `interactive`, takes no start of the
// budget's, and lets the person's ask answer.
test("a person's ask of the sign-in check whose check a background ask replaced answers past a budget that admits nothing, the replacing check named interactive", async () => {
  jest.useFakeTimers();
  // Each check is answered 200 ms after it is sent, so the background ask comes while the person's
  // check is out.
  const server = admittedServer(200);
  const queryClient = new DispatchQueryClient({
    api: server.api,
    defaultOptions: { queries: { retry: false } },
  });
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const unsubscribe = new QueryObserver(queryClient, {
    queryFn: readsWhoAmI,
    queryKey: ["whoami"],
    staleTime: Number.POSITIVE_INFINITY,
  }).subscribe(() => {});
  const answered: string[] = [];
  try {
    await settle();
    const person = askSignInAgain(queryClient, INTERACTIVE_READ).then(() => {
      answered.push("person");
    });
    await settle();
    expect(server.sent.map(({ read }) => read)).toEqual(["interactive"]);
    void askSignInAgain(queryClient).then(() => {
      answered.push("background");
    });
    await advance(1_000);
    expect({
      answered: [...answered].sort(),
      sent: server.sent.map(({ read }) => read),
      starts: server.held.starts(),
      waiting: server.held.waiting(),
    }).toEqual({
      answered: ["background", "person"],
      sent: ["interactive", "interactive"],
      starts: 0,
      waiting: 0,
    });
    await person;
  } finally {
    jest.useRealTimers();
    unsubscribe();
    queryClient.clear();
  }
});

// The same replacement while the browser is offline, as a live socket refused then makes it: the
// background ask cancels the person's check and starts its own, which the network pauses before
// its function runs. The person's ask still promotes that check, so once the network returns it
// goes at once as the person's read, past a budget that admits nothing, and the person's ask
// answers.
test("a person's ask of the sign-in check whose check a background ask replaced offline answers once the network returns, past a budget that admits nothing, the paused check named interactive", async () => {
  jest.useFakeTimers();
  const server = admittedServer(200);
  const queryClient = new DispatchQueryClient({
    api: server.api,
    defaultOptions: { queries: { retry: false } },
  });
  // Mounted, as the page's provider mounts it, so its queries hear the network come back.
  queryClient.mount();
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const unsubscribe = new QueryObserver(queryClient, {
    queryFn: readsWhoAmI,
    queryKey: ["whoami"],
    staleTime: Number.POSITIVE_INFINITY,
  }).subscribe(() => {});
  const answered: string[] = [];
  try {
    await settle();
    const person = askSignInAgain(queryClient, INTERACTIVE_READ).then(() => {
      answered.push("person");
    });
    await settle();
    expect(server.sent.map(({ read }) => read)).toEqual(["interactive"]);
    onlineManager.setOnline(false);
    void askSignInAgain(queryClient).then(() => {
      answered.push("background");
    });
    await advance(1_000);
    expect({
      answered,
      check: queryClient.getQueryState(["whoami"])?.fetchStatus,
      sent: server.sent.map(({ read }) => read),
    }).toEqual({ answered: [], check: "paused", sent: ["interactive"] });
    onlineManager.setOnline(true);
    await advance(1_000);
    expect({
      answered: [...answered].sort(),
      sent: server.sent.map(({ read }) => read),
      starts: server.held.starts(),
      waiting: server.held.waiting(),
    }).toEqual({
      answered: ["background", "person"],
      sent: ["interactive", "interactive"],
      starts: 0,
      waiting: 0,
    });
    await person;
  } finally {
    onlineManager.setOnline(true);
    jest.useRealTimers();
    unsubscribe();
    queryClient.unmount();
    queryClient.clear();
  }
});

// A read a write's hold gave up - cancelled while it waited, by a press that cancels it bare (a
// board move) - is read again once the hold ends (`holdBackReads`): as the person's read when
// their write's answer ends it, and as the page's own when its deadline or the write's live event
// does, which no one pressed.
test("a read a write's hold gave up is read again as the person's when the write's answer ends the hold, and in the background when its deadline or its event does", async () => {
  jest.useFakeTimers();
  try {
    for (const ending of ["answer", "deadline", "event"] as const) {
      const server = purposeServer();
      const queryClient = new DispatchQueryClient({
        api: server.api,
        defaultOptions: { queries: { retry: false } },
      });
      const unsubscribe = mounted(queryClient, ["user-state"]);
      try {
        await settle();
        const answered = holdBackReads(queryClient, {
          endsOn: (event) => event.type === "user_state.updated",
          keys: [["user-state"]],
        });
        void queryClient.invalidateQueries({ queryKey: ["user-state"] });
        await settle();
        void queryClient.cancelQueries({ queryKey: ["user-state"] });
        await settle();
        if (ending === "answer") answered();
        if (ending === "deadline") jest.advanceTimersByTime(SEND_DEADLINE_MS);
        if (ending === "event") hearLiveEvent(queryClient, snoozeEvent(), "alice");
        await settle();
        expect({ ending, named: server.named }).toEqual({
          ending,
          named: ["background", ending === "answer" ? "interactive" : "background"],
        });
      } finally {
        unsubscribe();
        queryClient.clear();
      }
    }
  } finally {
    jest.useRealTimers();
  }
});

// A fetch the network holds paused at its start (offline) calls its query function only once the
// network returns, long after the call that started it is over: it still names that call's
// purpose, here a person's prefetch.
test("a read the network paused at its start names the purpose of the call that started it when it goes out", async () => {
  const server = purposeServer();
  const queryClient = new DispatchQueryClient({
    api: server.api,
    defaultOptions: { queries: { retry: false } },
  });
  // Mounted, as the page's provider mounts it, so its queries hear the network come back.
  queryClient.mount();
  try {
    onlineManager.setOnline(false);
    void queryClient.prefetchQuery({ queryFn: readsWhoAmI, queryKey: ["issue-summary", "CORE-1"] });
    await settle();
    expect(server.named).toEqual([]);
    onlineManager.setOnline(true);
    await settle();
    expect(server.named).toEqual(["interactive"]);
  } finally {
    onlineManager.setOnline(true);
    queryClient.unmount();
    queryClient.clear();
  }
});

/** An admission a row lets requests through by hand (`grant`, the oldest first): what the page's
 *  client asks before each attempt of a background read, seen from outside, with no token in it
 *  until the row grants one. A request whose signal aborts leaves it and rejects with the signal's
 *  reason, as the page's does (`background-admission.ts`). `starts` counts the starts the client
 *  said it handed to transport (`Admission.started`), once each. */
function heldAdmission() {
  const waiting: { readonly admit: (admission: Admission) => void }[] = [];
  let starts = 0;
  const admission: ReadAdmission = {
    admit({ signal }) {
      if (signal?.aborted === true) return Promise.reject(signal.reason);
      const { promise, resolve, reject } = Promise.withResolvers<Admission>();
      const entry = { admit: resolve };
      waiting.push(entry);
      signal?.addEventListener(
        "abort",
        () => {
          const at = waiting.indexOf(entry);
          if (at === -1) return;
          waiting.splice(at, 1);
          reject(signal.reason);
        },
        { once: true }
      );
      return promise;
    },
  };
  return {
    admission,
    grant: () => {
      let handed = false;
      waiting.shift()?.admit({
        started: () => {
          if (!handed) starts += 1;
          handed = true;
        },
      });
    },
    starts: () => starts,
    waiting: () => waiting.length,
  };
}

/**
 * A Dispatch behind the browser's budget of background starts, as the page's client reaches it:
 * every background attempt of the client waits for `held` (`heldAdmission`) to let it start, and
 * the server answers each request `latencyMs` after it was sent - at once for none - with the
 * sign-in check's body, its `login` naming how many requests it had been sent by then, or `503`
 * for the next `refuse(n)`. `sent` keeps when each request went and the read it named.
 */
function admittedServer(latencyMs = 0) {
  const held = heldAdmission();
  const sent: { readonly at: number; readonly read: string | null }[] = [];
  let refusing = 0;
  const api = createApiClient(
    async (_path, init) => {
      sent.push({ at: Date.now(), read: new Headers(init?.headers).get("Dispatch-Web-Read") });
      const request = sent.length;
      const refused = refusing > 0;
      if (refused) refusing -= 1;
      if (latencyMs > 0) await sleep(latencyMs);
      return refused
        ? Response.json({ error: "service unavailable" }, { status: 503 })
        : Response.json({ event_head: "0", kind: "user", login: `alice-${request}` });
    },
    undefined,
    sleep,
    "initial",
    held.admission
  );
  return {
    api,
    held,
    refuse: (count: number) => {
      refusing = count;
    },
    sent,
  };
}

/** Moves the fake clock `ms` on in 10 ms steps, letting the promises each step releases run. */
async function advance(ms: number): Promise<void> {
  for (let moved = 0; moved < ms; moved += 10) {
    jest.advanceTimersByTime(Math.min(10, ms - moved));
    await settle();
  }
}

// An event that reaches a query while its background read waits for its start is answered by
// that read, since all of its answer is composed after the event (`retargetFetchOut`): no read
// follows it. One that reaches the query once its read was handed to transport, while the request
// is out, is owed by the refresh scheduler (`query-refresh.ts`): the read in hand goes out as it
// was asked, and one read follows it - once the read in hand has settled and the second since it
// began has passed - and waits for its own start in turn. No event is lost, and no read is left
// owed.
test("an event while a background read waits for its start is paid by that read, and one while its request is out is read after it", async () => {
  jest.useFakeTimers();
  const server = admittedServer(200);
  const queryClient = new DispatchQueryClient({
    api: server.api,
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  trackQueryFetches(queryClient);
  const target = [{ exact: true, queryKey: ["issue", "CORE-1"] }];
  const mountedAt = Date.now();
  const unsubscribe = mounted(queryClient, ["issue", "CORE-1"]);
  try {
    await settle();
    expect(server.held.waiting()).toBe(1);
    jest.advanceTimersByTime(100);
    refreshQueries(queryClient, target);
    jest.advanceTimersByTime(100);
    server.held.grant();
    await settle();
    expect(server.sent.map(({ at }) => at - mountedAt)).toEqual([200]);

    // Answered at 400 ms, with an answer composed after the event: past the second since its
    // fetch began, no read of the query waits for its start, and none went out.
    await advance(MIN_REFETCH_INTERVAL_MS);
    expect({ sent: server.sent.length, waiting: server.held.waiting() }).toEqual({
      sent: 1,
      waiting: 0,
    });

    // The next event's read begins at once and waits for its start. Once that read is handed to
    // transport, an event while its request is out is owed.
    refreshQueries(queryClient, target);
    await settle();
    expect(server.held.waiting()).toBe(1);
    server.held.grant();
    await settle();
    expect(server.sent).toHaveLength(2);
    jest.advanceTimersByTime(100);
    refreshQueries(queryClient, target);
    const whileOut = Date.now();
    await advance(2 * MIN_REFETCH_INTERVAL_MS);
    expect(server.held.waiting()).toBe(1);
    server.held.grant();
    await advance(300);

    const [, , afterOut] = server.sent.map(({ at }) => at);
    expect(server.sent).toHaveLength(3);
    expect(afterOut).toBeGreaterThan(whileOut);
    expect(server.sent.map(({ read }) => read)).toEqual(["background", "background", "background"]);
    expect(queryClient.getQueryData(["issue", "CORE-1"])).toMatchObject({ login: "alice-3" });
    expect({ starts: server.held.starts(), waiting: server.held.waiting() }).toEqual({
      starts: 3,
      waiting: 0,
    });
  } finally {
    jest.useRealTimers();
    unsubscribe();
    queryClient.clear();
  }
});

// A query function that reads another query as part of its own read, handing the fetch it starts
// its own read (`readingAs` with `readContextOf`), may build its answer on what that query held
// before an event, since such a fetch can answer from the cache. So its fetch has begun to compose
// its answer once it hands its read on (`ReadOwner.composing`), before the other query's request
// has gone to transport, and pays no targeted refresh asked from then on. Here the event comes
// while the read of the sign-in check that the issue's read started still waits for its start:
// once the issue's read has settled and the second since it began has passed, one more read of
// the issue follows, and reads the sign-in check again. Exactly two requests go, and the issue
// ends on the second answer.
test("delegating a background fetch begins composition before its child's transport starts", async () => {
  jest.useFakeTimers();
  const server = admittedServer();
  const queryClient = new DispatchQueryClient({
    api: server.api,
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  trackQueryFetches(queryClient);
  const queryKey = ["issue", "CORE-1"];
  const target = [{ exact: true, queryKey }];
  queryClient.setQueryData(queryKey, { login: "old" });
  const unsubscribe = new QueryObserver(queryClient, {
    queryFn: (context) =>
      readingAs(queryClient, readContextOf(context), () =>
        queryClient.fetchQuery({ queryFn: readsWhoAmI, queryKey: ["whoami"], staleTime: 0 })
      ),
    queryKey,
  }).subscribe(() => {});
  try {
    refreshQueries(queryClient, target);
    await settle();
    expect({
      sent: server.sent,
      starts: server.held.starts(),
      waiting: server.held.waiting(),
    }).toEqual({ sent: [], starts: 0, waiting: 1 });

    jest.advanceTimersByTime(100);
    refreshQueries(queryClient, target);
    server.held.grant();
    await advance(2 * MIN_REFETCH_INTERVAL_MS);
    expect({
      answer: queryClient.getQueryData<{ login: string }>(queryKey)?.login,
      sent: server.sent.length,
    }).toEqual({ answer: "alice-1", sent: 1 });

    // The read the event is owed waits for a start of its own, and no read follows its answer.
    server.held.grant();
    await advance(2 * MIN_REFETCH_INTERVAL_MS);
    expect({
      answer: queryClient.getQueryData<{ login: string }>(queryKey)?.login,
      sent: server.sent.map(({ read }) => read),
      starts: server.held.starts(),
      waiting: server.held.waiting(),
    }).toEqual({ answer: "alice-2", sent: ["background", "background"], starts: 2, waiting: 0 });
  } finally {
    jest.useRealTimers();
    unsubscribe();
    queryClient.clear();
  }
});

// A read of an infinite query's next page reads that page alone, and refreshes none of the pages
// the query holds (`query-refresh.ts`). So it pays no targeted refresh, even one that comes while
// it still waits for its start and has sent nothing: here the page the query holds changes on the
// server, and its event names the query, while the next page's automatic read waits. Once that
// page has landed, the query is read again from its first page, each page waiting for a start of
// its own, and it shows the page it held as the server holds it now, the page appended after it.
test("a queued background next-page read leaves refresh debt for held pages", async () => {
  jest.useFakeTimers();
  const held = heldAdmission();
  // The title the server holds for each issue, and each request it was sent, with its read.
  const titles: Record<string, string> = { "CORE-1": "v1", "CORE-2": "v1" };
  const sent: string[] = [];
  const api = createApiClient(
    async (input, init) => {
      const path = String(input);
      sent.push(`${new Headers(init?.headers).get("Dispatch-Web-Read")} ${path}`);
      const key = path.split("/").at(-1) ?? "";
      return Response.json({ key, title: titles[key] });
    },
    undefined,
    sleep,
    "initial",
    held.admission
  );
  const queryClient = new DispatchQueryClient({
    api,
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  trackQueryFetches(queryClient);
  const queryKey = ["issue-pages"];
  queryClient.setQueryData(queryKey, { pageParams: [1], pages: [{ key: "CORE-1", title: "v1" }] });
  const observer = new InfiniteQueryObserver(queryClient, {
    getNextPageParam: (_page: IssueDetails, pages: readonly IssueDetails[]) => pages.length + 1,
    initialPageParam: 1,
    queryFn: (context) => readerOf(context).getIssue(`CORE-${context.pageParam}`),
    queryKey,
  });
  const unsubscribe = observer.subscribe(() => {});
  try {
    const nextPage = readInBackground(queryClient, () =>
      observer.fetchNextPage({ cancelRefetch: false })
    );
    // Observe both outcomes at once, so a rejection is handled from the start; the
    // `await nextPage` below awaits the original promise, so it still throws that rejection.
    void nextPage.then(
      () => undefined,
      () => undefined
    );
    await settle();
    expect({ sent, waiting: held.waiting() }).toEqual({ sent: [], waiting: 1 });

    titles["CORE-1"] = "v2";
    jest.advanceTimersByTime(100);
    refreshQueries(queryClient, [{ exact: true, queryKey }]);
    held.grant();
    await advance(2 * MIN_REFETCH_INTERVAL_MS);
    await nextPage;
    expect({
      pages: observer.getCurrentResult().data?.pages.map(({ key, title }) => `${key} ${title}`),
      sent,
    }).toEqual({ pages: ["CORE-1 v1", "CORE-2 v1"], sent: ["background /api/v1/issues/CORE-2"] });

    // One start for each page the query holds, as the read from its first page asks for each.
    for (let page = 0; page < 2; page += 1) {
      held.grant();
      await advance(100);
    }
    expect({
      pages: observer.getCurrentResult().data?.pages.map(({ key, title }) => `${key} ${title}`),
      sent,
      starts: held.starts(),
      waiting: held.waiting(),
    }).toEqual({
      pages: ["CORE-1 v2", "CORE-2 v1"],
      sent: [
        "background /api/v1/issues/CORE-2",
        "background /api/v1/issues/CORE-1",
        "background /api/v1/issues/CORE-2",
      ],
      starts: 3,
      waiting: 0,
    });
  } finally {
    jest.useRealTimers();
    unsubscribe();
    queryClient.clear();
  }
});

// Show more replaces the waiting whole-query refresh, but reads none of the pages already held.
test("a whole-query refresh waiting for admission replaced by a person's next page still refreshes held pages", async () => {
  jest.useFakeTimers();
  const held = heldAdmission();
  const titles: Record<string, string> = { "CORE-1": "v1", "CORE-2": "v1" };
  const sent: string[] = [];
  const api = createApiClient(
    async (input, init) => {
      const path = String(input);
      sent.push(`${new Headers(init?.headers).get("Dispatch-Web-Read")} ${path}`);
      const key = path.split("/").at(-1) ?? "";
      return Response.json({ key, title: titles[key] });
    },
    undefined,
    sleep,
    "initial",
    held.admission
  );
  const queryClient = new DispatchQueryClient({
    api,
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  trackQueryFetches(queryClient);
  const queryKey = ["issue-pages"];
  queryClient.setQueryData(queryKey, { pageParams: [1], pages: [{ key: "CORE-1", title: "v1" }] });
  const observer = new InfiniteQueryObserver(queryClient, {
    getNextPageParam: (_page: IssueDetails, pages: readonly IssueDetails[]) => pages.length + 1,
    initialPageParam: 1,
    queryFn: (context) => readerOf(context).getIssue(`CORE-${context.pageParam}`),
    queryKey,
  });
  const unsubscribe = observer.subscribe(() => {});
  try {
    titles["CORE-1"] = "v2";
    refreshQueries(queryClient, [{ exact: true, queryKey }]);
    await turnsUntil("the whole-query refresh to wait for admission", () => held.waiting() === 1, {
      state: () => JSON.stringify({ sent, waiting: held.waiting() }),
    });
    expect({ sent, waiting: held.waiting() }).toEqual({ sent: [], waiting: 1 });

    requestQueryRead(queryClient, queryKey);
    const forward =
      queryClient.getQueryCache().find({ exact: true, queryKey })?.state.fetchMeta?.fetchMore
        ?.direction === "forward";
    expect(forward).toBe(false);
    let nextPageDone = false;
    const nextPage = readingAs(queryClient, INTERACTIVE_READ, () =>
      observer.fetchNextPage({ cancelRefetch: !forward })
    );
    void nextPage.then(
      () => {
        nextPageDone = true;
      },
      () => {
        nextPageDone = true;
      }
    );
    await turnsUntil("the person's next page to settle", () => nextPageDone, {
      state: () => JSON.stringify({ sent, waiting: held.waiting() }),
    });
    await nextPage;
    expect({
      invalidated: queryClient.getQueryState(queryKey)?.isInvalidated,
      pages: observer.getCurrentResult().data?.pages.map(({ key, title }) => `${key} ${title}`),
      sent,
    }).toEqual({
      invalidated: true,
      pages: ["CORE-1 v1", "CORE-2 v1"],
      sent: ["interactive /api/v1/issues/CORE-2"],
    });

    await advance(MIN_REFETCH_INTERVAL_MS + 100);
    await turnsUntil(
      "the replacement's follow-up refresh to wait for admission",
      () => held.waiting() === 1,
      { state: () => JSON.stringify({ sent, waiting: held.waiting() }) }
    );
    expect(held.waiting()).toBe(1);
    held.grant();
    await turnsUntil(
      "the follow-up refresh to wait for its second page",
      () => held.starts() === 1 && held.waiting() === 1,
      { state: () => JSON.stringify({ sent, starts: held.starts(), waiting: held.waiting() }) }
    );
    held.grant();
    await turnsUntil(
      "the follow-up refresh's second page to settle",
      () => queryClient.getQueryState(queryKey)?.fetchStatus === "idle",
      { state: () => JSON.stringify({ sent, waiting: held.waiting() }) }
    );
    await advance(2 * MIN_REFETCH_INTERVAL_MS);
    expect({
      invalidated: queryClient.getQueryState(queryKey)?.isInvalidated,
      pages: observer.getCurrentResult().data?.pages.map(({ key, title }) => `${key} ${title}`),
      sent,
      starts: held.starts(),
      waiting: held.waiting(),
    }).toEqual({
      invalidated: false,
      pages: ["CORE-1 v2", "CORE-2 v1"],
      sent: [
        "interactive /api/v1/issues/CORE-2",
        "background /api/v1/issues/CORE-1",
        "background /api/v1/issues/CORE-2",
      ],
      starts: 2,
      waiting: 0,
    });
  } finally {
    jest.useRealTimers();
    unsubscribe();
    queryClient.clear();
  }
});

// A next-page answer pays neither an event refresh nor a write's invalidation of held pages.
test.each(["event refresh", "write invalidation", "existing-fetch invalidation"] as const)(
  "a whole-query refresh in flight replaced by a person's next page still refreshes held pages (%s)",
  async (source) => {
    jest.useFakeTimers();
    const heldResponses: (() => void)[] = [];
    const titles: Record<string, string> = { "CORE-1": "v1", "CORE-2": "v1" };
    const sent: string[] = [];
    const api = createApiClient(async (input, init) => {
      const path = String(input);
      sent.push(`${new Headers(init?.headers).get("Dispatch-Web-Read")} ${path}`);
      const key = path.split("/").at(-1) ?? "";
      const body = { key, title: titles[key] };
      if (key === "CORE-1") {
        const { promise, resolve } = Promise.withResolvers<void>();
        heldResponses.push(resolve);
        await promise;
      }
      return Response.json(body);
    });
    const queryClient = new DispatchQueryClient({
      api,
      defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
    });
    trackQueryFetches(queryClient);
    const queryKey = ["issue-pages"];
    queryClient.setQueryData(queryKey, {
      pageParams: [1],
      pages: [{ key: "CORE-1", title: "v1" }],
    });
    const observer = new InfiniteQueryObserver(queryClient, {
      getNextPageParam: (_page: IssueDetails, pages: readonly IssueDetails[]) => pages.length + 1,
      initialPageParam: 1,
      queryFn: (context) => readerOf(context).getIssue(`CORE-${context.pageParam}`),
      queryKey,
    });
    const unsubscribe = observer.subscribe(() => {});
    const firstPurpose = source === "write invalidation" ? "interactive" : "background";
    const followUpPurpose = source === "event refresh" ? "background" : "interactive";
    try {
      if (source === "existing-fetch invalidation") {
        const refetch = readInBackground(queryClient, () =>
          observer.refetch({ cancelRefetch: false })
        );
        void refetch.then(
          () => undefined,
          () => undefined
        );
        await turnsUntil(
          "the existing background refetch to hold its first response",
          () => heldResponses.length === 1,
          { state: () => JSON.stringify({ held: heldResponses.length, sent }) }
        );
      }
      titles["CORE-1"] = "v2";
      let invalidation: Promise<void> | undefined;
      let invalidationDone = false;
      if (source === "event refresh") {
        refreshQueries(queryClient, [{ exact: true, queryKey }]);
      } else {
        invalidation = queryClient.invalidateQueries({ exact: true, queryKey });
        void invalidation.then(
          () => {
            invalidationDone = true;
          },
          () => {
            invalidationDone = true;
          }
        );
      }
      await turnsUntil(
        "the whole-query refresh's first response to wait",
        () => heldResponses.length === 1,
        { state: () => JSON.stringify({ held: heldResponses.length, sent }) }
      );
      expect({ held: heldResponses.length, sent }).toEqual({
        held: 1,
        sent: [`${firstPurpose} /api/v1/issues/CORE-1`],
      });

      requestQueryRead(queryClient, queryKey);
      let nextPageDone = false;
      const nextPage = readingAs(queryClient, INTERACTIVE_READ, () =>
        observer.fetchNextPage({ cancelRefetch: true })
      );
      void nextPage.then(
        () => {
          nextPageDone = true;
        },
        () => {
          nextPageDone = true;
        }
      );
      await turnsUntil("the person's next page to settle", () => nextPageDone, {
        state: () => JSON.stringify({ held: heldResponses.length, sent }),
      });
      await nextPage;
      if (invalidation !== undefined) expect(invalidationDone).toBe(false);
      heldResponses.shift()?.();

      await advance(MIN_REFETCH_INTERVAL_MS + 100);
      await turnsUntil(
        "the replacement's follow-up refresh to hold its first response",
        () => heldResponses.length === 1,
        { state: () => JSON.stringify({ held: heldResponses.length, sent }) }
      );
      expect(heldResponses).toHaveLength(1);
      if (invalidation !== undefined) expect(invalidationDone).toBe(false);
      heldResponses.shift()?.();
      await turnsUntil(
        "the follow-up whole-query refresh to settle",
        () => queryClient.getQueryState(queryKey)?.fetchStatus === "idle",
        { state: () => JSON.stringify({ held: heldResponses.length, sent }) }
      );
      if (invalidation !== undefined) {
        await turnsUntil("the write invalidation to settle", () => invalidationDone, {
          state: () => JSON.stringify({ held: heldResponses.length, sent }),
        });
        await invalidation;
      }
      await advance(2 * MIN_REFETCH_INTERVAL_MS);
      expect({
        held: heldResponses.length,
        invalidated: queryClient.getQueryState(queryKey)?.isInvalidated,
        pages: observer.getCurrentResult().data?.pages.map(({ key, title }) => `${key} ${title}`),
        sent,
      }).toEqual({
        held: 0,
        invalidated: false,
        pages: ["CORE-1 v2", "CORE-2 v1"],
        sent: [
          `${firstPurpose} /api/v1/issues/CORE-1`,
          "interactive /api/v1/issues/CORE-2",
          `${followUpPurpose} /api/v1/issues/CORE-1`,
          `${followUpPurpose} /api/v1/issues/CORE-2`,
        ],
      });
    } finally {
      for (const release of heldResponses) release();
      jest.useRealTimers();
      unsubscribe();
      queryClient.clear();
    }
  }
);

// A background read waiting for its start whose query leaves the cache - removed, or every query
// but the sign-in check's removed at a sign-out (`AuthGate`) - withdraws its request for a start
// (`ReadOwner.released`) and sends nothing, then or once a token comes.
test("a background read waiting for its start is called off without sending once its query is removed, or removed at a sign-out", async () => {
  const server = admittedServer();
  const queryClient = new DispatchQueryClient({
    api: server.api,
    defaultOptions: { queries: { retry: false } },
  });
  const observers = ["CORE-1", "CORE-2", "CORE-3"].map((key) =>
    mounted(queryClient, ["issue", key])
  );
  try {
    await settle();
    expect(server.held.waiting()).toBe(3);
    queryClient.removeQueries({ exact: true, queryKey: ["issue", "CORE-1"] });
    await settle();
    expect(server.held.waiting()).toBe(2);
    queryClient.removeQueries({ predicate: (query) => query.queryKey[0] !== "whoami" });
    await settle();
    expect(server.held.waiting()).toBe(0);
    for (let token = 0; token < 3; token += 1) server.held.grant();
    await settle();
    expect({ sent: server.sent, starts: server.held.starts() }).toEqual({ sent: [], starts: 0 });
  } finally {
    for (const unsubscribe of observers) unsubscribe();
    queryClient.clear();
  }
});

// A person's read that meets a background read of the same query still waiting for its start - a
// prefetch joining it rather than starting another - promotes it (`ReadOwner.promoted`): its wait
// ends at once, it takes no start of the budget's, and it names `interactive`.
test("a person's read that meets a background read waiting for its start ends the wait at once, and the attempt names interactive", async () => {
  const server = admittedServer();
  const queryClient = new DispatchQueryClient({
    api: server.api,
    defaultOptions: { queries: { retry: false } },
  });
  const unsubscribe = mounted(queryClient, ["issue", "CORE-1"]);
  try {
    await settle();
    expect(server.held.waiting()).toBe(1);
    await queryClient.prefetchQuery({ queryFn: readsWhoAmI, queryKey: ["issue", "CORE-1"] });
    expect({
      sent: server.sent.map(({ read }) => read),
      starts: server.held.starts(),
      waiting: server.held.waiting(),
    }).toEqual({ sent: ["interactive"], starts: 0, waiting: 0 });
  } finally {
    unsubscribe();
    queryClient.clear();
  }
});

// A background refresh the network paused as it started has no read yet, since its function has
// not run. A person's read that meets it - a press that joins it (`promoteFetchOut`), or a
// prefetch that joins it rather than starting another - marks it, and its read is decided as one
// already promoted. So once the network returns it goes at once, past a budget that admits
// nothing, and names `interactive`.
test("a person's read that meets a background refresh the network paused as it started sends it at once as interactive once the network returns, past a budget that admits nothing", async () => {
  for (const meeting of ["press", "prefetch"] as const) {
    const server = admittedServer();
    const queryClient = new DispatchQueryClient({
      api: server.api,
      defaultOptions: { queries: { retry: false } },
    });
    // Mounted, as the page's provider mounts it, so its queries hear the network come back.
    queryClient.mount();
    const queryKey = ["issue", "CORE-1"];
    queryClient.setQueryData(queryKey, { event_head: "0", kind: "user", login: "alice" });
    const unsubscribe = new QueryObserver(queryClient, {
      queryFn: readsWhoAmI,
      queryKey,
      staleTime: Number.POSITIVE_INFINITY,
    }).subscribe(() => {});
    try {
      await settle();
      onlineManager.setOnline(false);
      refreshQueries(queryClient, [{ exact: true, queryKey }]);
      await settle();
      const query = queryClient.getQueryCache().find({ exact: true, queryKey });
      expect({ check: query?.state.fetchStatus, sent: server.sent }).toEqual({
        check: "paused",
        sent: [],
      });
      if (query !== undefined && meeting === "press") promoteFetchOut(queryClient, query);
      if (meeting === "prefetch") {
        void queryClient.prefetchQuery({ queryFn: readsWhoAmI, queryKey });
      }
      onlineManager.setOnline(true);
      await settle();
      expect({
        meeting,
        sent: server.sent.map(({ read }) => read),
        starts: server.held.starts(),
        waiting: server.held.waiting(),
      }).toEqual({ meeting, sent: ["interactive"], starts: 0, waiting: 0 });
    } finally {
      onlineManager.setOnline(true);
      unsubscribe();
      queryClient.unmount();
      queryClient.clear();
    }
  }
});

// A press or a navigation that mounts a read whose query has a background read out still waiting
// for its start reuses that read rather than starting another, so the person would wait behind the
// budget: the mount promotes it, as a person's imperative read does, and its wait ends at once, its
// attempt naming `interactive`. So does a mount while the page's first load lasts. The same mount
// outside every scope - the page's own - leaves it waiting.
test("a mount inside a person's scope ends the wait of the background read it meets and names interactive, and the same mount outside any scope leaves it waiting", async () => {
  jest.useFakeTimers();
  const server = admittedServer();
  const queryClient = new DispatchQueryClient({
    api: server.api,
    defaultOptions: { queries: { retry: false } },
  });
  const stop = watchReadGestures(queryClient, window);
  const observers = [mounted(queryClient, ["thread", "CORE-1"])];
  try {
    await settle();
    observers.push(mounted(queryClient, ["thread", "CORE-1"]));
    await settle();
    expect({ sent: server.sent, waiting: server.held.waiting() }).toEqual({
      sent: [],
      waiting: 1,
    });
    document.body.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    observers.push(mounted(queryClient, ["thread", "CORE-1"]));
    await settle();
    expect({ sent: server.sent.map(({ read }) => read), waiting: server.held.waiting() }).toEqual({
      sent: ["interactive"],
      waiting: 0,
    });

    jest.advanceTimersByTime(READ_SCOPE_QUIET_MS);
    void readInBackground(queryClient, () =>
      queryClient.prefetchQuery({ queryFn: readsWhoAmI, queryKey: ["issue", "CORE-2"] })
    );
    await settle();
    expect(server.held.waiting()).toBe(1);
    openPageLoadScope(queryClient);
    observers.push(mounted(queryClient, ["issue", "CORE-2"]));
    await settle();
    expect({ sent: server.sent.map(({ read }) => read), waiting: server.held.waiting() }).toEqual({
      sent: ["interactive", "interactive"],
      waiting: 0,
    });
    expect(server.held.starts()).toBe(0);
  } finally {
    jest.useRealTimers();
    stop();
    for (const unsubscribe of observers) unsubscribe();
    queryClient.clear();
  }
});

/** Seeds `queryKey` with data and subscribes an observer that polls it every second
 *  (`refetchInterval`) through its bound client and never fetches it on its mount, and answers
 *  its unsubscribe. */
function mountedPoll(queryClient: QueryClient, queryKey: readonly unknown[]): () => void {
  queryClient.setQueryData(queryKey, { event_head: "0", kind: "user", login: "alice" });
  return new QueryObserver(queryClient, {
    queryFn: readsWhoAmI,
    queryKey,
    refetchInterval: 1_000,
    refetchIntervalInBackground: true,
    staleTime: Number.POSITIVE_INFINITY,
  }).subscribe(() => {});
}

// TanStack starts an interval refetch from a timer, whatever scope is open as it fires. Here a
// person's scope stays open past its quiet wait, held by the person's read still out, as the poll
// fires. The poll waits for the budget and names `background`. The person's read, and a mount in
// the same scope after the poll fired, go at once and name `interactive`.
test("an interval refetch inside a person's scope that their read still out holds open waits for the budget and names background, and the person's reads do not", async () => {
  jest.useFakeTimers();
  // Each request is answered 5 s after it is sent: the person's read is out as the poll fires.
  const server = admittedServer(5_000);
  const queryClient = new DispatchQueryClient({
    api: server.api,
    defaultOptions: { queries: { retry: false } },
  });
  const observers = [mountedPoll(queryClient, ["credential-pending"])];
  try {
    openInteractiveScope(queryClient);
    observers.push(mounted(queryClient, ["thread", "CORE-1"]));
    await settle();
    expect({ sent: server.sent.map(({ read }) => read), waiting: server.held.waiting() }).toEqual({
      sent: ["interactive"],
      waiting: 0,
    });
    await advance(READ_SCOPE_QUIET_MS + 600);
    observers.push(mounted(queryClient, ["issue", "CORE-2"]));
    await settle();
    expect({ sent: server.sent.map(({ read }) => read), waiting: server.held.waiting() }).toEqual({
      sent: ["interactive", "interactive"],
      waiting: 1,
    });
    server.held.grant();
    await settle();
    expect({
      sent: server.sent.map(({ read }) => read),
      starts: server.held.starts(),
      waiting: server.held.waiting(),
    }).toEqual({ sent: ["interactive", "interactive", "background"], starts: 1, waiting: 0 });
  } finally {
    jest.useRealTimers();
    for (const unsubscribe of observers) unsubscribe();
    queryClient.clear();
  }
});

// An interval refetch the network paused as its timer fired calls its function only once the
// network returns, after the timer's callback has ended. A person's scope can still be open then.
// The poll took its `background` read as the callback ended, so it still waits for the budget and
// names `background`.
test("an interval refetch the network paused inside a person's scope still waits for the budget and names background once the network returns", async () => {
  jest.useFakeTimers();
  const server = admittedServer(5_000);
  const queryClient = new DispatchQueryClient({
    api: server.api,
    defaultOptions: { queries: { retry: false } },
  });
  // Mounted, as the page's provider mounts it, so its queries hear the network come back.
  queryClient.mount();
  const queryKey = ["credential-pending"];
  const observers = [mountedPoll(queryClient, queryKey)];
  try {
    openInteractiveScope(queryClient);
    observers.push(mounted(queryClient, ["thread", "CORE-1"]));
    await settle();
    onlineManager.setOnline(false);
    await advance(READ_SCOPE_QUIET_MS + 600);
    expect({
      poll: queryClient.getQueryCache().find({ exact: true, queryKey })?.state.fetchStatus,
      sent: server.sent.map(({ read }) => read),
    }).toEqual({ poll: "paused", sent: ["interactive"] });
    onlineManager.setOnline(true);
    await settle();
    observers.push(mounted(queryClient, ["issue", "CORE-2"]));
    await settle();
    expect({ sent: server.sent.map(({ read }) => read), waiting: server.held.waiting() }).toEqual({
      sent: ["interactive", "interactive"],
      waiting: 1,
    });
    server.held.grant();
    await settle();
    expect({
      sent: server.sent.map(({ read }) => read),
      starts: server.held.starts(),
      waiting: server.held.waiting(),
    }).toEqual({ sent: ["interactive", "interactive", "background"], starts: 1, waiting: 0 });
  } finally {
    onlineManager.setOnline(true);
    jest.useRealTimers();
    for (const unsubscribe of observers) unsubscribe();
    queryClient.unmount();
    queryClient.clear();
  }
});

// Each attempt of a background read is a start of its own: the retry TanStack makes within the
// fetch, after an attempt Dispatch refused, waits for the budget again.
test("a background read's retry waits for the budget again", async () => {
  jest.useFakeTimers();
  const server = admittedServer();
  const queryClient = new DispatchQueryClient({
    api: server.api,
    defaultOptions: { queries: { retry: 1, retryDelay: QUERY_RETRY_DELAY_MS } },
  });
  server.refuse(1);
  const unsubscribe = mounted(queryClient, ["issue", "CORE-1"]);
  try {
    await settle();
    server.held.grant();
    await settle();
    jest.advanceTimersByTime(QUERY_RETRY_DELAY_MS);
    await settle();
    expect({ sent: server.sent.length, waiting: server.held.waiting() }).toEqual({
      sent: 1,
      waiting: 1,
    });
    server.held.grant();
    await settle();
    expect(server.sent.map(({ read }) => read)).toEqual(["background", "background"]);
    expect(queryClient.getQueryData(["issue", "CORE-1"])).toMatchObject({ login: "alice-2" });
    expect(server.held.starts()).toBe(2);
  } finally {
    jest.useRealTimers();
    unsubscribe();
    queryClient.clear();
  }
});

// A background read waiting for its start whose fetch TanStack gives up - a cancel, as
// `replaceQueryData` and `askSignInAgain` make one before they read again - ends
// (`ReadOwner.ended`): its request for a start leaves the queue at once, so it takes no start, and
// it sends nothing, then or once a start comes.
test("a background read waiting for its start whose fetch TanStack cancels leaves the queue and sends nothing, even once a start comes", async () => {
  const server = admittedServer();
  const queryClient = new DispatchQueryClient({
    api: server.api,
    defaultOptions: { queries: { retry: false } },
  });
  const unsubscribe = mounted(queryClient, ["issue", "CORE-1"]);
  try {
    await settle();
    expect(server.held.waiting()).toBe(1);
    void queryClient.cancelQueries({ exact: true, queryKey: ["issue", "CORE-1"] });
    await settle();
    expect(server.held.waiting()).toBe(0);
    server.held.grant();
    await settle();
    expect({ sent: server.sent, starts: server.held.starts() }).toEqual({ sent: [], starts: 0 });
  } finally {
    unsubscribe();
    queryClient.clear();
  }
});

// A `refetch()` with `cancelRefetch: true`, its default, ends the fetch out of a query that holds
// an answer and starts one of its own. The fetch it ended, still waiting for its start, leaves the
// queue at once (`ReadOwner.ended`): the one start that comes goes to the fetch that replaced it,
// whose answer lands, and the ended one sends nothing.
test("a background read waiting for its start whose fetch a refetch replaces leaves the queue, and the one start goes to the fetch that replaced it", async () => {
  const server = admittedServer();
  const queryClient = new DispatchQueryClient({
    api: server.api,
    defaultOptions: { queries: { retry: false } },
  });
  const queryKey = ["issue", "CORE-1"];
  queryClient.setQueryData(queryKey, { login: "before" });
  const observer = new QueryObserver(queryClient, { queryFn: readsWhoAmI, queryKey });
  const unsubscribe = observer.subscribe(() => {});
  try {
    await settle();
    expect(server.held.waiting()).toBe(1);
    void observer.refetch();
    await settle();
    expect(server.held.waiting()).toBe(1);
    server.held.grant();
    await settle();
    expect({
      sent: server.sent.map(({ read }) => read),
      starts: server.held.starts(),
      waiting: server.held.waiting(),
    }).toEqual({ sent: ["background"], starts: 1, waiting: 0 });
    expect(queryClient.getQueryData(queryKey)).toMatchObject({ login: "alice-1" });
  } finally {
    unsubscribe();
    queryClient.clear();
  }
});

// A fetch TanStack replaces after the budget handed its attempt a start, but before that attempt
// reached transport, is ended by then (`ReadOwner.ended`): the attempt sends nothing and still
// lets its start go, and the fetch that replaced it waits for a start of its own.
test("a background read whose fetch a refetch replaces after its start came but before transport sends nothing and releases its start", async () => {
  const server = admittedServer();
  const queryClient = new DispatchQueryClient({
    api: server.api,
    defaultOptions: { queries: { retry: false } },
  });
  const queryKey = ["issue", "CORE-1"];
  queryClient.setQueryData(queryKey, { login: "before" });
  const observer = new QueryObserver(queryClient, { queryFn: readsWhoAmI, queryKey });
  const unsubscribe = observer.subscribe(() => {});
  try {
    await settle();
    expect(server.held.waiting()).toBe(1);
    server.held.grant();
    // The admission's await resumes before this task; the send's continuation resumes after it.
    queueMicrotask(() => void observer.refetch());
    await settle();
    expect({
      sent: server.sent,
      starts: server.held.starts(),
      waiting: server.held.waiting(),
    }).toEqual({ sent: [], starts: 1, waiting: 1 });
  } finally {
    unsubscribe();
    queryClient.clear();
  }
});
