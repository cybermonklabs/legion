import { describe, expect, test } from "bun:test";
import { DispatchGatewayError, DispatchServiceError } from "../dispatch-http";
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
