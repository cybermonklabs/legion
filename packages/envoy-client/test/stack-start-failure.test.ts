// packages/envoy-client/test/stack-start-failure.test.ts
//
// A stack whose start fails stops what it started, and a stop that fails too is kept behind the
// start's own failure, never in its place (failureAfterStop, test/envoy-stack.ts). Bun prints the
// errors of an AggregateError in order, so the start's own failure prints first.

import { expect, test } from "bun:test";
import { failureAfterStop } from "./envoy-stack";

const STOP_FAILED = "Stopping the Dispatch stack failed after its start failed";

test("a stop that succeeds leaves the start's own failure as the one to throw", async () => {
  const start = new Error("Dispatch was not ready within 120000 ms");
  let stopped = false;
  const failure = await failureAfterStop(
    start,
    async () => {
      stopped = true;
    },
    STOP_FAILED
  );
  expect(stopped).toBe(true);
  expect(failure).toBe(start);
});

test("a stop that fails is kept behind the start's own failure, which prints first", async () => {
  const start = new Error("Dispatch was not ready within 120000 ms");
  const drop = new Error('database "dispatch_stack_0" is being accessed by other users');
  const failure = await failureAfterStop(start, () => Promise.reject(drop), STOP_FAILED);
  expect(failure).toBeInstanceOf(AggregateError);
  const { errors, cause } = failure as AggregateError;
  expect(cause).toBe(start);
  expect(errors).toHaveLength(2);
  const [first, second] = errors as [unknown, Error];
  expect(first).toBe(start);
  expect(second.message).toBe(STOP_FAILED);
  expect(second.cause).toBe(drop);
  const rendered = Bun.inspect(failure);
  const at = [start.message, STOP_FAILED, drop.message].map((text) => rendered.indexOf(text));
  expect(at.every((index) => index >= 0)).toBe(true);
  expect(at).toEqual([...at].sort((a, b) => a - b));
});

test("a stop that throws before it returns a promise is kept behind the start's failure too", async () => {
  const start = new Error("the listener exited 1");
  const refusal = new Error("kill ESRCH");
  const failure = await failureAfterStop(
    start,
    () => {
      throw refusal;
    },
    "Stopping the Envoy stack failed after its start failed"
  );
  const [first, second] = (failure as AggregateError).errors as [unknown, Error];
  expect(first).toBe(start);
  expect(second.cause).toBe(refusal);
});
