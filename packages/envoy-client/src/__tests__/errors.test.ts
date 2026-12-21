import { describe, expect, test } from "bun:test";
import * as path from "node:path";
import { moduleCopy } from "@legion/test-fixtures/module-copy";
import { bearerCredential } from "../bearer";
import type * as DispatchHttp from "../dispatch-http";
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

  test("coerces non-Error thrown values for diagnostic output", () => {
    expect(messageFor("plain failure")).toBe("plain failure");
    expect(messageFor(401)).toBe("401");
    expect(messageFor(null)).toBe("null");
  });

  // The tree of dispatch://INFRA-1523 read three refusals through curl because the command printed
  // no code, while skill://using-dispatch has every agent branch on the code. A Node errno error carries
  // a `code` of its own and is none of Dispatch's business, which is why `fromDispatch` decides.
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

// What fetch rejects with, as each runtime a session may run under answers it: Bun 1.4 a TypeError
// (measured on Bun 1.4.4), Bun 1.3 a plain Error, whose code for a refused connection is
// `ConnectionRefused`, and for a name that does not resolve `ConnectionRefused` and
// `FailedToOpenSocket` on alternate lookups of one process (measured on Bun 1.3.14).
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

// A refused connection, or a name that did not resolve, sent nothing, so a write it carried cannot
// have landed.
describe("reachedNothing", () => {
  test.each([
    ["Bun 1.4, refused", bun14("ECONNREFUSED")],
    ["Bun 1.3, refused", bun13("ConnectionRefused")],
    ["Bun 1.3, a name that did not resolve, looked up again", bun13("FailedToOpenSocket")],
  ])("a fetch that opened no connection (%s) reached no server", (_, error) => {
    expect(reachedNothing(error)).toBe(true);
  });

  test.each([
    ["Bun 1.4", bun14("ECONNRESET")],
    ["Bun 1.3", bun13("ECONNRESET")],
  ])(
    "a connection reset after the request went out (%s) may have reached the server",
    (_, error) => {
      expect(reachedNothing(error)).toBe(false);
    }
  );
});

// A caller's stop rejects the fetch with the caller's own reason, which can carry a string code as
// Bun 1.3's network errors do; it is the caller's, never Dispatch being unreachable.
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

// Oh My Pi's extension loader loads a package module that an extension imports with a `?mtime=`
// query, and the same file without it where another package imports it, so a process can hold two
// copies of `dispatch-http.ts` (`moduleCopy`). An error one copy made is an instance of the other
// copy's class.
test("an error that another copy of dispatch-http.ts made is an instance of this copy's class, and of no other", async () => {
  const other = await moduleCopy<typeof DispatchHttp>(
    path.join(import.meta.dir, "..", "dispatch-http.ts"),
    1
  );
  expect(other.DispatchServiceError).not.toBe(DispatchServiceError);
  const refused = new other.DispatchServiceError("ACCEPT_FORBIDDEN", 403, "another session's");
  const gateway = new other.DispatchGatewayError(502, "answered 502", "ask again");
  expect(refused instanceof DispatchServiceError).toBe(true);
  expect(gateway instanceof DispatchServiceError).toBe(true);
  expect(gateway instanceof DispatchGatewayError).toBe(true);
  expect(refused instanceof DispatchGatewayError).toBe(false);
  expect(new Error("plain") instanceof DispatchServiceError).toBe(false);
  // A subclass that is not marked keeps the ordinary check.
  class Unmarked extends DispatchServiceError {}
  expect(new Unmarked("X", 400, "x") instanceof DispatchServiceError).toBe(true);
  expect(refused instanceof Unmarked).toBe(false);
});
