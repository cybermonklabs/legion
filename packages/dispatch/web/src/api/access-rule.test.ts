import { expect, test } from "bun:test";
import { details } from "../__tests__/issue-picks";
import { ApiError, NetworkError, notOfferedYetError, RequestTimeoutError } from "./client";
import { knownReadRefusal, readState } from "./page-error";
import { issueQuery } from "./queries";
import { DispatchQueryClient } from "./query-client";

const short = issueQuery(details.key).queryKey;
const full = issueQuery(details.key, true).queryKey;
const issuePath = `/api/v1/issues/${details.key}`;

const unanswered = [
  ["a 408", new ApiError(408, { error: "too slow" })],
  ["a 429", new ApiError(429, { error: "slow down" })],
  ["a 503", new ApiError(503, { error: "busy" })],
  ["the client deadline", new RequestTimeoutError(issuePath, 30_000)],
  ["a lost connection", new NetworkError(issuePath, new TypeError("Failed to fetch"))],
  ["a broken body", new TypeError("the body broke off")],
  ["an unreadable answer", new SyntaxError("Unexpected token <")],
] as const;

test.each(unanswered)(
  "%s does not hide readable words or restore refused words",
  async (_name, failure) => {
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    const denied = new ApiError(403, { error: "access removed" });
    const failedRead = (error: Error) =>
      client.fetchQuery({ queryKey: short, queryFn: () => Promise.reject(error) });
    try {
      await client.fetchQuery({ queryKey: full, queryFn: async () => details });
      await client.fetchQuery({ queryKey: short, queryFn: async () => details });
      await expect(failedRead(failure)).rejects.toBe(failure);
      expect(readState(client, short)).toMatchObject({ kind: "old", error: failure });
      expect(readState(client, full).kind).toBe("current");
      expect(client.getQueryData(short)?.title).toBe(details.title);

      await expect(failedRead(denied)).rejects.toBe(denied);
      await expect(failedRead(failure)).rejects.toBe(failure);
      expect(readState(client, short)).toMatchObject({ kind: "refused", error: denied });
      expect(readState(client, full)).toMatchObject({ kind: "refused", error: denied });
    } finally {
      client.clear();
    }
  }
);

test("a pending follow-up attempt cannot delay a refusal already answered by Dispatch", async () => {
  const client = new DispatchQueryClient();
  const denied = new ApiError(404, { error: "access removed" });
  const started = Promise.withResolvers<void>();
  const retry = Promise.withResolvers<typeof details>();
  try {
    await client.fetchQuery({ queryKey: full, queryFn: async () => details });
    await client.fetchQuery({ queryKey: short, queryFn: async () => details });
    let first = true;
    const read = client.fetchQuery({
      queryKey: short,
      queryFn: async () => {
        if (first) {
          first = false;
          throw denied;
        }
        started.resolve();
        return retry.promise;
      },
      retry: 1,
      retryDelay: 0,
      staleTime: 0,
    });
    await started.promise;
    expect(readState(client, short)).toMatchObject({ kind: "refused", error: denied });
    expect(readState(client, full)).toMatchObject({ kind: "refused", error: denied });

    retry.resolve({ ...details, title: "Restored access" });
    await read;
    expect(readState(client, short).kind).toBe("current");
    expect(readState(client, full).kind).toBe("current");
  } finally {
    retry.resolve(details);
    client.clear();
  }
});

test("an unsupported reference route cannot supply or overwrite a definite item refusal", async () => {
  const client = new DispatchQueryClient();
  const rollout = notOfferedYetError();
  const denial = new ApiError(403, { error: "access removed" });
  const unavailable = new ApiError(503, { error: "service busy" });
  const checkingAccess = Promise.withResolvers<void>();
  const checkingAgain = Promise.withResolvers<void>();
  const denyAccess = Promise.withResolvers<Error>();
  const noAnswer = Promise.withResolvers<Error>();
  let attempts = 0;
  const read = client.fetchQuery({
    queryKey: full,
    queryFn: async () => {
      attempts += 1;
      if (attempts === 1) throw rollout;
      if (attempts === 2) {
        checkingAccess.resolve();
        throw await denyAccess.promise;
      }
      checkingAgain.resolve();
      throw await noAnswer.promise;
    },
    retry: 2,
    retryDelay: 0,
  });
  void read.catch(() => undefined);
  try {
    await checkingAccess.promise;
    expect(knownReadRefusal(client, full)).toBe(false);
    expect(knownReadRefusal(client, short)).toBe(false);

    denyAccess.resolve(denial);
    await checkingAgain.promise;
    expect(readState(client, full)).toMatchObject({ kind: "refused", error: denial });
    expect(readState(client, short)).toMatchObject({ kind: "refused", error: denial });

    noAnswer.resolve(unavailable);
    await expect(read).rejects.toBe(unavailable);
    await expect(
      client.fetchQuery({ queryKey: full, queryFn: () => Promise.reject(rollout), retry: false })
    ).rejects.toBe(rollout);
    expect(readState(client, full)).toMatchObject({ kind: "refused", error: denial });
    expect(readState(client, short)).toMatchObject({ kind: "refused", error: denial });
  } finally {
    denyAccess.resolve(denial);
    noAnswer.resolve(unavailable);
    client.clear();
  }
});

test("an issue refusal covers the short read before its cache entry exists", async () => {
  const client = new DispatchQueryClient();
  const denial = new ApiError(403, { error: "access removed" });
  try {
    await expect(
      client.fetchQuery({ queryFn: () => Promise.reject(denial), queryKey: full, retry: false })
    ).rejects.toBe(denial);
    expect(client.getQueryState(short)).toBeUndefined();
    expect(readState(client, short)).toMatchObject({ kind: "refused", error: denial });

    await client.fetchQuery({ queryKey: short, queryFn: async () => details });
    expect(readState(client, short).kind).toBe("current");
    expect(readState(client, full).kind).toBe("loading");
  } finally {
    client.clear();
  }
});
