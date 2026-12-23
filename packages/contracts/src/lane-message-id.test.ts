import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { laneMessageIdAllowed } from "./envoy-native-subjects";

// fixtures/envoy-native/lane-message-id.json, which the Go twin runs too
// (packages/envoy/listenerwire/native/lane_message_id_vectors_test.go), so the two cannot drift
// apart.
const { vectors } = JSON.parse(
  readFileSync(path.join(import.meta.dir, "../fixtures/envoy-native/lane-message-id.json"), "utf8")
) as {
  vectors: { lane_subject: string; msg_id: string; allowed: boolean }[];
};

test("the shared vectors hold their rows, each lane's forms accepted and refused", () => {
  expect(vectors.length).toBeGreaterThanOrEqual(27);
  for (const allowed of [true, false]) {
    for (const lane of ["notifications.envoy.brokerwake.", "notifications.envoy.notice."]) {
      expect(
        vectors.some((v) => v.allowed === allowed && v.lane_subject.startsWith(lane)),
        `a vector ${allowed ? "accepted" : "refused"} on ${lane}`
      ).toBe(true);
    }
  }
});

test("each Nats-Msg-Id is allowed on its lane subject exactly when its vector says", () => {
  for (const { lane_subject: laneSubject, msg_id: msgId, allowed } of vectors) {
    expect({ laneSubject, msgId, allowed: laneMessageIdAllowed(laneSubject, msgId) }).toEqual({
      laneSubject,
      msgId,
      allowed,
    });
  }
});

test("a subject of no lane takes no id form", () => {
  for (const subject of [
    "notifications.agent._.ses_a",
    "notifications.envoy.kept.session.INFRA.ses_a",
  ]) {
    for (const form of ["brokerwake", "notice.kept", "notice.catchup"]) {
      expect(laneMessageIdAllowed(subject, `${form}.0123456789abcdef0123456789abcdef`)).toBe(false);
    }
  }
});
