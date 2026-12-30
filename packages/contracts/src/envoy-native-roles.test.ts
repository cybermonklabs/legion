import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { RecordReader } from "./envoy-native-record-reader";
import {
  decodeRoleLeaseRead,
  decodeRoleLeaseReadRequest,
  encodeRoleLeaseRead,
  encodeRoleLeaseReadRequest,
  type RoleLeaseHolder,
  readRoleLeaseHolder,
  roleLeaseHolderText,
} from "./envoy-native-roles";
import { roleMailboxSubject } from "./envoy-native-subjects";
import { textBytes } from "./envoy-native-text";
import { type VectorSplice, vectorBody } from "./envoy-native-vectors.test-support";

const fixtures = path.join(import.meta.dir, "../fixtures/envoy-native");

interface Vector {
  name: string;
  mailbox_subject?: string;
  decoded?: Record<string, unknown>;
  refused?: true;
  splice?: VectorSplice;
}

const { requests: readRequests, reads } = JSON.parse(
  readFileSync(path.join(fixtures, "role-lease-read.json"), "utf8")
) as { requests: (Vector & { request: string })[]; reads: (Vector & { read: string })[] };

function plain(value: object): Record<string, unknown> {
  return Object.fromEntries(
    Object.entries(value).map(([key, field]) => [
      key,
      typeof field === "bigint" ? Number(field) : field,
    ])
  );
}

test("the shared role vectors hold their rows", () => {
  expect(readRequests.length).toBeGreaterThanOrEqual(26);
  expect(reads.length).toBeGreaterThanOrEqual(98);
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
    last_seen: 1798387260000,
    handed_back: false,
  };
  const lease = { result: "lease", holder, holder_epoch: 7n } as const;

  test("the encoder refuses a read the decoder refuses", () => {
    expect(encodeRoleLeaseRead(lease)).toBe(
      '{"protocol":1,"result":"lease","holder":{"session":"ses_a","client_instance_id":"","holder_state":"live","last_seen":1798387260000,"handed_back":false},"holder_epoch":7}'
    );
    const holders: RoleLeaseHolder[] = [
      { ...holder, session: "ses.a" },
      { ...holder, client_instance_id: "a".repeat(65) },
      { ...holder, last_seen: -1 },
      { ...holder, last_seen: 0.5 },
      { ...holder, last_seen: 2 ** 53 },
    ];
    for (const refused of holders) {
      expect(() => encodeRoleLeaseRead({ ...lease, holder: refused })).toThrow(TypeError);
    }
    for (const holder_epoch of [0n, -1n, 2n ** 53n]) {
      expect(() => encodeRoleLeaseRead({ ...lease, holder_epoch })).toThrow(TypeError);
      expect(() => encodeRoleLeaseRead({ ...lease, holder: null, holder_epoch })).toThrow(
        TypeError
      );
    }
  });

  test("the encoder refuses an unavailable read with no wait a caller can keep", () => {
    for (const retry_after_ms of [0, -1, 0.5, 2 ** 53]) {
      expect(() => encodeRoleLeaseRead({ result: "unavailable", retry_after_ms })).toThrow(
        TypeError
      );
    }
  });

  const numbers: Record<string, (value: never) => string> = {
    holder_epoch: (holder_epoch) => encodeRoleLeaseRead({ ...lease, holder_epoch }),
    last_seen: (last_seen) => encodeRoleLeaseRead({ ...lease, holder: { ...holder, last_seen } }),
    retry_after_ms: (retry_after_ms) =>
      encodeRoleLeaseRead({ result: "unavailable", retry_after_ms }),
    "last_seen of another codec's holder": (last_seen) =>
      roleLeaseHolderText({ ...holder, last_seen }),
  };
  for (const [field, write] of Object.entries(numbers)) {
    for (const value of ["7", "", true]) {
      test(`the encoder refuses ${JSON.stringify(value)} as ${field}`, () => {
        expect(() => write(value as never)).toThrow(TypeError);
      });
    }
  }

  test("the encoder refuses a read that carries a field of another result", () => {
    const noLease = { result: "no_lease" } as const;
    const notAllowed = { result: "not_allowed" } as const;
    const unavailable = { result: "unavailable", retry_after_ms: 1000 } as const;
    expect(encodeRoleLeaseRead(noLease)).toBe('{"protocol":1,"result":"no_lease"}');
    expect(encodeRoleLeaseRead(notAllowed)).toBe('{"protocol":1,"result":"not_allowed"}');
    expect(encodeRoleLeaseRead(unavailable)).toBe(
      '{"protocol":1,"result":"unavailable","retry_after_ms":1000}'
    );
    const carrying = [
      { ...lease, ...noLease },
      { ...noLease, holder },
      { ...noLease, holder: null },
      { ...noLease, holder_epoch: 8n },
      { ...noLease, retry_after_ms: 1000 },
      { ...lease, ...notAllowed },
      { ...notAllowed, holder },
      { ...notAllowed, holder: null },
      { ...notAllowed, holder_epoch: 8n },
      { ...notAllowed, retry_after_ms: 1000 },
      { ...unavailable, holder },
      { ...unavailable, holder: null },
      { ...unavailable, holder_epoch: 8n },
      { ...lease, retry_after_ms: 1000 },
    ];
    for (const read of carrying) expect(() => encodeRoleLeaseRead(read)).toThrow(TypeError);
  });
});

test("another codec reads the holder it writes", () => {
  const holder: RoleLeaseHolder = {
    session: "ses_a",
    client_instance_id: "",
    holder_state: "gone",
    last_seen: null,
    handed_back: true,
  };
  const text = roleLeaseHolderText(holder);
  expect(text).toBe(
    '{"session":"ses_a","client_instance_id":"","holder_state":"gone","last_seen":null,"handed_back":true}'
  );
  expect(readRoleLeaseHolder(RecordReader.parse("claim holder", text))).toEqual(holder);
  expect(() =>
    readRoleLeaseHolder(RecordReader.parse("claim holder", '{"session":"ses_a"}'))
  ).toThrow("claim holder: missing field client_instance_id");
});
