import { expect, jest, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";

import { onFakeClock, settle } from "../../__tests__/fake-clock";
import { keptTab, memoryFiles } from "../../__tests__/kept-sends-harness";
import { ApiError, api, type WriteBounds, type WriteRequest } from "../../api/client";
import { SignInEndedError } from "./keyed-write";
import "./kinds";
import { plainWrite } from "./write-kind";
import { Writes } from "./write-store";

function signedIn(login = "alice"): QueryClient {
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login });
  return client;
}

async function tick(ms: number): Promise<void> {
  for (let left = ms; left > 0; left -= 100) {
    jest.advanceTimersByTime(Math.min(100, left));
    await settle();
  }
}

const review: WriteRequest = {
  body: { decision: "approve", plan: 1, version: 1 },
  method: "PUT",
  path: "/api/v2/going-runs/run-1/plan-review",
};

const ended = new ApiError(401, { code: "AUTH_NO_IDENTITY", error: "sign in again" });

function approve(writes: Writes, answer: () => Promise<unknown>): Promise<unknown> {
  return writes.run({
    detail: null,
    endsAfterMs: 60_000,
    inline: true,
    kind: plainWrite,
    label: "Approve the plan",
    method: "PUT",
    presentation: "quiet",
    signInEnds: true,
    write: (bounds: WriteBounds) => {
      bounds.sent?.(review);
      return answer();
    },
  });
}

test("control: an approval that meets an ended sign-in ends there and is not sent again", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const writes = new Writes(signedIn(), tab.page(), memoryFiles());
    let sends = 0;
    try {
      const ending = approve(writes, () => {
        sends += 1;
        return sends === 1 ? Promise.reject(ended) : Promise.resolve({ state: "approved" });
      }).catch((error: unknown) => error);
      await tick(60_000);
      expect(await ending).toBeInstanceOf(SignInEndedError);
      expect(sends).toBe(1);
    } finally {
      tab.close();
    }
  });
});

test("an approval kept across a reload still ends at an ended sign-in and is not sent again by itself", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const before = new Writes(signedIn(), tab.page(), memoryFiles());
    let sends = 0;
    const send = spyOn(api, "send").mockImplementation((() => {
      sends += 1;
      return sends === 1 ? Promise.reject(ended) : Promise.resolve({ state: "approved" });
    }) as typeof api.send);
    try {
      void approve(before, () => Promise.withResolvers<never>().promise).catch(() => {});
      await settle();
      const key = before.rows()[0]?.key ?? "";
      expect(tab.kept(key)).toMatchObject({ presentation: "quiet", state: { status: "sending" } });

      const after = new Writes(signedIn(), tab.page(), memoryFiles());
      after.resume("alice");
      await tick(60_000);
      expect(sends).toBe(1);
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});
