import { expect, test } from "bun:test";
import vectors from "../fixtures/envoy-native/lane-message-id.json";
import {
  brokerWakeMessageId,
  LANE_MESSAGE_ID_FORMS,
  type LaneMessageIdForm,
  laneMessageIdAllowed,
  noticeCatchupMessageId,
  noticeKeptMessageId,
  parseLaneMessageId,
} from "./envoy-native-lane-message-id";
import { ENVOY_BROKER_WAKE_PREFIX, ENVOY_NOTICE_PREFIX } from "./envoy-native-subjects";

// fixtures/envoy-native/lane-message-id.json, which the Go twin runs too
// (packages/envoy/listenerwire/native/lane_message_id_vectors_test.go), so the two cannot drift
// apart.

const builders: Record<string, (nonce: string) => string> = {
  brokerWakeMessageId,
  noticeKeptMessageId,
  noticeCatchupMessageId,
};

const builderRows = vectors.builders as {
  fn: string;
  nonce: string;
  want: string;
  form: LaneMessageIdForm;
}[];

const parseRows = vectors.parse as ({ name: string; msg_id: string } & (
  | { form: LaneMessageIdForm; nonce: string }
  | { refused: true }
))[];

// Each section held at least this many rows when this was written, with every form built, parsed
// and judged on its lane: a read that finds a handful, or none, passes while covering nothing.
test("the shared vectors hold every section, each form accepted on its lane", () => {
  expect(vectors.builders.length).toBeGreaterThanOrEqual(4);
  expect(vectors.builders_refused.length).toBeGreaterThanOrEqual(19);
  expect(parseRows.length).toBeGreaterThanOrEqual(29);
  expect(vectors.vectors.length).toBeGreaterThanOrEqual(30);
  expect(vectors.off_lane.length).toBeGreaterThanOrEqual(11);
  expect([...new Set(vectors.builders.map((row) => row.fn))].sort()).toEqual(
    Object.keys(builders).sort()
  );
  expect([...new Set(vectors.builders.map((row) => row.form))].sort()).toEqual(
    [...LANE_MESSAGE_ID_FORMS].sort()
  );
  for (const lane of [ENVOY_BROKER_WAKE_PREFIX, ENVOY_NOTICE_PREFIX]) {
    for (const allowed of [true, false]) {
      expect(
        vectors.vectors.some((v) => v.allowed === allowed && v.lane_subject.startsWith(lane)),
        `a vector ${allowed ? "accepted" : "refused"} on ${lane}`
      ).toBe(true);
    }
  }
});

test("each builder writes its vector's id, which parses back to its form and nonce", () => {
  for (const { fn, nonce, want, form } of builderRows) {
    const build = builders[fn];
    if (build === undefined) throw new Error(`the vectors name a builder, ${fn}, with no twin`);
    expect({ fn, nonce, got: build(nonce), parsed: parseLaneMessageId(want) }).toEqual({
      fn,
      nonce,
      got: want,
      parsed: { form, nonce },
    });
  }
});

test("each builder refuses each nonce that is not 32 lowercase hexadecimal digits", () => {
  for (const { name, fn, nonce } of vectors.builders_refused) {
    const build = builders[fn];
    if (build === undefined) throw new Error(`the vectors name a builder, ${fn}, with no twin`);
    expect(() => build(nonce), `${fn}: ${name}`).toThrow();
  }
});

test("parseLaneMessageId answers each id's form and nonce, and refuses every other id", () => {
  for (const row of parseRows) {
    expect({ name: row.name, got: parseLaneMessageId(row.msg_id) }).toEqual({
      name: row.name,
      got: "refused" in row ? undefined : { form: row.form, nonce: row.nonce },
    });
  }
});

test("each Nats-Msg-Id is allowed on its lane subject exactly when its vector says", () => {
  for (const { lane_subject: laneSubject, msg_id: msgId, allowed } of vectors.vectors) {
    expect({ laneSubject, msgId, allowed: laneMessageIdAllowed(laneSubject, msgId) }).toEqual({
      laneSubject,
      msgId,
      allowed,
    });
  }
});

// Each id parses, so its refusal is the subject's.
test("a subject of neither lane takes no writer's id", () => {
  for (const { lane_subject: laneSubject, msg_id: msgId } of vectors.off_lane) {
    expect({
      laneSubject,
      msgId,
      parses: parseLaneMessageId(msgId) !== undefined,
      allowed: laneMessageIdAllowed(laneSubject, msgId),
    }).toEqual({ laneSubject, msgId, parses: true, allowed: false });
  }
});
