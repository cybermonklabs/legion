import { expect, test } from "bun:test";
import {
  decodeModEventsBody,
  decodeModRequestsBody,
  decodeModResultsBody,
  decodeModRowAttribution,
} from "../../../../claude-envoy/hooks/mod-protocol.gen";
import {
  decodeFrameCommitParams,
  decodeOpenParams,
  ENGINE_PROTOCOL_MAJOR,
} from "../engine/engine-protocol.gen";

test("a frame commit carries the session generation and one of the three durable outcomes", () => {
  const commit = { sessionId: "a", generation: 2, frameId: "f", evidence: { status: "applied" } };
  expect(decodeFrameCommitParams(commit)).toEqual(commit);
  expect(decodeFrameCommitParams({ ...commit, generation: 0 })).toBeUndefined();
  expect(decodeFrameCommitParams({ ...commit, evidence: { status: "sent" } })).toBeUndefined();
  const open = {
    sessionId: "a",
    generation: 1,
    dir: "/work",
    protocolMajor: ENGINE_PROTOCOL_MAJOR,
  };
  expect(decodeOpenParams(open)).toEqual(open);
  expect(decodeOpenParams({ ...open, generation: Number.MAX_SAFE_INTEGER + 1 })).toBeUndefined();
});

test("mod decoders admit matching routes and reject malformed variants", () => {
  const events = {
    events: [
      { kind: "hello", sessionId: "a", claudeVersion: "2.1.333", interactive: false },
      {
        kind: "step",
        turnId: "t",
        index: 0,
        model: "m",
        parts: [{ type: "text", text: "printed" }],
        done: false,
        stopReason: null,
      },
    ],
  };
  expect(decodeModEventsBody(events)).toEqual(events);
  expect(
    decodeModEventsBody({ events: [{ kind: "hello", sessionId: "a", interactive: false }] })
  ).toBeUndefined();
  const requests = {
    requests: [
      { id: "x", call: "session.state" },
      { id: "y", call: "session.recorded", args: { eventId: "ev" } },
    ],
  };
  expect(decodeModRequestsBody(requests)).toEqual(requests);
  expect(
    decodeModRequestsBody({ requests: [{ id: "y", call: "session.recorded", args: {} }] })
  ).toBeUndefined();
  const results = { results: [{ id: "x", ok: false, error: "stopped" }] };
  expect(decodeModResultsBody(results)).toEqual(results);
  expect(decodeModResultsBody({ results: [{ id: "x", ok: false }] })).toBeUndefined();
  expect(
    decodeModRowAttribution({ token: "x", door: "note", phase: "before-write" })
  ).toBeDefined();
  expect(
    decodeModRowAttribution({ token: "x", door: "prompt", phase: "before-write" })
  ).toBeUndefined();
});
