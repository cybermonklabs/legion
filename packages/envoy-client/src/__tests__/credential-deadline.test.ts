import { afterEach, beforeEach, expect, jest, test } from "bun:test";
import { credentialDeadline } from "../bearer";

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  jest.useRealTimers();
});

test("a request of 3 s leaves itself a 1 s reserve: the credential's wait ends at 2 s", () => {
  const deadline = AbortSignal.timeout(3_000);
  const waited = credentialDeadline(deadline, 3_000);
  jest.advanceTimersByTime(1_999);
  expect(waited.aborted).toBe(false);
  jest.advanceTimersByTime(1);
  expect(waited.aborted).toBe(true);
  expect(deadline.aborted).toBe(false);
});

test("a request shorter than 2 s leaves itself half: the credential's wait ends at 200 ms of 400", () => {
  const deadline = AbortSignal.timeout(400);
  const waited = credentialDeadline(deadline, 400);
  jest.advanceTimersByTime(199);
  expect(waited.aborted).toBe(false);
  jest.advanceTimersByTime(1);
  expect(waited.aborted).toBe(true);
  expect(deadline.aborted).toBe(false);
});

test("the credential's wait ends at once where the request's has", () => {
  const ended = new AbortController();
  ended.abort(new Error("the request's own deadline"));
  const waited = credentialDeadline(ended.signal, 60_000);
  expect(waited.aborted).toBe(true);
  expect((waited.reason as Error).message).toBe("the request's own deadline");
});
