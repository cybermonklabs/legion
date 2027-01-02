import { expect, jest, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import { QueryClient, type QueryKey, QueryObserver } from "@tanstack/react-query";

import { jump, realClock } from "../../__tests__/fake-clock";
import {
  ApiError,
  REFERENCE_TARGETS_MAX,
  REFERENCE_TARGETS_MAX_QUERY_CHARS,
} from "../../api/client";
import { QUERY_RETRY_DELAY_MS, queryRetryDelay } from "../../api/query-client";
import { refreshQueries, trackQueryFetches } from "../../api/query-refresh";
import { readTogetherOptions } from "./reference-queries";
import {
  fullBatches,
  type ReadMember,
  type ReadSeveralAnswer,
  ReadsTogether,
  type RowList,
} from "./reference-reads-together";

function afterTheLoadersTurn(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, 0);
  return promise;
}

function queryOf(paths: readonly string[]): string {
  return paths.map((path) => new URLSearchParams({ read: path }).toString()).join("&");
}

const comment = (index: number) =>
  `/api/v2/comments/${String(index).padStart(8, "0")}-0000-4000-8000-000000000000`;

const QUESTION_MAP = "/api/v1/references/questions?id=doc-1&kind=artifact";

interface StubReads {
  readonly sent: string[][];
  readonly readSeveral: (reads: readonly string[]) => Promise<ReadSeveralAnswer>;
}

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

interface AskBody {
  readonly read: string;
  readonly request?: number;
}

interface NamedRow {
  readonly key: string;
}

interface StubRows {
  readonly list: RowList<NamedRow>;
  readonly sent: string[][];
}

function rowsExcept(absent: readonly string[] = [], most = 250): StubRows {
  const sent: string[][] = [];
  return {
    list: {
      filter: "key",
      most,
      read: (keys) => {
        sent.push([...keys]);
        const answered = keys.filter((key) => !absent.includes(key));
        return Promise.resolve(new Map(answered.map((key) => [key, { key }])));
      },
      route: "/api/v2/issues",
    },
    sent,
  };
}

const keys = (count: number) => Array.from({ length: count }, (_, index) => `CORE-${index + 1}`);

const replacedRead = (): Promise<AskBody> =>
  Promise.reject(new Error("the page's reads answer this query"));

interface HeldReads extends StubReads {
  readonly release: () => void;
}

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

function gatheredAskReads(reads: StubReads = answeringEach()) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const together = new ReadsTogether(reads.readSeveral);
  const path = "/api/v1/asks/shared";
  together.open();
  return {
    client,
    path,
    reads,
    target: readTogetherOptions(
      { meta: { referenceRead: path }, queryFn: replacedRead, queryKey: ["ask", "shared"] },
      together
    ),
    thread: readTogetherOptions(
      {
        meta: { referenceRead: path, referenceReadAnswersSiblings: true },
        queryFn: replacedRead,
        queryKey: ["ask-thread", "shared"],
      },
      together
    ),
    together,
  };
}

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

test("an ask's retry after its first attempt failed reads again rather than take its thread's answer", async () => {
  const sent: string[][] = [];
  const busy = { code: "DATABASE_BUSY", error: "the database is busy" };
  await afterTheLoadersTurn();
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

  const long = `/r/${"x".repeat(REFERENCE_TARGETS_MAX_QUERY_CHARS - 100)}`;
  const short = "/r/short";
  expect(fullBatches([long, long, short], (path) => path)).toEqual([[long, short], [long]]);
  const past = `/r/${"x".repeat(REFERENCE_TARGETS_MAX_QUERY_CHARS)}`;
  expect(fullBatches([short, past], (path) => path)).toEqual([[short], [past]]);
});

test("reads wait for the page to open them, then go together, a lone read among them", async () => {
  const reads = answeringEach();
  const together = new ReadsTogether(reads.readSeveral);
  const answers = [together.read(comment(1)), together.read(comment(2))];
  await afterTheLoadersTurn();
  expect(reads.sent).toEqual([]);
  together.open();
  expect(await Promise.all(answers)).toEqual([{ read: comment(1) }, { read: comment(2) }]);
  expect(reads.sent).toEqual([[comment(1), comment(2)]]);

  const again = [together.read(comment(3)), together.read(comment(3))];
  expect(await Promise.all(again)).toEqual([{ read: comment(3) }, { read: comment(3) }]);
  expect(reads.sent).toEqual([[comment(1), comment(2)], [comment(3)]]);
});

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

    answers.push(together.read(comment(3)));
    body();
    body();
    await jump(60_000);
    expect(reads.sent).toEqual([first]);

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

test("the rows of one list go in one request beside the page's other reads, each answered by its id", async () => {
  const reads = answeringEach();
  const { list, sent } = rowsExcept();
  const together = new ReadsTogether(reads.readSeveral);
  const answers = [
    together.readRow(list, "CORE-1"),
    together.read(comment(1)),
    together.readRow(list, "CORE-2"),
    together.readRow(list, "CORE-1"),
  ];
  await afterTheLoadersTurn();
  expect(sent).toEqual([]);
  together.open();
  expect(await Promise.all(answers)).toEqual([
    { key: "CORE-1" },
    { read: comment(1) },
    { key: "CORE-2" },
    { key: "CORE-1" },
  ]);
  expect(sent).toEqual([["CORE-1", "CORE-2"]]);
  expect(reads.sent).toEqual([[comment(1)]]);
});

test("a list's ids are split at the most one request takes and at the longest address", async () => {
  const many = keys(7);
  const byCount = rowsExcept([], 3);
  const together = new ReadsTogether(answeringEach().readSeveral);
  together.open();
  expect(await Promise.all(many.map((key) => together.readRow(byCount.list, key)))).toEqual(
    many.map((key) => ({ key }))
  );
  expect(byCount.sent).toEqual([many.slice(0, 3), many.slice(3, 6), many.slice(6)]);

  const long = keys(3).map((key) => key + "0".repeat(REFERENCE_TARGETS_MAX_QUERY_CHARS / 2 - 20));
  const byLength = rowsExcept();
  expect(await Promise.all(long.map((key) => together.readRow(byLength.list, key)))).toEqual(
    long.map((key) => ({ key }))
  );
  expect(byLength.sent).toEqual([long.slice(0, 2), long.slice(2)]);
});

test("an id a list does not answer is not found for each reader of it alone, and a failed list fails them all", async () => {
  const { list } = rowsExcept(["CORE-2"]);
  const together = new ReadsTogether(answeringEach().readSeveral);
  together.open();
  const [found, ...missing] = await Promise.allSettled([
    together.readRow(list, "CORE-1"),
    together.readRow(list, "CORE-2"),
    together.readRow(list, "CORE-2"),
  ]);
  expect(found).toEqual({ status: "fulfilled", value: { key: "CORE-1" } });
  expect(missing).toHaveLength(2);
  for (const answer of missing) {
    const reason: unknown = answer.status === "rejected" ? answer.reason : undefined;
    expect(reason).toBeInstanceOf(ApiError);
    expect((reason as ApiError).status).toBe(404);
    expect((reason as ApiError).code).toBe("NOT_FOUND");
  }

  const failure = new Error("503 Service Unavailable");
  const failing = { ...list, read: () => Promise.reject(failure) };
  const failed = ["CORE-1", "CORE-2"].map((key) =>
    together.readRow(failing, key).catch((error: unknown) => error)
  );
  const beside = together.read(comment(1));
  expect(await Promise.all(failed)).toEqual([failure, failure]);
  expect(await beside).toEqual({ read: comment(1) });
});

test("a list's rows wait while a reader holds, and go with the read a reader waits on", async () => {
  const reads = answeringEach();
  const { list, sent } = rowsExcept();
  const together = new ReadsTogether(reads.readSeveral);
  const release = together.hold();
  const answers = [together.readRow(list, "CORE-1"), together.read(comment(1))];
  together.open();
  await afterTheLoadersTurn();
  expect(sent).toEqual([]);
  answers.push(together.read(QUESTION_MAP, true));
  await until("the request carrying the map is sent", () => reads.sent.length === 1);
  expect(reads.sent).toEqual([[QUESTION_MAP, comment(1)]]);
  expect(sent).toEqual([["CORE-1"]]);

  answers.push(together.readRow(list, "CORE-2"));
  const refreshed = together.readRow(list, "CORE-3", true);
  expect(await refreshed).toEqual({ key: "CORE-3" });
  await afterTheLoadersTurn();
  expect(sent).toEqual([["CORE-1"], ["CORE-3"]]);
  release();
  expect(await Promise.all(answers)).toEqual([
    { key: "CORE-1" },
    { read: comment(1) },
    { read: QUESTION_MAP },
    { key: "CORE-2" },
  ]);
  expect(sent).toEqual([["CORE-1"], ["CORE-3"], ["CORE-2"]]);
});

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

test("a page that is gone sends the reads it held", async () => {
  const reads = answeringEach();
  const together = new ReadsTogether(reads.readSeveral);
  together.hold();
  const held = together.read(comment(1));
  together.close();
  expect(await held).toEqual({ read: comment(1) });
  expect(reads.sent).toEqual([[comment(1)]]);
});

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

test("a reader's open surface sends the reads an opening pause holds, and later pauses hold none", async () => {
  jest.useFakeTimers();
  try {
    const reads = answeringEach();
    const together = new ReadsTogether(reads.readSeveral);
    together.pause();
    together.open();
    const pending = together.read(comment(1));
    await jump(0);
    expect(reads.sent).toEqual([]);
    together.beginInteractiveReads();
    await jump(0);
    expect(reads.sent).toEqual([[comment(1)]]);
    expect(await pending).toEqual({ read: comment(1) });
    together.pause();
    const later = together.read(comment(2));
    await jump(0);
    expect(reads.sent).toEqual([[comment(1)], [comment(2)]]);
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
  await afterTheLoadersTurn();
});
