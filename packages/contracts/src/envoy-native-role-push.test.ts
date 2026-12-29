import { describe, expect, test } from "bun:test";
import vectors from "../fixtures/envoy-native/role-push.json";
import { decodeFrame, NATS_STREAM_HEADER } from "./envoy-native-frames";
import { decodeRolePush, encodeRolePush } from "./envoy-native-role-push";
import { ENVOY_ROLE_MAX_BYTES, isRole, roleMailboxSubject } from "./envoy-native-subjects";
import { textBytes } from "./envoy-native-text";
import { refusalOf, type VectorSplice, vectorBody } from "./envoy-native-vectors.test-support";
import { SUBJECT_MAX_BYTES } from "./subject";

describe("TestRolePushVectors", () => {
  test("the shared vectors contain every required form", () => {
    expect(vectors.pushes.length).toBeGreaterThanOrEqual(6);
    expect(vectors.refusals.length).toBeGreaterThanOrEqual(22);
  });

  for (const vector of vectors.pushes as {
    name: string;
    encoded: string;
    decoded: { role: string; holder_epoch: number };
    canonical?: string;
  }[]) {
    test(vector.name, () => {
      expect(decodeRolePush(vector.encoded)).toEqual(vector.decoded);
      expect(decodeRolePush(textBytes(vector.encoded))).toEqual(vector.decoded);
      expect(encodeRolePush(vector.decoded)).toBe(vector.canonical ?? vector.encoded);
    });
  }

  for (const vector of vectors.refusals as {
    name: string;
    encoded: string;
    splice?: VectorSplice;
    reason?: string;
  }[]) {
    test(`refuses ${vector.name}`, () => {
      const body = vectorBody(vector.encoded, vector.splice);
      expect(refusalOf(() => decodeRolePush(body))).toEndWith(vector.reason ?? "");
    });
  }

  for (const vector of vectors.session_frames as {
    name: string;
    headers: [string, string][];
    body: string;
    item: "copy";
    push: { role: string; holder_epoch: number };
  }[]) {
    test(`${vector.name}, and Nats-Stream alone tells it apart`, () => {
      const frame = decodeFrame(vector.headers, textBytes(vector.body));
      expect(frame.ok && frame.value.item.type).toBe(vector.item);
      expect(decodeRolePush(vector.body)).toEqual(vector.push);
      expect(vector.headers.map(([name]) => name)).toContain(NATS_STREAM_HEADER);
    });
  }

  test("the encoder refuses a push that its reader refuses", () => {
    const role = "legion-acme-acme-12-architect";
    for (const push of [
      { role: "", holder_epoch: 1 },
      { role: `ACME.${role}`, holder_epoch: 1 },
      { role, holder_epoch: 0 },
      { role, holder_epoch: 1.5 },
      { role, holder_epoch: Number.MAX_SAFE_INTEGER + 1 },
    ]) {
      expect(() => encodeRolePush(push)).toThrow();
    }
  });

  test("the longest role is the longest that a mailbox subject holds", () => {
    const longest = "r".repeat(ENVOY_ROLE_MAX_BYTES);
    expect(roleMailboxSubject("_", longest).length).toBe(SUBJECT_MAX_BYTES);
    expect(isRole(longest)).toBe(true);
    expect(() => roleMailboxSubject("_", `${longest}r`)).toThrow();
    expect(isRole(`${longest}r`)).toBe(false);
  });
});
