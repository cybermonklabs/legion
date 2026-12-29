import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import type { QueryClient } from "@tanstack/react-query";
import { act, screen } from "@testing-library/react";

import { onRealTurns, realClock, tick } from "./__tests__/fake-clock";
import { issue } from "./__tests__/issue-picks";
import { keptWrites } from "./__tests__/kept-sends-harness";
import { TEST_ORIGIN } from "./__tests__/register-dom";
import { resetRouteAnswers } from "./__tests__/send-answers";
import { ApiError, api, issuePatchRequest, priorityPatchRequest } from "./api/client";
import type { Priority } from "./api/types";
import { renderApp } from "./app-sign-out-fixture";
import { priorityTextWrite } from "./features/priorities/priority-writes";
import { warmMarkdownRenderer } from "./features/refs/markdown-engine";
import { SignInChannel } from "./features/shell/sign-in-channel";
import {
  FIRST_BACKOFF_MS,
  KEYED_SEND_ATTEMPT_MS,
  SEND_DEADLINE_MS,
  SendStoppedError,
} from "./features/writes/keyed-write";
import { plainWrite, type Writes, writesOf } from "./features/writes/write-store";
import "./features/margin/Margin";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const aliceLink = { name: /^alice$/u };

interface WireRequest {
  readonly origin: string;
  readonly path: string;
  readonly method: string;
  readonly login: string | null;
  readonly body: unknown;
}

const identityRead = {
  origin: TEST_ORIGIN,
  path: "/auth/whoami",
  method: "GET",
  login: null,
  body: null,
} satisfies WireRequest;
const issuePatch = {
  origin: TEST_ORIGIN,
  path: "/api/v1/issues/CORE-1",
  method: "PATCH",
  login: "alice",
  body: { status: "done" },
} satisfies WireRequest;
const priorityArrayPatch = {
  origin: TEST_ORIGIN,
  path: "/api/v1/priorities/p1",
  method: "PATCH",
  login: "alice",
  body: { expected: { title: ["Old", "Mine"] }, title: "Mine, more" },
} satisfies WireRequest;
const priorityScalarPatch = {
  origin: TEST_ORIGIN,
  path: "/api/v1/priorities/p1",
  method: "PATCH",
  login: "alice",
  body: { expected: { title: "Old" }, title: "Mine, more" },
} satisfies WireRequest;
const unsubscribe = {
  origin: TEST_ORIGIN,
  path: "/api/v1/issues/CORE-1/subscribers/session-1",
  method: "DELETE",
  login: "alice",
  body: null,
} satisfies WireRequest;

const priorityAnswer: Priority = {
  id: "p1",
  title: "Mine, more",
  description: "",
  owner: "",
  rank: "n",
  state: "live",
  made_at: "2026-11-10T09:00:00Z",
  made_by: { kind: "user", id: "alice" },
};
const invalidJson = { code: "INVALID_JSON", error: "Only scalar preconditions are supported." };

function noIdentity(): Response {
  return Response.json({ code: "NO_IDENTITY", error: "No signed-in identity." }, { status: 401 });
}

async function press(run: () => Promise<unknown>): Promise<readonly unknown[]> {
  const outcomes: unknown[] = [];
  await act(async () => {
    void run().then(
      (answer) => outcomes.push(answer),
      (error: unknown) => outcomes.push(error)
    );
  });
  return outcomes;
}

function pressIssue(writes: Writes, status: "done" | "in_progress" = "done") {
  return press(() =>
    writes.run({
      detail: null,
      kind: plainWrite,
      label: status === "done" ? "Close CORE-1" : "Start CORE-1",
      presentation: "indicator",
      request: issuePatchRequest("CORE-1", { status }),
      target: "issue:CORE-1",
    })
  );
}

function pressPriority(writes: Writes) {
  return press(() =>
    writes.run({
      detail: { id: "p1", attribute: "title", text: "Mine, more", expected: "Old", also: ["Mine"] },
      kind: priorityTextWrite,
      label: "Edit priority p1",
      presentation: "indicator",
      request: priorityPatchRequest("p1", {
        expected: { title: ["Old", "Mine"] },
        title: "Mine, more",
      }),
      target: "priority:p1",
    })
  );
}

function pressUnsubscribe(writes: Writes) {
  return press(() =>
    writes.run({
      detail: null,
      inline: true,
      kind: plainWrite,
      label: "Unsubscribe session",
      method: "DELETE",
      presentation: "indicator",
      write: (bounds) => api.unsubscribeIssueSession("CORE-1", "session-1", bounds),
    })
  );
}

function rows(writes: Writes) {
  return writes.rows().map((row) => ({
    label: row.label,
    status: row.status,
    sent: row.sent,
    ...(row.status === "refused" && row.refusal instanceof ApiError
      ? { code: row.refusal.code }
      : {}),
  }));
}

const stopException = "Stop: no further sends for that write";

function recordParity(
  name: string,
  wire: OrdinaryWire,
  writes: Writes,
  exception?: typeof stopException
): void {
  if (process.env.DISPATCH_ORDINARY_PARITY_TRACE !== "1") return;
  // A managed hold can make its own identity read; count only ordinary writes as attempts.
  const requests = wire.requests.filter(({ method }) => method !== "GET");
  console.log(
    `PARITY ${JSON.stringify({
      name,
      exception,
      requests,
      attempts: requests.length,
      rows: rows(writes),
      aliceVisible: screen.queryByRole("link", aliceLink) !== null,
    })}`
  );
}

function noticeTab(id: string, channelName: string) {
  const channel = new BroadcastChannel(channelName);
  let sequence = 0;
  let answer: string | undefined;
  channel.addEventListener("message", (event: MessageEvent<{ answer?: string } | null>) => {
    const heard = event.data?.answer;
    if (heard !== undefined) answer = heard;
  });
  const tell = async (notice: object) => {
    const barrier = `${id}-${++sequence}`;
    channel.postMessage({ ...notice, tab: id });
    // The app answers on this same channel only after handling the preceding notice.
    channel.postMessage({ ask: barrier, unsentOf: "alice" });
    await onRealTurns(() => answer === barrier, `the app to acknowledge ${JSON.stringify(notice)}`);
  };
  return { tell, close: () => channel.close() };
}

type WriteReply = (signal: AbortSignal | null | undefined) => Response | Promise<Response>;

interface OrdinaryWire {
  readonly requests: readonly WireRequest[];
  readonly signedOut: () => void;
  readonly parkRead: (answer: Promise<Response>) => void;
  readonly answerWrites: (...answers: WriteReply[]) => void;
  readonly restore: () => void;
}

function observeWire(): OrdinaryWire {
  const fetchThrough = globalThis.fetch;
  const requests: WireRequest[] = [];
  let signedIn = true;
  let nextRead: Promise<Response> | undefined;
  let nextWrite = 0;
  let writeAnswers: readonly WriteReply[] = [];
  const intercept = async (input: RequestInfo | URL, init?: RequestInit) => {
    const request = input instanceof Request ? input : undefined;
    const url = new URL(request?.url ?? String(input), document.baseURI);
    const method = init?.method ?? request?.method ?? "GET";
    const isIdentity = method === "GET" && url.pathname === "/auth/whoami";
    if (!isIdentity && (method === "GET" || method === "HEAD")) return fetchThrough(input, init);
    const body = init?.body ?? (request?.body == null ? undefined : await request.clone().text());
    requests.push({
      origin: url.origin,
      path: url.pathname + url.search,
      method,
      login: new Headers(init?.headers ?? request?.headers).get("Dispatch-Login"),
      body: body === undefined || body === null ? null : JSON.parse(String(body)),
    });
    if (isIdentity) {
      const parked = nextRead;
      nextRead = undefined;
      return (
        parked ??
        (signedIn ? Response.json({ event_head: "0", kind: "user", login: "alice" }) : noIdentity())
      );
    }
    const respond = writeAnswers[nextWrite++];
    return (
      respond?.(init?.signal ?? request?.signal) ??
      Response.json(
        { code: "UNEXPECTED_WRITE", error: `No response for ${method} ${url.pathname}` },
        { status: 418 }
      )
    );
  };
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(intercept, { preconnect: fetchThrough.preconnect })
  );
  return {
    requests,
    signedOut: () => {
      signedIn = false;
    },
    parkRead: (answer: Promise<Response>) => {
      expect(nextRead).toBeUndefined();
      nextRead = answer;
    },
    answerWrites: (...answers) => {
      writeAnswers = answers;
    },
    restore: () => fetch.mockRestore(),
  };
}

async function asAlice(
  scenario: (fixture: {
    channelName: string;
    client: QueryClient;
    initialReads: readonly WireRequest[];
    wire: OrdinaryWire;
    writes: Writes;
  }) => Promise<void>
) {
  jest.useFakeTimers();
  const wire = observeWire();
  const channelName = `dispatch-sign-in:${crypto.randomUUID()}`;
  const channel = new BroadcastChannel(channelName);
  const app = renderApp({
    signIns: new SignInChannel(channel, undefined),
    whoAmI: api.whoAmI.bind(api),
  });
  resetRouteAnswers();
  const writes = writesOf(app.queryClient);
  try {
    await screen.findByRole("link", aliceLink);
    await tick(0);
    const initialReads = [...wire.requests];
    expect(initialReads).toEqual([identityRead, identityRead]);
    expect(rows(writes)).toEqual([]);
    expect(keptWrites()).toEqual([]);
    await scenario({ channelName, client: app.queryClient, initialReads, wire, writes });
  } finally {
    app.teardown();
    channel.close();
    writes.clear();
    app.queryClient.clear();
    wire.restore();
    realClock();
  }
}

const completionCases = [
  { start: "seen", first: "completion" },
  { start: "missed", first: "completion" },
  { start: "seen", first: "identity read" },
  { start: "missed", first: "identity read" },
] as const;

test.each([...completionCases])("sign-out start $start: $first comes first", ({ start, first }) =>
  asAlice(async ({ channelName, client, initialReads, wire, writes }) => {
    const tab = noticeTab("ordinary-completion", channelName);
    const read = Promise.withResolvers<Response>();
    const issueReply = Promise.withResolvers<Response>();
    const priorityReply = Promise.withResolvers<Response>();
    const unsubscribeReply = Promise.withResolvers<Response>();
    wire.answerWrites(
      () => issueReply.promise,
      () => priorityReply.promise,
      () => unsubscribeReply.promise
    );
    const writesOnWire = [...initialReads, issuePatch, priorityArrayPatch, unsubscribe];
    const inFlight = [
      { label: "Close CORE-1", status: "sending", sent: true },
      { label: "Edit priority p1", status: "sending", sent: true },
      { label: "Unsubscribe session", status: "sending", sent: true },
    ] satisfies ReturnType<typeof rows>;
    try {
      const outcomes = [
        await pressIssue(writes),
        await pressPriority(writes),
        await pressUnsubscribe(writes),
      ];
      expect(wire.requests).toEqual(writesOnWire);
      expect(rows(writes)).toEqual(inFlight);
      if (start === "seen") await tab.tell({ signingOut: "alice" });
      expect(writes.heldSignOut("alice") !== undefined).toBe(start === "seen");

      wire.signedOut();
      wire.parkRead(read.promise);
      if (first === "completion") {
        await tab.tell({ signedOut: "alice" });
        expect(rows(writes)).toEqual([]);
      } else {
        await act(async () => {
          void client.invalidateQueries({ queryKey: ["whoami"] });
        });
        expect(rows(writes)).toEqual(inFlight);
      }
      expect(wire.requests).toEqual([...writesOnWire, identityRead]);
      expect(screen.getByRole("link", aliceLink)).toBeInTheDocument();
      await act(async () => read.resolve(noIdentity()));
      await tick(0);
      expect(screen.queryByRole("link", aliceLink)).toBeNull();

      if (first === "identity read") {
        expect(rows(writes)).toEqual(start === "seen" ? [] : inFlight);
        await tab.tell({ signedOut: "alice" });
      }
      expect(rows(writes)).toEqual([]);
      expect(keptWrites()).toEqual([]);
      expect(outcomes).toEqual(Array.from({ length: 3 }, () => [expect.any(SendStoppedError)]));

      await act(async () => {
        issueReply.resolve(Response.json({ ...issue, status: "done" }));
        priorityReply.resolve(Response.json(invalidJson, { status: 400 }));
        unsubscribeReply.resolve(new Response(null, { status: 204 }));
      });
      await tick(1_000);
      expect(wire.requests).toEqual([
        ...writesOnWire,
        identityRead,
        ...(first === "identity read" ? [identityRead] : []),
      ]);
      expect(rows(writes)).toEqual([]);
      expect(screen.queryByRole("link", aliceLink)).toBeNull();
      recordParity(`${start}:${first}`, wire, writes);
    } finally {
      read.resolve(noIdentity());
      issueReply.resolve(new Response(null, { status: 204 }));
      priorityReply.resolve(new Response(null, { status: 204 }));
      unsubscribeReply.resolve(new Response(null, { status: 204 }));
      try {
        await tab.tell({ gone: true });
      } finally {
        tab.close();
      }
    }
  })
);

test("older gone-holder 401 under a newer hold hides Alice and prevents a new ordinary issue PATCH", () =>
  asAlice(async ({ channelName, initialReads, wire, writes }) => {
    const first = noticeTab("ordinary-older-holder", channelName);
    const second = noticeTab("ordinary-newer-holder", channelName);
    const read = Promise.withResolvers<Response>();
    wire.answerWrites(() => Promise.reject(new TypeError("The network lost the reply")));
    try {
      const old = await pressIssue(writes);
      await tick(0);
      expect(wire.requests).toEqual([...initialReads, issuePatch]);
      expect(writes.rows()).toMatchObject([{ sent: true, retried: true }]);
      await first.tell({ signingOut: "alice" });
      const oldHold = writes.heldSignOut("alice");
      expect(oldHold).toBeDefined();
      expect(rows(writes)).toEqual([{ label: "Close CORE-1", status: "queued", sent: true }]);

      wire.parkRead(read.promise);
      await first.tell({ gone: true });
      expect(wire.requests).toEqual([...initialReads, issuePatch, identityRead]);
      await second.tell({ signingOut: "alice" });
      const newHold = writes.heldSignOut("alice");
      expect(newHold).toBeDefined();
      expect(newHold).not.toBe(oldHold);
      expect(screen.getByRole("link", aliceLink)).toBeInTheDocument();

      wire.signedOut();
      await act(async () => read.resolve(noIdentity()));
      await tick(0);
      expect(rows(writes)).toEqual([]);
      expect(keptWrites()).toEqual([]);
      expect(old).toEqual([expect.any(SendStoppedError)]);

      const aliceStillVisible = screen.queryByRole("link", aliceLink) !== null;
      // A programmatic press tests the send guard even after the authenticated controls unmount.
      const fresh = await pressIssue(writes, "in_progress");
      await tick(1_000);
      expect({ aliceStillVisible, requests: wire.requests }).toEqual({
        aliceStillVisible: false,
        requests: [...initialReads, issuePatch, identityRead, identityRead],
      });
      expect(rows(writes)).toEqual([{ label: "Start CORE-1", status: "queued", sent: false }]);
      expect(fresh).toEqual([]);
      expect(screen.queryByRole("link", aliceLink)).toBeNull();
      recordParity("older-401", wire, writes);
    } finally {
      read.resolve(noIdentity());
      try {
        await first.tell({ gone: true });
        await second.tell({ gone: true });
      } finally {
        first.close();
        second.close();
      }
    }
  }));

test("Stop leaves late issue PATCH and subscriber DELETE replies in force", () =>
  asAlice(async ({ initialReads, wire, writes }) => {
    const lost = Promise.withResolvers<Response>();
    const issueReply = Promise.withResolvers<Response>();
    const unsubscribeReply = Promise.withResolvers<Response>();
    const retrySignals: (AbortSignal | null | undefined)[] = [];
    const retried =
      (reply: Promise<Response>): WriteReply =>
      (signal) => {
        retrySignals.push(signal);
        return reply;
      };
    wire.answerWrites(
      () => lost.promise,
      () => lost.promise,
      retried(issueReply.promise),
      retried(unsubscribeReply.promise)
    );
    const issueAnswer = { ...issue, status: "done" };
    try {
      const issueOutcome = await pressIssue(writes);
      const unsubscribeOutcome = await pressUnsubscribe(writes);
      expect(wire.requests).toEqual([...initialReads, issuePatch, unsubscribe]);

      const lostAt = KEYED_SEND_ATTEMPT_MS - FIRST_BACKOFF_MS / 2;
      await tick(lostAt);
      await act(async () => lost.reject(new TypeError("The network lost both replies")));
      await tick(FIRST_BACKOFF_MS);
      const requests = [...initialReads, issuePatch, unsubscribe, issuePatch, unsubscribe];
      expect(wire.requests).toEqual(requests);

      await tick(SEND_DEADLINE_MS - lostAt - FIRST_BACKOFF_MS);
      const late = writes.rows();
      expect(late).toMatchObject([
        { label: "Close CORE-1", status: "late", sent: true, stopping: false },
        { label: "Unsubscribe session", status: "late", sent: true, stopping: false },
      ]);
      act(() => {
        for (const row of late) expect(writes.stop(row.id)).toBe(true);
      });
      expect(retrySignals.map((signal) => signal?.aborted)).toEqual([false, false]);
      expect(issueOutcome).toEqual([]);
      expect(unsubscribeOutcome).toEqual([]);

      await act(async () => {
        issueReply.resolve(Response.json(issueAnswer));
        unsubscribeReply.resolve(new Response(null, { status: 204 }));
      });
      await onRealTurns(
        () => issueOutcome.length > 0 && unsubscribeOutcome.length > 0,
        "the two writes with late success to settle"
      );
      await tick(1_000);
      expect(wire.requests).toEqual(requests);
      expect(issueOutcome).toEqual([issueAnswer]);
      expect(unsubscribeOutcome).toEqual([undefined]);
      expect(rows(writes)).toEqual([]);
      expect(keptWrites()).toEqual([]);
      expect(screen.getByRole("link", aliceLink)).toBeInTheDocument();
      recordParity("ordinary-stop", wire, writes);
    } finally {
      await act(async () => {
        lost.resolve(new Response(null, { status: 204 }));
        issueReply.resolve(new Response(null, { status: 204 }));
        unsubscribeReply.resolve(new Response(null, { status: 204 }));
      });
    }
  }));

const transientWrites = [
  {
    kind: "issue",
    pressWrite: pressIssue,
    request: issuePatch,
    label: "Close CORE-1",
    answer: { ...issue, status: "done" },
  },
  {
    kind: "unsubscribe",
    pressWrite: pressUnsubscribe,
    request: unsubscribe,
    label: "Unsubscribe session",
    answer: undefined,
  },
] as const;
const transientCases = transientWrites.flatMap((write) => [
  { ...write, stop: false },
  { ...write, stop: true },
]);

test.each(transientCases)(
  "$kind Stop=$stop after a late transient reply under a sign-out hold",
  ({ kind, pressWrite, request, label, answer, stop }) =>
    asAlice(async ({ channelName, wire, writes }) => {
      const tab = noticeTab(`late-transient-${kind}`, channelName);
      const lost = Promise.withResolvers<Response>();
      const retry = Promise.withResolvers<Response>();
      wire.answerWrites(
        () => lost.promise,
        () => retry.promise,
        () => (answer === undefined ? new Response(null, { status: 204 }) : Response.json(answer))
      );
      const attempts = () => wire.requests.filter(({ method }) => method !== "GET");
      try {
        const outcome = await pressWrite(writes);
        expect(attempts()).toEqual([request]);
        const lostAt = KEYED_SEND_ATTEMPT_MS - FIRST_BACKOFF_MS / 2;
        await tick(lostAt);
        await act(async () => lost.reject(new TypeError("The network lost the first reply")));
        await tick(FIRST_BACKOFF_MS);
        expect(attempts()).toEqual([request, request]);

        await tick(SEND_DEADLINE_MS - lostAt - FIRST_BACKOFF_MS);
        expect(writes.rows()).toMatchObject([
          { label, status: "late", sent: true, stopping: false },
        ]);
        const late = writes.rows()[0];
        if (late === undefined) throw new Error("The second write attempt never became late.");
        const saved = keptWrites();
        await tab.tell({ signingOut: "alice" });
        expect(writes.heldSignOut("alice")).toBeDefined();
        if (stop) act(() => expect(writes.stop(late.id)).toBe(true));
        expect(writes.rows()).toMatchObject([{ status: "late", stopping: stop }]);
        expect(outcome).toEqual([]);

        await act(async () =>
          retry.resolve(
            Response.json(
              { code: "TRANSACTION_OUTCOME_UNKNOWN", error: "Late transient failure." },
              { status: 503 }
            )
          )
        );
        await onRealTurns(
          () => writes.rows().every(({ status }) => status !== "late"),
          "the held write to process the transient reply"
        );
        expect(writes.heldSignOut("alice")).toBeDefined();
        expect(attempts()).toEqual([request, request]);
        const heldRows = rows(writes);

        await tab.tell({ stillSignedIn: "alice" });
        expect(writes.heldSignOut("alice")).toBeUndefined();
        await tick(FIRST_BACKOFF_MS);
        await onRealTurns(() => outcome.length > 0, "the ordinary write to settle");
        const resumes = !stop || process.env.DISPATCH_ORDINARY_PARITY_BASELINE === "1";
        if (resumes) {
          expect(attempts()).toEqual([request, request, request]);
          expect(heldRows).toEqual([{ label, status: "queued", sent: true }]);
          expect(outcome).toEqual([answer]);
          expect(rows(writes)).toEqual([]);
          expect(keptWrites()).toEqual([]);
        } else {
          expect(attempts()).toEqual([request, request]);
          expect(outcome).toEqual([expect.any(SendStoppedError)]);
          if (kind === "issue") {
            const stopped = [{ label, status: "refused", sent: true }] satisfies ReturnType<
              typeof rows
            >;
            expect(heldRows).toEqual(stopped);
            expect(rows(writes)).toEqual(stopped);
            expect(writes.rows()).toMatchObject([
              { id: late.id, key: late.key, refusal: outcome[0] },
            ]);
            expect(saved).toHaveLength(1);
            expect(keptWrites()).toEqual(saved);
          } else {
            expect(heldRows).toEqual([]);
            expect(rows(writes)).toEqual([]);
            expect(keptWrites()).toEqual([]);
          }
        }
        expect(screen.getByRole("link", aliceLink)).toBeInTheDocument();
        recordParity(
          `${kind}-${stop ? "stop" : "no-stop"}-late-503`,
          wire,
          writes,
          stop ? stopException : undefined
        );
      } finally {
        await act(async () => {
          lost.resolve(new Response(null, { status: 204 }));
          retry.resolve(new Response(null, { status: 204 }));
        });
        try {
          await tab.tell({ gone: true });
        } finally {
          tab.close();
        }
      }
    })
);

const priorityCases = [
  { name: "no-Stop control: a late INVALID_JSON sends the scalar fallback", stop: false },
  { name: `${stopException} after a late INVALID_JSON`, stop: true },
] as const;

test.each([...priorityCases])("$name", ({ stop }) =>
  asAlice(async ({ channelName, initialReads, wire, writes }) => {
    const tab = noticeTab("ordinary-priority-holder", channelName);
    let stream: ReadableStreamDefaultController<Uint8Array> | undefined;
    const body = new ReadableStream<Uint8Array>({
      start: (controller) => {
        stream = controller;
      },
    });
    const bytes = new TextEncoder();
    let firstSignal: AbortSignal | null | undefined;
    wire.answerWrites(
      (signal) => {
        firstSignal = signal;
        return new Response(body, { status: 400, headers: { "Content-Type": "application/json" } });
      },
      () => Response.json(priorityAnswer)
    );
    try {
      const outcome = await pressPriority(writes);
      expect(wire.requests).toEqual([...initialReads, priorityArrayPatch]);
      // Body progress keeps the transport deadline live while the write's Stop control becomes available.
      for (let elapsed = 0; elapsed < SEND_DEADLINE_MS; ) {
        const step = Math.min(10_000, SEND_DEADLINE_MS - elapsed);
        await tick(step, step);
        elapsed += step;
        expect(firstSignal?.aborted).toBe(false);
        await act(async () => {
          if (stream === undefined) throw new Error("Expected an open priority response body.");
          stream.enqueue(bytes.encode(" "));
        });
      }
      const late = writes.rows()[0];
      expect(late).toMatchObject({ status: "late", sent: true, stopping: false });
      if (late === undefined) throw new Error("The sent priority row never became late.");
      await tab.tell({ signingOut: "alice" });
      expect(writes.heldSignOut("alice")).toBeDefined();
      if (stop) act(() => expect(writes.stop(late.id)).toBe(true));
      await tab.tell({ stillSignedIn: "alice" });
      expect(writes.heldSignOut("alice")).toBeUndefined();
      expect(firstSignal?.aborted).toBe(false);
      expect(wire.requests.filter(({ method }) => method !== "GET")).toEqual([priorityArrayPatch]);
      expect(outcome).toEqual([]);

      await act(async () => {
        if (stream === undefined) throw new Error("Expected an open priority response body.");
        stream.enqueue(bytes.encode(JSON.stringify(invalidJson)));
        stream.close();
        stream = undefined;
      });
      await onRealTurns(() => outcome.length > 0, "the priority PATCH to settle");
      await tick(1_000);
      const baseline = process.env.DISPATCH_ORDINARY_PARITY_BASELINE === "1";
      if (stop && !baseline) {
        expect(wire.requests.filter(({ method }) => method !== "GET")).toEqual([
          priorityArrayPatch,
        ]);
        expect(outcome).toEqual([expect.any(ApiError)]);
        expect(outcome[0]).toMatchObject({ status: 400, code: "INVALID_JSON" });
        expect(rows(writes)).toEqual([
          { label: "Edit priority p1", status: "refused", sent: true, code: "INVALID_JSON" },
        ]);
        expect(writes.requestOf(late.id)?.body).toEqual({
          expected: { title: ["Old", "Mine"] },
          title: "Mine, more",
        });
      } else {
        expect(wire.requests.filter(({ method }) => method !== "GET")).toEqual([
          priorityArrayPatch,
          priorityScalarPatch,
        ]);
        expect(outcome).toEqual([priorityAnswer]);
        expect(rows(writes)).toEqual([]);
        expect(keptWrites()).toEqual([]);
      }
      expect(screen.getByRole("link", aliceLink)).toBeInTheDocument();
      recordParity(
        stop ? "priority-stop" : "priority-fallback",
        wire,
        writes,
        stop ? stopException : undefined
      );
    } finally {
      await act(async () => {
        stream?.close();
      });
      try {
        await tab.tell({ gone: true });
      } finally {
        tab.close();
      }
    }
  })
);
