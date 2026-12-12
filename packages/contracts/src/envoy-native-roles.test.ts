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

// fixtures/envoy-native/role-receipt-request.json and role-lease-read.json, which the Go twins run
// too (packages/envoy/listenerwire/native: role_receipt_request_vectors_test.go and
// role_lease_read_vectors_test.go), so the two codecs of each cannot drift apart.
const fixtures = path.join(import.meta.dir, "../fixtures/envoy-native");

interface Vector {
  name: string;
  mailbox_subject?: string;
  decoded?: Record<string, unknown>;
  refused?: true;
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
  expect(requests.length).toBeGreaterThanOrEqual(66);
  expect(readRequests.length).toBeGreaterThanOrEqual(25);
  expect(reads.length).toBeGreaterThanOrEqual(63);
});

describe("decodeRoleReceiptRequest", () => {
  for (const vector of requests) {
    test(`${vector.name} is ${vector.refused ? "refused" : "taken"}`, () => {
      const request = decodeRoleReceiptRequest(vector.request);
      if (vector.refused) {
        expect(request).toBeUndefined();
        return;
      }
      expect(request).toBeDefined();
      if (request === undefined) return;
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

  test("a handled receipt's text is the one it had before a receipt could carry a refusal", () => {
    const request = {
      role: "legion-infra-controller",
      project: "INFRA",
      receipt_seq: 30n,
      holder_generation: 2n,
      holder_epoch: 7n,
    };
    expect(encodeRoleReceiptRequest(request)).toBe(
      '{"protocol":1,"role":"legion-infra-controller","project":"INFRA","receipt_seq":30,"holder_generation":2,"holder_epoch":7}'
    );
    expect(decodeRoleReceiptRequest(encodeRoleReceiptRequest(request))).toEqual(request);
  });
});

describe("decodeRoleLeaseReadRequest", () => {
  for (const vector of readRequests) {
    test(`${vector.name} is ${vector.refused ? "refused" : "taken"}`, () => {
      const request = decodeRoleLeaseReadRequest(vector.request);
      if (vector.refused) {
        expect(request).toBeUndefined();
        return;
      }
      expect(request).toBeDefined();
      if (request === undefined) return;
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
      const read = decodeRoleLeaseRead(vector.read);
      if (vector.refused) {
        expect(read).toBeUndefined();
        return;
      }
      expect(read).toBeDefined();
      if (read === undefined) return;
      expect(plain(read)).toEqual(vector.decoded as Record<string, unknown>);
      expect(encodeRoleLeaseRead(read)).toBe(vector.read);
    });
  }

  test("the encoder refuses a read the decoder refuses", () => {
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
  });
});
