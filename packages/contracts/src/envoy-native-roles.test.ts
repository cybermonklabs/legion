import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import {
  decodeRoleLeaseRead,
  decodeRoleLeaseReadRequest,
  encodeRoleLeaseRead,
  encodeRoleLeaseReadRequest,
  type RoleLeaseHolder,
} from "./envoy-native-roles";
import { roleMailboxSubject } from "./envoy-native-subjects";

// fixtures/envoy-native/role-lease-read.json, which the Go twin runs too
// (packages/envoy/listenerwire/native/role_lease_read_vectors_test.go), so the two codecs
// cannot drift apart.
const fixtures = path.join(import.meta.dir, "../fixtures/envoy-native");

interface Vector {
  name: string;
  mailbox_subject?: string;
  decoded?: Record<string, unknown>;
  refused?: true;
}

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
  expect(readRequests.length).toBeGreaterThanOrEqual(25);
  expect(reads.length).toBeGreaterThanOrEqual(63);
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
