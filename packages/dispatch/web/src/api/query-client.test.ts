import { expect, jest, spyOn, test } from "bun:test";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts";
import {
  focusManager,
  onlineManager,
  QueryClient,
  QueryObserver,
  skipToken,
} from "@tanstack/react-query";

import { SEND_DEADLINE_MS } from "../features/writes/keyed-write";
import { ApiError, createApiClient, isRetryableQueryError } from "./client";
import {
  askSignInAgain,
  DispatchQueryClient,
  hearLiveEvent,
  holdBackReads,
  invalidateWaitingForPaused,
  joinReadOut,
  QUERY_RETRY_DELAY_MS,
  queryRetry,
  queryRetryDelay,
  replaceQueryData,
} from "./query-client";
import type { DispatchEvent } from "./types";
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

/** The comments of an issue as the rows below read them, the read an edit's save lands into. */
const COMMENTS = ["comments", "CORE-1"];

// An edit's save lands, and the write store reads the comments again at once (`held-sends.ts`'s
// `refreshAfter`); the host holds Save through that read (`joinReadOut`). Joining the fetch out, it
// answers once that fetch answers, and asks for no request after it, where reading again
// (`invalidateWaitingForPaused`) would follow that fetch with a second and hold Save through both.
test("a read joined while its fetch is out answers once that fetch answers, and asks for no request after it", async () => {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const server = heldServer("before");
  const observer = new QueryObserver(queryClient, { queryFn: server.queryFn, queryKey: COMMENTS });
  const unsubscribe = observer.subscribe(() => {});
  try {
    await settle();
    server.answer();
    await settle();

    server.write("after");
    void queryClient.invalidateQueries({ queryKey: COMMENTS });
    let joined = false;
    void joinReadOut(queryClient, COMMENTS).then(() => {
      joined = true;
    });
    await settle();
    expect({ joined, requests: server.requests() }).toEqual({ joined: false, requests: 2 });

    server.answer();
    await settle();
    expect({
      data: queryClient.getQueryData(COMMENTS),
      joined,
      requests: server.requests(),
    }).toEqual({ data: "after", joined: true, requests: 2 });
  } finally {
    unsubscribe();
  }
});

// A read asked before the save landed is still out as it lands, so the store's read is the
// follow-up queued after it (`DispatchQueryClient`). The joined read answers once that follow-up
// does, not at the fetch from before the write, and asks for no request after it.
test("a read joined while a follow-up is queued answers once the follow-up answers, and asks for no request after it", async () => {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const server = heldServer("before");
  const observer = new QueryObserver(queryClient, { queryFn: server.queryFn, queryKey: COMMENTS });
  const unsubscribe = observer.subscribe(() => {});
  try {
    await settle();
    server.write("after");
    void queryClient.invalidateQueries({ queryKey: COMMENTS });
    let joined = false;
    void joinReadOut(queryClient, COMMENTS).then(() => {
      joined = true;
    });
    await settle();
    expect({ joined, requests: server.requests() }).toEqual({ joined: false, requests: 1 });

    server.answer();
    await settle();
    expect({
      data: queryClient.getQueryData(COMMENTS),
      joined,
      requests: server.requests(),
    }).toEqual({ data: "before", joined: false, requests: 2 });

    server.answer();
    await settle();
    expect({
      data: queryClient.getQueryData(COMMENTS),
      joined,
      requests: server.requests(),
    }).toEqual({ data: "after", joined: true, requests: 2 });
  } finally {
    unsubscribe();
  }
});

// Offline, the store's read is a fetch the network pauses. The joined read waits on it, as a read
// waiting for paused reads does (`waitingForPausedReads`), rather than answer at once as TanStack
// answers a paused fetch's refetch, so the hold's bound is what lets Save go. Back online, that
// one fetch is sent and answers it, with no request after it.
test("a read joined while its fetch is paused waits on that fetch, and answers once it does with no request after it", async () => {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  // Mounted, as the page's provider mounts it, so its queries hear the network come back.
  queryClient.mount();
  const server = heldServer("before");
  const observer = new QueryObserver(queryClient, { queryFn: server.queryFn, queryKey: COMMENTS });
  const unsubscribe = observer.subscribe(() => {});
  try {
    await settle();
    server.answer();
    await settle();

    onlineManager.setOnline(false);
    server.write("after");
    void queryClient.invalidateQueries({ queryKey: COMMENTS });
    let joined = false;
    void joinReadOut(queryClient, COMMENTS).then(() => {
      joined = true;
    });
    await settle();
    expect({
      fetchStatus: queryClient.getQueryState(COMMENTS)?.fetchStatus,
      joined,
      requests: server.requests(),
    }).toEqual({ fetchStatus: "paused", joined: false, requests: 1 });

    onlineManager.setOnline(true);
    await settle();
    expect({ joined, requests: server.requests() }).toEqual({ joined: false, requests: 2 });
    server.answer();
    await settle();
    expect({
      data: queryClient.getQueryData(COMMENTS),
      joined,
      requests: server.requests(),
    }).toEqual({ data: "after", joined: true, requests: 2 });
  } finally {
    onlineManager.setOnline(true);
    unsubscribe();
    queryClient.unmount();
  }
});

// With no fetch out, there is no read to join: the query is read again, and the joined read
// answers once that read does.
test("a read joined with no fetch out reads the query, and answers once that read answers", async () => {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const server = heldServer("before");
  const observer = new QueryObserver(queryClient, { queryFn: server.queryFn, queryKey: COMMENTS });
  const unsubscribe = observer.subscribe(() => {});
  try {
    await settle();
    server.answer();
    await settle();

    server.write("after");
    let joined = false;
    void joinReadOut(queryClient, COMMENTS).then(() => {
      joined = true;
    });
    await settle();
    expect({ joined, requests: server.requests() }).toEqual({ joined: false, requests: 2 });
    server.answer();
    await settle();
    expect({ data: queryClient.getQueryData(COMMENTS), joined }).toEqual({
      data: "after",
      joined: true,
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
  error: "the search statement ran past its 15s bound, so nothing was found",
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
 * fake and moves in 10 ms steps until `ms` have passed.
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
  jest.useFakeTimers();
  try {
    void queryClient
      .fetchQuery({
        queryFn: () => client.search("navigation"),
        queryKey: ["search", "navigation"],
      })
      .catch(() => undefined);
    for (let elapsed = 0; elapsed < ms; elapsed += 10) {
      await settle();
      jest.advanceTimersByTime(10);
    }
    await settle();
  } finally {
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
