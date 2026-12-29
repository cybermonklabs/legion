import { afterEach, expect, spyOn, test } from "bun:test";
import type { AgentStreamFrame } from "@legion/contracts";
import { act, cleanup, renderHook, waitFor } from "@testing-library/react";

import { api } from "../../api/client";
import { useSubagentTranscript } from "./useSubagentTranscript";

const SESSION = "01a0e090-4848-7473-acc5-fc96e6a646d3";
const CURSOR = "child.AAAAAAAAAAAAAAAAAAAAAA";
const EARLIER = `${CURSOR}.older`;

interface PageAnswer {
  readonly earlier?: string;
  readonly frames: AgentStreamFrame[];
  readonly kind: "history";
  readonly session_id: string;
  readonly v: number;
}

const spies: { mockRestore: () => void }[] = [];

afterEach(() => {
  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();
});

function turn(index: number): AgentStreamFrame {
  return {
    kind: "message",
    message: {
      at: index + 1,
      id: `m${index}`,
      parts: [{ text: `Turn ${index}`, type: "text" }],
      role: "assistant",
      streaming: false,
    },
    seq: 1,
    v: 1,
  };
}

function turns(from: number, to: number): AgentStreamFrame[] {
  return Array.from({ length: to - from }, (_, index) => turn(from + index));
}

function withUnknownPart(index: number): AgentStreamFrame {
  const frame = turn(index);
  if (frame.kind !== "message") throw new Error("the turn is not a message");
  const parts: unknown[] = [...frame.message.parts, { type: "image", url: "x" }];
  return { ...frame, message: { ...frame.message, parts } } as AgentStreamFrame;
}

function page(frames: AgentStreamFrame[], earlier?: string): PageAnswer {
  return {
    frames,
    kind: "history",
    session_id: SESSION,
    v: 1,
    ...(earlier === undefined ? {} : { earlier }),
  };
}

function answer(read: (before: string) => PageAnswer | Promise<PageAnswer>) {
  const history = spyOn(api, "getAgentStreamHistory").mockImplementation(async (_session, before) =>
    read(before)
  );
  spies.push(history);
  return Object.assign(() => history.mock.calls.map((call) => call[1]), {
    forget: () => history.mockClear(),
  });
}

function shown(view: { current: ReturnType<typeof useSubagentTranscript> }): string[] {
  return view.current.conversation.messages.map(({ id }) => id);
}

function watch(entry = "0", front = true) {
  return renderHook(({ entry, front }) => useSubagentTranscript(SESSION, CURSOR, entry, front), {
    initialProps: { entry, front },
  });
}

async function drain(): Promise<void> {
  await act(async () => {});
  await act(async () => {});
}

test("one read runs at a time: changes while it runs ask for one more read after it, and a view out of front reads nothing", async () => {
  const waiting: ((page: PageAnswer) => void)[] = [];
  const reads = answer(() => {
    const { promise, resolve } = Promise.withResolvers<PageAnswer>();
    waiting.push(resolve);
    return promise;
  });
  const { rerender, result } = watch();
  await waitFor(() => expect(reads()).toHaveLength(1));

  for (const entry of ["1", "2", "3"]) {
    rerender({ entry, front: true });
    await drain();
  }
  expect(reads()).toHaveLength(1);
  await act(async () => waiting[0]?.(page(turns(0, 2))));
  await waitFor(() => expect(reads()).toHaveLength(2));
  await act(async () => waiting[1]?.(page(turns(0, 3))));
  await drain();
  expect(reads()).toHaveLength(2);
  expect(shown(result)).toEqual(["m0", "m1", "m2"]);

  rerender({ entry: "4", front: false });
  await drain();
  expect(reads()).toHaveLength(2);
  rerender({ entry: "4", front: true });
  await waitFor(() => expect(reads()).toHaveLength(3));
});

test("a page asked with Load earlier turns shows, though a read of the newest page answered while it ran", async () => {
  const older = Promise.withResolvers<PageAnswer>();
  answer((before) => (before === EARLIER ? older.promise : page(turns(10, 20), EARLIER)));
  const { rerender, result } = watch();
  await waitFor(() => expect(shown(result)).toHaveLength(10));
  const { earlierTurns } = result.current;
  if (earlierTurns?.kind !== "page") throw new Error("no earlier page is offered");
  act(() => void earlierTurns.load(() => {}));
  rerender({ entry: "1", front: true });
  await drain();
  await act(async () => older.resolve(page(turns(0, 10))));
  expect(shown(result)).toHaveLength(20);
});

test("a newest page that slides past the rows held keeps each of those rows once and lets the pages it read go", async () => {
  const pages: WeakRef<object>[] = [];
  let from = 0;
  const reads = answer(() => {
    const frames = turns(from, from + 50);
    pages.push(new WeakRef(frames), new WeakRef(frames.at(-1) ?? {}));
    return page(frames, EARLIER);
  });
  const { rerender, result } = watch();
  await waitFor(() => expect(shown(result)).toHaveLength(50));
  for (let read = 1; read <= 30; read += 1) {
    from = read;
    rerender({ entry: String(read), front: true });
    await waitFor(() => expect(shown(result)).toHaveLength(50 + read));
  }
  expect(shown(result)).toEqual(
    turns(0, 80).map((frame) => (frame.kind === "message" ? frame.message.id : ""))
  );
  expect(result.current.replaced).toBe(0);
  reads.forget();
  Bun.gc(true);
  const { promise: settled, resolve: settle } = Promise.withResolvers<void>();
  setTimeout(settle, 20);
  await settled;
  Bun.gc(true);
  expect(pages.filter((held) => held.deref() !== undefined).length).toBeLessThan(6);
});

test("a newest page that holds every row of the one before keeps the earlier turns loaded, and one with no row in common replaces all that was held", async () => {
  let newest = page(turns(10, 20), EARLIER);
  answer((before) => (before === EARLIER ? page(turns(0, 10)) : newest));
  const { rerender, result } = watch();
  await waitFor(() => expect(shown(result)).toHaveLength(10));
  const { earlierTurns } = result.current;
  if (earlierTurns?.kind !== "page") throw new Error("no earlier page is offered");
  await act(async () => earlierTurns.load(() => {}));
  expect(shown(result)).toHaveLength(20);

  newest = page(turns(10, 25), EARLIER);
  rerender({ entry: "1", front: true });
  await waitFor(() => expect(shown(result)).toHaveLength(25));
  expect(result.current.earlierTurns).toBeUndefined();

  newest = page(turns(40, 45), "child.AAAAAAAAAAAAAAAAAAAAAA.later");
  rerender({ entry: "2", front: true });
  await waitFor(() => expect(shown(result)).toEqual(["m40", "m41", "m42", "m43", "m44"]));
  expect(result.current.replaced).toBe(1);
  expect(result.current.earlierTurns?.kind).toBe("page");
});

test("a turn with one part this build cannot draw stays on an earlier page and once the newest page has moved past it", async () => {
  let newest = page([withUnknownPart(5), turn(6)], EARLIER);
  answer((before) => (before === CURSOR ? newest : page([turn(3), withUnknownPart(4)])));
  const view = watch();
  await waitFor(() => expect(view.result.current.read).toBe("read"));
  await act(async () => {
    const earlier = view.result.current.earlierTurns;
    if (earlier?.kind === "page") await earlier.load(() => {});
  });
  expect(shown(view.result)).toEqual(["m3", "m4", "m5", "m6"]);
  newest = page([turn(6), turn(7)], EARLIER);
  view.rerender({ entry: "1", front: true });
  await waitFor(() => expect(shown(view.result)).toEqual(["m3", "m4", "m5", "m6", "m7"]));
});
