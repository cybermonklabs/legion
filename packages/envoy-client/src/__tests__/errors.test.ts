import { describe, expect, test } from "bun:test";
import { createHash, createPublicKey, generateKeyPairSync, verify } from "node:crypto";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { requestLine } from "../../test/request-line";
import { bearerCredential } from "../bearer";
import { brokerCredential } from "../broker-credential";
import {
  DISPATCH_WRITE_RETRY,
  DispatchClient,
  DispatchGatewayError,
  DispatchServiceError,
  DispatchUnreachableError,
  DispatchWriteUnsettledError,
  isNoRoute,
  writeOutcomeUnknown,
} from "../dispatch-http";
import { fetchFailed, messageFor, reachedNothing } from "../errors";

describe("messageFor", () => {
  test("returns the message from Error values", () => {
    expect(messageFor(new Error("network unavailable"))).toBe("network unavailable");
  });

  // If this test fails because it is brittle, delete it.
  test("coerces non-Error thrown values for diagnostic output", () => {
    expect(messageFor("plain failure")).toBe("plain failure");
    expect(messageFor(401)).toBe("401");
    expect(messageFor(null)).toBe("null");
  });

  test("a refusal Dispatch decided prints its code before its message", () => {
    expect(
      messageFor(new DispatchServiceError("NOT_AUTHOR", 403, "only the author may edit"))
    ).toBe("NOT_AUTHOR: only the author may edit");
    expect(messageFor(new DispatchGatewayError(502, "answered 502", "ask again"))).toBe(
      "HTTP_502: answered 502, so ask again."
    );
  });

  test("an error carrying no Dispatch code prints as it always did", () => {
    const errno = Object.assign(new Error("no such file"), { code: "ENOENT" });
    expect(messageFor(errno)).toBe("no such file");
  });

  test("a message that already opens with its code is not prefixed twice", () => {
    const refusal = new DispatchServiceError(
      "ISSUE_CLOSED",
      409,
      "ISSUE_CLOSED: the issue is closed"
    );
    expect(messageFor(refusal)).toBe("ISSUE_CLOSED: the issue is closed");
  });
});

const bun14 = (code: string) => Object.assign(new TypeError("Unable to connect"), { code });
const bun13 = (code: string) => Object.assign(new Error("Unable to connect"), { code });

// These socket cases exercise the client's outcome when an injected transport
// reuses a connection. The default Dispatch transport disables reuse.
const pooledFetch = Object.assign(
  (input: Parameters<typeof fetch>[0], init?: RequestInit) =>
    fetch(input, { ...init, keepalive: true }),
  { preconnect: fetch.preconnect }
);

describe("fetchFailed", () => {
  test.each([
    ["Bun 1.4, refused", bun14("ECONNREFUSED")],
    ["Bun 1.3, refused", bun13("ConnectionRefused")],
    ["Bun 1.3, a name that did not resolve, looked up again", bun13("FailedToOpenSocket")],
    ["Bun 1.3, reset", bun13("ECONNRESET")],
  ])("a request that got no answer (%s) is a fetch failure", (_, error) => {
    expect(fetchFailed(error)).toBe(true);
  });

  test("a deadline, and an error that carries no code, are not", () => {
    expect(fetchFailed(new DOMException("The operation timed out.", "TimeoutError"))).toBe(false);
    expect(fetchFailed(new Error("a bug of this client"))).toBe(false);
  });
});

describe("reachedNothing", () => {
  test.each([
    ["Bun 1.4, refused", bun14("ECONNREFUSED")],
    ["Bun 1.3, refused", bun13("ConnectionRefused")],
    ["Bun 1.3, a name that did not resolve, looked up again", bun13("FailedToOpenSocket")],
    ["Bun 1.4, no local address to connect from", bun14("EADDRNOTAVAIL")],
    ["Bun 1.4, a self-signed certificate", bun14("DEPTH_ZERO_SELF_SIGNED_CERT")],
    ["Bun 1.4, an unknown authority", bun14("UNABLE_TO_GET_ISSUER_CERT_LOCALLY")],
    ["Bun 1.4, a certificate for another name", bun14("ERR_TLS_CERT_ALTNAME_INVALID")],
    ["Bun 1.4, an expired certificate", bun14("CERT_HAS_EXPIRED")],
  ])(
    "a POST or a PATCH whose connection or handshake failed (%s) reached no server",
    (_, error) => {
      expect(reachedNothing(error, "POST")).toBe(true);
      expect(reachedNothing(error, "patch")).toBe(true);
    }
  );

  test.each([
    ["Bun 1.4, a reset", bun14("ECONNRESET")],
    ["Bun 1.3, a reset", bun13("ECONNRESET")],
    ["Bun 1.4, a TLS session that failed after its handshake", bun14("EPROTO")],
  ])(
    "a failure that can follow the request on its connection (%s) may have reached the server",
    (_, error) => {
      expect(reachedNothing(error, "POST")).toBe(false);
    }
  );

  test.each(["GET", "HEAD", "PUT", "DELETE", "OPTIONS"])(
    "Bun sends a request of method %s again after its kept-alive connection closed, so a failure on the new connection can follow a request the server read",
    async (method) => {
      const server = keptAliveThen("refused");
      try {
        expect(await (await fetch(server.url)).text()).toBe("ok");
        const error = await fetch(server.url, {
          method,
          ...(method === "PUT" || method === "DELETE" ? { body: "{}" } : {}),
        }).catch((caught: unknown) => caught);
        expect(server.read).toEqual(["GET /write HTTP/1.1", `${method} /write HTTP/1.1`]);
        expect(error).toMatchObject({ code: "ECONNREFUSED" });
        expect(reachedNothing(error, method)).toBe(false);
      } finally {
        server.stop();
      }
    }
  );

  test.each(["POST", "PATCH"])(
    "Bun does not send a request of method %s again after its kept-alive connection closed: it reports the reset",
    async (method) => {
      const server = keptAliveThen("refused");
      try {
        expect(await (await fetch(server.url)).text()).toBe("ok");
        const error = await fetch(server.url, { method, body: "{}" }).catch(
          (caught: unknown) => caught
        );
        expect(server.read).toEqual(["GET /write HTTP/1.1", `${method} /write HTTP/1.1`]);
        expect(error).toMatchObject({ code: "ECONNRESET" });
        expect(reachedNothing(error, method)).toBe(false);
      } finally {
        server.stop();
      }
    }
  );

  test("a delete Dispatch read on a kept-alive connection, then refused on a new one, is unsettled and says to check it", async () => {
    const server = keptAliveThen("refused");
    try {
      expect(await (await fetch(server.url)).text()).toBe("ok");
      const client = new DispatchClient(server.origin, bearerCredential("secret"), pooledFetch);
      const error = await client
        .deleteComment("comment-1", { kind: "session", id: "session-1" })
        .catch((caught: unknown) => caught);
      expect(server.read).toEqual([
        "GET /write HTTP/1.1",
        "DELETE /api/v1/comments/comment-1 HTTP/1.1",
      ]);
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect(writeOutcomeUnknown(error)).toBe(true);
      expect((error as Error).message).toContain("ECONNREFUSED");
      expect((error as Error).message).toMatch(/\bcheck\b.*\bbefore retrying\b/i);
    } finally {
      server.stop();
    }
  });

  test("a POST to a port nothing listens on reached no server", async () => {
    const server = keptAliveThen("refused");
    try {
      server.close();
      const error = await fetch(server.url, { method: "POST", body: "{}" }).catch(
        (caught: unknown) => caught
      );
      expect(server.read).toEqual([]);
      expect(error).toMatchObject({ code: "ECONNREFUSED" });
      expect(reachedNothing(error, "POST")).toBe(true);
    } finally {
      server.stop();
    }
  });

  test("a session move reservation to a port nothing listens on says nothing reached Dispatch, not that it may have taken effect", async () => {
    const server = keptAliveThen("refused");
    try {
      server.close();
      const client = new DispatchClient(server.origin, bearerCredential("secret"));
      const error = await client
        .sendRoute("POST", "/api/v2/session-moves", '{"sandbox_uid":"sandbox-1"}')
        .catch((caught: unknown) => caught);
      expect(server.read).toEqual([]);
      const message = (error as Error).message;
      expect(message).toContain("ECONNREFUSED");
      expect(message).toContain("Nothing reached Dispatch");
      expect(message).not.toContain("may have taken effect");
      expect(message).not.toContain("sandbox-1");
    } finally {
      server.stop();
    }
  });

  test("a session move reservation whose tunnel the proxy refused says it was not made, not that it may have taken effect", async () => {
    const tunnelRefused = Object.assign(
      new Error("Proxy refused to open a tunnel: 407 Proxy Authentication Required"),
      { code: "ERR_PROXY_TUNNEL" }
    );
    const client = new DispatchClient("http://dispatch.test", bearerCredential("secret"), (() =>
      Promise.reject(tunnelRefused)) as unknown as typeof fetch);
    const error = await client
      .sendRoute("POST", "/api/v2/session-moves", '{"sandbox_uid":"sandbox-1"}')
      .catch((caught: unknown) => caught);
    const message = (error as Error).message;
    expect(message).toMatch(/\breservation\b.*\bnot made\b/i);
    expect(message).toContain("407 Proxy Authentication Required");
    expect(message).not.toContain("may have taken effect");
    expect(message).not.toContain("sandbox-1");
  });
});

async function runRawPost(origin: string, path: string, body: string) {
  const state = makeDirectory();
  const entry = join(import.meta.dir, "..", "..", "bin", "dispatch.ts");
  const child = Bun.spawn(
    [process.execPath, entry, "api", "--method", "POST", "--path", path, "--body-file", "-"],
    {
      cwd: state,
      env: {
        PATH: process.env.PATH,
        NO_PROXY: process.env.NO_PROXY,
        no_proxy: process.env.no_proxy,
        HOME: state,
        DISPATCH_STATE_DIR: state,
        DISPATCH_URL: origin,
        DISPATCH_TOKEN: fixtureSecret("cli"),
      },
      stdin: Buffer.from(body),
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  const [exit, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  return { exit, stdout, stderr };
}

test.each([
  ["plain-text", "forwarded", true, false, false],
  ["plain-text", "blocked without proof", false, false, false],
  ["plain-text", "blocked with an unverified forwarding header", false, true, false],
  ["plain-text", "forwarded with a false forwarding header", true, true, false],
  ["JSON", "forwarded", true, false, false],
  ["JSON", "blocked without proof", false, false, false],
  ["UPSTREAM_QUOTA", "forwarded", true, false, false],
  ["UPSTREAM_QUOTA", "blocked with an unverified forwarding header", false, true, false],
  ["UPSTREAM_QUOTA", "forwarded with a code-only JSON body", true, false, true],
  ["GOING_RUN_QUEUE_FULL", "forwarded", true, false, false],
  ["GOING_RUN_QUEUE_FULL", "forwarded with a false forwarding header", true, true, false],
  ["EDIT_QUEUE_FULL", "forwarded", true, false, false],
  ["OVERLOADED", "forwarded", true, false, false],
  ["BROKER_TOKEN_RATE_LIMITED", "forwarded", true, false, false],
] as const)(
  "a %s gateway 429 after an unkeyed POST that was %s",
  async (format, _, forward, marked, codeOnly) => {
    const path = "/api/v1/issues";
    const saved: string[] = [];
    const originStatuses: number[] = [];
    const requests: { method: string; path: string; key: string | null }[] = [];
    const origin = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        if (new URL(request.url).pathname !== path) return new Response(null, { status: 404 });
        if (request.method === "GET") return Response.json(saved);
        saved.push(await request.text());
        return Response.json({ created: true }, { status: 201 });
      },
    });
    const gateway = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        const pathname = new URL(request.url).pathname;
        requests.push({
          method: request.method,
          path: pathname,
          key: request.headers.get("Idempotency-Key"),
        });
        if (forward) {
          const answer = await fetch(new URL(pathname, origin.url), {
            method: request.method,
            body: await request.text(),
            headers: { "Content-Type": "application/json" },
          });
          originStatuses.push(answer.status);
          await answer.text();
        }
        const headers: HeadersInit = marked
          ? { "Cipher-Proxy-Forwarded": "false", "Cipher-Proxy-Code": "GRANT_NOT_LIVE" }
          : {};
        if (format !== "plain-text") {
          return Response.json(
            codeOnly
              ? { code: format }
              : { ...(format === "JSON" ? {} : { code: format }), error: "slow down" },
            { status: 429, headers: { ...headers, "Retry-After": "0" } }
          );
        }
        return new Response("slow down", {
          status: 429,
          headers: { "Content-Type": "text/plain", ...headers },
        });
      },
    });
    try {
      const libraryBody = JSON.stringify({ project: "EXAMPLE", title: "Library request" });
      const cliBody = JSON.stringify({ project: "EXAMPLE", title: "CLI request" });
      const client = new DispatchClient(
        gateway.url.origin,
        bearerCredential(fixtureSecret("post"))
      );
      const error = await client
        .sendRoute("POST", path, libraryBody)
        .catch((caught: unknown) => caught);
      const { exit, stdout, stderr } = await runRawPost(gateway.url.origin, path, cliBody);
      expect(requests).toEqual([
        { method: "POST", path, key: null },
        { method: "POST", path, key: null },
      ]);
      expect(originStatuses).toEqual(forward ? [201, 201] : []);
      const read = await fetch(new URL(path, origin.url));
      expect(read.status).toBe(200);
      expect(await read.json()).toEqual(forward ? [libraryBody, cliBody] : []);
      expect(exit).toBe(1);
      expect(stderr.trim().split("\n")).toContain("dispatch: status: 429");
      for (const message of [stdout, (error as Error).message]) {
        expect(message).toMatch(/\bmay (?:or may not )?have reached Dispatch\b/i);
        expect(message).toMatch(/\bcheck\b.*\bbefore retrying\b/i);
        expect(message).not.toMatch(/did not (?:reach|forward the write to) Dispatch/i);
      }
      expect(error).toBeInstanceOf(DispatchGatewayError);
      expect((error as DispatchGatewayError).status).toBe(429);
      if (format !== "plain-text" && format !== "JSON") {
        expect((error as DispatchGatewayError).code).toBe(format);
        expect(stdout).toContain(`${format}:`);
      }
      expect(writeOutcomeUnknown(error)).toBe(true);
    } finally {
      gateway.stop(true);
      origin.stop(true);
    }
  }
);

const wholeDocumentToken = `sha256:${"17".repeat(32)}`;

test("a guarded edit retains the first 429 if the caller changes before retry", async () => {
  let caller = "first";
  const sent: Array<string | null> = [];
  const fetchEdit = (async (_url, init) => {
    sent.push(new Headers(init?.headers).get("Authorization"));
    return Response.json({ code: "UPSTREAM_QUOTA", error: "Wait." }, { status: 429 });
  }) as typeof fetch;
  const client = new DispatchClient(
    "http://dispatch.test",
    {
      ...bearerCredential("fixture-token"),
      headers: () => ({ Authorization: `Bearer ${caller}` }),
      identity: (headers) => new Headers(headers).get("Authorization") ?? undefined,
    },
    fetchEdit,
    {
      writeRetry: {
        ...DISPATCH_WRITE_RETRY,
        pause: async () => {
          caller = "changed";
        },
      },
    }
  );
  const error = await client
    .sendRoute(
      "POST",
      "/api/v1/artifacts/example-doc/edits",
      JSON.stringify({ ops: [], precondition: { document: wholeDocumentToken } })
    )
    .catch((cause: unknown) => cause);
  expect(error).toMatchObject({ status: 429, code: "UPSTREAM_QUOTA" });
  expect(writeOutcomeUnknown(error)).toBe(true);
  expect(sent).toEqual(["Bearer first"]);
});

test.each([
  { name: "protected before storage", guarded: true, forwardFirst: false, sends: 2, status: 200 },
  { name: "protected after storage", guarded: true, forwardFirst: true, sends: 2, status: 429 },
  {
    name: "protected after storage with a failed credential refresh",
    guarded: true,
    forwardFirst: true,
    refreshFailure: true,
    sends: 2,
    status: 429,
  },
  {
    name: "unconditional after storage",
    guarded: false,
    forwardFirst: true,
    sends: 1,
    status: 429,
  },
  ...["text/html", "application/json"].map((substitute) => ({
    name: `protected with a later substituted ${substitute} response`,
    guarded: true,
    forwardFirst: true,
    sends: 2,
    status: 429,
    substitute,
  })),
  ...["lost_ops", "version"].map((missing) => ({
    name: `protected with a later response missing ${missing}`,
    guarded: true,
    forwardFirst: false,
    sends: 2,
    status: 429,
    missing,
  })),
  ...[
    ["malformed token", '"precondition":{"document":"initial-document-token"}'],
    ["block condition", '"precondition":{"blocks":[{"id":"example","token":"block-token"}]}'],
    [
      "duplicate root condition",
      `"precondition":null,"precondition":{"document":"${wholeDocumentToken}"}`,
    ],
    [
      "duplicate document token",
      `"precondition":{"document":null,"document":"${wholeDocumentToken}"}`,
    ],
    [
      "case alias of root condition",
      `"precondition":{"document":"${wholeDocumentToken}"},"Precondition":null`,
    ],
    [
      "case alias of document token",
      `"precondition":{"document":"${wholeDocumentToken}","Document":null}`,
    ],
    [
      "mixed document and block conditions",
      `"precondition":{"document":"${wholeDocumentToken}","blocks":[{"id":"example","token":"block-token"}]}`,
    ],
  ].map(([name, condition]) => ({
    name,
    condition,
    guarded: false,
    forwardFirst: true,
    sends: 1,
    status: 429,
  })),
])("raw document edit retries an ordinary 429 only when $name", async (row) => {
  const path = "/api/v1/artifacts/example-doc/edits";
  const operations = JSON.stringify([
    { op: "insert", into: "last", markdown: "A fixture paragraph." },
  ]);
  const condition =
    "condition" in row
      ? row.condition
      : row.guarded
        ? `"precondition":{"document":"${wholeDocumentToken}"}`
        : undefined;
  const body = `{"ops":${operations}${condition === undefined ? "" : `,${condition}`}}`;
  const sent: string[] = [];
  const edited = {
    applied: 1,
    changed: true,
    token: `sha256:${"8a".repeat(32)}`,
    lost_ops: [],
    unchanged_ops: [],
    version: {
      number: 2,
      named: false,
      summary: null,
      authors: [{ kind: "user", id: "fixture-author", proven: true }],
      created_at: "2026-12-29T15:36:37.720442Z",
      size: 17,
    },
    written: "A fixture paragraph.",
  };
  const saved: string[] = [];
  const replies: number[] = [];
  const origin = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      if (request.method === "GET") return Response.json(saved);
      const bytes = await request.text();
      const hasBase = JSON.parse(bytes).precondition?.document === wholeDocumentToken;
      if (saved.length !== 0 && hasBase) {
        return Response.json(
          { code: "PRECONDITION_FAILED", error: "document changed" },
          { status: 409 }
        );
      }
      saved.push(bytes);
      return Response.json(edited);
    },
  });
  const gateway = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      sent.push(await request.text());
      if ("refreshFailure" in row && row.refreshFailure && sent.length === 2) {
        return Response.json({ code: "BROKER_TOKEN_NOT_ACTIVE" }, { status: 401 });
      }
      if ("substitute" in row && sent.length === 2) {
        return new Response(row.substitute === "text/html" ? "<p>OK</p>" : "{}", {
          headers: { "Content-Type": row.substitute },
        });
      }
      if (sent.length === 1 && !row.forwardFirst) return new Response("slow down", { status: 429 });
      const response = await fetch(new URL(path, origin.url), {
        method: "POST",
        body: sent.at(-1),
      });
      replies.push(response.status);
      if ("missing" in row) {
        const captured = (await response.json()) as Record<string, unknown>;
        return Response.json({ ...captured, [row.missing]: undefined });
      }
      if (sent.length !== 1) return response;
      await response.body?.cancel();
      return new Response("slow down", { status: 429 });
    },
  });
  try {
    if ("refreshFailure" in row && row.refreshFailure) {
      let stale = false;
      let refreshes = 0;
      const token = fixtureSecret("edit");
      const client = new DispatchClient(
        gateway.url.origin,
        {
          ...bearerCredential(token),
          stale() {
            stale = true;
          },
          headers() {
            if (stale) {
              refreshes++;
              throw new Error("fixture broker refused refresh");
            }
            return { Authorization: `Bearer ${token}` };
          },
        },
        fetch,
        { writeRetry: { ...DISPATCH_WRITE_RETRY, pause: async () => {} } }
      );
      const error = await client.sendRoute("POST", path, body).catch((caught: unknown) => caught);
      expect(refreshes).toBe(1);
      const readBack = await fetch(new URL(path, origin.url));
      expect(readBack.status).toBe(200);
      expect(await readBack.json()).toEqual([body]);
      expect(sent).toEqual([body, body]);
      expect(replies).toEqual([200]);
      expect(error).toBeInstanceOf(DispatchGatewayError);
      expect(error).toMatchObject({ status: 429, code: "HTTP_429" });
      expect(writeOutcomeUnknown(error)).toBe(true);
      return;
    }
    const result = await runRawPost(gateway.url.origin, path, body);
    const readBack = await fetch(new URL(path, origin.url));
    expect(readBack.status).toBe(200);
    expect(await readBack.json()).toEqual([body]);
    expect(sent).toEqual(Array(row.sends).fill(body));
    expect(replies).toEqual(
      row.guarded && row.forwardFirst && !("substitute" in row) ? [200, 409] : [200]
    );
    if (row.status === 200) {
      expect(result.exit).toBe(0);
      expect(JSON.parse(result.stdout)).toEqual(edited);
    } else {
      expect(result.exit).toBe(1);
      expect(result.stderr.trim().split("\n")).toContain("dispatch: status: 429");
      expect(result.stdout).toMatch(/may .*have reached Dispatch.*before retrying/i);
    }
  } finally {
    gateway.stop(true);
    origin.stop(true);
  }
});

test.each([
  [429, "forwarding", true, false],
  [302, "forwarding", true, false],
  [429, "refusal with an unverified forwarding header", false, true],
  [429, "forwarding with a false forwarding header", true, true],
] as const)(
  "raw session move reservation gets %i after gateway %s",
  async (status, _, forwarded, marked) => {
    const path = "/api/v2/session-moves";
    const redirectPath = "/redirect-target";
    const sandboxUid = "00000000-0000-4000-8000-000000000001";
    const registrationProof = "fixture-registration-proof";
    const responseMarker = "fixture-gateway-reservation-response-body";
    const reservations: { session_id: string; sandbox_uid: string }[] = [];
    const originStatuses: number[] = [];
    const gatewayRequests: string[] = [];
    const origin = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        if (new URL(request.url).pathname !== path) return new Response(null, { status: 404 });
        if (request.method === "GET") return Response.json(reservations);
        if (request.method !== "POST") return new Response(null, { status: 405 });
        const input = (await request.json()) as {
          sandbox_uid?: string;
          registration_proof?: string;
        };
        if (input.sandbox_uid !== sandboxUid || input.registration_proof !== registrationProof) {
          return new Response(null, { status: 400 });
        }
        const reservation = { session_id: "fixture-session", sandbox_uid: input.sandbox_uid };
        reservations.push(reservation);
        return Response.json(reservation, { status: 201 });
      },
    });
    const gateway = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        const pathname = new URL(request.url).pathname;
        gatewayRequests.push(`${request.method} ${pathname}`);
        if (pathname === redirectPath) return new Response("redirect target");
        if (request.method !== "POST" || pathname !== path) {
          return new Response(null, { status: 404 });
        }
        if (forwarded) {
          const answer = await fetch(new URL(path, origin.url), {
            method: "POST",
            body: await request.text(),
            headers: { "Content-Type": "application/json" },
          });
          originStatuses.push(answer.status);
          await answer.text();
        }
        const headers = new Headers();
        if (status === 302) headers.set("Location", redirectPath);
        if (marked) {
          headers.set("Cipher-Proxy-Forwarded", "false");
          headers.set("Cipher-Proxy-Code", "GRANT_NOT_LIVE");
        }
        return Response.json({ error: responseMarker }, { status, headers });
      },
    });
    try {
      if (status === 302) {
        const target = await fetch(new URL(redirectPath, gateway.url));
        expect(await target.text()).toBe("redirect target");
        expect(gatewayRequests.splice(0)).toEqual([`GET ${redirectPath}`]);
      }
      const body = JSON.stringify({
        sandbox_uid: sandboxUid,
        registration_proof: registrationProof,
      });
      const { exit, stdout, stderr } = await runRawPost(gateway.url.origin, path, body);
      expect(gatewayRequests).toEqual([`POST ${path}`]);
      expect(originStatuses).toEqual(forwarded ? [201] : []);
      const readBack = await fetch(new URL(path, origin.url));
      expect(readBack.status).toBe(200);
      expect(await readBack.json()).toEqual(
        forwarded ? [{ session_id: "fixture-session", sandbox_uid: sandboxUid }] : []
      );
      expect(exit).toBe(1);
      expect(stdout + stderr).not.toContain(responseMarker);
      const uncertain = /\bmay (?:or may not )?have (?:reached Dispatch|taken effect|been made)\b/i;
      const notSent =
        /\b(?:did not forward|did not reach Dispatch|nothing reached Dispatch|reservation was not made)\b/i;
      const checkBeforeRetrying = /\b(?:check|read)\b.*\bbefore retrying\b/i;
      expect(stdout).toMatch(uncertain);
      expect(stdout).toMatch(checkBeforeRetrying);
      expect(stdout).not.toMatch(notSent);
      if (status === 429) {
        expect(stderr.trim().split("\n")).toContain("dispatch: status: 429");
      } else {
        expect(stdout).toMatch(/\b302\b/);
      }
    } finally {
      gateway.stop(true);
      origin.stop(true);
    }
  }
);

test.each([
  ["uncoded JSON alone", false, undefined, false],
  ["uncoded JSON and false forwarding headers", true, undefined, false],
  ["coded JSON alone", false, "UPSTREAM_QUOTA", false],
  ["coded JSON and false forwarding headers", true, "UPSTREAM_QUOTA", false],
  ["code-only JSON", false, "UPSTREAM_QUOTA", true],
  ["a going-run queue code", false, "GOING_RUN_QUEUE_FULL", false],
  ["a going-run queue code and false forwarding headers", true, "GOING_RUN_QUEUE_FULL", false],
  ["a document edit queue code", false, "EDIT_QUEUE_FULL", false],
  ["an overload code", false, "OVERLOADED", false],
  ["a broker token limit code", false, "BROKER_TOKEN_RATE_LIMITED", false],
] as const)(
  "a keyed default write stays uncertain after a gateway 429 with %s",
  async (_, marked, code, codeOnly) => {
    const path = "/api/v1/issues/EXAMPLE-1/comments";
    const requests: { key: string | null; body: string }[] = [];
    const stored: typeof requests = [];
    const originStatuses: number[] = [];
    const origin = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        if (new URL(request.url).pathname !== path) return new Response(null, { status: 404 });
        if (request.method === "GET") return Response.json(stored);
        if (request.method !== "POST") return new Response(null, { status: 405 });
        stored.push({ key: request.headers.get("Idempotency-Key"), body: await request.text() });
        return Response.json({ id: "comment-1" }, { status: 201 });
      },
    });
    const gateway = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        if (request.method !== "POST" || new URL(request.url).pathname !== path) {
          return new Response(null, { status: 404 });
        }
        const key = request.headers.get("Idempotency-Key");
        const body = await request.text();
        requests.push({ key, body });
        if (requests.length === 1) {
          const answer = await fetch(new URL(path, origin.url), {
            method: "POST",
            body,
            headers: { "Idempotency-Key": key ?? "" },
          });
          originStatuses.push(answer.status);
          await answer.text();
        }
        const headers: HeadersInit = marked
          ? { "Cipher-Proxy-Forwarded": "false", "Cipher-Proxy-Code": "GRANT_NOT_LIVE" }
          : {};
        return Response.json(codeOnly ? { code } : { code, error: "slow down" }, {
          status: 429,
          headers,
        });
      },
    });
    try {
      const client = new DispatchClient(
        gateway.url.origin,
        bearerCredential(fixtureSecret("post")),
        fetch,
        {
          writeRetry: { ...DISPATCH_WRITE_RETRY, pause: async () => {}, now: () => 0 },
        }
      );
      const error: unknown = await client
        .comment("EXAMPLE-1", { body: "A fixture comment." })
        .catch((caught: unknown) => caught);
      expect(requests).toHaveLength(5);
      const first = requests[0];
      if (!first?.key) throw new Error("first request was received without a key");
      expect(JSON.parse(first.body)).toEqual({ body: "A fixture comment." });
      expect(requests).toEqual(Array(5).fill(first));
      expect(originStatuses).toEqual([201]);
      const read = await fetch(new URL(path, origin.url));
      expect(read.status).toBe(200);
      expect(await read.json()).toEqual([first]);
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      const unsettled = error as DispatchWriteUnsettledError;
      expect(unsettled.key).toBe(first.key);
      expect(unsettled.last).toBeInstanceOf(DispatchGatewayError);
      expect(unsettled.last).toMatchObject({ status: 429, code: code ?? "HTTP_429" });
      expect(unsettled.message).toMatch(/\bread the write back before you send it again\b/i);
      expect(writeOutcomeUnknown(error)).toBe(true);
    } finally {
      gateway.stop(true);
      origin.stop(true);
    }
  }
);

describe("an answer to the copy Bun sent again after its kept-alive connection closed", () => {
  const DELETE = "DELETE /api/v1/comments/comment-1 HTTP/1.1";
  const actor = { kind: "session", id: "session-1" } as const;

  async function afterResend(
    answer: string,
    send: (client: DispatchClient) => Promise<unknown> = (client) =>
      client.deleteComment("comment-1", actor)
  ): Promise<{
    readonly read: readonly string[];
    readonly error: unknown;
  }> {
    const server = keptAliveThen({ answer });
    try {
      expect(await (await fetch(server.url)).text()).toBe("ok");
      const client = new DispatchClient(server.origin, bearerCredential("secret"), pooledFetch, {
        retryNoRoute: false,
      });
      const error = await send(client).then(
        () => undefined,
        (caught: unknown) => caught
      );
      return { read: [...server.read], error };
    } finally {
      server.stop();
    }
  }

  const refusalAnswer = (status: string, code: string, error: string): string =>
    rawAnswer(status, { "Content-Type": "application/json" }, JSON.stringify({ code, error }));

  test("a plain-text 429 to a delete leaves it unsettled, never that it did not reach Dispatch", async () => {
    const { read, error } = await afterResend(
      rawAnswer("429 Too Many Requests", { "Content-Type": "text/plain" }, "slow down")
    );
    expect(read).toEqual(["GET /write HTTP/1.1", DELETE, DELETE]);
    expect(writeOutcomeUnknown(error)).toBe(true);
    expect((error as Error).message).toContain("429");
    expect((error as Error).message).not.toContain("did not reach Dispatch");
  });

  test.each(["ARTIFACT_NOT_FOUND", "NOT_FOUND"])(
    "Dispatch's 404 %s to an artifact's removal may follow the first copy's removal, which leaves no row, so the removal may have taken effect",
    async (code) => {
      const removal = "DELETE /api/v1/artifacts/artifact-1 HTTP/1.1";
      const { read, error } = await afterResend(
        refusalAnswer("404 Not Found", code, "artifact not found"),
        (client) => client.deleteArtifact("artifact-1", actor)
      );
      expect(read).toEqual(["GET /write HTTP/1.1", removal, removal]);
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect(writeOutcomeUnknown(error)).toBe(true);
      expect((error as Error).message).toContain(`${code}: artifact not found`);
      expect((error as Error).message).toContain("may or may not have taken effect");
    }
  );

  test.each([
    [
      "comment",
      "DELETE /api/v1/comments/comment-1 HTTP/1.1",
      (client: DispatchClient) => client.deleteComment("comment-1", actor),
    ],
    [
      "message",
      "DELETE /api/v1/messages/message-1 HTTP/1.1",
      (client: DispatchClient) => client.deleteMessage("message-1", actor),
    ],
  ] as const)(
    "Dispatch's 404 NOT_FOUND to the delete of a %s is its refusal, since a delete keeps the post's row",
    async (kind, line, send) => {
      const { read, error } = await afterResend(
        refusalAnswer("404 Not Found", "NOT_FOUND", `${kind} not found`),
        send
      );
      expect(read).toEqual(["GET /write HTTP/1.1", line, line]);
      expect(error).not.toBeInstanceOf(DispatchWriteUnsettledError);
      expect(error).toBeInstanceOf(DispatchServiceError);
      expect([
        (error as DispatchServiceError).code,
        (error as DispatchServiceError).status,
      ]).toEqual(["NOT_FOUND", 404]);
      expect(writeOutcomeUnknown(error)).toBe(false);
    }
  );

  test("Dispatch's 403 to a delete may follow an earlier copy's effect, so it leaves the delete unsettled", async () => {
    const { read, error } = await afterResend(
      rawAnswer(
        "403 Forbidden",
        { "Content-Type": "application/json" },
        JSON.stringify({ code: "NOT_AUTHOR", error: "only the author may delete this comment" })
      )
    );
    expect(read).toEqual(["GET /write HTTP/1.1", DELETE, DELETE]);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((error as DispatchWriteUnsettledError).last).toMatchObject({
      code: "NOT_AUTHOR",
      status: 403,
    });
    expect(writeOutcomeUnknown(error)).toBe(true);
  });

  test("Dispatch's 400 to a delete judges the request as sent, so it is the delete's refusal", async () => {
    const { read, error } = await afterResend(
      refusalAnswer("400 Bad Request", "ACTOR_KIND", "bearer callers require actor.kind session")
    );
    expect(read).toEqual(["GET /write HTTP/1.1", DELETE, DELETE]);
    expect(error).not.toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toBeInstanceOf(DispatchServiceError);
    expect([(error as DispatchServiceError).code, (error as DispatchServiceError).status]).toEqual([
      "ACTOR_KIND",
      400,
    ]);
    expect(writeOutcomeUnknown(error)).toBe(false);
  });

  test.each([
    [
      "SOURCE_ACCESS",
      "409 Conflict",
      "PUT /api/v1/projects/CORE/architecture-sources/acme/infra HTTP/1.1",
      (client: DispatchClient) =>
        client.sendRoute(
          "PUT",
          "/api/v1/projects/CORE/architecture-sources/acme/infra",
          JSON.stringify({ branch: "main", actor })
        ),
    ],
    [
      "PROJECT_NOT_FOUND",
      "404 Not Found",
      "PUT /api/v1/projects/NOPE/default-repository HTTP/1.1",
      (client: DispatchClient) =>
        client.sendRoute(
          "PUT",
          "/api/v1/projects/NOPE/default-repository",
          JSON.stringify({ repo: "acme/infra", actor })
        ),
    ],
    [
      "ASK_THREAD",
      "409 Conflict",
      "PUT /api/v1/comments/comment-1/followers/session-1 HTTP/1.1",
      (client: DispatchClient) => client.followCommentThread("comment-1", "session-1", actor),
    ],
    [
      "NOT_AN_ISSUE_MESSAGE",
      "409 Conflict",
      "DELETE /api/v1/messages/message-1 HTTP/1.1",
      (client: DispatchClient) => client.deleteMessage("message-1", actor),
    ],
    [
      "ARTIFACT_NOT_UNTOUCHED",
      "409 Conflict",
      "DELETE /api/v1/artifacts/artifact-1 HTTP/1.1",
      (client: DispatchClient) => client.deleteArtifact("artifact-1", actor),
    ],
    [
      "COMMENT_NOT_FOUND",
      "404 Not Found",
      "DELETE /api/v2/comments/comment-1 HTTP/1.1",
      (client: DispatchClient) =>
        client.sendRoute("DELETE", "/api/v2/comments/comment-1", JSON.stringify({ actor })),
    ],
    [
      "MESSAGE_NOT_FOUND",
      "404 Not Found",
      "DELETE /api/v2/messages/message-1 HTTP/1.1",
      (client: DispatchClient) =>
        client.sendRoute("DELETE", "/api/v2/messages/message-1", JSON.stringify({ actor })),
    ],
  ] as const)(
    "Dispatch's %s, which no earlier copy's effect can cause, is its refusal",
    async (code, status, line, send) => {
      const { read, error } = await afterResend(
        refusalAnswer(status, code, "refused for every copy"),
        send
      );
      expect(read).toEqual(["GET /write HTTP/1.1", line, line]);
      expect(error).not.toBeInstanceOf(DispatchWriteUnsettledError);
      expect(error).toBeInstanceOf(DispatchServiceError);
      expect([
        (error as DispatchServiceError).code,
        (error as DispatchServiceError).status,
      ]).toEqual([code, Number(status.slice(0, 3))]);
      expect(writeOutcomeUnknown(error)).toBe(false);
    }
  );

  test("Dispatch's 409 with a code no list names leaves a delete unsettled", async () => {
    const { read, error } = await afterResend(
      refusalAnswer("409 Conflict", "POST_DELETED", "the comment is deleted")
    );
    expect(read).toEqual(["GET /write HTTP/1.1", DELETE, DELETE]);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((error as DispatchWriteUnsettledError).last).toMatchObject({
      code: "POST_DELETED",
      status: 409,
    });
    expect(writeOutcomeUnknown(error)).toBe(true);
  });

  test("a 200 page in Dispatch's place says the delete may have reached Dispatch, since an earlier copy may have", async () => {
    const { read, error } = await afterResend(
      rawAnswer("200 OK", { "Content-Type": "text/html" }, "<html>portal</html>")
    );
    expect(read).toEqual(["GET /write HTTP/1.1", DELETE, DELETE]);
    expect(error).toBeInstanceOf(DispatchGatewayError);
    expect(error).toMatchObject({ mayHaveReachedDispatch: true });
    expect(writeOutcomeUnknown(error)).toBe(true);
    expect((error as DispatchGatewayError).advice).toMatch(/\bcheck\b.*\bbefore retrying\b/i);
  });

  test.each(["NOT_FOUND", "NO_ROUTE"])(
    "a delete can take effect before its resend meets a server answering %s",
    async (code) => {
      const path = "/api/v1/comments/comment-1";
      const comments = new Set(["comment-1"]);
      let onNewReplica = true;
      const server = firstAnswerLost(() => {
        if (onNewReplica) {
          onNewReplica = false;
          comments.delete("comment-1");
          return rawAnswer("204 No Content", {}, "");
        }
        return refusalAnswer("404 Not Found", code, `no route for DELETE ${path}`);
      });
      try {
        expect(await (await fetch(server.origin)).text()).toBe("ok");
        const client = new DispatchClient(server.origin, bearerCredential("secret"), pooledFetch, {
          retryNoRoute: false,
        });
        const error = await client
          .deleteComment("comment-1", actor)
          .catch((caught: unknown) => caught);
        expect(wire(server.copies)).toEqual([
          [1, DELETE, "HTTP/1.1 204 No Content", false],
          [2, DELETE, "HTTP/1.1 404 Not Found", true],
        ]);
        expect(comments.has("comment-1")).toBe(false);
        expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
        expect(isNoRoute((error as DispatchWriteUnsettledError).last)).toBe(true);
        expect(writeOutcomeUnknown(error)).toBe(true);
      } finally {
        server.stop();
      }
    }
  );

  test("an ask follow can take effect before its resend meets a server without the route", async () => {
    const path = "/api/v1/asks/ask-1/followers/session-1";
    const follow = `PUT ${path} HTTP/1.1`;
    const { read, error } = await afterResend(
      refusalAnswer("404 Not Found", "NOT_FOUND", `no route for PUT ${path}`),
      (client) => client.followAsk("ask-1", "session-1", actor)
    );
    expect(read).toEqual(["GET /write HTTP/1.1", follow, follow]);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(isNoRoute((error as DispatchWriteUnsettledError).last)).toBe(true);
    expect(writeOutcomeUnknown(error)).toBe(true);
  });

  test("a conditional edit can take effect before its resend names a removed block", async () => {
    const path = "/api/v2/comments/comment-1/body";
    const edit = `PUT ${path} HTTP/1.1`;
    const liveBlocks = new Set(["first", "second"]);
    const server = firstAnswerLost(() => {
      if (liveBlocks.delete("second")) {
        return rawAnswer("200 OK", { "Content-Type": "application/json", ETag: '"2"' }, "{}");
      }
      return refusalAnswer("400 Bad Request", "INVALID_COMMENT", "second is no longer live");
    });
    try {
      expect(await (await fetch(server.origin)).text()).toBe("ok");
      const credential = bearerCredential("secret");
      const client = new DispatchClient(
        server.origin,
        {
          ...credential,
          headers: async (...args) => ({
            ...(await credential.headers(...args)),
            "If-Match": '"1", "2"',
          }),
        },
        pooledFetch
      );
      const replacement = JSON.stringify({
        body: "One paragraph",
        blocks: [
          { id: "first", from: 0 },
          { id: "second", from: 4 },
        ],
      });
      const error = await client
        .sendRoute("PUT", path, replacement)
        .catch((caught: unknown) => caught);
      expect(wire(server.copies)).toEqual([
        [1, edit, "HTTP/1.1 200 OK", false],
        [2, edit, "HTTP/1.1 400 Bad Request", true],
      ]);
      expect(server.copies.map((copy) => [copy.headers["if-match"], copy.body])).toEqual([
        ['"1", "2"', replacement],
        ['"1", "2"', replacement],
      ]);
      expect([...liveBlocks]).toEqual(["first"]);
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect((error as DispatchWriteUnsettledError).last).toMatchObject({
        code: "INVALID_COMMENT",
      });
      expect(writeOutcomeUnknown(error)).toBe(true);
    } finally {
      server.stop();
    }
  });

  test("a conditional edit missing If-Match is a refusal for every copy", async () => {
    const path = "/api/v2/comments/comment-1/body";
    const edit = `PUT ${path} HTTP/1.1`;
    const { read, error } = await afterResend(
      refusalAnswer("400 Bad Request", "PRECONDITION_REQUIRED", "Give the body ETag"),
      (client) => client.sendRoute("PUT", path, '{"body":"Replacement"}')
    );
    expect(read).toEqual(["GET /write HTTP/1.1", edit, edit]);
    expect(error).toBeInstanceOf(DispatchServiceError);
    expect(error).toMatchObject({ code: "PRECONDITION_REQUIRED", status: 400 });
    expect(writeOutcomeUnknown(error)).toBe(false);
  });

  test("a keyed write retries the downlevel route with its original key and leaves the outcome uncertain", async () => {
    const path = "/api/v2/comments/comment-1/deliveries/1/state";
    const take = `PUT ${path} HTTP/1.1`;
    const committed: string[] = [];
    const server = firstAnswerLost((request) => {
      if (committed.length === 0) {
        committed.push(request.headers["idempotency-key"] ?? "");
        return rawAnswer("200 OK", { "Content-Type": "application/json" }, "{}");
      }
      return refusalAnswer("404 Not Found", "NO_ROUTE", `no route for PUT ${path}`);
    });
    try {
      expect(await (await fetch(server.origin)).text()).toBe("ok");
      const waits: number[] = [];
      const client = new DispatchClient(server.origin, bearerCredential("secret"), pooledFetch, {
        sleep: async (ms) => {
          waits.push(ms);
        },
      });
      const error = await client
        .acceptCommentDelivery("comment-1", 1, { actor })
        .catch((caught: unknown) => caught);
      expect(committed).toHaveLength(1);
      expect(committed[0]).toMatch(/^[0-9a-f-]+$/i);
      expect(waits).toHaveLength(3);
      expect(
        server.copies.map((copy) => [copy.line, copy.headers["idempotency-key"], copy.delivered])
      ).toEqual([
        [take, committed[0], false],
        [take, committed[0], true],
        [take, committed[0], true],
        [take, committed[0], true],
        [take, committed[0], true],
      ]);
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect(error).toMatchObject({ attempts: 4, key: committed[0] });
      expect(writeOutcomeUnknown(error)).toBe(true);
    } finally {
      server.stop();
    }
  });

  test("an ordinary 407 with a forwarding header leaves a resent keyed PUT unsettled", async () => {
    const server = keptAliveThen({
      answer: rawAnswer(
        "407 Proxy Authentication Required",
        {
          "Content-Type": "text/plain",
          "Cipher-Proxy-Forwarded": "false",
          "Cipher-Proxy-Code": "GRANT_NOT_LIVE",
        },
        "the grant is not live"
      ),
    });
    try {
      expect(await (await fetch(server.url)).text()).toBe("ok");
      const client = new DispatchClient(server.origin, bearerCredential("secret"), pooledFetch);
      const error = await client.acceptCommentDelivery("comment-1", 1, { actor }).then(
        () => undefined,
        (caught: unknown) => caught
      );
      const put = "PUT /api/v2/comments/comment-1/deliveries/1/state HTTP/1.1";
      expect(server.read).toEqual(["GET /write HTTP/1.1", put, put]);
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect(writeOutcomeUnknown(error)).toBe(true);
      expect(error).toMatchObject({ last: { status: 407, code: "HTTP_407" } });
      expect((error as Error).message).not.toMatch(/GRANT_NOT_LIVE|sent nothing on/);
    } finally {
      server.stop();
    }
  });

  test("an unfollow whose first copy took effect is unsettled when Dispatch refuses the copy Bun sent again 401 BROKER_TOKEN_PROOF_INVALID, since both copies carry one single-use DPoP proof", async () => {
    const directory = makeDirectory();
    const { privateKey, publicKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
    writeFileSync(
      join(directory, "key.pem"),
      privateKey.export({ type: "pkcs8", format: "pem" }).toString()
    );
    const accessToken = fixtureSecret("brk");
    writeFileSync(
      join(directory, "token"),
      JSON.stringify({
        access_token: accessToken,
        token_type: "DPoP",
        expires_at: new Date(Date.now() + 3_600_000).toISOString(),
        session: "session-1",
      })
    );
    const bound = publicKey.export({ format: "jwk" });
    const followers = new Set(["session-1"]);
    const spent = new Set<string>();
    const checks: string[] = [];
    const server = firstAnswerLost((request) => {
      const proof = provenProof(request, server.origin, accessToken, bound);
      if (proof === undefined || spent.has(proof)) {
        checks.push(proof === undefined ? "unproven" : "spent");
        return refusalAnswer(
          "401 Unauthorized",
          "BROKER_TOKEN_PROOF_INVALID",
          "the DPoP proof did not verify"
        );
      }
      spent.add(proof);
      checks.push("proven");
      followers.delete("session-1");
      return rawAnswer("204 No Content", {}, "");
    });
    try {
      expect(await (await fetch(`${server.origin}/warm`)).text()).toBe("ok");
      const client = new DispatchClient(
        server.origin,
        brokerCredential(
          {
            AGENT_SECRETS_MACHINE_IDENTITY: "token-file",
            AGENT_SECRETS_KEY_DIR: directory,
            AGENT_SECRETS_SESSION: "session-1",
            CIPHER_TOKEN_FILE: join(directory, "token"),
          },
          "session-1"
        ),
        pooledFetch
      );
      const error = await client.unfollowAsk("ask-1", "session-1", actor).then(
        () => undefined,
        (caught: unknown) => caught
      );
      const unfollow = "DELETE /api/v1/asks/ask-1/followers/session-1 HTTP/1.1";
      expect(wire(server.copies)).toEqual([
        [1, unfollow, "HTTP/1.1 204 No Content", false],
        [2, unfollow, "HTTP/1.1 401 Unauthorized", true],
      ]);
      expect(server.copies[1]?.headers.dpop).toBe(server.copies[0]?.headers.dpop);
      expect(checks).toEqual(["proven", "spent"]);
      expect([...followers]).toEqual([]);
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect((error as DispatchWriteUnsettledError).last).toMatchObject({
        code: "BROKER_TOKEN_PROOF_INVALID",
        status: 401,
      });
      expect(writeOutcomeUnknown(error)).toBe(true);
    } finally {
      server.stop();
    }
  });

  test("a token's revoke of itself whose first copy took effect is unsettled when Dispatch refuses the copy Bun sent again 401 TOKEN_REVOKED", async () => {
    const id = "3f0c6d1e-8a4b-4c2d-9e7f-1a2b3c4d5e6f";
    const presented = fixtureSecret("dsp");
    const held = { id, revoked: false };
    const checks: string[] = [];
    const server = firstAnswerLost((request) => {
      if (request.headers.authorization !== `Bearer ${presented}`) {
        checks.push("unknown");
        return refusalAnswer("401 Unauthorized", "NO_IDENTITY", "unauthorized");
      }
      if (held.revoked) {
        checks.push("revoked");
        return refusalAnswer("401 Unauthorized", "TOKEN_REVOKED", "agent token has been revoked");
      }
      checks.push("live");
      if (request.line !== `DELETE /api/v1/me/agent-tokens/${held.id} HTTP/1.1`) {
        return refusalAnswer("404 Not Found", "NOT_FOUND", "not found");
      }
      held.revoked = true;
      return rawAnswer("204 No Content", {}, "");
    });
    try {
      expect(await (await fetch(`${server.origin}/warm`)).text()).toBe("ok");
      const client = new DispatchClient(server.origin, bearerCredential(presented), pooledFetch);
      const error = await client.sendRoute("DELETE", `/api/v1/me/agent-tokens/${id}`).then(
        () => undefined,
        (caught: unknown) => caught
      );
      const revoke = `DELETE /api/v1/me/agent-tokens/${id} HTTP/1.1`;
      expect(wire(server.copies)).toEqual([
        [1, revoke, "HTTP/1.1 204 No Content", false],
        [2, revoke, "HTTP/1.1 401 Unauthorized", true],
      ]);
      expect(checks).toEqual(["live", "revoked"]);
      expect(held.revoked).toBe(true);
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect((error as DispatchWriteUnsettledError).last).toMatchObject({
        code: "TOKEN_REVOKED",
        status: 401,
      });
      expect(writeOutcomeUnknown(error)).toBe(true);
    } finally {
      server.stop();
    }
  });

  test.each([
    ["public", "403 Forbidden", "PROJECT_OWNER_REQUIRED", "not the owner"],
    ["private", "404 Not Found", "PROJECT_NOT_FOUND", "unseen"],
  ] as const)(
    "an ownership move of a %s project whose first copy took effect is unsettled when Dispatch refuses the copy Bun sent again %s %s",
    async (visibility, status, code, check) => {
      const presented = fixtureSecret("dsp");
      const project = { owner: "alice@example.com", visibility };
      const checks: string[] = [];
      const server = firstAnswerLost((request) => {
        const caller =
          request.headers.authorization === `Bearer ${presented}` ? "alice@example.com" : "";
        if (project.owner !== caller && project.visibility !== "public") {
          checks.push("unseen");
          return refusalAnswer("404 Not Found", "PROJECT_NOT_FOUND", "project not found");
        }
        if (project.owner !== caller) {
          checks.push("not the owner");
          return refusalAnswer(
            "403 Forbidden",
            "PROJECT_OWNER_REQUIRED",
            "only the project's owner or an administrator of this Dispatch changes who may see it"
          );
        }
        checks.push("the owner");
        const moved: unknown = JSON.parse(request.body);
        if (
          typeof moved !== "object" ||
          moved === null ||
          !("owner" in moved) ||
          typeof moved.owner !== "string"
        ) {
          return refusalAnswer(
            "400 Bad Request",
            "PROJECT_ACCESS_INPUT",
            "name the owner, the visibility, or both"
          );
        }
        project.owner = moved.owner;
        return rawAnswer("200 OK", { "Content-Type": "application/json" }, JSON.stringify(project));
      });
      try {
        expect(await (await fetch(`${server.origin}/warm`)).text()).toBe("ok");
        const client = new DispatchClient(server.origin, bearerCredential(presented), pooledFetch);
        const error = await client
          .sendRoute(
            "PUT",
            "/api/v2/projects/CORE/access",
            JSON.stringify({ owner: "bob@example.com" })
          )
          .then(
            () => undefined,
            (caught: unknown) => caught
          );
        const move = "PUT /api/v2/projects/CORE/access HTTP/1.1";
        expect(wire(server.copies)).toEqual([
          [1, move, "HTTP/1.1 200 OK", false],
          [2, move, `HTTP/1.1 ${status}`, true],
        ]);
        expect(checks).toEqual(["the owner", check]);
        expect(project.owner).toBe("bob@example.com");
        expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
        expect((error as DispatchWriteUnsettledError).last).toMatchObject({
          code,
          status: Number(status.slice(0, 3)),
        });
        expect(writeOutcomeUnknown(error)).toBe(true);
      } finally {
        server.stop();
      }
    }
  );
});

const makeDirectory = temporaryDirectories("resent-write-answers");

function wire(copies: readonly Copy[]): readonly (string | number | boolean)[][] {
  return copies.map(({ socket, line, answered, delivered }) => [socket, line, answered, delivered]);
}

interface HeardRequest {
  readonly line: string;
  readonly headers: Readonly<Record<string, string>>;
  readonly body: string;
}

interface Copy extends HeardRequest {
  readonly socket: number;
  readonly answered: string;
  readonly delivered: boolean;
}

function wholeRequest(bytes: Buffer): HeardRequest | undefined {
  const end = bytes.indexOf("\r\n\r\n");
  if (end < 0) return undefined;
  const [line = "", ...fields] = bytes.subarray(0, end).toString("latin1").split("\r\n");
  const headers: Record<string, string> = {};
  for (const field of fields) {
    const colon = field.indexOf(":");
    headers[field.slice(0, colon).trim().toLowerCase()] = field.slice(colon + 1).trim();
  }
  const length = Number(headers["content-length"] ?? "0");
  if (bytes.length < end + 4 + length) return undefined;
  return { line, headers, body: bytes.subarray(end + 4, end + 4 + length).toString("utf8") };
}

function firstAnswerLost(serve: (request: HeardRequest) => string): {
  readonly origin: string;
  readonly copies: Copy[];
  stop(): void;
} {
  const restore = captureEnvironment(["no_proxy", "NO_PROXY"]);
  process.env.no_proxy = "*";
  const copies: Copy[] = [];
  let opened = 0;
  let warmed = false;
  const listener = Bun.listen<{ readonly socket: number; pending: Buffer }>({
    hostname: "127.0.0.1",
    port: 0,
    socket: {
      open(socket) {
        opened += 1;
        socket.data = { socket: opened, pending: Buffer.alloc(0) };
      },
      data(socket, chunk) {
        socket.data.pending = Buffer.concat([socket.data.pending, chunk]);
        const request = wholeRequest(socket.data.pending);
        if (request === undefined) return;
        socket.data.pending = Buffer.alloc(0);
        if (!warmed) {
          warmed = true;
          socket.write("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok");
          return;
        }
        const answer = serve(request);
        const delivered = socket.data.socket !== 1 || copies.length > 0;
        copies.push({
          ...request,
          socket: socket.data.socket,
          answered: answer.split("\r\n")[0] ?? "",
          delivered,
        });
        if (delivered) socket.write(answer);
        else socket.end();
      },
    },
  });
  return {
    origin: `http://127.0.0.1:${listener.port}`,
    copies,
    stop: () => {
      listener.stop(true);
      restore();
    },
  };
}

function provenProof(
  request: HeardRequest,
  origin: string,
  accessToken: string,
  bound: JsonWebKey
): string | undefined {
  if (request.headers.authorization !== `DPoP ${accessToken}`) return undefined;
  const [head = "", body = "", signature = ""] = (request.headers.dpop ?? "").split(".");
  const header = JSON.parse(Buffer.from(head, "base64url").toString("utf8")) as {
    readonly jwk: JsonWebKey;
  };
  const claims = JSON.parse(Buffer.from(body, "base64url").toString("utf8")) as Readonly<
    Record<string, string>
  >;
  const [method, target] = request.line.split(" ");
  const signed = verify(
    "sha256",
    Buffer.from(`${head}.${body}`),
    { key: createPublicKey({ key: header.jwk, format: "jwk" }), dsaEncoding: "ieee-p1363" },
    Buffer.from(signature, "base64url")
  );
  const proven =
    signed &&
    header.jwk.x === bound.x &&
    header.jwk.y === bound.y &&
    claims.htm === method &&
    claims.htu === `${origin}${target}` &&
    claims.ath === createHash("sha256").update(accessToken).digest("base64url");
  return proven ? `${claims.jti} ${claims.htu}` : undefined;
}

function rawAnswer(
  status: string,
  headers: Readonly<Record<string, string>>,
  body: string
): string {
  const lines = Object.entries({ ...headers, "Content-Length": String(Buffer.byteLength(body)) });
  return `HTTP/1.1 ${status}\r\n${lines.map(([name, value]) => `${name}: ${value}\r\n`).join("")}\r\n${body}`;
}

function keptAliveThen(newConnection: "refused" | { readonly answer: string }): {
  readonly origin: string;
  readonly url: string;
  readonly read: string[];
  close(): void;
  stop(): void;
} {
  const restore = captureEnvironment(["no_proxy", "NO_PROXY"]);
  process.env.no_proxy = "*";
  const read: string[] = [];
  const listener = Bun.listen<{ readonly first: boolean }>({
    hostname: "127.0.0.1",
    port: 0,
    socket: {
      open(socket) {
        socket.data = { first: read.length === 0 };
      },
      data(socket, chunk) {
        const line = requestLine(chunk);
        if (line === undefined) return;
        read.push(line);
        if (read.length === 1) {
          socket.write("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok");
          return;
        }
        if (socket.data.first) {
          if (newConnection === "refused") listener.stop();
          socket.end();
          return;
        }
        if (newConnection !== "refused") socket.write(newConnection.answer);
      },
    },
  });
  const origin = `http://127.0.0.1:${listener.port}`;
  return {
    origin,
    url: `${origin}/write`,
    read,
    close: () => listener.stop(true),
    stop: () => {
      listener.stop(true);
      restore();
    },
  };
}

test("a read its caller stopped with a coded reason is not told Dispatch is unreachable", async () => {
  const stop = new AbortController();
  const reason = Object.assign(new Error("the session is ending"), { code: "SESSION_ENDING" });
  const fetchImpl = (async (_input: unknown, init?: RequestInit) => {
    stop.abort(reason);
    throw init?.signal?.reason;
  }) as unknown as typeof fetch;
  const client = new DispatchClient("http://dispatch.test", bearerCredential("secret"), fetchImpl, {
    signal: stop.signal,
  });
  const error = await client.getIssue("DSP-1").catch((caught: unknown) => caught);
  expect(error).not.toBeInstanceOf(DispatchUnreachableError);
  expect(String((error as Error).message)).not.toContain("unreachable");
});
