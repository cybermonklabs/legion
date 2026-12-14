import { expect, test } from "bun:test";
import { waitFor } from "@testing-library/react";

import { PreparedSnapshot } from "./prepared-snapshot";

// A preparation runs its steps on the window's timers. Once its last reader has left - every
// consumer of the tree unmounted - no step and no publication of it may run: a later case's fake
// clock would take its timer, and happy-dom would then run no zero-delay timer at all
// (`outline-fixtures.ts`'s `zeroDelayTimersRun`).
test("a preparation stops once no reader is left, and sets no timer after", async () => {
  const ran: string[] = [];
  function* prepare(input: string): Generator<undefined, string, undefined> {
    for (const step of [1, 2, 3]) {
      ran.push(`${input} ${step}`);
      yield;
    }
    return input;
  }
  const same = (one: string, other: string) => one === other;
  const left = new PreparedSnapshot(same, prepare);
  const leave = left.subscribe(() => undefined);
  left.request("left");
  leave();
  // A preparation as long, asked for after it: timers run in the order they were set, so its
  // value is published after the first one's would have been.
  const read = new PreparedSnapshot(same, prepare);
  const stop = read.subscribe(() => undefined);
  try {
    read.request("read");
    await waitFor(() => expect(read.published()?.value).toBe("read"));
    expect(ran, "the preparation with no reader left ran on").toEqual([
      "read 1",
      "read 2",
      "read 3",
    ]);
    expect(
      left.published(),
      "the preparation with no reader left published its value"
    ).toBeUndefined();
  } finally {
    stop();
  }
});
