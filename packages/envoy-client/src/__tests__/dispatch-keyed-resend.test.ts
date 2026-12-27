import { afterEach, describe, expect, test } from "bun:test";
import { routeAnswer } from "../../test/route-answers";
import { bearerCredential } from "../bearer";
import { DISPATCH_WRITE_RETRY, DispatchClient, type DispatchWriteRetry } from "../dispatch-http";

const ISSUE_COMMENTS = "/api/v1/issues/DSP-1/comments";

const REFUSED = "http://127.0.0.1:1";

const KEYED_LAYER_HEALTH = { ok: true, db: true, nats: true, idempotency_keys: true };

const comment = { body: "Shipped.", actor: { kind: "session" as const, id: "session-1" } };

const opened: { stop(): void }[] = [];

afterEach(() => {
  for (const made of opened.splice(0)) made.stop();
});

type Comment = Record<string, unknown>;

function keyedStore() {
  const comments: Comment[] = [];
  const posts: { key: string | null; stored: boolean }[] = [];
  const answers = new Map<string, Comment>();
  return {
    comments,
    posts,
    async take(
      request: Request
    ): Promise<
      { readonly replay: Response } | { readonly made: Comment; readonly key: string | null }
    > {
      const key = request.headers.get("Idempotency-Key");
      const held = key === null ? undefined : answers.get(key);
      if (key !== null && held !== undefined) {
        posts.push({ key, stored: false });
        return {
          replay: Response.json(held, {
            status: 201,
            headers: { "Idempotency-Key": key, "Idempotency-Replayed": "?1" },
          }),
        };
      }
      const input = (await request.json()) as { body: string };
      const made = routeAnswer("POST /api/v1/issues/{key}/comments", {
        id: `comment-${comments.length + 1}`,
        issue_key: "DSP-1",
        body: input.body,
      });
      comments.push(made);
      posts.push({ key, stored: true });
      if (key !== null) answers.set(key, made);
      return { made, key };
    },
  };
}

function keyedDispatch() {
  const { comments, posts, take } = keyedStore();
  const held: (() => void)[] = [];
  let served = 0;
  const hold = (): Promise<Response> => {
    const { promise, resolve } = Promise.withResolvers<Response>();
    held.push(() => resolve(new Response(null, { status: 499 })));
    return promise;
  };
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const { pathname } = new URL(request.url);
      if (pathname === "/healthz") served += 1;
      if (request.method !== "POST" || pathname !== ISSUE_COMMENTS) {
        return Response.json({ code: "NOT_FOUND", error: "not found" }, { status: 404 });
      }
      const taken = await take(request);
      if ("replay" in taken) return taken.replay;
      if (posts.length === 1) return hold();
      return Response.json(taken.made, {
        status: 201,
        headers: taken.key === null ? {} : { "Idempotency-Key": taken.key },
      });
    },
  });
  opened.push({
    stop: () => {
      for (const release of held.splice(0)) release();
      server.stop(true);
    },
  });
  const url = `http://127.0.0.1:${server.port}`;
  const asked: string[] = [];
  const fetchImpl = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const { pathname } = new URL(String(input));
    if (pathname !== "/healthz") return fetch(input, init);
    asked.push(`${init?.method ?? "GET"} ${pathname}`);
    return fetch(`${REFUSED}/healthz`, init);
  }) as typeof fetch;
  return {
    url,
    fetchImpl,
    comments,
    posts,
    asked,
    served: () => served,
  };
}

function pacing(): DispatchWriteRetry {
  let clock = 0;
  return {
    ...DISPATCH_WRITE_RETRY,
    silenceMs: 200,
    pause: async (ms) => {
      clock += ms;
    },
    now: () => clock,
  };
}

describe("a keyed write whose answer was lost after Dispatch stored it", () => {
  test("case: lost to the client's silence cut, with /healthz refused, it is sent again under its key and lands once, and /healthz is never asked", async () => {
    const dispatch = keyedDispatch();
    const client = new DispatchClient(
      dispatch.url,
      bearerCredential("secret"),
      dispatch.fetchImpl,
      {
        writeRetry: pacing(),
      }
    );

    const got: unknown = await client.comment("DSP-1", comment).then(
      (answer) => ({ answer }),
      (error: Error) => ({ error: `${error.name}: ${error.message}` })
    );

    const key = dispatch.posts[0]?.key;
    expect(key).toEqual(expect.any(String));
    expect({
      got,
      posts: dispatch.posts,
      comments: dispatch.comments.length,
      healthz: dispatch.asked,
    }).toEqual({
      got: { answer: dispatch.comments[0] },
      posts: [
        { key, stored: true },
        { key, stored: false },
      ],
      comments: 1,
      healthz: [],
    });
    expect(dispatch.served()).toBe(0);
  }, 20_000);
});

test("accept resends the explicit invocation key and first handoff proof after a gateway failure", async () => {
  const key = "50ea8ecd-8c18-4e56-a11a-c8a13aba3364";
  const token = "ABCDEFGHIJKLMNOPQRSTUVWXYZ";
  const actor = { kind: "session" as const, id: "session-1" };
  const path = "/api/v1/messages/message-1/deliveries/2/accept";
  const accepted = routeAnswer("POST /api/v1/messages/{id}/deliveries/{attempt}/accept", {
    message_id: "message-1",
    session_id: "session-1",
    attempt: 2,
    body: "Ship it.",
    delivery: "steer",
    state: "sent",
    accepted_as: "user_turn",
    accepted_at: new Date().toISOString(),
  });
  const sent: {
    method: string;
    path: string;
    key: string | null;
    body: string;
    contentType: string | null;
  }[] = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const requestKey = request.headers.get("Idempotency-Key");
      sent.push({
        method: request.method,
        path: new URL(request.url).pathname,
        key: requestKey,
        body: await request.text(),
        contentType: request.headers.get("Content-Type"),
      });
      if (sent.length === 1) {
        return new Response("<h1>502 Bad Gateway</h1>", {
          status: 502,
          headers: { "Content-Type": "text/html" },
        });
      }
      return Response.json(accepted, {
        headers: requestKey === null ? {} : { "Idempotency-Key": requestKey },
      });
    },
  });
  opened.push({ stop: () => server.stop(true) });
  const url = `http://127.0.0.1:${server.port}`;
  const client = new DispatchClient(url, bearerCredential("secret"), fetch, {
    writeRetry: pacing(),
  });

  await expect(
    client.acceptMessageDelivery("message-1", 2, { actor, firstHandling: { key, token } })
  ).resolves.toMatchObject({ attempt: 2, body: "Ship it.", accepted_as: "user_turn" });

  expect(sent).toHaveLength(2);
  for (const { body, ...request } of sent) {
    expect(request).toEqual({ method: "POST", path, key, contentType: "application/json" });
    expect(JSON.parse(body)).toEqual({ actor, first_handling: token });
  }
  expect(sent[1]?.body).toBe(sent[0]?.body);
});

function rollingDispatch() {
  const { comments, posts, take } = keyedStore();
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const { pathname } = new URL(request.url);
      if (pathname === "/healthz") return Response.json(KEYED_LAYER_HEALTH);
      if (request.method !== "POST" || pathname !== ISSUE_COMMENTS) {
        return Response.json({ code: "NOT_FOUND", error: "not found" }, { status: 404 });
      }
      if (posts.length === 1) {
        posts.push({ key: request.headers.get("Idempotency-Key"), stored: false });
        return Response.json(
          { code: "NOT_FOUND", error: `no route for POST ${ISSUE_COMMENTS}` },
          { status: 404 }
        );
      }
      const taken = await take(request);
      if ("replay" in taken) return taken.replay;
      if (posts.length === 1) {
        return new Response("<html><body><h1>502 Bad Gateway</h1></body></html>", {
          status: 502,
          statusText: "Bad Gateway",
          headers: { "Content-Type": "text/html" },
        });
      }
      return Response.json(taken.made, {
        status: 201,
        headers: taken.key === null ? {} : { "Idempotency-Key": taken.key },
      });
    },
  });
  opened.push({ stop: () => server.stop(true) });
  return { url: `http://127.0.0.1:${server.port}`, comments, posts };
}

describe("a keyed write stored, then answered 502, then answered with no route", () => {
  test("case: the no-route retry sends it again under its first key, and it lands once", async () => {
    const dispatch = rollingDispatch();
    const client = new DispatchClient(dispatch.url, bearerCredential("secret"), fetch, {
      writeRetry: pacing(),
      sleep: async () => undefined,
    });

    const got: unknown = await client.comment("DSP-1", comment).then(
      (answer) => ({ answer }),
      (error: Error) => ({ error: `${error.name}: ${error.message}` })
    );

    const key = dispatch.posts[0]?.key;
    expect(key).toEqual(expect.any(String));
    expect({ got, posts: dispatch.posts, comments: dispatch.comments.length }).toEqual({
      got: { answer: dispatch.comments[0] },
      posts: [
        { key, stored: true },
        { key, stored: false },
        { key, stored: false },
      ],
      comments: 1,
    });
  });
});

const ISSUE_ARTIFACTS = "/api/v1/issues/DSP-1/artifacts";

function rollingUploads() {
  const posts: { key: string | null; stored: boolean; bytes: string }[] = [];
  const answers = new Map<string, unknown>();
  let uploads = 0;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const { pathname } = new URL(request.url);
      if (pathname === "/healthz") return Response.json(KEYED_LAYER_HEALTH);
      if (request.method !== "POST" || pathname !== ISSUE_ARTIFACTS) {
        return Response.json({ code: "NOT_FOUND", error: "not found" }, { status: 404 });
      }
      const key = request.headers.get("Idempotency-Key");
      const bytes = await request.text();
      if (posts.length === 1) {
        posts.push({ key, stored: false, bytes });
        return Response.json(
          { code: "NOT_FOUND", error: `no route for POST ${ISSUE_ARTIFACTS}` },
          { status: 404 }
        );
      }
      const held = key === null ? undefined : answers.get(key);
      if (key !== null && held !== undefined) {
        posts.push({ key, stored: false, bytes });
        return Response.json(held, {
          status: 201,
          headers: { "Idempotency-Key": key, "Idempotency-Replayed": "?1" },
        });
      }
      uploads += 1;
      const made = routeAnswer("POST /api/v1/issues/{key}/artifacts", {
        artifact: { id: `artifact-${uploads}`, issue_key: "DSP-1" },
      });
      posts.push({ key, stored: true, bytes });
      if (key !== null) answers.set(key, made);
      if (posts.length === 1) {
        return new Response("<html><body><h1>502 Bad Gateway</h1></body></html>", {
          status: 502,
          statusText: "Bad Gateway",
          headers: { "Content-Type": "text/html" },
        });
      }
      return Response.json(made, {
        status: 201,
        headers: key === null ? {} : { "Idempotency-Key": key },
      });
    },
  });
  opened.push({ stop: () => server.stop(true) });
  return { url: `http://127.0.0.1:${server.port}`, posts, uploads: () => uploads };
}

describe("a multipart upload stored, then answered 502, then answered with no route", () => {
  test("case: the no-route retry sends the same bytes under its first key, and it lands once", async () => {
    const dispatch = rollingUploads();
    const client = new DispatchClient(dispatch.url, bearerCredential("secret"), fetch, {
      writeRetry: pacing(),
      sleep: async () => undefined,
    });

    const got = await client
      .artifact("DSP-1", {
        name: "notes.txt",
        file: new Blob(["the notes"], { type: "text/plain" }),
      })
      .then(
        () => "answered",
        (error: Error) => `${error.name}: ${error.message}`
      );

    const first = dispatch.posts[0];
    expect(first?.key).toEqual(expect.any(String));
    expect({
      got,
      posts: dispatch.posts.map((post) => ({
        key: post.key,
        stored: post.stored,
        sameBytes: post.bytes === first?.bytes,
      })),
      uploads: dispatch.uploads(),
    }).toEqual({
      got: "answered",
      posts: [
        { key: first?.key, stored: true, sameBytes: true },
        { key: first?.key, stored: false, sameBytes: true },
        { key: first?.key, stored: false, sameBytes: true },
      ],
      uploads: 1,
    });
  });
});
