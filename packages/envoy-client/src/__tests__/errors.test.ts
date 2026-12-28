import { describe, expect, test } from "bun:test";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { bearerCredential } from "../bearer";
import {
  DispatchClient,
  DispatchGatewayError,
  DispatchServiceError,
  DispatchUnreachableError,
  DispatchWriteUnsettledError,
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
      const server = keptAliveThenRefusing();
      try {
        expect(await (await fetch(server.url)).text()).toBe("ok");
        const error = await fetch(server.url, {
          method,
          ...(method === "PUT" || method === "DELETE" ? { body: "{}" } : {}),
        }).catch((caught: unknown) => caught);
        expect(server.read).toEqual(["GET /write HTTP/1.1", `${method} /write HTTP/1.1`]);
        expect(error).toMatchObject({ code: "ECONNREFUSED" });
        expect(reachedNothing(error, method)).toBe(false);
        expect(reachedNothing(bun14("UNABLE_TO_GET_ISSUER_CERT_LOCALLY"), method)).toBe(false);
      } finally {
        server.stop();
      }
    }
  );

  test.each(["POST", "PATCH"])(
    "Bun does not send a request of method %s again after its kept-alive connection closed: it reports the reset",
    async (method) => {
      const server = keptAliveThenRefusing();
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
    const server = keptAliveThenRefusing();
    try {
      expect(await (await fetch(server.url)).text()).toBe("ok");
      const client = new DispatchClient(server.origin, bearerCredential("secret"));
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
      expect((error as Error).message).toContain("check whether it did before retrying it");
    } finally {
      server.stop();
    }
  });

  test("a POST to a port nothing listens on reached no server", async () => {
    const server = keptAliveThenRefusing();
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
});

function keptAliveThenRefusing(): {
  readonly origin: string;
  readonly url: string;
  readonly read: string[];
  close(): void;
  stop(): void;
} {
  const restore = captureEnvironment(["no_proxy", "NO_PROXY"]);
  process.env.no_proxy = "*";
  const read: string[] = [];
  const listener = Bun.listen({
    hostname: "127.0.0.1",
    port: 0,
    socket: {
      data(socket, chunk) {
        const head = chunk.toString("latin1");
        if (!/^[A-Z]+ \//.test(head)) return;
        read.push(head.split("\r\n")[0] ?? "");
        if (read.length === 1) {
          socket.write("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok");
          return;
        }
        listener.stop();
        socket.end();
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
