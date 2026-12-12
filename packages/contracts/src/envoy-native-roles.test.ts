import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import {
  decodeRoleLeaseRead,
  decodeRoleReceiptRequest,
  encodeRoleLeaseRead,
  encodeRoleReceiptRequest,
} from "./envoy-native-roles";
import { roleMailboxSubject } from "./envoy-native-subjects";

// fixtures/envoy-native/role-receipt-request.json and role-lease-read.json, which the Go twins run
// too (packages/envoy/listenerwire/native: role_receipt_request_vectors_test.go and
// role_lease_read_vectors_test.go), so the two codecs of each cannot drift apart.
const fixtures = path.join(import.meta.dir, "../fixtures/envoy-native");

const { requests } = JSON.parse(
  readFileSync(path.join(fixtures, "role-receipt-request.json"), "utf8")
) as {
  requests: {
    name: string;
    request: string;
    mailbox_subject?: string;
    decoded?: Record<string, string | number>;
    refused?: true;
  }[];
};

const { reads } = JSON.parse(readFileSync(path.join(fixtures, "role-lease-read.json"), "utf8")) as {
  reads: {
    name: string;
    read: string;
    decoded?: Record<string, string | number | boolean>;
    refused?: true;
  }[];
};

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
  expect(requests.length).toBeGreaterThanOrEqual(41);
  expect(reads.length).toBeGreaterThanOrEqual(52);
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
    expect(() =>
      encodeRoleLeaseRead({
        lease: "held",
        role: "legion-infra-controller",
        holder: "ses.a",
        instance_missing: true,
        holder_state: "live",
        holder_generation: 2n,
        holder_epoch: 7n,
        serving_side: "role_service",
      })
    ).toThrow(TypeError);
    expect(() =>
      encodeRoleLeaseRead({
        lease: "vacant",
        role: "legion-infra-controller",
        holder_generation: 2n,
        holder_epoch: 2n ** 53n,
        serving_side: "role_service",
      })
    ).toThrow(TypeError);
  });
});
