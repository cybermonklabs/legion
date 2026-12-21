import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { onFakeClock, onRealTurns, settle, tick } from "../../__tests__/fake-clock";
import { whoAmIQuery } from "../../api/queries";
import type { GoingRun } from "./going-run";
import {
  continueRun,
  goingState,
  newestRun,
  offersContinue,
  openConversation,
  openRun,
  resetGoingStore,
  shownState,
  startRun,
  stopRun,
  useGoing,
} from "./going-store";
import { useAsk } from "./useAsk";

const RUNS = "/api/v2/going-runs";
const CREATED = "2026-12-20T00:00:00Z";
const CONTEXT = { issue: "CORE-1", path: "/issues/CORE-1" };

function record(id: string, words: string, fields: Partial<GoingRun> = {}): GoingRun {
  return {
    context: { ...CONTEXT, block: "", project: "" },
    continues: null,
    conversation: "first",
    created_at: CREATED,
    finished_at: null,
    first_step_at: null,
    first_text_at: null,
    id,
    issues: [],
    level: "standard",
    line: null,
    mode: "ask",
    state: "queued",
    stop_reason: null,
    used: { calls: 0, tokens: 0, working_ms: 0 },
    words,
    ...fields,
  };
}

function frame(id: number, name: string, data: object): string {
  return `id: ${id}\nevent: ${name}\ndata: ${JSON.stringify(data)}\n\n`;
}

function stream(body: string): Response {
  return new Response(body, { headers: { "Content-Type": "text/event-stream" } });
}

const reply = (id: number, text: string) => frame(id, "reply", { labels: [], text, tools: [] });
const done = (id: number) => frame(id, "end", { offers: [], state: "done" });

function serve(answer: (path: string, init?: RequestInit) => Response | Promise<Response>) {
  return spyOn(globalThis, "fetch").mockImplementation((async (
    input: RequestInfo | URL,
    init?: RequestInit
  ) => answer(String(input), init)) as typeof fetch);
}

afterEach(resetGoingStore);

// The transport must resume after the last complete event, not a partially received event.
// The server supplies the tail only to the correct cursor, so restarting at zero or advancing
// to the truncated event cannot make this case pass.
test("TestRunEventsReadOnFromTheLastEventIdAfterADrop", async () => {
  const release = Promise.withResolvers<Response>();
  const cursors: (string | null)[] = [];
  const fetch = serve((path, init) => {
    if (path === RUNS && init?.method === "POST") {
      return Response.json(record("first", "Watch the moons"), { status: 201 });
    }
    if (path !== `${RUNS}/first/events`) throw new Error(`Unexpected request ${path}`);
    const cursor = new Headers(init?.headers).get("Last-Event-ID");
    cursors.push(cursor);
    if (cursors.length === 1) {
      return stream(
        frame(1, "tool", { kind: "read", label: "Read CORE-1", step: 1, tool: "read" }) +
          'id: 2\nevent: reply\ndata: {"text":"truncated'
      );
    }
    return cursor === "1" ? release.promise : new Response(null, { status: 409 });
  });
  try {
    expect(await startRun("Watch the moons", CONTEXT, "alice")).toBe(true);
    await waitFor(() => expect(cursors).toEqual(["0", "1"]), { timeout: 5000 });
    const opening = newestRun();
    expect(opening).toBeDefined();
    if (opening === undefined) throw new Error("No panel run");
    expect(shownState(opening)).toBe("working");
    expect(opening.reconnecting).toBe(true);
    expect(opening.frames.replies).toEqual([]);
    release.resolve(stream(reply(2, "There are two moons.") + done(3)));
    await waitFor(() => expect(newestRun()?.frames.state).toBe("done"));
    expect(newestRun()?.frames.steps.map((step) => step.label)).toEqual(["Read CORE-1"]);
    expect(newestRun()?.frames.replies).toEqual(["There are two moons."]);
    expect(newestRun()?.reconnecting).toBe(false);
    expect(cursors).toEqual(["0", "1"]);
  } finally {
    release.resolve(stream(""));
    resetGoingStore();
    fetch.mockRestore();
  }
});

test("a closed stream without an end never presents a partial reply as final", () =>
  onFakeClock(async () => {
    const fetch = serve((path, init) => {
      if (path !== `${RUNS}/first/events`) throw new Error(`Unexpected request ${path}`);
      return new Headers(init?.headers).get("Last-Event-ID") === "0"
        ? stream(reply(1, "An unfinished reply"))
        : stream("");
    });
    try {
      openConversation([record("first", "Watch the moons")]);
      await onRealTurns(() => newestRun()?.reconnecting === true, "drop after the partial reply");
      await tick(5_000);
      expect(newestRun()?.unreadable).toBeUndefined();
      await tick(120_000);
      const run = newestRun();
      expect(run?.unreadable).toBeDefined();
      expect(run?.frames.replies).toEqual(["An unfinished reply"]);
      expect(run?.frames.state).not.toBe("done");
      expect(run?.frames.end).toBeUndefined();
      expect(run?.reconnecting).toBe(false);
    } finally {
      resetGoingStore();
      fetch.mockRestore();
    }
  }));

test("a 503 and a failed connection reopen from the same Last-Event-ID", () =>
  onFakeClock(async () => {
    const cursors: (string | null)[] = [];
    const fetch = serve((path, init) => {
      if (path !== `${RUNS}/first/events`) throw new Error(`Unexpected request ${path}`);
      const cursor = new Headers(init?.headers).get("Last-Event-ID");
      cursors.push(cursor);
      switch (cursors.length) {
        case 1:
          return stream(reply(1, "A saved reply"));
        case 2:
          return new Response(null, { status: 503 });
        case 3:
          throw new TypeError("connection lost");
        default:
          return cursor === "1" ? stream(done(2)) : new Response(null, { status: 409 });
      }
    });
    try {
      openConversation([record("first", "Watch the moons")]);
      await onRealTurns(() => newestRun()?.reconnecting === true, "first dropped stream");
      await tick(600);
      await settle();
      expect(cursors).toEqual(["0", "1"]);
      expect(newestRun()?.unreadable).toBeUndefined();
      await tick(1_510);
      expect(cursors).toEqual(["0", "1", "1", "1"]);
      expect(newestRun()?.frames.state).toBe("done");
      expect(newestRun()?.frames.replies).toEqual(["A saved reply"]);
    } finally {
      resetGoingStore();
      fetch.mockRestore();
    }
  }));

test("idle keepalive closes do not exhaust retries or mark the run as reconnecting", () =>
  onFakeClock(async () => {
    const cursors: (string | null)[] = [];
    const fetch = serve((path, init) => {
      if (path !== `${RUNS}/first/events`) throw new Error(`Unexpected request ${path}`);
      const cursor = new Headers(init?.headers).get("Last-Event-ID");
      cursors.push(cursor);
      const idle = "event: keepalive\ndata: {}\n\n";
      if (cursors.length === 1) return stream(reply(1, "A saved reply") + idle);
      if (cursor !== "1") return new Response(null, { status: 409 });
      return stream(cursors.length <= 4 ? idle : done(2));
    });
    try {
      openConversation([record("first", "Watch the moons")]);
      await onRealTurns(() => newestRun()?.frames.replies.length === 1, "first saved reply");
      await settle();
      expect(newestRun()?.reconnecting).toBe(false);
      for (let opened = 2; opened <= 5; opened += 1) {
        await tick(500);
        await settle();
        expect(cursors).toHaveLength(opened);
        expect(newestRun()?.unreadable).toBeUndefined();
        expect(newestRun()?.reconnecting).toBe(false);
      }
      expect(cursors).toEqual(["0", "1", "1", "1", "1"]);
      expect(newestRun()?.frames.state).toBe("done");
    } finally {
      resetGoingStore();
      fetch.mockRestore();
    }
  }));

test("an absent run is refused once, not retried like a dropped connection", async () => {
  const fetch = serve(() => new Response(null, { status: 404 }));
  try {
    openConversation([record("first", "Watch the moons")]);
    await onRealTurns(() => newestRun()?.unreadable !== undefined, "the run's 404 refusal");
    expect(fetch).toHaveBeenCalledTimes(1);
    expect(newestRun()?.reconnecting).toBe(false);
  } finally {
    resetGoingStore();
    fetch.mockRestore();
  }
});

test("opening saved turns waits for a reader slot rather than exceeding twenty", async () => {
  const reads: ((response: Response) => void)[] = [];
  const fetch = serve(() => {
    const held = Promise.withResolvers<Response>();
    reads.push(held.resolve);
    return held.promise;
  });
  const records = Array.from({ length: 21 }, (_, i) =>
    record(`r-${i}`, `Question ${i}`, { state: "done" })
  );
  try {
    openConversation(records);
    await onRealTurns(() => reads.length >= 20, "twenty saved turn readers");
    expect(reads).toHaveLength(20);
    reads[0]?.(stream(done(1)));
    await onRealTurns(() => reads.length === 21, "the delayed reader after a slot opens");
    for (const read of reads) read(stream(done(1)));
    await onRealTurns(
      () => records.every((run) => goingState().runs.get(run.id)?.frames.state === "done"),
      "all saved turns finished reading"
    );
  } finally {
    resetGoingStore();
    for (const read of reads) read(stream(""));
    fetch.mockRestore();
  }
});

test("a stopped turn whose model sent no answer offers Continue", async () => {
  const fetch = serve(() =>
    stream(frame(1, "end", { offers: [], reason: "MODEL_EMPTY_REPLY", state: "stopped" }))
  );
  try {
    openConversation([
      record("first", "Watch the moons", { state: "stopped", stop_reason: "MODEL_EMPTY_REPLY" }),
    ]);
    await onRealTurns(() => newestRun()?.frames.end !== undefined, "recorded stopped turn");
    const run = newestRun();
    if (run === undefined) throw new Error("No panel run");
    expect(offersContinue(run)).toBe(true);
  } finally {
    resetGoingStore();
    fetch.mockRestore();
  }
});

test("Continue creates a separate saved turn without reopening or appending to its predecessor", async () => {
  const posts: unknown[] = [];
  const reads: string[] = [];
  const fetch = serve((path, init) => {
    if (path === RUNS && init?.method === "POST") {
      if (typeof init.body !== "string") throw new Error("Expected a JSON request");
      const body: unknown = JSON.parse(init.body);
      posts.push(body);
      return Response.json(record("next", "Continue", { continues: "first", level: "deep" }), {
        status: 201,
      });
    }
    reads.push(path);
    if (path === `${RUNS}/first/events`) {
      return stream(
        reply(1, "There are two moons.") +
          frame(2, "end", { offers: ["continue"], reason: "TIME_BUDGET: paused", state: "stopped" })
      );
    }
    if (path === `${RUNS}/next/events`) return stream(reply(1, "One is Phobos.") + done(2));
    throw new Error(`Unexpected request ${path}`);
  });
  try {
    openConversation([record("first", "Watch the moons", { state: "stopped" })]);
    await waitFor(() => expect(newestRun()?.frames.state).toBe("stopped_bound"));
    expect(await continueRun("first", CONTEXT, "alice", "deep")).toBe(true);
    await waitFor(() => expect(newestRun()?.frames.state).toBe("done"));
    expect(posts).toEqual([
      { context: CONTEXT, continues: "first", level: "deep", words: "Continue" },
    ]);
    expect(goingState().conversation).toEqual(["first", "next"]);
    expect(goingState().runs.get("first")?.frames.replies).toEqual(["There are two moons."]);
    expect(goingState().runs.get("first")?.frames.state).toBe("stopped_bound");
    expect(newestRun()?.frames.replies).toEqual(["One is Phobos."]);
    expect(reads).toEqual([`${RUNS}/first/events`, `${RUNS}/next/events`]);
    expect(await continueRun("first", CONTEXT, "alice")).toBe(false);
    expect(posts).toHaveLength(1);
  } finally {
    resetGoingStore();
    fetch.mockRestore();
  }
});

test("Stop writes the stopped state to the run, not to its event stream", async () => {
  const stopped = Promise.withResolvers<Response>();
  const writes: unknown[] = [];
  const fetch = serve((path, init) => {
    if (path === `${RUNS}/first/events`) return stopped.promise;
    if (path === `${RUNS}/first/state` && init?.method === "PUT" && typeof init.body === "string") {
      writes.push(JSON.parse(init.body));
      stopped.resolve(
        stream(
          frame(1, "end", {
            offers: [],
            reason: "STOPPED: its person stopped it",
            state: "stopped",
          })
        )
      );
      return Response.json(record("first", "Watch the moons", { state: "stopped" }));
    }
    throw new Error(`Unexpected request ${path}`);
  });
  try {
    openConversation([record("first", "Watch the moons")]);
    stopRun("first", "alice");
    await waitFor(() => expect(newestRun()?.frames.state).toBe("stopped_person"));
    expect(writes).toEqual([{ state: "stopped" }]);
  } finally {
    stopped.resolve(stream(""));
    resetGoingStore();
    fetch.mockRestore();
  }
});

test("a late follow-up does not join the conversation opened while its start was pending", async () => {
  const held = Promise.withResolvers<Response>();
  const fetch = serve((path, init) => {
    if (path === RUNS && init?.method === "POST") return held.promise;
    if (path === `${RUNS}/first/events`) return stream(reply(1, "First answer") + done(2));
    if (path === `${RUNS}/other/events`) return stream(reply(1, "Other answer") + done(2));
    if (path === `${RUNS}/next/events`) return stream(reply(1, "Follow-up answer") + done(2));
    throw new Error(`Unexpected request ${path}`);
  });
  try {
    openConversation([record("first", "First question", { state: "done" })]);
    await waitFor(() => expect(newestRun()?.frames.state).toBe("done"));
    const starting = startRun("Follow-up question", CONTEXT, "alice");
    openConversation([record("other", "Other question", { conversation: "other", state: "done" })]);
    held.resolve(Response.json(record("next", "Follow-up question", { continues: "first" })));
    expect(await starting).toBe(true);
    await waitFor(() =>
      expect(goingState().runs.get("next")?.frames.replies).toEqual(["Follow-up answer"])
    );
    expect(goingState().conversation).toEqual(["other"]);
    await waitFor(() => expect(newestRun()?.frames.replies).toEqual(["Other answer"]));
    openRun("next");
    expect(goingState().conversation).toEqual(["first", "next"]);
    expect(goingState().runs.get("first")?.frames.replies).toEqual(["First answer"]);
  } finally {
    held.resolve(new Response(null, { status: 409 }));
    resetGoingStore();
    fetch.mockRestore();
  }
});

test("Open in panel sends the words once and moves the pending conversation to the side", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const start = Promise.withResolvers<Response>();
  const posts: unknown[] = [];
  const fetch = serve((path, init) => {
    if (path === RUNS && init?.method === "POST" && typeof init.body === "string") {
      posts.push(JSON.parse(init.body));
      return start.promise;
    }
    if (path === `${RUNS}/first/events`) return stream(reply(1, "There are two moons.") + done(2));
    throw new Error(`Unexpected request ${path}`);
  });
  const hook = renderHook(() => ({ ask: useAsk(CONTEXT), panel: useGoing() }), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children),
  });
  try {
    act(() => {
      expect(hook.result.current.ask.openInPanel("  Watch the moons  ")).toBe(true);
      expect(hook.result.current.ask.openInPanel("  Watch the moons  ")).toBe(false);
    });
    expect(hook.result.current.panel.place).toBe("side");
    expect(hook.result.current.panel.starting?.words).toBe("Watch the moons");
    await act(async () => start.resolve(Response.json(record("first", "Watch the moons"))));
    await waitFor(() => expect(newestRun()?.frames.state).toBe("done"));
    expect(hook.result.current.panel.conversation).toEqual(["first"]);
    expect(posts).toEqual([
      { context: CONTEXT, level: "standard", line: "ask", words: "Watch the moons" },
    ]);
  } finally {
    hook.unmount();
    start.resolve(new Response(null, { status: 409 }));
    resetGoingStore();
    client.clear();
    fetch.mockRestore();
  }
});
