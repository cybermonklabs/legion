import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { Envelope } from "@legion/contracts";
import {
  type ConsumerDeliverySnapshot,
  ConsumerDeliverySnapshotSchema,
  type ConsumerFrame,
  createConsumerDelivery,
} from "../consumer-delivery";
import { inboundInterestSubject, renderInbound } from "../delivery";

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

const notices = JSON.parse(
  readFileSync(
    new URL("../../../contracts/fixtures/relay-too-large-notice.json", import.meta.url),
    "utf8"
  )
) as { readonly cases: readonly { name: string; subject: string; notice: string }[] };

function tooLargeNotice(name: string, topic = TOPIC): string {
  const found = notices.cases.find((notice) => notice.name === name);
  if (found === undefined) throw new Error(`the notice fixture holds no ${name} notice`);
  return found.notice.replaceAll(found.subject, topic);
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
  const receive = (seq: number, topic: string, raw: string) => {
    const headers: Record<string, string> = {
      "Envoy-Subject": topic,
      "Envoy-Stream-Seq": String(seq),
      "Envoy-Stream-Id": "stream-1",
      "Envoy-Delivered": "1",
      "Envoy-Stored-At": new Date(AT + 1000).toISOString(),
    };
    delivery.receive({
      data: new TextEncoder().encode(raw),
      headers: { get: (key) => headers[key] ?? "" },
      reply: `_INBOX.${seq}`,
    });
  };
  receive(1, TOPIC, JSON.stringify(record()));
  receive(2, TOPIC, JSON.stringify(record()));
  expect(handed.map((frame) => frame.subject)).toEqual([TOPIC]);
  expect(replies.filter((reply) => reply === "done")).toHaveLength(2);
  receive(3, TOPIC, tooLargeNotice("private full"));
  expect(handed.map((frame) => frame.subject)).toEqual([TOPIC, TOPIC]);
  receive(4, TOPIC, JSON.stringify({ ...record(TOPIC, "OTHER"), event_id: "record-2" }));
  expect(handed).toHaveLength(2);
  expect(replies.filter((reply) => reply === "done")).toHaveLength(4);
  delivery.close();
});

test("a private record that only a task subagent follows is handed on by its canonical subject", () => {
  const canonical = "notifications.dispatch.record.PRIV.PRIV-1.plan.recorded";
  for (const [follower, handedOn] of [
    [canonical, [TOPIC]],
    ["notifications.dispatch.record.PRIV.PRIV-2.plan.recorded", []],
  ] as const) {
    const handed: string[] = [];
    const replies: string[] = [];
    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver(frame) {
          handed.push(frame.subject);
          frame.done();
        },
        isForSubagent: (mail) => mail.subject === follower,
        gap() {},
        log() {},
      },
      publish: (_reply, body) => replies.push(body),
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => AT,
      every: () => () => {},
    });
    delivery.setFollowed([]);
    const headers: Record<string, string> = {
      "Envoy-Subject": TOPIC,
      "Envoy-Stream-Seq": "1",
      "Envoy-Stream-Id": "stream-1",
      "Envoy-Delivered": "1",
      "Envoy-Stored-At": new Date(AT + 1000).toISOString(),
    };
    delivery.receive({
      data: JSON.stringify(record()),
      headers: { get: (key) => headers[key] ?? "" },
      reply: "_INBOX.1",
    });
    expect(handed, follower).toEqual([...handedOn]);
    expect(replies.at(-1), follower).toBe("done");
    delivery.close();
  }
});

test("a private record a session still holds is owed after its follow ends, and shown once after a restart", () => {
  const start = (snapshot?: ConsumerDeliverySnapshot) => {
    const shown: number[] = [];
    const saved: ConsumerDeliverySnapshot[] = [];
    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver(frame) {
          shown.push(frame.streamSeq);
        },
        gap() {},
        log() {},
      },
      publish: () => {},
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (current) => {
        saved.push(current);
        return true;
      },
      now: () => AT,
      every: () => () => {},
    });
    if (snapshot !== undefined) {
      delivery.restore(ConsumerDeliverySnapshotSchema.parse(JSON.parse(JSON.stringify(snapshot))));
    }
    return { delivery, shown, saved };
  };
  const relay = (seq: number, subject: string, storedAt: number, data: string) => {
    const headers: Record<string, string> = {
      "Envoy-Subject": subject,
      "Envoy-Stream-Seq": String(seq),
      "Envoy-Stream-Id": "stream-1",
      "Envoy-Delivered": "1",
      "Envoy-Stored-At": new Date(storedAt).toISOString(),
    };
    return { data, headers: { get: (key: string) => headers[key] ?? "" }, reply: `_INBOX.${seq}` };
  };
  const held = relay(1, TOPIC, AT + 1000, JSON.stringify(record()));
  const interest = "notifications.dispatch.record.>";
  const end = AT + 60_000;
  const past = relay(
    2,
    `notifications.agent.${SESSION}`,
    end + 60_000,
    JSON.stringify({ source: "agent", event_id: "later" })
  );

  const first = start();
  first.delivery.setFollowed([interest]);
  first.delivery.receive(held);
  first.delivery.endFollowsAt([interest], end);
  first.delivery.receive(past);
  first.delivery.setFollowed([]);
  expect(first.delivery.snapshot().drain?.owed.map(({ seq }) => seq)).toEqual([1]);

  const restarted = start(first.delivery.snapshot());
  restarted.delivery.setFollowed([]);
  restarted.delivery.receive(held);
  expect(restarted.shown).toEqual([1]);

  const ending = start();
  ending.delivery.setFollowed([interest]);
  ending.delivery.endFollowsAt([interest], end);
  ending.delivery.receive(held);
  expect(ending.saved.at(-1)?.drain?.owed.map(({ seq }) => seq)).toEqual([1]);
  first.delivery.close();
  restarted.delivery.close();
  ending.delivery.close();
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

test("the listener's notice of a private record too large to relay follows the record's interest", () => {
  const canonical = "notifications.dispatch.record.PRIV.PRIV-1.plan.recorded";
  for (const name of ["private full", "private bare"]) {
    for (const topic of [TOPIC, canonical]) {
      const raw = tooLargeNotice(name, topic);
      expect(inboundInterestSubject(raw, TOPIC), `${name} on ${topic}`).toBe(canonical);
      const rendered = renderInbound(raw, SESSION, TOPIC);
      expect(rendered.skip).toBe(false);
      expect(rendered.content).toContain("a message too large to deliver:");
    }
  }
});

test("no other envoy payload gains a private record's interest", () => {
  const notice = JSON.parse(tooLargeNotice("private full"));
  const payload = JSON.parse(notice.payload);
  const other = "private.PRIV.notifications.dispatch.record.PRIV.PRIV-2.plan.recorded";
  for (const [what, envelope] of Object.entries({
    "another reason": { ...notice, payload: JSON.stringify({ ...payload, reason: "gap" }) },
    "another message's topic": {
      ...notice,
      payload: JSON.stringify({ ...payload, original_topic: other }),
    },
    "another envelope topic": { ...notice, topic: other },
    "no notice key": { ...notice, dedupe_key: "envoy.gap.1" },
    "another source": { ...notice, source: "slack" },
    "a text payload": { ...notice, payload: "too_large" },
  })) {
    expect(inboundInterestSubject(JSON.stringify(envelope), TOPIC), what).toBeUndefined();
  }
});

test("a notice of a private issue's event has the issue's interest, and one under another project's wrapper has none", () => {
  const canonical = "notifications.dispatch.issue.PRIV.PRIV-1.closed";
  for (const [wrapper, interest] of [
    ["PRIV", canonical],
    ["OTHER", undefined],
  ] as const) {
    const topic = `private.${wrapper}.${canonical}`;
    const raw = tooLargeNotice("private full", topic);
    expect(inboundInterestSubject(raw, topic), wrapper).toBe(interest);
  }
});
