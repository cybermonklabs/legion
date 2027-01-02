import { afterEach, expect, mock, spyOn, test } from "bun:test";
import { act, renderHook, waitFor } from "@testing-library/react";

import { onFakeClock, tick } from "../__tests__/fake-clock";
import { afterFrameAndTasks } from "../__tests__/frames";
import { ApiError, api } from "./client";
import { streamDraft, useModelDraft } from "./model-draft";
import { readContext } from "./read-purpose";

interface Draft {
  readonly body: string;
}

interface HeldRead {
  readonly path: string;
  readonly signal: AbortSignal;
  give(frame: string): void;
  close(): void;
}

const bytes = new TextEncoder();
const reads: HeldRead[] = [];
const readStream = spyOn(api, "readStream");

function holdReads(): void {
  readStream.mockImplementation(async (path, signal) => {
    let controller: ReadableStreamDefaultController<Uint8Array> | undefined;
    const body = new ReadableStream<Uint8Array>({
      start(given) {
        controller = given;
      },
    });
    reads.push({
      close: () => controller?.close(),
      give: (frame) => controller?.enqueue(bytes.encode(frame)),
      path,
      signal,
    });
    return new Response(body);
  });
}

function draftFrame(body: string): string {
  return `event: draft\ndata: ${JSON.stringify({ body })}\n\n`;
}

afterEach(() => {
  readStream.mockReset();
  reads.length = 0;
});

test("streamDraft hands on each draft, parsed, and resolves end at the end frame", async () => {
  holdReads();
  const drafts: Draft[] = [];
  const read = streamDraft<Draft>(
    "/api/v1/asks/a/rewrite/stream",
    (draft) => drafts.push(draft),
    new AbortController().signal
  );
  await waitFor(() => expect(reads).toHaveLength(1));
  reads[0]?.give(draftFrame("Ship"));
  reads[0]?.give(": a comment\n\nevent: other\ndata: {}\n\n");
  reads[0]?.give(draftFrame("Ship it?"));
  reads[0]?.give("event: end\ndata: {}\n\n");
  expect(await read).toBe("end");
  expect(drafts).toEqual([{ body: "Ship" }, { body: "Ship it?" }]);
});

test("useModelDraft shows each draft as it arrives, and none for no path", async () => {
  holdReads();
  const hook = renderHook(({ path }) => useModelDraft<Draft>(path), {
    initialProps: { path: null as string | null },
  });
  try {
    expect(hook.result.current).toBeUndefined();
    expect(reads).toHaveLength(0);
    hook.rerender({ path: "/api/v1/asks/a/rewrite/stream" });
    await waitFor(() => expect(reads).toHaveLength(1));
    expect(hook.result.current).toBeUndefined();
    act(() => reads[0]?.give(draftFrame("Ship")));
    await waitFor(() => expect(hook.result.current).toEqual({ body: "Ship" }));
    act(() => reads[0]?.give(draftFrame("Ship it?")));
    await waitFor(() => expect(hook.result.current).toEqual({ body: "Ship it?" }));
  } finally {
    hook.unmount();
  }
  expect(reads[0]?.signal.aborted).toBe(true);
});

test("a stream that goes before its end leaves no draft, so the page shows what the ask's read holds", async () => {
  holdReads();
  const hook = renderHook(() => useModelDraft<Draft>("/api/v1/asks/a/rewrite/stream"));
  try {
    await waitFor(() => expect(reads).toHaveLength(1));
    act(() => reads[0]?.give(draftFrame("Ship")));
    await waitFor(() => expect(hook.result.current).toEqual({ body: "Ship" }));
    act(() => reads[0]?.close());
    await waitFor(() => expect(hook.result.current).toBeUndefined());
  } finally {
    hook.unmount();
  }
});

test("a new path stops the old read and shows none of its draft", async () => {
  holdReads();
  const hook = renderHook(({ path }) => useModelDraft<Draft>(path), {
    initialProps: { path: "/api/v1/asks/a/rewrite/stream" },
  });
  try {
    await waitFor(() => expect(reads).toHaveLength(1));
    act(() => reads[0]?.give(draftFrame("Ship")));
    await waitFor(() => expect(hook.result.current).toEqual({ body: "Ship" }));
    hook.rerender({ path: "/api/v1/asks/b/rewrite/stream" });
    expect(hook.result.current).toBeUndefined();
    await waitFor(() => expect(reads).toHaveLength(2));
    expect(reads[0]?.signal.aborted).toBe(true);
    expect(reads[1]?.path).toBe("/api/v1/asks/b/rewrite/stream");
  } finally {
    hook.unmount();
  }
});

test("a null path drops the draft, so the same path read again starts with none", async () => {
  holdReads();
  const path = "/api/v1/asks/a/rewrite/stream";
  const hook = renderHook(({ path }) => useModelDraft<Draft>(path), {
    initialProps: { path: path as string | null },
  });
  try {
    await waitFor(() => expect(reads).toHaveLength(1));
    act(() => reads[0]?.give(draftFrame("Ship it?")));
    await waitFor(() => expect(hook.result.current).toEqual({ body: "Ship it?" }));
    hook.rerender({ path: null });
    expect(hook.result.current).toBeUndefined();
    hook.rerender({ path });
    expect(hook.result.current).toBeUndefined();
    await waitFor(() => expect(reads).toHaveLength(2));
    expect(hook.result.current).toBeUndefined();
    act(() => reads[1]?.give(draftFrame("Hold")));
    await waitFor(() => expect(hook.result.current).toEqual({ body: "Hold" }));
  } finally {
    hook.unmount();
  }
});

test("the end frame tells the caller the run ended and keeps the draft until the caller's read lands, and a drop or a stop does not tell it", async () => {
  holdReads();
  const ends: string[] = [];
  const read = Promise.withResolvers<void>();
  const hook = renderHook(
    ({ path }) =>
      useModelDraft<Draft>(path, async (last) => {
        if (!last) return;
        ends.push(path ?? "none");
        await read.promise;
      }),
    { initialProps: { path: "/api/v1/asks/a/rewrite/stream" as string | null } }
  );
  try {
    await waitFor(() => expect(reads).toHaveLength(1));
    act(() => reads[0]?.give(draftFrame("Ship")));
    await waitFor(() => expect(hook.result.current).toEqual({ body: "Ship" }));
    act(() => reads[0]?.give("event: end\ndata: {}\n\n"));
    await waitFor(() => expect(ends).toEqual(["/api/v1/asks/a/rewrite/stream"]));
    await afterFrameAndTasks();
    expect(hook.result.current).toEqual({ body: "Ship" });
    await act(async () => read.resolve());
    await waitFor(() => expect(hook.result.current).toBeUndefined());

    hook.rerender({ path: "/api/v1/asks/b/rewrite/stream" });
    await waitFor(() => expect(reads).toHaveLength(2));
    act(() => reads[1]?.give(draftFrame("Hold")));
    await waitFor(() => expect(hook.result.current).toEqual({ body: "Hold" }));
    act(() => reads[1]?.close());
    await waitFor(() => expect(hook.result.current).toBeUndefined());
    hook.rerender({ path: "/api/v1/asks/c/rewrite/stream" });
    await waitFor(() => expect(reads).toHaveLength(3));
    hook.rerender({ path: null });
    await waitFor(() => expect(reads[2]?.signal.aborted).toBe(true));
    expect(ends).toEqual(["/api/v1/asks/a/rewrite/stream"]);
  } finally {
    hook.unmount();
  }
});

test("the end frame tells the caller that the page gave last, also where the page gave it after the read began", async () => {
  holdReads();
  const ends: string[] = [];
  const path = "/api/v1/asks/a/rewrite/stream";
  const hook = renderHook(
    ({ caller }) =>
      useModelDraft<Draft>(path, async () => {
        ends.push(caller);
      }),
    { initialProps: { caller: "first" } }
  );
  try {
    await waitFor(() => expect(reads).toHaveLength(1));
    hook.rerender({ caller: "second" });
    act(() => reads[0]?.give("event: end\ndata: {}\n\n"));
    await waitFor(() => expect(ends).toEqual(["second"]));
    expect(reads).toHaveLength(1);
  } finally {
    hook.unmount();
  }
});

test("a second run of the same ask reads its own stream and never the first run's words", async () => {
  holdReads();
  const path = "/api/v2/asks/a/rewrite";
  const first = renderHook(({ run }) => useModelDraft<Draft>(path, undefined, run), {
    initialProps: { run: "2026-12-26T10:00:00Z" },
  });
  try {
    await waitFor(() => expect(reads).toHaveLength(1));
    act(() => reads[0]?.give(draftFrame("Ship the first run's words")));
    await waitFor(() =>
      expect(first.result.current).toEqual({ body: "Ship the first run's words" })
    );
    const second = renderHook(() => useModelDraft<Draft>(path, undefined, "2026-12-26T10:00:09Z"));
    try {
      expect(second.result.current).toBeUndefined();
      await waitFor(() => expect(reads).toHaveLength(2));
      act(() => reads[1]?.give(draftFrame("Ship the second run's words")));
      await waitFor(() =>
        expect(second.result.current).toEqual({ body: "Ship the second run's words" })
      );
      expect(first.result.current).toEqual({ body: "Ship the first run's words" });
    } finally {
      second.unmount();
    }
  } finally {
    first.unmount();
  }
});

test("the second run keeps its own reader while the first run's read is still out", async () => {
  holdReads();
  const path = "/api/v2/asks/a/rewrite";
  const landing = Promise.withResolvers<void>();
  const first = renderHook(() =>
    useModelDraft<Draft>(path, () => landing.promise, "2026-12-26T10:00:00Z")
  );
  try {
    await waitFor(() => expect(reads).toHaveLength(1));
    act(() => reads[0]?.give(draftFrame("The first run")));
    await waitFor(() => expect(first.result.current).toEqual({ body: "The first run" }));
    act(() => reads[0]?.give("event: end\ndata: {}\n\n"));
    const second = renderHook(() => useModelDraft<Draft>(path, undefined, "2026-12-26T10:00:09Z"));
    try {
      await waitFor(() => expect(reads).toHaveLength(2));
      act(() => reads[1]?.give(draftFrame("The second run")));
      await waitFor(() => expect(second.result.current).toEqual({ body: "The second run" }));
      landing.resolve();
      await waitFor(() => expect(first.result.current).toBeUndefined());
      expect(second.result.current).toEqual({ body: "The second run" });
    } finally {
      second.unmount();
    }
  } finally {
    first.unmount();
  }
});

const rewritesPath = "/api/v2/asks/a/rewrite";
const routeGone = new ApiError(410, { code: "GONE", error: "Reload the page." });

test("a stream that breaks while the run goes on is opened again and shows the run's draft until its end", async () => {
  holdReads();
  const told = mock(async () => undefined);
  await onFakeClock(async () => {
    const hook = renderHook(() => useModelDraft<Draft>(rewritesPath, told));
    try {
      await waitFor(() => expect(reads).toHaveLength(1));
      act(() => reads[0]?.give(draftFrame("Ship")));
      await waitFor(() => expect(hook.result.current).toEqual({ body: "Ship" }));
      act(() => reads[0]?.close());
      await waitFor(() => expect(told).toHaveBeenCalledTimes(1));
      expect(hook.result.current).toBeUndefined();
      expect(reads).toHaveLength(1);

      await tick(5_000);
      expect(reads.map((read) => read.path)).toEqual([rewritesPath, rewritesPath]);
      act(() => reads[1]?.give(draftFrame("Ship it?")));
      await waitFor(() => expect(hook.result.current).toEqual({ body: "Ship it?" }));
      act(() => reads[1]?.give("event: end\ndata: {}\n\n"));
      await waitFor(() => expect(told).toHaveBeenCalledTimes(2));
      await waitFor(() => expect(hook.result.current).toBeUndefined());

      await tick(60_000);
      expect(reads).toHaveLength(2);
      expect(told).toHaveBeenCalledTimes(2);
    } finally {
      hook.unmount();
    }
  });
});

test("a caller whose read after a break is slow holds back no later try of the stream", async () => {
  holdReads();
  const told = mock(() => new Promise<void>(() => undefined));
  await onFakeClock(async () => {
    const hook = renderHook(() => useModelDraft<Draft>(rewritesPath, told));
    try {
      await waitFor(() => expect(reads).toHaveLength(1));
      act(() => reads[0]?.close());
      await waitFor(() => expect(told).toHaveBeenCalledTimes(1));
      await tick(1_000);
      expect(reads).toHaveLength(2);
      act(() => reads[1]?.give(draftFrame("Ship it?")));
      await waitFor(() => expect(hook.result.current).toEqual({ body: "Ship it?" }));
    } finally {
      hook.unmount();
    }
  });
});

test("a draft brings the wait before the next try of the stream back to one second", async () => {
  holdReads();
  const told = mock(async () => undefined);
  await onFakeClock(async () => {
    const hook = renderHook(() => useModelDraft<Draft>(rewritesPath, told));
    try {
      await waitFor(() => expect(reads).toHaveLength(1));
      act(() => reads[0]?.close());
      await waitFor(() => expect(told).toHaveBeenCalledTimes(1));
      await tick(1_000);
      expect(reads).toHaveLength(2);
      act(() => reads[1]?.give(draftFrame("Ship")));
      await waitFor(() => expect(hook.result.current).toEqual({ body: "Ship" }));
      act(() => reads[1]?.close());
      await waitFor(() => expect(told).toHaveBeenCalledTimes(2));
      await tick(1_000);
      expect(reads).toHaveLength(3);
    } finally {
      hook.unmount();
    }
  });
});

test("a stream that breaks and then meets a route that is gone tells the caller at least every five seconds, until no reader is left", async () => {
  holdReads();
  const told = mock(async () => undefined);
  await onFakeClock(async () => {
    const hook = renderHook(({ path }) => useModelDraft<Draft>(path, told), {
      initialProps: { path: rewritesPath as string | null },
    });
    try {
      await waitFor(() => expect(reads).toHaveLength(1));
      readStream.mockRejectedValue(routeGone);
      act(() => reads[0]?.close());
      await waitFor(() => expect(told).toHaveBeenCalledTimes(1));
      for (let waited = 0; waited < 20_000; waited += 5_000) {
        const before = told.mock.calls.length;
        await tick(5_000);
        expect(told.mock.calls.length).toBeGreaterThan(before);
      }

      hook.rerender({ path: null });
      const [asked, tellings] = [readStream.mock.calls.length, told.mock.calls.length];
      await tick(60_000);
      expect(readStream).toHaveBeenCalledTimes(asked);
      expect(told).toHaveBeenCalledTimes(tellings);
    } finally {
      hook.unmount();
    }
  });
});

test("the first stream reads as the person's, and each later stream and each read by the caller as the background's", async () => {
  holdReads();
  const held = readStream.getMockImplementation();
  const streams: string[] = [];
  readStream.mockImplementation((...asked) => {
    streams.push(readContext(false).purpose);
    return held === undefined ? Promise.reject(routeGone) : held(...asked);
  });
  const callers: string[] = [];
  const told = async () => {
    callers.push(readContext(false).purpose);
  };
  await onFakeClock(async () => {
    const hook = renderHook(() => useModelDraft<Draft>(rewritesPath, told));
    try {
      await waitFor(() => expect(reads).toHaveLength(1));
      act(() => reads[0]?.close());
      await tick(5_000);
      expect(reads).toHaveLength(2);
      act(() => reads[1]?.close());
      await tick(5_000);
      expect(reads).toHaveLength(3);
      act(() => reads[2]?.give("event: end\ndata: {}\n\n"));
      await waitFor(() => expect(callers).toHaveLength(3));
      expect(streams).toEqual(["interactive", "background", "background"]);
      expect(callers).toEqual(["background", "background", "background"]);
    } finally {
      hook.unmount();
    }
  });
});

test("a stream that stays open and says nothing has the caller read on a clock of its own, and a draft starts that clock again", async () => {
  holdReads();
  const told = mock(async () => undefined);
  await onFakeClock(async () => {
    const hook = renderHook(() => useModelDraft<Draft>(rewritesPath, told));
    try {
      await waitFor(() => expect(reads).toHaveLength(1));
      act(() => reads[0]?.close());
      await tick(5_000);
      expect(reads).toHaveLength(2);
      const broken = told.mock.calls.length;
      await tick(8_000);
      act(() => reads[1]?.give(draftFrame("Ship")));
      await waitFor(() => expect(hook.result.current).toEqual({ body: "Ship" }));
      await tick(14_000);
      expect(told).toHaveBeenCalledTimes(broken);
      await tick(1_000);
      expect(told).toHaveBeenCalledTimes(broken + 1);
      await tick(15_000);
      expect(told).toHaveBeenCalledTimes(broken + 2);
      expect(reads).toHaveLength(2);
      expect(hook.result.current).toEqual({ body: "Ship" });
    } finally {
      hook.unmount();
    }
  });
});

for (const [streaming, drop] of [
  ["whose route is gone", true],
  ["that stays open", false],
] as const) {
  test(`a stream ${streaming} has its last try once the server counts any run as over`, async () => {
    holdReads();
    const told = mock(async (_last: boolean) => undefined);
    await onFakeClock(async () => {
      const hook = renderHook(() => useModelDraft<Draft>(rewritesPath, told));
      try {
        await waitFor(() => expect(reads).toHaveLength(1));
        readStream.mockRejectedValue(routeGone);
        act(() => (drop ? reads[0]?.close() : reads[0]?.give(draftFrame("Ship"))));
        await tick(319_000);
        expect(told).toHaveBeenLastCalledWith(false);
        await tick(1_000);
        expect(told).toHaveBeenLastCalledWith(true);
        expect(hook.result.current).toBeUndefined();

        const [asked, tellings] = [readStream.mock.calls.length, told.mock.calls.length];
        await tick(60_000);
        expect(readStream).toHaveBeenCalledTimes(asked);
        expect(told).toHaveBeenCalledTimes(tellings);
      } finally {
        hook.unmount();
      }
    });
  });
}

test("a reader that leaves while the caller's read after a break is out opens no stream again", async () => {
  holdReads();
  const landing = Promise.withResolvers<void>();
  const told = mock(() => landing.promise);
  await onFakeClock(async () => {
    const hook = renderHook(() => useModelDraft<Draft>(rewritesPath, told));
    await waitFor(() => expect(reads).toHaveLength(1));
    act(() => reads[0]?.close());
    await waitFor(() => expect(told).toHaveBeenCalledTimes(1));
    hook.unmount();
    landing.resolve();
    await tick(60_000);
    expect(reads).toHaveLength(1);
    expect(told).toHaveBeenCalledTimes(1);
  });
});
