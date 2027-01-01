import { expect, test } from "bun:test";
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts";
import { createDeliveryDedupe, DELIVERY_DEDUPE_KEY_LIMIT } from "../delivery";

const attempt = { event_id: "evt-attempt", source: "dispatch", dedupe_key: "agent.ses_a.m1:aside" };
const retry = { event_id: "evt-retry", source: "dispatch", dedupe_key: "agent.ses_a.m1:aside" };
const otherMode = { event_id: "evt-other", source: "dispatch", dedupe_key: "agent.ses_a.m1:btw" };

test("a re-send under a claimed dedupe key is a repeat, whatever its event id", () => {
  const dedupe = createDeliveryDedupe();

  expect(dedupe.claim(attempt)).toBeDefined();
  expect(dedupe.claim(retry)).toBeUndefined();
  expect(dedupe.claim(otherMode)).toBeDefined();
});

test("a frame without a dedupe key or an event id is never a repeat", () => {
  const dedupe = createDeliveryDedupe();

  expect(dedupe.claim({})).toBeDefined();
  expect(dedupe.claim({})).toBeDefined();
  expect(dedupe.claim(undefined)).toBeDefined();
});

test("a takeover's copy of a message the host already showed is a repeat by its event id, under its own key", () => {
  const dedupe = createDeliveryDedupe();
  const original = {
    event_id: "evt-role-1",
    source: "agent",
    dedupe_key: "publish.notifications.role.reviewer.k1",
  };
  const copy = { ...original, dedupe_key: "publish.0f1e2d3c4b5a69788796a5b4c3d2e1f0" };

  expect(dedupe.claim(original)).toBeDefined();
  expect(dedupe.claim(copy)).toBeUndefined();
  expect(dedupe.claim({ ...copy, event_id: "evt-role-2" })).toBeDefined();
});

test("a second copy of one publish is a repeat by its event id, whatever its key", () => {
  const dedupe = createDeliveryDedupe();
  const settlement = (eventId: string) => ({
    event_id: eventId,
    source: "github",
    source_event_id: `ci-${eventId}`,
    dedupe_key: "github.checks.acme.widgets.pr.7.0a1b2c3.g1",
  });

  expect(dedupe.claim(settlement("evt-1"))).toBeDefined();
  expect(dedupe.claim(settlement("evt-1"))).toBeUndefined();
  expect(dedupe.claim(settlement("evt-2"))).toBeDefined();
});

test("the outbox's topic copy and session copy of one event are one delivery, in either order", () => {
  const topicCopy = {
    event_id: "dispatch-42",
    source: "dispatch",
    topic: "notifications.dispatch.issue.T-1.message.created",
    dedupe_key: "dispatch-42",
  };
  const sessionCopy = { ...topicCopy, topic: "notifications.agent.S" };
  const projectCopy = {
    ...topicCopy,
    topic: "notifications.dispatch.issue.TT.T-1.message.created",
  };
  const roleForward = {
    ...topicCopy,
    topic: "notifications.role.reviewer",
    dedupe_key: "envoy.role.forward.dispatch-42",
  };
  const failedMentionCopy = {
    ...topicCopy,
    topic: "notifications.agent.S",
    dedupe_key: "agent.S.5a660655-04ad-4ce0-8a9b-93dd03c412b7:session:S:steer",
  };
  for (const [first, second] of [
    [topicCopy, sessionCopy],
    [sessionCopy, topicCopy],
    [topicCopy, roleForward],
    [roleForward, topicCopy],
    [topicCopy, failedMentionCopy],
    [topicCopy, projectCopy],
    [projectCopy, topicCopy],
    [failedMentionCopy, topicCopy],
  ]) {
    const dedupe = createDeliveryDedupe();
    expect(dedupe.claim(first)).toBeDefined();
    expect(dedupe.claim(second)).toBeUndefined();
  }
});

test("a key that names its event is remembered for the duplicate window and not a moment longer", () => {
  let now = 0;
  const dedupe = createDeliveryDedupe(() => now);
  dedupe.claim(attempt);

  now = DELIVERY_DUPLICATE_WINDOW_MS - 1;
  expect(dedupe.claim(retry)).toBeUndefined();
  now = DELIVERY_DUPLICATE_WINDOW_MS;
  expect(dedupe.claim({ ...retry, event_id: "evt-retry-late" })).toBeDefined();
});

test("an outbox event still in the reader's event-id memory is a repeat at key expiry", () => {
  let now = 0;
  const dedupe = createDeliveryDedupe(() => now);
  const frame = {
    event_id: "dispatch-42",
    source: "dispatch",
    topic: "notifications.dispatch.issue.T-1.message.created",
    dedupe_key: "dispatch-42",
  };
  const claimed = dedupe.claim(frame);
  expect(claimed).toBeDefined();
  claimed?.settle();

  now = DELIVERY_DUPLICATE_WINDOW_MS;
  expect(dedupe.claim(frame)).toBeUndefined();
  const sessionCopy = { ...frame, topic: "notifications.agent.S" };
  const roleCopy = {
    ...frame,
    topic: "notifications.role.reviewer",
    dedupe_key: "envoy.role.forward.dispatch-42",
  };
  expect(dedupe.claim(sessionCopy)).toBeUndefined();
  expect(dedupe.claim(roleCopy)).toBeUndefined();
});

test("a repeat is still recognised after as many other keys as the whole stream stored in one window", () => {
  const dedupe = createDeliveryDedupe(() => 0);
  const frame = (n: number) => ({
    event_id: `evt-${n}`,
    source: "dispatch",
    dedupe_key: `dispatch-${n}`,
  });
  dedupe.claim(frame(0));
  for (let n = 1; n <= 100_028; n++) dedupe.claim(frame(n));

  expect(dedupe.claim({ ...frame(0), event_id: "evt-0-retry" })).toBeUndefined();
});

// If this test fails because it is brittle, delete it.
test("past the key limit the oldest key is forgotten first, and only it", () => {
  const dedupe = createDeliveryDedupe(() => 0);
  let sends = 0;
  const send = (n: number) => ({
    event_id: `evt-${sends++}`,
    source: "dispatch",
    dedupe_key: `dispatch-${n}`,
  });
  for (let n = 0; n < DELIVERY_DEDUPE_KEY_LIMIT; n++) dedupe.claim(send(n));
  expect(dedupe.claim(send(0))).toBeUndefined();

  expect(dedupe.claim(send(DELIVERY_DEDUPE_KEY_LIMIT))).toBeDefined();
  expect(dedupe.claim(send(1))).toBeUndefined();
  expect(dedupe.claim(send(DELIVERY_DEDUPE_KEY_LIMIT))).toBeUndefined();
  expect(dedupe.claim(send(0))).toBeDefined();
});

test("a key that does not name its event is never a repeat, a key the listener minted is", () => {
  const dedupe = createDeliveryDedupe();
  const bridge = (eventId: string) => ({
    event_id: eventId,
    source: "github",
    source_event_id: "mcp://acme/alerts",
    dedupe_key: "github.3f2a",
  });
  const outbox = (eventId: string) => ({
    event_id: eventId,
    source: "agent",
    dedupe_key: "legion-outbox:1",
  });
  const minted = (eventId: string) => ({
    event_id: eventId,
    source: "envoy",
    dedupe_key: "envoy.role.forward.publish.0123456789abcdef0123456789abcdef",
  });

  expect([dedupe.claim(bridge("b1")), dedupe.claim(bridge("b2"))]).toEqual([
    expect.anything(),
    expect.anything(),
  ]);
  expect([dedupe.claim(outbox("o1")), dedupe.claim(outbox("o2"))]).toEqual([
    expect.anything(),
    expect.anything(),
  ]);
  expect(dedupe.claim(minted("m1"))).toBeDefined();
  expect(dedupe.claim(minted("m2"))).toBeUndefined();
});

const UUID = "3f2a9c1e-5b7d-4e8f-9a0b-1c2d3e4f5a6b";
const PROGRAM_TOPIC = "notifications.team.program.deploys";

test.each([
  ["dispatch", "dispatch-4711", "4711"],
  ["github", `github.${UUID}`, UUID],
  ["agent", "legion-outbox:17", "17"],
  ["agent", "legion-update-ask:7", "7"],
  ["agent", `publish.${UUID}`, UUID],
  ["agent", `agent.ses_a.${UUID}`, UUID],
  ["program", `publish.${UUID}`, UUID],
])(
  "a program's message and one of %s under the key %s both arrive, in either order",
  (source, dedupe_key, source_event_id) => {
    const program = {
      event_id: "evt-program",
      source: "program",
      source_event_id,
      topic: PROGRAM_TOPIC,
      dedupe_key,
    };
    const other = { ...program, event_id: "evt-other", source, topic: `${PROGRAM_TOPIC}.other` };
    for (const [first, second] of [
      [program, other],
      [other, program],
    ]) {
      const dedupe = createDeliveryDedupe();
      expect(dedupe.claim(first)).toBeDefined();
      expect(dedupe.claim(second)).toBeDefined();
      expect(dedupe.claim(program)).toBeUndefined();
    }
  }
);

test("a claim released after a failed delivery lets its re-send, and its other copy, through", () => {
  const dedupe = createDeliveryDedupe();
  dedupe.claim(attempt)?.release();

  expect(dedupe.claim(attempt)).toBeDefined();
  dedupe.claim(otherMode)?.release();
  expect(dedupe.claim({ ...otherMode, event_id: "evt-other-retry" })).toBeDefined();
});

test("a release undoes only what its own claim recorded", () => {
  const dedupe = createDeliveryDedupe();
  dedupe.claim(attempt);

  const borrowed = dedupe.claim({
    event_id: "evt-borrowed",
    source: "agent",
    dedupe_key: attempt.dedupe_key,
  });
  expect(borrowed).toBeDefined();
  borrowed?.release();

  expect(dedupe.claim(retry)).toBeUndefined();
});

test("a second release of one claim leaves a later claim of the same key in place", () => {
  const dedupe = createDeliveryDedupe();
  const first = dedupe.claim(attempt);
  first?.release();
  expect(dedupe.claim(retry)).toBeDefined();

  first?.release();
  expect(dedupe.claim({ ...retry, event_id: "evt-retry-2" })).toBeUndefined();
});

test("a claim is pending until it settles, and a release leaves no trace", () => {
  let now = 0;
  const dedupe = createDeliveryDedupe(() => now);
  expect(dedupe.pending(attempt)).toBe(false);

  const claim = dedupe.claim(attempt);
  expect(dedupe.pending(attempt)).toBe(true);
  expect(dedupe.pending(retry)).toBe(true);

  claim?.settle();
  expect(dedupe.pending(attempt)).toBe(false);
  expect(dedupe.pending(retry)).toBe(false);
  expect(dedupe.claim(retry)).toBeUndefined();

  const other = dedupe.claim(otherMode);
  other?.release();
  expect(dedupe.pending(otherMode)).toBe(false);
  claim?.release();
  expect(dedupe.pending(attempt)).toBe(false);

  dedupe.claim(attempt)?.settle();
  now = DELIVERY_DUPLICATE_WINDOW_MS;
  expect(dedupe.pending(retry)).toBe(false);
  expect(dedupe.pending(attempt)).toBe(false);
});

test("a key that does not name its event never makes another frame pending", () => {
  const dedupe = createDeliveryDedupe();
  const bridge = { event_id: "evt-b1", source: "mcp", dedupe_key: "mcp.0f3a" };
  dedupe.claim(bridge);

  expect(dedupe.pending(bridge)).toBe(true);
  expect(dedupe.pending({ ...bridge, event_id: "evt-b2" })).toBe(false);
});
