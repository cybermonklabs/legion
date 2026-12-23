import { expect, jest, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import { QueryClient, type QueryKey, QueryObserver } from "@tanstack/react-query";

import { jump, realClock } from "../../__tests__/fake-clock";
import {
  ApiError,
  REFERENCE_TARGETS_MAX,
  REFERENCE_TARGETS_MAX_QUERY_CHARS,
} from "../../api/client";
import { unknownEventTargets } from "../../api/event-refresh";
import { QUERY_RETRY_DELAY_MS, queryRetryDelay } from "../../api/query-client";
import {
  hearRefresh,
  refreshQueries,
  settleHeardRefreshes,
  trackQueryFetches,
} from "../../api/query-refresh";
import {
  fullBatches,
  type ReadMember,
  type ReadSeveralAnswer,
  ReadsTogether,
} from "./reference-reads-together";
import { cancelGatheredFetch, readTogetherOptions } from "./reference-target";

/**
 * One turn of the loader's own flush: a zero-delay timer made after the loader scheduled its
 * flush fires after that flush, since timers of one delay fire in the order they were made. A row
 * that asserts a request was not sent waits for this turn, the one the request would have gone
 * in; a request that was sent is waited for as a fact (`until`).
 */
function afterTheLoadersTurn(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, 0);
  return promise;
}

/** The query string one request of `paths` writes, as the client writes it. */
function queryOf(paths: readonly string[]): string {
  return paths.map((path) => new URLSearchParams({ read: path }).toString()).join("&");
}

/** A comment's single read, named as its client sends it. */
const comment = (index: number) =>
  `/api/v1/comments/${String(index).padStart(8, "0")}-0000-4000-8000-000000000000`;

/** A question map's single read, which a reader holds the page's reads for. */
const QUESTION_MAP = "/api/v1/references/questions?id=doc-1&kind=artifact";

/** A stub read of several records, and the reads each request it was sent named. */
interface StubReads {
  readonly sent: string[][];
  readonly readSeveral: (reads: readonly string[]) => Promise<ReadSeveralAnswer>;
}

/** A read of several records whose every member answers 200 with a body naming its read. */
function answeringEach(): StubReads {
  const sent: string[][] = [];
  return {
    readSeveral: (reads) => {
      sent.push([...reads]);
      return Promise.resolve({
        items: reads.map((read): ReadMember => ({ body: { read }, read, status: 200 })),
      });
    },
    sent,
  };
}

/** The body each stub member answers; a stub that counts its requests adds the number of the
 *  request that carried it, so a row can tell an earlier answer from a later one. */
interface AskBody {
  readonly read: string;
  readonly request?: number;
}

/** A query function `readTogetherOptions` replaces, there to type each fixture query's data. */
const replacedRead = (): Promise<AskBody> =>
  Promise.reject(new Error("the page's reads answer this query"));

/** A stub whose requests answer only once `release` is called. */
interface HeldReads extends StubReads {
  readonly release: () => void;
}

/** `answeringEach`, but each request answers only once `release` is called, and each member's
 *  body names the request that carried it. */
function holdingEach(): HeldReads {
  const sent: string[][] = [];
  const held: (() => void)[] = [];
  return {
    readSeveral: (reads) => {
      sent.push([...reads]);
      const request = sent.length;
      const { promise, resolve } = Promise.withResolvers<ReadSeveralAnswer>();
      held.push(() =>
        resolve({
          items: reads.map(
            (read): ReadMember => ({ body: { read, request } satisfies AskBody, read, status: 200 })
          ),
        })
      );
      return promise;
    },
    release: () => {
      for (const answer of held.splice(0)) answer();
    },
    sent,
  };
}

/** An ask's read and its thread's, gathered under one read path; `id` keys both. */
function gatheredAskReads(reads: StubReads = answeringEach(), id = "shared") {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const together = new ReadsTogether(reads.readSeveral);
  const path = `/api/v1/asks/${id}`;
  together.open();
  return {
    client,
    path,
    reads,
    target: readTogetherOptions(
      { meta: { referenceRead: path }, queryFn: replacedRead, queryKey: ["ask", id] },
      together
    ),
    thread: readTogetherOptions(
      {
        meta: { referenceRead: path, referenceReadAnswersSiblings: true },
        queryFn: replacedRead,
        queryKey: ["ask-thread", id],
      },
      together
    ),
    together,
  };
}

/** Answers the mounted thread's first read, then starts a refetch of it that `held` holds. */
async function refetchHeld(
  held: HeldReads,
  client: QueryClient,
  queryKey: QueryKey
): Promise<{ readonly refetch: Promise<void> }> {
  await until("the thread's first read is sent", () => held.sent.length === 1);
  held.release();
  await until("the thread holds its first answer", () => client.getQueryData(queryKey));
  const refetch = client.refetchQueries({ exact: true, queryKey });
  await until("the thread's refetch is sent", () => held.sent.length === 2);
  return { refetch };
}

test("a first read does not take a sibling's answer that an event's refresh still owes", async () => {
  const held = holdingEach();
  const { client, target, thread } = gatheredAskReads(held);
  trackQueryFetches(client);
  const unsubscribe = new QueryObserver(client, thread).subscribe(() => undefined);
  try {
    const { refetch } = await refetchHeld(held, client, thread.queryKey);
    refreshQueries(client, [{ queryKey: ["ask-thread"] }]);
    held.release();
    await refetch;
    // The read begun before the event landed and cleared the stale mark; the refresh it owes
    // waits for the scheduler's interval.
    const beforeTheEvent = client.getQueryData(thread.queryKey);
    expect(client.getQueryState(thread.queryKey)?.isInvalidated).toBe(false);
    const answer = client.fetchQuery(target);
    await afterTheLoadersTurn();
    held.release();
    expect(await answer).not.toEqual(beforeTheEvent);
  } finally {
    unsubscribe();
    held.release();
    client.clear();
  }
});

test("a first read does not take a sibling's answer while the refresh an event made is out", async () => {
  const held = holdingEach();
  const { client, target, thread } = gatheredAskReads(held);
  trackQueryFetches(client);
  const unsubscribe = new QueryObserver(client, thread).subscribe(() => undefined);
  try {
    const { refetch } = await refetchHeld(held, client, thread.queryKey);
    refreshQueries(client, [{ queryKey: ["ask-thread"] }]);
    held.release();
    await refetch;
    await until("the refresh the event owed the thread is sent", () => held.sent.length === 3);
    // The scheduler forgave the debt as it sent that read, and the body from before the event is
    // still the thread's, with no stale mark.
    const beforeTheEvent = client.getQueryData(thread.queryKey);
    expect(client.getQueryState(thread.queryKey)?.isInvalidated).toBe(false);
    const answer = client.fetchQuery(target);
    await afterTheLoadersTurn();
    held.release();
    expect(await answer).not.toEqual(beforeTheEvent);
  } finally {
    unsubscribe();
    held.release();
    client.clear();
  }
});

test("a first read does not take a sibling's answer while an event's check waits on its cancelled fetch", async () => {
  const held = holdingEach();
  const { client, target, thread } = gatheredAskReads(held);
  const unsubscribe = new QueryObserver(client, thread).subscribe(() => undefined);
  try {
    const { refetch } = await refetchHeld(held, client, thread.queryKey);
    refreshQueries(client, [{ queryKey: ["ask-thread"], when: () => true }]);
    // The check waits on the read that is out. Cancelling that read leaves the thread idle with
    // its body from before the event, and no answer has judged the check.
    await client.cancelQueries({ exact: true, queryKey: thread.queryKey });
    await refetch;
    const beforeTheEvent = client.getQueryData<AskBody>(thread.queryKey);
    expect(client.getQueryState(thread.queryKey)).toMatchObject({
      fetchStatus: "idle",
      isInvalidated: false,
      status: "success",
    });
    const answer = client.fetchQuery(target);
    await until("the ask's read is sent", () => held.sent.length === 3);
    held.release();
    expect<AskBody>(await answer).not.toEqual(beforeTheEvent);
  } finally {
    unsubscribe();
    held.release();
    client.clear();
  }
});

// The feed hears an event as it arrives and hands its refresh to the scheduler at the end of its
// batch window: inside the window the thread holds no stale mark and owes the scheduler nothing,
// though its answer is older than the event.
test("a first read does not take a sibling's answer that an event the feed has heard owes", async () => {
  const held = holdingEach();
  const { client, target, thread } = gatheredAskReads(held);
  trackQueryFetches(client);
  const unsubscribe = new QueryObserver(client, thread).subscribe(() => undefined);
  try {
    await until("the thread's first read is sent", () => held.sent.length === 1);
    held.release();
    await until("the thread holds its first answer", () => client.getQueryData(thread.queryKey));
    const beforeTheEvent = client.getQueryData<AskBody>(thread.queryKey);
    hearRefresh(client, [{ queryKey: ["ask-thread"] }, { queryKey: ["ask"] }]);
    expect(client.getQueryState(thread.queryKey)?.isInvalidated).toBe(false);
    const answer = client.fetchQuery(target);
    await afterTheLoadersTurn();
    held.release();
    expect<AskBody>(await answer).not.toEqual(beforeTheEvent);
  } finally {
    unsubscribe();
    held.release();
    settleHeardRefreshes(client);
    client.clear();
  }
});

// An event this build cannot read reaches a read only through a test of its key or data, so its
// arrival owes nothing the sibling rule reads, and an ask in the cache but not yet read - one a
// component has just mounted - takes the thread's answer from before the event. The batch's
// refresh must still mark the ask stale. The keys name the event's issue, as
// `unknownEventTargets`' first target tests.
test("an ask that took its thread's answer while the feed held an event this build cannot read is marked stale by the batch's refresh", async () => {
  const held = holdingEach();
  const { client, target, thread } = gatheredAskReads(held, "CORE-1");
  trackQueryFetches(client);
  const unsubscribe = new QueryObserver(client, thread).subscribe(() => undefined);
  try {
    await until("the thread's first read is sent", () => held.sent.length === 1);
    held.release();
    await until("the thread holds its first answer", () => client.getQueryData(thread.queryKey));
    const beforeTheEvent = client.getQueryData<AskBody>(thread.queryKey);
    client.getQueryCache().build(client, target);
    const targets = unknownEventTargets({ issue_key: "CORE-1", type: "dispatch.unread_kind" });
    hearRefresh(client, targets);
    expect<AskBody | undefined>(await client.fetchQuery(target)).toEqual(beforeTheEvent);
    refreshQueries(client, targets, { heard: true });
    expect(client.getQueryState(target.queryKey)?.isInvalidated).toBe(true);
  } finally {
    unsubscribe();
    held.release();
    settleHeardRefreshes(client);
    client.clear();
  }
});

test("an ask whose first read failed reads a new body when an event refreshes it before its thread", async () => {
  const held = holdingEach();
  const { client, target, thread } = gatheredAskReads(held);
  const failure = new Error("the ask's first read failed");
  let unsubscribe: () => void = () => undefined;
  try {
    const threadAnswer = client.fetchQuery(thread);
    await until("the thread's read is sent", () => held.sent.length === 1);
    held.release();
    const beforeTheEvent = await threadAnswer;
    await expect(
      client.fetchQuery({ ...target, queryFn: () => Promise.reject(failure) })
    ).rejects.toBe(failure);
    unsubscribe = new QueryObserver(client, { ...target, retryOnMount: false }).subscribe(
      () => undefined
    );
    // The event names the ask before its thread, so the ask's refetch starts before the thread,
    // which nothing renders, is marked stale.
    refreshQueries(client, [
      { queryKey: ["ask", "shared"] },
      { queryKey: ["ask-thread", "shared"] },
    ]);
    await until("the ask's refetch is sent", () => held.sent.length === 2);
    held.release();
    await until("the ask holds an answer", () => client.getQueryData(target.queryKey));
    expect(client.getQueryData<AskBody>(target.queryKey)).not.toEqual(beforeTheEvent);
  } finally {
    unsubscribe();
    held.release();
    client.clear();
  }
});

// A margin card's thread can hold what the Inbox answered (`useAskThreadRead`'s `initialThread`)
// rather than a read of its own; an event's refresh treats that seed as it treats a read.
test("an ask whose first read failed reads a new body when an event refreshes it before its seeded thread", async () => {
  const held = holdingEach();
  const { client, path, target, thread } = gatheredAskReads(held);
  const failure = new Error("the ask's first read failed");
  const seed: AskBody = { read: path, request: 0 };
  let unsubscribe: () => void = () => undefined;
  try {
    expect<AskBody>(await client.ensureQueryData({ ...thread, initialData: seed })).toBe(seed);
    await expect(
      client.fetchQuery({ ...target, queryFn: () => Promise.reject(failure) })
    ).rejects.toBe(failure);
    unsubscribe = new QueryObserver(client, { ...target, retryOnMount: false }).subscribe(
      () => undefined
    );
    refreshQueries(client, [
      { queryKey: ["ask", "shared"] },
      { queryKey: ["ask-thread", "shared"] },
    ]);
    await until("the ask's refetch is sent", () => held.sent.length === 1);
    held.release();
    await until("the ask holds an answer", () => client.getQueryData(target.queryKey));
    expect(client.getQueryData<AskBody>(target.queryKey)).toEqual({ read: path, request: 1 });
  } finally {
    unsubscribe();
    held.release();
    client.clear();
  }
});

// The whole-cache refresh after a gap in the live feed (`refreshQueries` with no targets) reaches
// queries in the order the cache holds them; the ask's key here is cached before its thread's, so
// the refresh drives the failed ask before it marks the thread.
test("an ask whose first read failed reads a new body when a feed gap refreshes the whole cache", async () => {
  const held = holdingEach();
  const { client, path, target, thread } = gatheredAskReads(held);
  const failure = new Error("the ask's first read failed");
  let unsubscribe: () => void = () => undefined;
  try {
    await expect(
      client.fetchQuery({ ...target, queryFn: () => Promise.reject(failure) })
    ).rejects.toBe(failure);
    unsubscribe = new QueryObserver(client, { ...target, retryOnMount: false }).subscribe(
      () => undefined
    );
    const threadAnswer = client.fetchQuery(thread);
    await until("the thread's read is sent", () => held.sent.length === 1);
    held.release();
    expect<AskBody>(await threadAnswer).toEqual({ read: path, request: 1 });
    refreshQueries(client);
    await until("the ask's refetch is sent", () => held.sent.length === 2);
    held.release();
    await until("the ask holds an answer", () => client.getQueryData(target.queryKey));
    expect(client.getQueryData<AskBody>(target.queryKey)).toEqual({ read: path, request: 2 });
  } finally {
    unsubscribe();
    held.release();
    client.clear();
  }
});

test("an ask whose first read failed reads again when it is asked again, with no event", async () => {
  const held = holdingEach();
  const { client, path, target, thread } = gatheredAskReads(held);
  const failure = new Error("the ask's first read failed");
  try {
    const threadAnswer = client.fetchQuery(thread);
    await until("the thread's read is sent", () => held.sent.length === 1);
    held.release();
    await threadAnswer;
    await expect(
      client.fetchQuery({ ...target, queryFn: () => Promise.reject(failure) })
    ).rejects.toBe(failure);
    const answer = client.fetchQuery(target);
    await until("the ask's second read is sent", () => held.sent.length === 2);
    held.release();
    expect<AskBody>(await answer).toEqual({ read: path, request: 2 });
  } finally {
    held.release();
    client.clear();
  }
});

// A query's retry runs its function again inside the same fetch, after the first attempt failed
// and before the fetch counts an error: by then a sibling may hold an answer, which the retry
// must not take.
test("an ask's retry after its first attempt failed reads again rather than take its thread's answer", async () => {
  const sent: string[][] = [];
  const busy = { code: "DATABASE_BUSY", error: "the database is busy" };
  // An earlier row's loader can leave its zero-delay flush timer on the real clock. Installed over
  // it, the fake clock fires this row's flush one jump late, so one real turn lets it fire first.
  await afterTheLoadersTurn();
  // The fake clock goes in before the loader opens, so its flush timer is the clock's to move.
  jest.useFakeTimers();
  const { client, path, target, thread } = gatheredAskReads({
    readSeveral: (reads) => {
      sent.push([...reads]);
      const request = sent.length;
      return Promise.resolve({
        items: reads.map(
          (read): ReadMember =>
            request === 1
              ? { body: busy, read, status: 503 }
              : { body: { read, request } satisfies AskBody, read, status: 200 }
        ),
      });
    },
    sent,
  });
  try {
    const answer = client.fetchQuery({ ...target, retry: 1, retryDelay: 1_000 });
    await jump(0);
    expect(sent).toHaveLength(1);
    expect(client.getQueryState(target.queryKey)?.fetchFailureCount).toBe(1);
    const threadAnswer = client.fetchQuery(thread);
    await jump(0);
    expect<AskBody>(await threadAnswer).toEqual({ read: path, request: 2 });
    await jump(1_000);
    expect<AskBody>(await answer).toEqual({ read: path, request: 3 });
  } finally {
    client.clear();
    realClock();
  }
});

test("a first read reuses a successful sibling's answer without another request", async () => {
  const { client, path, reads, target, thread } = gatheredAskReads();
  try {
    const first = await client.fetchQuery(thread);
    expect(first).toEqual({ read: "/api/v1/asks/shared" });
    expect<AskBody>(await client.fetchQuery(target)).toBe(first);
    await afterTheLoadersTurn();
    expect(reads.sent).toEqual([[path]]);
  } finally {
    client.clear();
  }
});

test("a first read does not reuse an invalidated sibling's answer", async () => {
  const { client, path, reads, target, thread } = gatheredAskReads();
  try {
    await client.fetchQuery(thread);
    await client.invalidateQueries({ exact: true, queryKey: thread.queryKey });
    expect<AskBody>(await client.fetchQuery(target)).toEqual({ read: "/api/v1/asks/shared" });
    expect(reads.sent).toEqual([[path], [path]]);
  } finally {
    client.clear();
  }
});

test("a refresh reads again even while a successful sibling holds the same answer", async () => {
  const { client, path, reads, target, thread } = gatheredAskReads();
  try {
    await client.fetchQuery(thread);
    await client.fetchQuery(target);
    expect(reads.sent).toEqual([[path]]);
    expect<AskBody>(await client.fetchQuery({ ...target, staleTime: 0 })).toEqual({
      read: "/api/v1/asks/shared",
    });
    expect(reads.sent).toEqual([[path], [path]]);
  } finally {
    client.clear();
  }
});

test("a first read does not reuse a sibling whose refresh failed", async () => {
  const { client, path, reads, target, thread } = gatheredAskReads();
  const failure = new Error("the thread's refresh failed");
  try {
    await client.fetchQuery(thread);
    await expect(
      client.fetchQuery({
        ...thread,
        queryFn: () => Promise.reject(failure),
        staleTime: 0,
      })
    ).rejects.toBe(failure);
    expect(client.getQueryData<AskBody>(thread.queryKey)).toEqual({ read: "/api/v1/asks/shared" });
    expect<AskBody>(await client.fetchQuery(target)).toEqual({ read: "/api/v1/asks/shared" });
    expect(reads.sent).toEqual([[path], [path]]);
  } finally {
    client.clear();
  }
});

test("a thread's first read does not take the answer of the ask's own key", async () => {
  const { client, path, reads, target, thread } = gatheredAskReads();
  try {
    await client.fetchQuery(target);
    expect<AskBody>(await client.fetchQuery(thread)).toEqual({ read: "/api/v1/asks/shared" });
    expect(reads.sent).toEqual([[path], [path]]);
  } finally {
    client.clear();
  }
});

test("a first read does not reuse a sibling that names another read path", async () => {
  const { client, path, reads, target, thread, together } = gatheredAskReads();
  const other = readTogetherOptions(
    {
      ...thread,
      meta: { referenceRead: "/api/v1/asks/other", referenceReadAnswersSiblings: true },
    },
    together
  );
  try {
    await client.fetchQuery(other);
    expect<AskBody>(await client.fetchQuery(target)).toEqual({ read: "/api/v1/asks/shared" });
    expect(reads.sent).toEqual([["/api/v1/asks/other"], [path]]);
  } finally {
    client.clear();
  }
});

// A reader that must send its own read of a record - an Inbox open - takes back a fetch of it that
// waits on the page's reads (`cancelGatheredFetch`): its query stands as it did before that fetch,
// and the read leaves the page's next request unless another key still waits on it there. A
// fetch sent alone is left out.
test("a gathered fetch taken back before it is sent stands as before and leaves the page's request unless another key waits on its read", async () => {
  const { client, path, reads, target, thread, together } = gatheredAskReads();
  const threadQuery = () => client.getQueryCache().find({ exact: true, queryKey: thread.queryKey });
  try {
    let release = together.pause();
    void client.prefetchQuery(thread);
    expect(threadQuery()?.state.fetchStatus).toBe("fetching");
    cancelGatheredFetch(threadQuery());
    expect(threadQuery()?.state).toMatchObject({
      data: undefined,
      fetchStatus: "idle",
      status: "pending",
    });
    release();
    await afterTheLoadersTurn();
    expect(reads.sent).toEqual([]);

    release = together.pause();
    void client.prefetchQuery(thread);
    const answer = client.fetchQuery(target);
    cancelGatheredFetch(threadQuery());
    release();
    expect<AskBody>(await answer).toEqual({ read: path });
    expect(reads.sent).toEqual([[path]]);
    expect(threadQuery()?.state.data).toBeUndefined();

    const alone = { queryFn: () => new Promise<AskBody>(() => {}), queryKey: ["ask", "alone"] };
    void client.prefetchQuery(alone);
    const aloneQuery = client.getQueryCache().find({ exact: true, queryKey: alone.queryKey });
    cancelGatheredFetch(aloneQuery);
    expect(aloneQuery?.state.fetchStatus).toBe("fetching");
  } finally {
    client.clear();
  }
});

// A read the page's reads have already sent goes on as it went: the fetch taken back stands as
// before it, and that request's answer does not land in its query.
test("a gathered fetch taken back once its read is sent stands as before, and the read's answer does not land in it", async () => {
  const held = holdingEach();
  const { client, thread } = gatheredAskReads(held);
  const threadQuery = () => client.getQueryCache().find({ exact: true, queryKey: thread.queryKey });
  try {
    void client.prefetchQuery(thread);
    await until("the thread's read is sent", () => held.sent.length === 1);
    cancelGatheredFetch(threadQuery());
    expect(threadQuery()?.state).toMatchObject({ fetchStatus: "idle", status: "pending" });
    held.release();
    await afterTheLoadersTurn();
    expect(threadQuery()?.state).toMatchObject({
      data: undefined,
      fetchStatus: "idle",
      status: "pending",
    });
  } finally {
    client.clear();
  }
});

// Every request but the last is full: one more of the reads would pass the count or the
// characters of query string the names read keeps (`referenceTargetBatches`), and every read is in
// exactly one request, in the order the reads came.
test("reads are packed into requests that are each full but the last, within both bounds", () => {
  const many = Array.from({ length: REFERENCE_TARGETS_MAX * 2 + 3 }, (_, index) => `/r/${index}`);
  const byCount = fullBatches(many, (path) => path);
  expect(byCount.map((batch) => batch.length)).toEqual([
    REFERENCE_TARGETS_MAX,
    REFERENCE_TARGETS_MAX,
    3,
  ]);
  expect(byCount.flat()).toEqual(many);

  const comments = Array.from({ length: 400 }, (_, index) => comment(index));
  const byLength = fullBatches(comments, (path) => path);
  expect(byLength.length).toBeGreaterThan(1);
  expect(byLength.flat()).toEqual(comments);
  const shortest = Math.min(
    ...comments.map((path) => new URLSearchParams({ read: path }).toString().length)
  );
  for (const [index, batch] of byLength.entries()) {
    expect(queryOf(batch).length).toBeLessThanOrEqual(REFERENCE_TARGETS_MAX_QUERY_CHARS);
    if (index < byLength.length - 1) {
      expect(
        batch.length === REFERENCE_TARGETS_MAX ||
          queryOf(batch).length + 1 + shortest > REFERENCE_TARGETS_MAX_QUERY_CHARS
      ).toBe(true);
    }
  }

  // A request a later, shorter read still fits takes it rather than closing early.
  const long = `/r/${"x".repeat(REFERENCE_TARGETS_MAX_QUERY_CHARS - 100)}`;
  const short = "/r/short";
  expect(fullBatches([long, long, short], (path) => path)).toEqual([[long, short], [long]]);
  // A read longer than the whole budget goes alone.
  const past = `/r/${"x".repeat(REFERENCE_TARGETS_MAX_QUERY_CHARS)}`;
  expect(fullBatches([short, past], (path) => path)).toEqual([[short], [past]]);
});

// The page's first wave goes in one flush once the page opens its reads, and every read of it,
// one read alone included, goes in a read of several: no record the page gathers is read alone.
test("reads wait for the page to open them, then go together, a lone read among them", async () => {
  const reads = answeringEach();
  const together = new ReadsTogether(reads.readSeveral);
  const answers = [together.read(comment(1)), together.read(comment(2))];
  await afterTheLoadersTurn();
  expect(reads.sent).toEqual([]);
  together.open();
  expect(await Promise.all(answers)).toEqual([{ read: comment(1) }, { read: comment(2) }]);
  expect(reads.sent).toEqual([[comment(1), comment(2)]]);

  // A read made once the reads are open - an event's refresh of one record - goes alone in a
  // read of several, and two queries naming one read share it.
  const again = [together.read(comment(3)), together.read(comment(3))];
  expect(await Promise.all(again)).toEqual([{ read: comment(3) }, { read: comment(3) }]);
  expect(reads.sent).toEqual([[comment(1), comment(2)], [comment(3)]]);
});

// A member answers what its single read answers: its body, or the refusal its status and body
// say, as the client makes the error of a refused single read. A member the answer lacks, and a
// request that failed, fail every read they hold, so each query retries and shows its error as
// the single read's failure would.
test("each read is answered by its member, and a failed request fails each read it held", async () => {
  const together = new ReadsTogether((reads) =>
    Promise.resolve({
      items: [
        { body: { body: "A remark." }, read: reads[0] ?? "", status: 200 },
        {
          body: { code: "NOT_FOUND", error: "comment not found" },
          read: reads[1] ?? "",
          status: 404,
        },
      ],
    })
  );
  together.open();
  const [found, missing, unanswered] = [
    together.read(comment(1)),
    together.read(comment(2)),
    together.read(comment(3)),
  ];
  expect(await found).toEqual({ body: "A remark." });
  const refusal = await missing.catch((error: unknown) => error);
  expect(refusal).toBeInstanceOf(ApiError);
  expect((refusal as ApiError).status).toBe(404);
  expect((refusal as ApiError).code).toBe("NOT_FOUND");
  expect(await unanswered.catch((error: unknown) => (error as Error).message)).toContain(
    comment(3)
  );

  const failure = new Error("503 Service Unavailable");
  const failing = new ReadsTogether(() => Promise.reject(failure));
  failing.open();
  const held = [failing.read(comment(4)), failing.read(comment(5))];
  expect(await Promise.all(held.map((read) => read.catch((error: unknown) => error)))).toEqual([
    failure,
    failure,
  ]);
});

// A member refused for a busy moment carries the Retry-After its single read's route wrote, and
// the read's failure carries the wait it names: the page's query waits that long before it reads
// the member again (`queryRetryDelay`), as it waits before it reads the single read again, rather
// than the page's own short wait. A busy member that names no wait keeps the page's own.
test("a member refused for a busy moment is read again after the wait its route asked for", async () => {
  const busy = { code: "DATABASE_BUSY", error: "the database is busy" };
  const together = new ReadsTogether((reads) =>
    Promise.resolve({
      items: [
        { body: busy, read: reads[0] ?? "", retry_after: "7", status: 503 },
        { body: busy, read: reads[1] ?? "", status: 503 },
      ],
    })
  );
  together.open();
  const [named, unnamed] = await Promise.all(
    [together.read(comment(1)), together.read(comment(2))].map((read) =>
      read.catch((error: unknown) => error)
    )
  );
  expect(named).toBeInstanceOf(ApiError);
  expect((named as ApiError).retryAfterMs).toBe(7_000);
  expect(queryRetryDelay(0, named, () => 0)).toBe(7_000);
  expect((unnamed as ApiError).retryAfterMs).toBeUndefined();
  expect(queryRetryDelay(0, unnamed, () => 0)).toBe(QUERY_RETRY_DELAY_MS);
});

// Every request is one kind, a read of several records. A reader that waits on an answer which
// makes more reads - a body whose question map names the ask a `#id` reads, a link whose
// shortened id's graph read names its record - holds the page's reads until the render that
// mounts those reads. The first request leads with the question map, since a reader holds until
// it answers, and is filled with the records already waiting, so it is full; the last request,
// the rest of the records, waits for every hold, however long the answer or the render takes -
// here a minute, far past any quiet time a loader could guess - and goes once the last is
// released, with the reads made meanwhile in it. So only the page's last request is not full. A
// hold released twice is released once.
test("the first request is full of the map and the waiting records, and the late reads join the last", async () => {
  jest.useFakeTimers();
  try {
    const reads = answeringEach();
    const together = new ReadsTogether(reads.readSeveral);
    const body = together.hold();
    const link = together.hold();
    const records = Array.from({ length: REFERENCE_TARGETS_MAX + 2 }, (_, index) => `/r/${index}`);
    const answers = [
      ...records.map((path) => together.read(path)),
      together.read(QUESTION_MAP, true),
    ];
    together.open();
    await jump(60_000);
    const first = [QUESTION_MAP, ...records.slice(0, REFERENCE_TARGETS_MAX - 1)];
    expect(reads.sent).toEqual([first]);
    expect(first).toHaveLength(REFERENCE_TARGETS_MAX);

    // The body draws the `#id` the map named a minute later, and releases its hold twice.
    answers.push(together.read(comment(3)));
    body();
    body();
    await jump(60_000);
    expect(reads.sent).toEqual([first]);

    // The shortened id's record, read in the render its graph read answered in.
    answers.push(together.read(comment(4)));
    link();
    await jump(0);
    expect(reads.sent).toEqual([
      first,
      [...records.slice(REFERENCE_TARGETS_MAX - 1), comment(3), comment(4)],
    ]);
    expect(await Promise.all(answers)).toEqual(
      [...records, QUESTION_MAP, comment(3), comment(4)].map((read) => ({ read }))
    );
  } finally {
    realClock();
  }
});

// A request that carries a read a reader waits on goes at once, with every record that fits it,
// whatever holds: holding it would hold the page for ever. A page whose every read fits one
// request so sends it, and the reads its answers make go in one more, once no reader holds.
test("a request that carries a read a reader waits on goes at once, and the reads it makes go next", async () => {
  const reads = answeringEach();
  const together = new ReadsTogether(reads.readSeveral);
  const release = together.hold();
  const answers = [
    together.read(comment(1)),
    together.read(QUESTION_MAP, true),
    together.read(comment(2)),
  ];
  together.open();
  await until("the request carrying the map is sent", () => reads.sent.length === 1);
  expect(reads.sent).toEqual([[QUESTION_MAP, comment(1), comment(2)]]);
  answers.push(together.read(comment(3)));
  await afterTheLoadersTurn();
  expect(reads.sent).toHaveLength(1);
  release();
  await until("the read the map made is sent", () => reads.sent.length === 2);
  expect(reads.sent[1]).toEqual([comment(3)]);
  expect(await Promise.all(answers)).toEqual(
    [comment(1), QUESTION_MAP, comment(2), comment(3)].map((read) => ({ read }))
  );
});

// A refresh of a query that already holds data - an event's, the one after a gap in the feed -
// is no read of a wave: no reader waits on it to draw, so it goes at the next flush while a
// reader holds, in a request of the refreshes alone, and the read of the wave beside it goes on
// waiting for the hold.
test("a refresh of a read that holds data goes while a reader holds, and the wave's read waits", async () => {
  const reads = answeringEach();
  const together = new ReadsTogether(reads.readSeveral);
  together.open();
  const release = together.hold();
  const wave = together.read(comment(1));
  const refreshed = together.read(comment(2), false, true);
  expect(await refreshed).toEqual({ read: comment(2) });
  expect(reads.sent).toEqual([[comment(2)]]);
  await afterTheLoadersTurn();
  expect(reads.sent).toEqual([[comment(2)]]);
  release();
  expect(await wave).toEqual({ read: comment(1) });
  expect(reads.sent).toEqual([[comment(2)], [comment(1)]]);
});

// The refreshes one event batch makes (`refreshQueries`) are asked in one synchronous turn, the
// turn in which the batch's refreshes of other queries fetch. They go in one request at the end of
// that turn, in a microtask, so they leave ahead of a task queued before them rather than behind
// it, and the read of the wave asked beside them goes on waiting for the reader's hold. The task
// is a real zero-delay timer, since what the row claims is the order of the event loop's turns.
// The row first waits out the flush `open` queued: a read asked before it fires joins it, and it
// fires ahead of the row's own timer.
test("refreshes asked in one turn go in one request ahead of a task queued before them", async () => {
  const reads = answeringEach();
  const together = new ReadsTogether(reads.readSeveral);
  together.open();
  await afterTheLoadersTurn();
  const release = together.hold();
  const { promise: sentByTheTask, resolve } = Promise.withResolvers<string[][]>();
  setTimeout(() => resolve([...reads.sent]), 0);
  const wave = together.read(comment(1));
  const refreshed = [
    together.read(comment(2), false, true),
    together.read(comment(3), false, true),
  ];
  expect(await sentByTheTask).toEqual([[comment(2), comment(3)]]);
  expect(await Promise.all(refreshed)).toEqual([{ read: comment(2) }, { read: comment(3) }]);
  await afterTheLoadersTurn();
  expect(reads.sent).toEqual([[comment(2), comment(3)]]);
  release();
  expect(await wave).toEqual({ read: comment(1) });
  expect(reads.sent).toEqual([[comment(2), comment(3)], [comment(1)]]);
});

// A full request goes at once, whatever holds: only the page's last request waits.
test("a full request of records goes at once while a reader holds", async () => {
  const sent: string[][] = [];
  const together = new ReadsTogether((reads) => {
    sent.push([...reads]);
    return Promise.withResolvers<ReadSeveralAnswer>().promise;
  });
  together.hold();
  const records = Array.from({ length: REFERENCE_TARGETS_MAX + 1 }, (_, index) => `/r/${index}`);
  for (const path of records) void together.read(path);
  together.open();
  await until("the full request is sent", () => sent.length === 1);
  await afterTheLoadersTurn();
  expect(sent.map((batch) => batch.length)).toEqual([REFERENCE_TARGETS_MAX]);
});

// A page that unmounts sends whatever it still holds, holds and all, so no query waits on a page
// that is gone.
test("a page that is gone sends the reads it held", async () => {
  const reads = answeringEach();
  const together = new ReadsTogether(reads.readSeveral);
  together.hold();
  const held = together.read(comment(1));
  together.close();
  expect(await held).toEqual({ read: comment(1) });
  expect(reads.sent).toEqual([[comment(1)]]);
});

// A document pauses the whole first wave, not only the last request. Replacing its loading
// view with the document hands the pause over in one commit; either cleanup releases once.
test("a loading view hands its pause to the document before the shared first wave goes", async () => {
  const reads = answeringEach();
  const together = new ReadsTogether(reads.readSeveral);
  const loaded = together.pause();
  together.open();
  const pending = together.read(comment(1));
  await afterTheLoadersTurn();
  expect(reads.sent).toEqual([]);
  const drawn = together.pause();
  loaded();
  loaded();
  await afterTheLoadersTurn();
  expect(reads.sent).toEqual([]);
  drawn();
  expect(await pending).toEqual({ read: comment(1) });
  expect(reads.sent).toEqual([[comment(1)]]);
});

test("an opening pause that never releases cannot strand the shared reads", async () => {
  jest.useFakeTimers();
  try {
    const reads = answeringEach();
    const together = new ReadsTogether(reads.readSeveral);
    const first = together.pause();
    together.open();
    const pending = together.read(comment(1));
    await jump(2_500);
    expect(reads.sent).toEqual([]);
    const second = together.pause();
    await jump(2_500);
    expect(reads.sent).toEqual([[comment(1)]]);
    expect(await pending).toEqual({ read: comment(1) });
    first();
    second();
    const third = together.pause();
    const later = together.read(comment(2));
    await jump(0);
    expect(reads.sent).toHaveLength(1);
    third();
    await jump(0);
    expect(await later).toEqual({ read: comment(2) });
  } finally {
    jest.useRealTimers();
  }
});

test("closing a page sends its reads despite a document pause and a reader's hold", async () => {
  const reads = answeringEach();
  const together = new ReadsTogether(reads.readSeveral);
  const drawn = together.pause();
  const held = together.hold();
  const pending = together.read(comment(1));
  together.close();
  expect(await pending).toEqual({ read: comment(1) });
  expect(reads.sent).toEqual([[comment(1)]]);
  drawn();
  held();
  // Each release schedules a flush; it fires in this row rather than on the clock of the next.
  await afterTheLoadersTurn();
});
