import { expect, jest, setSystemTime, spyOn, test } from "bun:test";
import { type DispatchEvent, IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts";
import {
  focusManager,
  InfiniteQueryObserver,
  onlineManager,
  QueryObserver,
  skipToken,
} from "@tanstack/react-query";

import { SEND_DEADLINE_MS } from "../features/writes/keyed-write";
import { ApiError, createApiClient, isRetryableQueryError } from "./client";
import { keepItemRefusals } from "./item-refusals";
import { readState } from "./page-error";
import { askThreadQuery } from "./queries";
import {
  APP_QUERY_DEFAULTS,
  askSignInAgain,
  DispatchQueryClient,
  failedRead,
  hearLiveEvent,
  holdBackReads,
  invalidateWaitingForPaused,
  notingReads,
  QUERY_RETRY_DELAY_MS,
  queryRetry,
  queryRetryDelay,
  readAfresh,
  replaceQueryData,
} from "./query-client";
import { forgetUndrawnReads } from "./query-refresh";
import { snoozeWritten } from "./write-events";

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

test("the app's client remembers from its first read that a question was refused, through later failures and writes into the cache, until a read of it succeeds", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retryDelay: 0 } } });
  const answers = [
    new ApiError(403, { error: "refused" }),
    new ApiError(500, { error: "failed" }),
    new ApiError(500, { error: "failed again" }),
  ];
  const read = (queryFn: () => Promise<never>) =>
    client
      .fetchQuery({ ...askThreadQuery("ask-1"), queryFn, retry: 2 })
      .catch((error: unknown) => error);
  expect(await read(() => Promise.reject(answers.shift()))).toMatchObject({ status: 500 });
  expect(keepItemRefusals(client).askRefused("ask-1")).toBe(true);
  expect(
    await read(() => Promise.reject(new ApiError(500, { error: "still failing" })))
  ).toMatchObject({ status: 500 });
  expect(keepItemRefusals(client).askRefused("ask-1")).toBe(true);
  client.setQueryData(askThreadQuery("ask-1").queryKey, { ask: { id: "ask-1" } } as never);
  expect(keepItemRefusals(client).askRefused("ask-1")).toBe(true);
  await client.fetchQuery({
    ...askThreadQuery("ask-1"),
    queryFn: async () => ({ ask: { id: "ask-1" } }) as never,
    staleTime: 0,
  });
  expect(keepItemRefusals(client).askRefused("ask-1")).toBe(false);
  client.clear();
});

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

    server.write("after");
    let invalidated = false;
    void queryClient.invalidateQueries({ queryKey: ["issues"] }).then(() => {
      invalidated = true;
    });
    void queryClient.invalidateQueries({ queryKey: ["issues", "pinned"] });
    await settle();
    expect(server.requests()).toBe(1);

    server.answer();
    await settle();
    expect(queryClient.getQueryData<string>(["issues", "pinned"])).toBe("before");
    expect(server.requests()).toBe(2);
    expect(invalidated).toBe(false);

    server.answer();
    await settle();
    expect(queryClient.getQueryData<string>(["issues", "pinned"])).toBe("after");
    expect(invalidated).toBe(true);
    expect(server.requests()).toBe(2);
    expect(server.mostInFlight()).toBe(1);
  } finally {
    unsubscribe();
  }
});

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
    void queryClient.invalidateQueries({ queryKey: ["user-agent-state"] });
    await settle();
    expect(server.requests()).toBe(1);

    server.write("after");
    replaceQueryData<string>(queryClient, ["user-agent-state"], "after");
    expect(queryClient.getQueryData<string>(["user-agent-state"])).toBe("after");

    server.answer();
    await settle();
    expect(queryClient.getQueryData<string>(["user-agent-state"])).toBe("after");
    expect(server.requests()).toBe(2);
    server.answer();
    await settle();
    expect(queryClient.getQueryData<string>(["user-agent-state"])).toBe("after");
  } finally {
    unsubscribe();
  }
});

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
    expect({ invalidated, requests: server.requests() }).toEqual({
      invalidated: false,
      requests: 3,
    });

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

    void queryClient.cancelQueries({ exact: true, queryKey: key });
    queryClient.setQueryData(key, "the other press");
    await settle();
    expect({
      fetchStatus: queryClient.getQueryState(key)?.fetchStatus,
      invalidated,
    }).toEqual({ fetchStatus: "idle", invalidated: false });

    void queryClient.invalidateQueries({ queryKey: key });
    await settle();
    expect(server.requests()).toBe(3);
    void queryClient.cancelQueries({ exact: true, queryKey: key });
    await settle();
    expect(invalidated).toBe(false);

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

    const release = holdBackReads(queryClient, { keys: [["issues", "pinned"]] });
    queryClient.setQueryData(["issues", "pinned"], "optimistic");
    void queryClient.invalidateQueries({ queryKey: ["issues", "pinned"] });
    await settle();
    expect(server.requests()).toBe(1);
    expect(queryClient.getQueryData<string>(["issues", "pinned"])).toBe("optimistic");

    server.write("after");
    release();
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

/** A drawn read under the app's own settings, and a clock that only `pass` moves. */
async function drawnRead(answer: () => unknown) {
  jest.useFakeTimers();
  const start = Date.now();
  let passed = 0;
  let requests = 0;
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { ...APP_QUERY_DEFAULTS, retry: false } },
  });
  const unsubscribe = new QueryObserver(client, {
    queryFn: async () => {
      requests += 1;
      return answer();
    },
    queryKey: ["issue", "CORE-1", "coverage"],
  }).subscribe(() => {});
  await settle();
  return {
    requests: () => requests,
    pass: async (ms: number) => {
      passed += ms;
      jest.advanceTimersByTime(ms);
      setSystemTime(start + passed);
      await settle();
    },
    end: () => {
      unsubscribe();
      client.clear();
      setSystemTime();
      jest.useRealTimers();
    },
  };
}

test.each([
  ["the coverage", { index_owed: { documents: [], more: 1 } }, {}],
  ["the references", { targets: [{ index_owed: true }] }, { targets: [{}] }],
  [
    "the priorities",
    { items: [{ description_references: [{ index_owed: true }] }] },
    { items: [] },
  ],
])("%s is read again, after growing waits, until no index is owed", async (_name, owed, whole) => {
  let answer: unknown = owed;
  const read = await drawnRead(() => answer);
  try {
    expect(read.requests()).toBe(1);
    for (const [wait, asked] of [
      [2_000, 2],
      [2_000, 3],
      [4_000, 4],
    ] as const) {
      await read.pass(wait - 1);
      expect(read.requests()).toBe(asked - 1);
      await read.pass(1);
      expect(read.requests()).toBe(asked);
    }
    answer = whole;
    await read.pass(8_000);
    expect(read.requests()).toBe(5);
    await read.pass(600_000);
    expect(read.requests()).toBe(5);
  } finally {
    read.end();
  }
});

test("reads that fail while an index is owed wait longer each time, up to a minute", async () => {
  let fails = false;
  const read = await drawnRead(() => {
    if (fails) throw new Error("the server is away");
    return { index_owed: { documents: [], more: 1 } };
  });
  try {
    fails = true;
    for (const [failed, wait] of [
      2_000, 2_000, 4_000, 8_000, 16_000, 32_000, 60_000, 60_000,
    ].entries()) {
      await read.pass(wait - 1);
      expect(read.requests()).toBe(failed + 1);
      await read.pass(1);
      expect(read.requests()).toBe(failed + 2);
    }
  } finally {
    read.end();
  }
});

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
    release();
    await settle();
    expect(server.requests()).toBe(2);
  } finally {
    unsubscribe();
    jest.useRealTimers();
  }
});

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
    jest.advanceTimersByTime(SEND_DEADLINE_MS / 2);
    const later = holdBackReads(queryClient, { endsOn: snoozeWritten, keys: [["inbox"]] });
    void queryClient.invalidateQueries({ queryKey: ["inbox"] });
    await settle();
    expect(server.requests()).toBe(1);

    jest.advanceTimersByTime(SEND_DEADLINE_MS / 2 - 1);
    hearLiveEvent(queryClient, snoozeEvent(), "alice");
    await settle();
    expect(server.requests()).toBe(1);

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
    jest.advanceTimersByTime(5_000);
    const later = holdBackReads(queryClient, { endsOn: snoozeWritten, keys: [["inbox"]] });
    void queryClient.invalidateQueries({ queryKey: ["inbox"] });
    await settle();
    expect(server.requests()).toBe(1);

    jest.advanceTimersByTime(10_000);
    hearLiveEvent(queryClient, snoozeEvent(), "alice");
    await settle();
    expect(server.requests()).toBe(1);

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

    jest.advanceTimersByTime(SEND_DEADLINE_MS / 2 - 1);
    hearLiveEvent(queryClient, snoozeEvent(), "alice");
    await settle();
    expect(server.requests()).toBe(1);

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

test("an ask of the sign-in check waits through a check paused offline for the newest answer", async () => {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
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

const searchTimedOut = new ApiError(503, {
  code: "SEARCH_TIMEOUT",
  error:
    "the search did not finish within its 15s bound, so its result is unknown: this is not an empty result",
});
const databaseBusy = new ApiError(503, { code: "DATABASE_BUSY", error: "the database is busy" });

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
        return { degraded: "meaning_timeout", items: [{ id: "ACME-1" }], total: 1 };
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

    void observer.refetch();
    await settle();
    expect(out).toHaveLength(3);
    replaceQueryData<string>(queryClient, ["search", "astrolabe"], "hits, one edited");
    expect(queryClient.getQueryData<string>(["search", "astrolabe"])).toBe("hits, one edited");
    await settle();
    expect(out).toHaveLength(4);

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

      replaceQueryData<string>(queryClient, ["search", "astrolabe"], "hits, one edited");
      expect(queryClient.getQueryData<string>(["search", "astrolabe"])).toBe("hits, one edited");
      expect(queryClient.getQueryState(["search", "astrolabe"])?.fetchFailureReason).toBe(
        searchTimedOut
      );

      if (act === "reopened") {
        unsubscribes.shift()?.();
        unsubscribes.push(new QueryObserver(queryClient, search("astrolabe")).subscribe(() => {}));
      } else {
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

test("a search held after 503 SEARCH_TIMEOUT that a value is put into with no read out is sent again by neither focus, reconnect, refetchQueries nor an invalidation of every query", async () => {
  const queryClient = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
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
    for (let elapsed = 0; elapsed < ms; elapsed += 1) {
      await settle();
      jest.advanceTimersByTime(1);
    }
    await settle();
  } finally {
    jest.useRealTimers();
    queryClient.clear();
  }
  return starts.map((start) => start - (starts[0] ?? start));
}

// If this test fails because it is brittle, delete it.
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

test("a read refused with a Retry-After longer than a minute still retries within a minute", () => {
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

test("reads started inside a callback of a write are noted for that write, and those after it for the write around it", async () => {
  const client = new DispatchQueryClient();
  const keys = ["before", "inside", "after"].map((name) => [name]);
  const answers = keys.map(() => Promise.withResolvers<string>());
  const [before, inside, after] = keys;
  const observers = keys.map((queryKey, at) => {
    client.setQueryData(queryKey, "shown");
    return new QueryObserver(client, {
      queryFn: () => answers[at]?.promise ?? "none",
      queryKey,
      staleTime: Number.POSITIVE_INFINITY,
    }).subscribe(() => {});
  });
  const outer: Promise<void>[] = [];
  const inner: Promise<void>[] = [];
  const ended: string[] = [];
  try {
    notingReads(client, outer, () => {
      void client.invalidateQueries({ queryKey: before });
      notingReads(client, inner, () => void client.invalidateQueries({ queryKey: inside }));
      void client.invalidateQueries({ queryKey: after });
    });
    void client.invalidateQueries({ queryKey: inside });
    void Promise.all(outer).then(() => ended.push("outer"));
    void Promise.all(inner).then(() => ended.push("inner"));

    answers[1]?.resolve("read");
    await settle();
    expect(ended).toEqual(["inner"]);
    answers[0]?.resolve("read");
    await settle();
    expect(ended).toEqual(["inner"]);
    answers[2]?.resolve("read");
    await settle();
    expect(ended).toEqual(["inner", "outer"]);
  } finally {
    for (const stop of observers) stop();
    client.clear();
  }
});

test("a history read the session did not answer is not asked again, since each ask waited out the session; another 409 is", () => {
  const noAnswer = new ApiError(409, { code: "AGENT_HISTORY_NO_ANSWER", error: "no answer" });
  const other = new ApiError(409, { code: "AGENT_NO_ANSWER", error: "no answer" });
  expect(isRetryableQueryError(noAnswer)).toBe(false);
  expect(queryRetry(0, noAnswer)).toBe(false);
  expect(queryRetry(0, other)).toBe(true);
});

const commentsRead = ["comments", "CORE-1"];
const serverDown = { error: new Error("the server is down"), nextPage: false, refused: false };

async function failedThenWritten(): Promise<DispatchQueryClient> {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(commentsRead, ["kept"]);
  await client
    .fetchQuery({
      queryFn: () => Promise.reject(serverDown.error),
      queryKey: commentsRead,
    })
    .catch(() => undefined);
  client.setQueryData(commentsRead, ["kept", "written"]);
  return client;
}

function nextReadStarts(client: DispatchQueryClient): void {
  void client
    .fetchQuery({ queryFn: () => new Promise<string[]>(() => {}), queryKey: commentsRead })
    .catch(() => undefined);
}

test("a failed read stays failed after a write and when the next read starts", async () => {
  const client = await failedThenWritten();
  expect(failedRead(client, commentsRead)).toEqual(serverDown);
  nextReadStarts(client);
  expect(client.getQueryState(commentsRead)?.fetchStatus).toBe("fetching");
  expect(failedRead(client, commentsRead)).toEqual(serverDown);
});

test("a failed read stays failed while the next read is paused offline", async () => {
  const client = await failedThenWritten();
  onlineManager.setOnline(false);
  try {
    nextReadStarts(client);
    expect(client.getQueryState(commentsRead)?.fetchStatus).toBe("paused");
    expect(failedRead(client, commentsRead)).toEqual(serverDown);
  } finally {
    onlineManager.setOnline(true);
  }
});

test("a failed read stays failed through a write during the next read", async () => {
  const client = await failedThenWritten();
  nextReadStarts(client);
  client.setQueryData(commentsRead, ["kept", "written", "again"]);
  expect(failedRead(client, commentsRead)).toEqual(serverDown);
});

test("a failed read stays failed when the next read is cancelled after a write during it", async () => {
  const client = await failedThenWritten();
  nextReadStarts(client);
  client.setQueryData(commentsRead, ["kept", "written", "again"]);
  await client.cancelQueries({ queryKey: commentsRead });
  expect(client.getQueryState(commentsRead)?.fetchStatus).toBe("idle");
  expect(failedRead(client, commentsRead)).toEqual(serverDown);
});

test("a read that succeeds ends a failed read, and a read that never failed is not failed after a write", async () => {
  const client = await failedThenWritten();
  await client.fetchQuery({ queryFn: () => Promise.resolve(["read"]), queryKey: commentsRead });
  expect(failedRead(client, commentsRead)).toBeUndefined();
  const fresh = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  await fresh.fetchQuery({ queryFn: () => Promise.resolve(["read"]), queryKey: commentsRead });
  fresh.setQueryData(commentsRead, ["read", "written"]);
  expect(failedRead(fresh, commentsRead)).toBeUndefined();
});

test.each([403, 404])(
  "a read answered with %i stays refused through a later failure, until a read succeeds",
  async (status) => {
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(commentsRead, ["kept"]);
    const read = (queryFn: () => Promise<string[]>) =>
      client.fetchQuery({ queryFn, queryKey: commentsRead }).catch(() => undefined);
    await read(() => Promise.reject(serverDown.error));
    expect(failedRead(client, commentsRead)?.refused).toBe(false);
    const refusal = new ApiError(status, { error: "no" });
    await read(() => Promise.reject(refusal));
    await read(() => Promise.reject(serverDown.error));
    expect(failedRead(client, commentsRead)).toEqual({
      error: refusal,
      nextPage: false,
      refused: true,
    });
    await read(() => Promise.resolve(["read"]));
    await read(() => Promise.reject(serverDown.error));
    expect(failedRead(client, commentsRead)).toEqual(serverDown);
  }
);

test.each([
  { end: "got no answer", error: serverDown.error, kind: "loading" },
  { end: "was refused", error: new ApiError(404, { error: "no" }), kind: "refused" },
] as const)(
  "a forgotten read that $end is $kind when it is read again",
  async ({ error, kind }) => {
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(commentsRead, ["kept"]);
    const read = (queryFn: () => Promise<string[]>) =>
      client.fetchQuery({ queryFn, queryKey: commentsRead }).catch(() => undefined);
    await read(() => Promise.reject(error));
    forgetUndrawnReads(client, [{ queryKey: commentsRead }]);
    const answer = Promise.withResolvers<string[]>();
    const again = read(() => answer.promise);
    expect(client.getQueryState(commentsRead)).toMatchObject({
      data: undefined,
      fetchStatus: "fetching",
    });
    expect(readState(client, commentsRead).kind).toBe(kind);
    answer.resolve(["read"]);
    await again;
    expect(readState(client, commentsRead).kind).toBe("current");
  }
);

function pagedRead(client: DispatchQueryClient) {
  let failure: Error | undefined;
  const queryKey = ["activity", "CORE-1"];
  const list = new InfiniteQueryObserver(client, {
    getNextPageParam: (last: number) => last + 1,
    initialPageParam: 0,
    queryFn: ({ pageParam }) =>
      failure === undefined ? Promise.resolve(pageParam) : Promise.reject(failure),
    queryKey,
  });
  return {
    failed: () => failedRead(client, queryKey),
    pages: () => client.getQueryData<{ pages: number[] }>(queryKey)?.pages,
    stale: () => client.getQueryState(queryKey)?.isInvalidated,
    read: async (what: "next page" | "whole list", failsWith?: Error) => {
      failure = failsWith;
      await (what === "next page" ? list.fetchNextPage() : list.refetch());
    },
  };
}

test("the next page of a list, loaded or not, leaves the failure of the list's last refresh until the list is read again", async () => {
  const list = pagedRead(
    new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })
  );
  const refresh = new Error("the refresh failed");
  await list.read("whole list");
  await list.read("whole list", refresh);
  expect(list.failed()).toEqual({ error: refresh, nextPage: false, refused: false });
  await list.read("next page");
  expect(list.pages()).toEqual([0, 1]);
<<<<<<< db616a0bcd0d98aaca3948d8afaca4383c175885
  expect(list.failed()).toEqual({ error: refresh, nextPage: false, refused: false });
=======
  expect(list.failed()).toEqual({ error: refresh, gone: false, nextPage: false });
  expect(list.stale(), "the page made the list read as fresh").toBe(true);
>>>>>>> 1e738c0c6c4c3f242c259d56a37a986543453c16
  await list.read("next page", new Error("the page failed"));
  expect(list.failed()).toEqual({ error: refresh, nextPage: false, refused: false });
  await list.read("whole list");
  expect(list.failed()).toBeUndefined();
  await list.read("next page");
  expect(list.stale()).toBe(false);
});

test("the failure of a next page ends with that page, and gives way to the failure of a refresh", async () => {
  const list = pagedRead(
    new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })
  );
  const page = new Error("the page failed");
  const refresh = new Error("the refresh failed");
  await list.read("whole list");
  await list.read("next page", page);
  expect(list.failed()).toEqual({ error: page, nextPage: true, refused: false });
  await list.read("next page");
  expect(list.failed()).toBeUndefined();
  await list.read("next page", page);
  await list.read("whole list", refresh);
  expect(list.failed()).toEqual({ error: refresh, nextPage: false, refused: false });
});

test("a refused next page is not a refusal of the list, whatever its refreshes did before and do after", async () => {
  const list = pagedRead(
    new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })
  );
  const refused = new ApiError(403, { error: "no" });
  const refresh = new Error("the refresh failed");
  await list.read("whole list");
  await list.read("next page", refused);
  expect(list.failed()).toEqual({ error: refused, nextPage: true, refused: true });
  await list.read("whole list", refresh);
  expect(list.failed()).toEqual({ error: refresh, nextPage: false, refused: false });
  await list.read("next page", refused);
  expect(list.failed()).toEqual({ error: refresh, nextPage: false, refused: false });
  await list.read("whole list", refused);
  await list.read("next page", refresh);
  await list.read("whole list", refresh);
  expect(list.failed()).toEqual({ error: refused, nextPage: false, refused: true });
  expect(list.pages()).toEqual([0]);
});

test("a read asked afresh is judged by the answer of a read that started after it, not by the one already out, a write, or a read with no answer", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const queryKey = ["afresh"];
  const asked: { reject: (error: Error) => void; resolve: (words: string) => void }[] = [];
  const observer = new QueryObserver(client, {
    queryFn: () => {
      const read = Promise.withResolvers<string>();
      asked.push(read);
      return read.promise;
    },
    queryKey,
  });
  const stop = observer.subscribe(() => {});
  const judged: boolean[] = [];
  const judge = () => void readAfresh(client, queryKey).then((isRead) => judged.push(isRead));
  try {
    await settle();
    judge();
    await settle();
    asked[0]?.resolve("asked before");
    await settle();
    expect(asked).toHaveLength(2);
    client.setQueryData(queryKey, "written");
    asked[1]?.reject(new TypeError("Failed to fetch"));
    await settle();
    client.setQueryData(queryKey, "written again");
    await settle();
    expect(judged).toEqual([]);
    void client.invalidateQueries({ queryKey });
    await settle();
    asked[2]?.resolve("asked after");
    await settle();
    expect(judged).toEqual([true]);

    judge();
    await settle();
    asked[3]?.reject(new ApiError(403, { code: "FORBIDDEN", error: "not yours" }));
    await settle();
    expect(judged).toEqual([true, false]);
    expect(asked).toHaveLength(4);
  } finally {
    stop();
  }
  expect(await readAfresh(client, queryKey)).toBe(false);
});
