import { expect, jest, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { onFakeClock } from "../../__tests__/fake-clock";
import { answerSends } from "../../__tests__/send-answers";
import { ApiError, NetworkError, type WriteRequest } from "../../api/client";
import { useSendMarkOnce } from "./useSendMarkOnce";
import { writesOf } from "./write-store";

interface Props {
  readonly key: string | undefined;
  readonly shouldSend: boolean;
  readonly wake?: number;
}

const refused = new ApiError(400, { code: "MARK_INPUT", error: "refused" });

function renderMark(send: (value: string) => Promise<void>, initial: Props) {
  const sent: string[] = [];
  const keys: string[] = [];
  let succeeded = 0;
  const sends = answerSends();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const request = (value: string): WriteRequest =>
    sends.answer(
      { body: { value }, method: "PUT", path: "/api/v1/me/threads/t/read" },
      (bounds) => {
        sent.push(value);
        keys.push(bounds.key);
        return send(value);
      }
    );
  const hook = renderHook(
    (props: Props) =>
      useSendMarkOnce({
        mark: props.key === undefined ? undefined : { key: props.key, value: props.key },
        onSuccess: () => {
          succeeded += 1;
        },
        request,
        shouldSend: props.shouldSend,
        target: "read:test",
        wake: props.wake,
      }),
    {
      initialProps: initial,
      wrapper: ({ children }: { children: ReactNode }) =>
        createElement(QueryClientProvider, { client }, children),
    }
  );
  const unmount = () => {
    hook.unmount();
    sends.restore();
  };
  return { client, hook: { ...hook, unmount }, keys, sent, succeeded: () => succeeded };
}

async function settle(): Promise<void> {
  await act(async () => {
    for (let turn = 0; turn < 30; turn += 1) await Promise.resolve();
  });
}

async function tick(ms: number): Promise<void> {
  for (let left = ms; left > 0; left -= 500) {
    jest.advanceTimersByTime(Math.min(500, left));
    await settle();
  }
}

test("sends once per key, and only while it should", async () => {
  const { hook, sent, succeeded } = renderMark(async () => {}, { key: "a", shouldSend: false });
  try {
    expect(sent).toEqual([]);
    hook.rerender({ key: "a", shouldSend: true });
    await settle();
    expect(succeeded()).toBe(1);
    hook.rerender({ key: "a", shouldSend: true, wake: 1 });
    hook.rerender({ key: "a", shouldSend: false });
    hook.rerender({ key: "a", shouldSend: true });
    expect(sent).toEqual(["a"]);
    hook.rerender({ key: "b", shouldSend: true });
    await settle();
    expect(succeeded()).toBe(2);
    expect(sent).toEqual(["a", "b"]);
  } finally {
    hook.unmount();
  }
});

test("a mark whose attempts fail short of a verdict is tried again under its key", async () => {
  await onFakeClock(async () => {
    let calls = 0;
    const { client, hook, keys, sent, succeeded } = renderMark(
      async () => {
        calls += 1;
        if (calls < 3) throw new NetworkError("/api/v1/me/threads/t/read", new TypeError("x"));
      },
      { key: "a", shouldSend: true }
    );
    try {
      await settle();
      expect(
        writesOf(client)
          .rows()
          .map((write) => write.presentation)
      ).toEqual(["quiet"]);
      await tick(4_000);
      expect(succeeded()).toBe(1);
      expect(sent).toEqual(["a", "a", "a"]);
      expect(new Set(keys).size).toBe(1);
    } finally {
      hook.unmount();
    }
  });
});

test("a refused mark of the latest key is sent again at the next wake", async () => {
  let fail = true;
  const { client, hook, sent } = renderMark(
    async () => {
      if (fail) throw refused;
    },
    { key: "a", shouldSend: true, wake: 1 }
  );
  try {
    await settle();
    expect(sent).toEqual(["a"]);
    expect(writesOf(client).rows()).toEqual([]);
    fail = false;
    hook.rerender({ key: "a", shouldSend: true, wake: 2 });
    await settle();
    expect(sent).toEqual(["a", "a"]);
  } finally {
    hook.unmount();
  }
});

test("a refused mark is not sent again by a render that changes none of its inputs", async () => {
  const { hook, sent } = renderMark(
    async () => {
      throw refused;
    },
    { key: "a", shouldSend: true, wake: 1 }
  );
  try {
    await settle();
    expect(sent).toEqual(["a"]);
    hook.rerender({ key: "a", shouldSend: true, wake: 1 });
    await settle();
    expect(sent).toEqual(["a"]);
  } finally {
    hook.unmount();
  }
});

test("a superseded mark goes first, and its refusal sends nothing again", async () => {
  const first = Promise.withResolvers<void>();
  const { hook, sent } = renderMark(
    (value) => (value === "a" ? first.promise : Promise.resolve()),
    { key: "a", shouldSend: true, wake: 1 }
  );
  try {
    await settle();
    hook.rerender({ key: "b", shouldSend: true, wake: 1 });
    await settle();
    expect(sent).toEqual(["a"]);
    first.reject(refused);
    await settle();
    expect(sent).toEqual(["a", "b"]);
    hook.rerender({ key: "b", shouldSend: true, wake: 2 });
    hook.rerender({ key: "c", shouldSend: true, wake: 2 });
    await settle();
    expect(sent).toEqual(["a", "b", "c"]);
  } finally {
    hook.unmount();
  }
});
