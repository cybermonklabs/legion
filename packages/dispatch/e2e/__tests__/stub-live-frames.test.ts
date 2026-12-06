/** Live frame builders (`e2e/stub/answers/builders/live.ts`) and `/ws/live` socket answerer
 *  (`e2e/stub/answers/sockets.ts`) held against captured frames from the real server (plan D10,
 *  section 5 "Live frames"). */
import { describe, expect, test } from "bun:test";
import type {
  DeliveryLiveSnapshot,
  DeliveryPipelineResponse,
  LiveAgentFrame,
  LiveServerFrame,
  LiveView,
} from "@legion/contracts";

import {
  agentReplayFrame,
  agentResponderFrame,
  DEFAULT_OPENING_FRAMES,
  liveAgent,
  livePipeline,
  liveSnapshotFrame,
} from "../stub/answers/builders/live";
import { createLiveSocketAnswerer, createRowSocketAnswerer } from "../stub/answers/sockets";
import type { RegisteredState } from "../stub/answers/states";
import { defineLiveEntry, defineState, type FixtureRowAnswers } from "../stub/answers/types";
import agentCapture from "./fixtures/live-frames/agent.frames.json";
import pipelineCapture from "./fixtures/live-frames/pipeline.frames.json";

interface LiveCaptureFixture {
  readonly header: {
    readonly base: string;
    readonly sources: readonly { readonly recording: string; readonly command: string }[];
    readonly taken: string;
  };
  readonly view: LiveView;
  readonly frames: readonly LiveServerFrame[];
}

const agentFixture = agentCapture as unknown as LiveCaptureFixture;
const pipelineFixture = pipelineCapture as unknown as LiveCaptureFixture;

/** Strips a list of RFC 6901 JSON pointers (minted fields and `sub`) from a cloned JSON value so
 *  all remaining fields are compared by exact value. */
function withoutPointers(value: unknown, pointers: readonly string[]): unknown {
  const clone = structuredClone(value);
  for (const pointer of pointers) {
    const parts = pointer
      .replace(/^\//, "")
      .split("/")
      .map((part) => part.replaceAll("~1", "/").replaceAll("~0", "~"));
    let cursor: unknown = clone;
    for (let i = 0; i < parts.length - 1; i += 1) {
      if (cursor === null || typeof cursor !== "object") break;
      cursor = (cursor as Record<string, unknown>)[parts[i] ?? ""];
    }
    const leaf = parts[parts.length - 1];
    if (leaf !== undefined && cursor !== null && typeof cursor === "object") {
      delete (cursor as Record<string, unknown>)[leaf];
    }
  }
  return clone;
}

describe("live frame builders and /ws/live socket answerer (plan D10)", () => {
  test("each captured live-frame fixture carries its provenance header", () => {
    for (const [name, fixture] of [
      ["agent.frames.json", agentFixture],
      ["pipeline.frames.json", pipelineFixture],
    ] as const) {
      expect(fixture.header.base, name).toBe("6fe28d84be4f");
      expect(fixture.header.sources.length, name).toBeGreaterThan(0);
      for (const source of fixture.header.sources) {
        expect(source.recording, name).toContain("e2e/__recordings__/");
        expect(source.command, name).toContain("e2e:stub:record");
      }
      expect(fixture.frames.length, name).toBeGreaterThan(0);
    }
  });

  test("the agent live builder matches the captured agent view frames in every field but sub", () => {
    const sessionId = "019a5200-0008-7a00-8000-000000000008";
    const capturedReplay = agentFixture.frames[1] as Extract<LiveAgentFrame, { event: "replay" }>;

    const state = defineState({
      id: "agent-live-capture",
      fixed: { person: "alice", sessionId },
      scene: (ids) => ({ person: ids.person, sessionId: ids.sessionId }),
      make: async () => ({ person: "alice", sessionId }),
    });

    const entry = defineLiveEntry(state, {
      id: "agent-live-view",
      answer: (ids) =>
        liveAgent([
          agentResponderFrame({ v: 1, responding: true }),
          agentReplayFrame({
            v: 1,
            session_id: ids.sessionId,
            frames: [
              {
                v: 1,
                seq: 1,
                kind: "message",
                message: {
                  at: 1000,
                  id: "u1000",
                  role: "user",
                  streaming: false,
                  parts: [
                    {
                      type: "text",
                      text: "Read the layout audit and fix the issue header - measured on production at every width from 360 to 1920 pixels, where a row of elements either scrolls sideways or wraps wherever the width happens to fall - measured on production at every width from 360 to 1920 pixels, where a row of elements either",
                    },
                  ],
                },
              },
              {
                v: 1,
                seq: 2,
                kind: "message",
                message: {
                  at: 2000,
                  id: "a2000",
                  role: "assistant",
                  streaming: false,
                  parts: [
                    {
                      type: "text",
                      text: "The audit is read. The rail lives in packages/dispatch/web/src/features/issue/IssueHeader.tsx/and/its/rail/component/at/one/hundred/and/twenty/characters.tsx\n\nNext - measured on production at every width from 360 to 1920 pixels, where a row of elements either scrolls sideways or wraps wherever the width happens to fall - measured on production at every width from 360 to 1920 pixels, where a row of elements either scrolls sideways or wraps wherever the width happens to fall - measured on production at every width from 360 to 1920 pixels, where a row of elements either scrolls sideways or wraps wherever the width happens to fall - measured on production at every width from 360 to 1920 pixels, where a row of elements either scrolls sideways or wraps wh",
                    },
                  ],
                },
              },
            ],
          }),
        ]),
      compare: [
        { kind: "value", pointer: "/0/event" },
        { kind: "value", pointer: "/1/data/session_id" },
      ],
      minted: ["/0/sub", "/1/sub"],
      request: (ids) => ({
        subscribe: {
          type: "subscribe",
          sub: "sub-agent-0",
          view: { kind: "agent", session_id: ids.sessionId },
        },
        principal: { kind: "user", login: ids.person },
      }),
    });

    const states = new Map<string, RegisteredState>([[state.id, state]]);
    const answerer = createLiveSocketAnswerer({ entries: [entry] }, { states });
    const reply = answerer.answer({
      type: "subscribe",
      sub: "page-sub-42",
      view: agentFixture.view,
    });

    expect(reply).toHaveLength(agentFixture.frames.length);
    // Every frame carries the page's subscription id rather than the captured "s2".
    expect(reply.map((frame) => ("sub" in frame ? frame.sub : undefined))).toEqual([
      "page-sub-42",
      "page-sub-42",
    ]);
    // Every field besides `sub` equals the real server's captured frames.
    expect(withoutPointers(reply, ["/0/sub", "/1/sub"])).toEqual(
      withoutPointers(agentFixture.frames, ["/0/sub", "/1/sub"])
    );
    expect((reply[1] as Extract<LiveAgentFrame, { event: "replay" }>).data).toEqual(
      capturedReplay.data
    );
  });

  test("the pipeline live builder matches the captured pipeline snapshot in every field but minted fields and sub", () => {
    const captured = pipelineFixture.frames[0] as DeliveryLiveSnapshot;
    const capturedBody = captured.body as DeliveryPipelineResponse;

    const state = defineState({
      id: "pipeline-live-capture",
      fixed: { person: "alice", at: "2026-10-02T12:00:00Z" },
      scene: (ids) => ({ person: ids.person, at: ids.at }),
      make: async () => ({ person: "alice", at: "2026-10-02T12:00:00Z" }),
    });

    const entry = defineLiveEntry(state, {
      id: "pipeline-live-view",
      answer: () =>
        livePipeline([
          liveSnapshotFrame({
            seq: "1",
            changed_at: "2026-01-01T00:00:00Z",
            body: {
              ...capturedBody,
              // Minted server timestamp: differs intentionally from capture to prove comparison
              // checks every non-minted field and only skips minted ones.
              computed_at: "2026-01-01T00:00:00Z",
            },
            revs: captured.revs,
          }),
        ]),
      compare: [
        { kind: "value", pointer: "/0/body/days" },
        { kind: "value", pointer: "/0/body/pr_checks/run/total/n" },
      ],
      minted: ["/0/sub", "/0/seq", "/0/changed_at", "/0/body/computed_at"],
      request: (ids) => ({
        subscribe: {
          type: "subscribe",
          sub: "sub-pipeline-0",
          view: { kind: "pipeline", at: ids.at },
        },
        principal: { kind: "user", login: ids.person },
      }),
    });

    const states = new Map<string, RegisteredState>([[state.id, state]]);
    const answerer = createLiveSocketAnswerer({ entries: [entry] }, { states });
    const reply = answerer.answer({
      type: "subscribe",
      sub: "page-pipe-7",
      view: pipelineFixture.view,
    });

    expect(reply).toHaveLength(1);
    const frame = reply[0] as DeliveryLiveSnapshot;
    expect(frame.sub).toBe("page-pipe-7");
    expect(typeof frame.seq).toBe(typeof captured.seq);
    expect(typeof frame.changed_at).toBe(typeof captured.changed_at);
    expect(typeof (frame.body as DeliveryPipelineResponse).computed_at).toBe(
      typeof capturedBody.computed_at
    );

    const minted = ["/0/sub", "/0/seq", "/0/changed_at", "/0/body/computed_at"];
    expect(withoutPointers(reply, minted)).toEqual(withoutPointers(pipelineFixture.frames, minted));
  });

  test("client heartbeats get no echo, unsubscribe gets nothing, and opening fixtures stay the default", async () => {
    const emptyServed: FixtureRowAnswers = { entries: [] };
    const opening = await createRowSocketAnswerer(emptyServed);

    // Go schedules server heartbeats in liveSocket.write, never as a reply to the page.
    expect(opening.answer({ kind: "live" }, JSON.stringify({ type: "heartbeat" }))).toEqual([]);
    expect(
      opening.answer({ kind: "live" }, JSON.stringify({ type: "unsubscribe", sub: "s1" }))
    ).toEqual([]);

    // Default opening frames from packages/contracts/fixtures/live/*.json carry the page's sub.
    const eventsReply = opening.answer(
      { kind: "live" },
      JSON.stringify({ type: "subscribe", sub: "ev-99", view: { kind: "events" } })
    );
    expect(eventsReply).toHaveLength(1);
    expect(JSON.parse(eventsReply[0] as string)).toEqual({
      ...DEFAULT_OPENING_FRAMES.events,
      sub: "ev-99",
    });

    const agentReply = opening
      .answer(
        { kind: "live" },
        JSON.stringify({
          type: "subscribe",
          sub: "ag-3",
          view: { kind: "agent", session_id: "s-any" },
        })
      )
      .map((frame) => JSON.parse(frame as string));
    const defaultAgent = DEFAULT_OPENING_FRAMES.agent;
    expect(defaultAgent).toBeDefined();
    if (defaultAgent !== undefined) {
      expect(agentReply).toEqual([{ ...defaultAgent, sub: "ag-3" } as LiveServerFrame]);
    }
    // Disabling defaults returns no frame when the row serves no matching entry.
    const noDefaults = createLiveSocketAnswerer(emptyServed, { defaults: false });
    expect(
      noDefaults.answer({ type: "subscribe", sub: "ev-99", view: { kind: "events" } })
    ).toEqual([]);

    // Sequences on a live view advance in order and repeat the last.
    const state = defineState({
      id: "seq-live",
      fixed: { person: "alice" },
      scene: (ids) => ({ person: ids.person }),
      make: async () => ({ person: "alice" }),
    });
    const first = defineLiveEntry(state, {
      id: "live-seq-1",
      answer: () => liveAgent([agentResponderFrame({ v: 1, responding: false })]),
      compare: [{ kind: "value", pointer: "/0/data/responding" }],
      minted: ["/0/sub"],
      request: (ids) => ({
        subscribe: { type: "subscribe", sub: "s", view: { kind: "agent", session_id: "sess-1" } },
        principal: { kind: "user", login: ids.person },
      }),
    });
    const second = defineLiveEntry(state, {
      id: "live-seq-2",
      answer: () => liveAgent([agentResponderFrame({ v: 1, responding: true })]),
      compare: [{ kind: "value", pointer: "/0/data/responding" }],
      minted: ["/0/sub"],
      request: (ids) => ({
        subscribe: { type: "subscribe", sub: "s", view: { kind: "agent", session_id: "sess-1" } },
        principal: { kind: "user", login: ids.person },
      }),
    });
    const states = new Map<string, RegisteredState>([[state.id, state]]);
    const answerer = await createRowSocketAnswerer(
      { entries: [{ sequence: [first, second] }] },
      { states }
    );
    const subMsg = JSON.stringify({
      type: "subscribe",
      sub: "s-seq",
      view: { kind: "agent", session_id: "sess-1" },
    });
    const r1 = JSON.parse(answerer.answer({ kind: "live" }, subMsg)[0] as string);
    const r2 = JSON.parse(answerer.answer({ kind: "live" }, subMsg)[0] as string);
    const r3 = JSON.parse(answerer.answer({ kind: "live" }, subMsg)[0] as string);
    expect([r1.data.responding, r2.data.responding, r3.data.responding]).toEqual([
      false,
      true,
      true,
    ]);
  });
});
