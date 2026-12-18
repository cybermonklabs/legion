import { afterEach, expect, spyOn, test } from "bun:test";
import { act, renderHook, waitFor } from "@testing-library/react";

import { api } from "./client";
import { streamDraft, useModelDraft } from "./model-draft";

interface Draft {
  readonly body: string;
}

/** One stream read the page made: the body the test feeds, and the signal the read was given. */
interface HeldRead {
  readonly path: string;
  readonly signal: AbortSignal;
  give(frame: string): void;
  close(): void;
}

const bytes = new TextEncoder();
const reads: HeldRead[] = [];
const readStream = spyOn(api, "readStream");

/** Each stream read answers a body the test feeds frame by frame (`reads`). */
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

// Every run of one ask reads the same path, and the path is null between two runs: the next
// run's read starts with none of the run before's draft, which was its whole reply.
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

// A run whose process stopped sends no event, so the end frame is the caller's one word that the
// run ended: the caller reads how. The draft stays until that read has landed, the promise the
// caller answers settling, so the page goes from the last draft to what the read says; then it
// goes, so it does not outlive its run where the read still says it runs. A stream that goes, or
// one the hook stops, says nothing of the end.
test("the end frame tells the caller the run ended and keeps the draft until the caller's read lands, and a drop or a stop does not tell it", async () => {
  holdReads();
  const ends: string[] = [];
  const read = Promise.withResolvers<void>();
  const hook = renderHook(
    ({ path }) =>
      useModelDraft<Draft>(path, () => {
        ends.push(path ?? "none");
        return read.promise;
      }),
    { initialProps: { path: "/api/v1/asks/a/rewrite/stream" as string | null } }
  );
  try {
    await waitFor(() => expect(reads).toHaveLength(1));
    act(() => reads[0]?.give(draftFrame("Ship")));
    await waitFor(() => expect(hook.result.current).toEqual({ body: "Ship" }));
    act(() => reads[0]?.give("event: end\ndata: {}\n\n"));
    await waitFor(() => expect(ends).toEqual(["/api/v1/asks/a/rewrite/stream"]));
    // Nothing signals that the draft stays, so the test gives the hook's promise chain a turn, in
    // which a draft the end frame dropped would go, before it reads the draft.
    const turn = Promise.withResolvers<void>();
    setTimeout(turn.resolve, 0);
    await act(() => turn.promise);
    expect(hook.result.current).toEqual({ body: "Ship" });
    await act(async () => read.resolve());
    await waitFor(() => expect(hook.result.current).toBeUndefined());

    // A stream that goes before its end: its draft goes, and the caller hears nothing.
    hook.rerender({ path: "/api/v1/asks/b/rewrite/stream" });
    await waitFor(() => expect(reads).toHaveLength(2));
    act(() => reads[1]?.give(draftFrame("Hold")));
    await waitFor(() => expect(hook.result.current).toEqual({ body: "Hold" }));
    act(() => reads[1]?.close());
    await waitFor(() => expect(hook.result.current).toBeUndefined());
    // A read the hook stops, as its path goes: the caller hears nothing either.
    hook.rerender({ path: "/api/v1/asks/c/rewrite/stream" });
    await waitFor(() => expect(reads).toHaveLength(3));
    hook.rerender({ path: null });
    await waitFor(() => expect(reads[2]?.signal.aborted).toBe(true));
    expect(ends).toEqual(["/api/v1/asks/a/rewrite/stream"]);
  } finally {
    hook.unmount();
  }
});
