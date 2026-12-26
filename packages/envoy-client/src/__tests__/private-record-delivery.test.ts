import { expect, test } from "bun:test";
import type { Envelope } from "@legion/contracts";
import { type ConsumerFrame, createConsumerDelivery } from "../consumer-delivery";
import { inboundInterestSubject, renderInbound } from "../delivery";
import {
  registrationTopics,
  registrySubscriptionTopics,
  replayFollowedSubjects,
} from "../stream-topics";

const SESSION = "ses_private_reader";
const AT = Date.parse("2026-12-26T00:00:00Z");
const TOPIC = "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded";

function record(topic = TOPIC, project = "PRIV", issue = "PRIV-1"): Envelope {
  return {
    event_id: "record-1",
    source: "dispatch",
    source_event_id: "41",
    topic,
    dedupe_key: "dispatch.41",
    issued_at: AT,
    payload_summary: "plan.recorded",
    trace_id: "trace-1",
    payload: JSON.stringify({
      id: 41,
      project,
      issue_key: issue,
      seq: 7,
      type: "plan.recorded",
      actor: { kind: "session", id: "ses_writer" },
      notify: false,
      quiet: true,
      created_at: "2026-12-26T00:00:00Z",
      payload: { body: "the private plan", extra: ["kept"] },
    }),
  };
}

test("private records keep the shared quiet rendering rule and controller payload", () => {
  const raw = JSON.stringify(record());
  expect(renderInbound(raw, SESSION, TOPIC).skip).toBe(true);
  const controller = renderInbound(raw, SESSION, TOPIC, undefined, { skipNothing: true });
  expect(controller.skip).toBe(false);
  expect(controller.content).toContain("the private plan");
  expect(controller.content).toContain("kept");
  expect(controller.envelope?.topic).toBe(TOPIC);
  const canonical = {
    ...record(),
    topic: "notifications.dispatch.record.PRIV.PRIV-1.plan.recorded",
  };
  expect(
    renderInbound(JSON.stringify(canonical), SESSION, TOPIC, undefined, { skipNothing: true })
      .content
  ).toContain("the private plan");
  expect(inboundInterestSubject(JSON.stringify(canonical), TOPIC)).toBe(canonical.topic);
});

test("a canonical stored record interest accepts its private physical relay exactly once", () => {
  const handed: ConsumerFrame[] = [];
  const written = new Set<string>();
  const replies: string[] = [];
  const delivery = createConsumerDelivery({
    sessionID: SESSION,
    host: {
      deliver(frame) {
        handed.push(frame);
        written.add("record-1");
        frame.done();
      },
      gap() {},
      log() {},
    },
    publish: (_reply, body) => replies.push(body),
    ledger: {
      delivered: (identity) => written.has(identity.event_id ?? ""),
      liveFailed: async () => true,
    },
    persist: () => true,
    now: () => AT,
    every: () => () => {},
  });
  delivery.setFollowed(["notifications.dispatch.record.>"]);
  const receive = (seq: number, topic: string, item: Envelope) => {
    const headers: Record<string, string> = {
      "Envoy-Subject": topic,
      "Envoy-Stream-Seq": String(seq),
      "Envoy-Stream-Id": "stream-1",
      "Envoy-Delivered": "1",
      "Envoy-Stored-At": new Date(AT + 1000).toISOString(),
    };
    delivery.receive({
      data: new TextEncoder().encode(JSON.stringify(item)),
      headers: { get: (key) => headers[key] ?? "" },
      reply: `_INBOX.${seq}`,
    });
  };
  receive(1, TOPIC, record());
  receive(2, TOPIC, record());
  expect(handed.map((frame) => frame.subject)).toEqual([TOPIC]);
  expect(replies.filter((reply) => reply === "done")).toHaveLength(2);
  delivery.close();
});

test("forged private wrapper and carried owner never gain canonical matching", () => {
  for (const [topic, project] of [
    ["private.OTHER.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded", "PRIV"],
    [TOPIC, "OTHER"],
    ["private.*.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded", "PRIV"],
  ]) {
    const rendered = renderInbound(
      JSON.stringify(record(topic, project)),
      SESSION,
      topic,
      undefined,
      { skipNothing: true }
    );
    expect(rendered.skip, topic).toBe(true);
    expect(rendered.content, topic).toBe("");
    expect(
      inboundInterestSubject(JSON.stringify(record(topic, project)), topic),
      topic
    ).toBeUndefined();
  }
});

test("canonical record interests survive registry restoration and replay unchanged", () => {
  const canonical = "notifications.dispatch.record.PRIV.>";
  const own = `notifications.agent.${SESSION}`;
  expect(registrySubscriptionTopics([canonical]).topics).toEqual([canonical]);
  expect(registrationTopics(own, [canonical])).toEqual([own, canonical]);
  expect(replayFollowedSubjects(own, [canonical])).toEqual([own, canonical]);
});

test("a stored project need not equal the issue key's prefix", () => {
  const topic = "private.PRIV.notifications.dispatch.record.PRIV.OTHER-7.plan.recorded";
  const item = record(topic, "PRIV", "OTHER-7");
  expect(
    renderInbound(JSON.stringify(item), SESSION, topic, undefined, { skipNothing: true }).content
  ).toContain("the private plan");
  expect(inboundInterestSubject(JSON.stringify(item), topic)).toBe(
    "notifications.dispatch.record.PRIV.OTHER-7.plan.recorded"
  );
});
