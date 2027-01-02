import { describe, expect, test } from "bun:test";
import { bearerCredential } from "../bearer";
import {
  DispatchClient,
  DispatchGatewayError,
  DispatchServiceError,
  DispatchUnreachableError,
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
  ])("a fetch that opened no connection (%s) reached no server", (_, error) => {
    expect(reachedNothing(error, "POST")).toBe(true);
    expect(reachedNothing(error, "PUT")).toBe(true);
  });

  test.each([
    ["Bun 1.4", bun14("ECONNRESET")],
    ["Bun 1.3", bun13("ECONNRESET")],
  ])(
    "a connection reset after the request went out (%s) may have reached the server",
    (_, error) => {
      expect(reachedNothing(error, "POST")).toBe(false);
    }
  );

  const refused = [
    "DEPTH_ZERO_SELF_SIGNED_CERT",
    "UNABLE_TO_GET_ISSUER_CERT_LOCALLY",
    "CERT_HAS_EXPIRED",
    "ERR_TLS_CERT_ALTNAME_INVALID",
  ];

  test.each(refused.flatMap((code) => ["POST", "PATCH", "post"].map((method) => [code, method])))(
    "a TLS handshake that refused the certificate (%s) sent nothing of a %s",
    (code, method) => {
      expect(reachedNothing(bun14(code), method)).toBe(true);
    }
  );

  test.each(
    refused.flatMap((code) =>
      ["GET", "HEAD", "PUT", "DELETE", "OPTIONS"].map((method) => [code, method])
    )
  )(
    "a TLS handshake that refused the certificate (%s) may follow a %s that Bun sent again after the server read it",
    (code, method) => {
      expect(reachedNothing(bun14(code), method)).toBe(false);
    }
  );

  test("a TLS failure Bun also reports after the request went out (EPROTO) may have reached the server", () => {
    expect(reachedNothing(bun14("EPROTO"), "POST")).toBe(false);
  });
});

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
  const error = await client.getIssue("DSP-1", []).catch((caught: unknown) => caught);
  expect(error).not.toBeInstanceOf(DispatchUnreachableError);
  expect(String((error as Error).message)).not.toContain("unreachable");
});
