import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { CATCHUP_LIMITS } from "./envoy-catchup";
import {
  decodeRoleLeaseRead,
  decodeRoleLeaseReadRequest,
  decodeRoleReceiptRequest,
  encodeRoleLeaseRead,
  encodeRoleLeaseReadRequest,
  encodeRoleReceiptRequest,
  type RoleLeaseHolder,
} from "./envoy-native-roles";
import { roleMailboxSubject } from "./envoy-native-subjects";
import { textBytes } from "./envoy-native-text";
import { type VectorSplice, vectorBody } from "./envoy-native-vectors.test-support";

// fixtures/envoy-native/role-receipt-request.json and role-lease-read.json, which the Go twins run
// too (packages/envoy/listenerwire/native: role_receipt_request_vectors_test.go and
// role_lease_read_vectors_test.go), so the two codecs of each cannot drift apart.
const fixtures = path.join(import.meta.dir, "../fixtures/envoy-native");

interface Vector {
  name: string;
  mailbox_subject?: string;
  decoded?: Record<string, unknown>;
  refused?: true;
  splice?: VectorSplice;
}

const { requests } = JSON.parse(
  readFileSync(path.join(fixtures, "role-receipt-request.json"), "utf8")
) as { requests: (Vector & { request: string })[] };

const { requests: readRequests, reads } = JSON.parse(
  readFileSync(path.join(fixtures, "role-lease-read.json"), "utf8")
) as { requests: (Vector & { request: string })[]; reads: (Vector & { read: string })[] };

/** `value`'s fields as the vectors write them: each bigint a JSON number. */
function plain(value: object): Record<string, unknown> {
  return Object.fromEntries(
    Object.entries(value).map(([key, field]) => [
      key,
      typeof field === "bigint" ? Number(field) : field,
    ])
  );
}

test("the shared role vectors hold their rows", () => {
  expect(requests.length).toBeGreaterThanOrEqual(67);
  expect(readRequests.length).toBeGreaterThanOrEqual(26);
  expect(reads.length).toBeGreaterThanOrEqual(66);
});

describe("decodeRoleReceiptRequest", () => {
  for (const vector of requests) {
    test(`${vector.name} is ${vector.refused ? "refused" : "taken"}`, () => {
      const request = decodeRoleReceiptRequest(vectorBody(vector.request, vector.splice));
      if (vector.refused) {
        expect(request).toBeUndefined();
        return;
      }
      expect(request).toBeDefined();
      if (request === undefined) return;
      expect(decodeRoleReceiptRequest(textBytes(vector.request))).toEqual(request);
      expect(plain(request)).toEqual(vector.decoded as Record<string, unknown>);
      expect(roleMailboxSubject(request.project, request.role)).toBe(
        vector.mailbox_subject as string
      );
      expect(encodeRoleReceiptRequest(request)).toBe(vector.request);
    });
  }

  test("the encoder refuses a request the decoder refuses", () => {
    const request = {
      role: "legion-infra-controller",
      project: "INFRA",
      receipt_seq: 30n,
      holder_generation: 2n,
      holder_epoch: 7n,
    };
    expect(() => encodeRoleReceiptRequest({ ...request, receipt_seq: 0n })).toThrow(TypeError);
    expect(() => encodeRoleReceiptRequest({ ...request, holder_epoch: -1n })).toThrow(TypeError);
    expect(() => encodeRoleReceiptRequest({ ...request, project: "infra" })).toThrow(TypeError);
    for (const refusal of [
      { reason: "" },
      { reason: "Agent" },
      { reason: "r".repeat(CATCHUP_LIMITS.reason_bytes + 1) },
      { reason: "agent_input_refused", detail: "" },
      { reason: "agent_input_refused", detail: "a\u0001b" },
      { reason: "agent_input_refused", detail: "\ud800" },
      { reason: "agent_input_refused", detail: "é".repeat(CATCHUP_LIMITS.detail_bytes / 2 + 1) },
    ]) {
      expect(() => encodeRoleReceiptRequest({ ...request, refusal })).toThrow(TypeError);
    }
  });
});

describe("decodeRoleLeaseReadRequest", () => {
  for (const vector of readRequests) {
    test(`${vector.name} is ${vector.refused ? "refused" : "taken"}`, () => {
      const request = decodeRoleLeaseReadRequest(vectorBody(vector.request, vector.splice));
      if (vector.refused) {
        expect(request).toBeUndefined();
        return;
      }
      expect(request).toBeDefined();
      if (request === undefined) return;
      expect(decodeRoleLeaseReadRequest(textBytes(vector.request))).toEqual(request);
      expect(plain(request)).toEqual(vector.decoded as Record<string, unknown>);
      expect(roleMailboxSubject(request.project, request.role)).toBe(
        vector.mailbox_subject as string
      );
      expect(encodeRoleLeaseReadRequest(request)).toBe(vector.request);
    });
  }

  test("the encoder refuses a request the decoder refuses", () => {
    const role = "legion-infra-controller";
    expect(() => encodeRoleLeaseReadRequest({ role, project: "infra" })).toThrow(TypeError);
    expect(() => encodeRoleLeaseReadRequest({ role: "a.b", project: "INFRA" })).toThrow(TypeError);
    expect(() => encodeRoleLeaseReadRequest({ role: "\ud800", project: "INFRA" })).toThrow(
      TypeError
    );
  });
});

describe("decodeRoleLeaseRead", () => {
  for (const vector of reads) {
    test(`${vector.name} is ${vector.refused ? "refused" : "taken"}`, () => {
      const read = decodeRoleLeaseRead(vectorBody(vector.read, vector.splice));
      if (vector.refused) {
        expect(read).toBeUndefined();
        return;
      }
      expect(read).toBeDefined();
      if (read === undefined) return;
      expect(decodeRoleLeaseRead(textBytes(vector.read))).toEqual(read);
      expect(plain(read)).toEqual(vector.decoded as Record<string, unknown>);
      expect(encodeRoleLeaseRead(read)).toBe(vector.read);
    });
  }

  const holder: RoleLeaseHolder = {
    session: "ses_a",
    client_instance_id: "",
    holder_state: "live",
  };
  const lease = {
    result: "lease",
    holder,
    holder_generation: 2n,
    holder_epoch: 7n,
    serving_side: "role_service",
  } as const;

  test("the encoder refuses a read the decoder refuses", () => {
    expect(encodeRoleLeaseRead(lease)).toBe(
      '{"protocol":1,"result":"lease","holder":{"session":"ses_a","client_instance_id":"","holder_state":"live"},"holder_generation":2,"holder_epoch":7,"serving_side":"role_service"}'
    );
    expect(() =>
      encodeRoleLeaseRead({ ...lease, holder: { ...holder, session: "ses.a" } })
    ).toThrow(TypeError);
    expect(() =>
      encodeRoleLeaseRead({ ...lease, holder: { ...holder, client_instance_id: "a".repeat(65) } })
    ).toThrow(TypeError);
    expect(() => encodeRoleLeaseRead({ ...lease, holder: null, holder_epoch: 2n ** 53n })).toThrow(
      TypeError
    );
    expect(() => encodeRoleLeaseRead({ ...lease, holder_generation: 0n })).toThrow(TypeError);
  });

  // As Go's EncodeRoleLeaseRead refuses them: TypeScript compiles each, and the text would drop
  // the lease's fields.
  test("the encoder refuses a no_lease read that carries a holder, an epoch pair or a side", () => {
    expect(encodeRoleLeaseRead({ result: "no_lease" })).toBe('{"protocol":1,"result":"no_lease"}');
    const carrying = [
      { ...lease, result: "no_lease" },
      { result: "no_lease", holder },
      { result: "no_lease", holder: null },
      { result: "no_lease", holder_generation: 2n, holder_epoch: 8n },
      { result: "no_lease", serving_side: "role_service" },
    ] as const;
    for (const read of carrying) expect(() => encodeRoleLeaseRead(read)).toThrow(TypeError);
  });
});
