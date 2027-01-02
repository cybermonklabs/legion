import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import deadLetters from "../fixtures/envoy-native/dead-letter.json";
import * as calls from "./envoy-native-role-calls";
import { textBytes } from "./envoy-native-text";
import { refusalOf, type VectorSplice, vectorBody } from "./envoy-native-vectors.test-support";

interface Vector {
  name: string;
  body: string;
  decoded?: unknown;
  refused?: true;
  reason?: string;
  splice?: VectorSplice;
}

const { page_fits: pageFits, ...tables } = JSON.parse(
  readFileSync(path.join(import.meta.dir, "../fixtures/envoy-native/role-calls.json"), "utf8")
) as Record<string, Vector[]> & {
  page_fits: { name: string; copy: calls.RoleMailCopy; max_payload: number; fits: boolean }[];
};

const codecs: Record<
  string,
  readonly [decode: (body: string | Uint8Array) => object, encode: (value: never) => string]
> = {
  claim_requests: [calls.decodeRoleClaimRequest, calls.encodeRoleClaimRequest],
  claim_answers: [calls.decodeRoleClaimAnswer, calls.encodeRoleClaimAnswer],
  catchup_requests: [calls.decodeRoleCatchupRequest, calls.encodeRoleCatchupRequest],
  catchup_answers: [calls.decodeRoleCatchupAnswer, calls.encodeRoleCatchupAnswer],
  receipt_requests: [calls.decodeRoleReceiptRequest, calls.encodeRoleReceiptRequest],
  refuse_requests: [calls.decodeRoleRefuseRequest, calls.encodeRoleRefuseRequest],
  release_requests: [calls.decodeRoleReleaseRequest, calls.encodeRoleReleaseRequest],
  end_answers: [calls.decodeRoleEndAnswer, calls.encodeRoleEndAnswer],
  holders_requests: [calls.decodeRoleHoldersRequest, calls.encodeRoleHoldersRequest],
  holders_answers: [calls.decodeRoleHoldersAnswer, calls.encodeRoleHoldersAnswer],
};

function plain(value: unknown): unknown {
  return JSON.parse(
    JSON.stringify(value, (_key, field) => (typeof field === "bigint" ? Number(field) : field))
  );
}

for (const [table, [decode, encode]] of Object.entries(codecs)) {
  describe(table, () => {
    const vectors = tables[table] ?? [];
    test("holds a body that is read and one that is refused", () => {
      expect(new Set(vectors.map((vector) => vector.refused === true))).toEqual(
        new Set([true, false])
      );
    });
    for (const vector of vectors) {
      test(`${vector.name} is ${vector.refused ? "refused" : "read"}`, () => {
        const body = vectorBody(vector.body, vector.splice);
        if (vector.refused) {
          const refusal = refusalOf(() => decode(body));
          expect(refusal).toBeDefined();
          expect(refusal).toEndWith(vector.reason ?? "");
          return;
        }
        const decoded = decode(body);
        expect(plain(decoded)).toEqual(vector.decoded);
        expect(decode(textBytes(vector.body))).toEqual(decoded);
        expect(encode(decoded as never)).toBe(vector.body);
      });
    }
  });
}

describe("the reason of a refusal", () => {
  const held = { role: "architect", project: "INFRA", holder_epoch: 1n };
  const receipt = { ...held, copy: "a".repeat(64), seq: 1n };
  for (const row of deadLetters.reasons as {
    name: string;
    reason: calls.RoleRefuseRequest["reason"];
    refused?: string;
  }[]) {
    test(`${row.name} is ${row.refused === undefined ? "kept" : "refused"}`, () => {
      const body = calls
        .encodeRoleRefuseRequest({ ...receipt, reason: { kind: "unreadable" } })
        .replace('{"kind":"unreadable"}', JSON.stringify(row.reason));
      const written = () => calls.encodeRoleRefuseRequest({ ...receipt, reason: row.reason });
      if (row.refused === undefined) {
        expect(calls.decodeRoleRefuseRequest(body).reason).toEqual(row.reason);
        expect(written()).toBe(body);
        return;
      }
      expect(refusalOf(() => calls.decodeRoleRefuseRequest(body))).toEndWith(row.refused);
      expect(refusalOf(written)).toEndWith(row.refused);
    });
  }
});

describe("page_fits", () => {
  for (const vector of pageFits) {
    test(vector.name, () => {
      const copy = { ...vector.copy, seq: BigInt(vector.copy.seq) };
      expect(calls.roleCopyFitsPage(copy, vector.max_payload)).toBe(vector.fits);
    });
  }
});

const copy: calls.RoleMailCopy = {
  copy: "a".repeat(64),
  seq: 1n,
  first_at: 1,
  repeat: false,
  publication_digest: "b".repeat(64),
  origin_subject: "a",
  origin_project: "",
  body: "{}",
};
const copies = Array.from({ length: 101 }, (_, i) => ({ ...copy, seq: BigInt(i + 1) }));
const page = (held: readonly calls.RoleMailCopy[]): calls.RoleCatchupAnswer => ({
  result: "page",
  next: 101n,
  more: false,
  gap_at: null,
  copies: held,
});

test("a page holds as many copies as fit, and never more than 100", () => {
  const full = calls.encodeRoleCatchupAnswer(page(copies.slice(0, 100)));
  expect(() => calls.encodeRoleCatchupAnswer(page(copies))).toThrow("101 copies, more than 100");
  expect(calls.rolePageTake(copies, 2 ** 20)).toBe(100);
  const taken = calls.rolePageTake(copies, full.length);
  expect(taken).toBeGreaterThan(80);
  expect(taken).toBeLessThan(100);
  const text = calls.encodeRoleCatchupAnswer(page(copies.slice(0, taken)));
  expect(text.length).toBeLessThanOrEqual(full.length);
});

test("a page of holders names at most 100 unreadable roles", () => {
  const roles = Array.from({ length: 101 }, (_, i) => ({
    project: "ACME",
    role: `role-${String(i).padStart(3, "0")}`,
  }));
  const group = { side: "service", number: 9 } as const;
  const text = (unreadable: readonly calls.RoleName[]): string =>
    calls.encodeRoleHoldersAnswer({
      result: "page",
      next: null,
      listener_serves_all: false,
      groups: { small: group, rest: group },
      holders: [],
      unreadable,
    });
  expect(text(roles.slice(1))).toContain('"role":"role-100"');
  expect(() => text(roles)).toThrow("101 unreadable roles, more than 100");
});

test("a body of more than 10,000 brackets is text", () => {
  const nested = page([{ ...copy, body: "[".repeat(10_001) }]);
  expect(calls.decodeRoleCatchupAnswer(calls.encodeRoleCatchupAnswer(nested))).toEqual(nested);
});

test("an encoder refuses what its decoder refuses", () => {
  const claim = { role: "r", project: "ACME", client_instance_id: "", mode: "soft" } as const;
  expect(() => calls.encodeRoleClaimRequest({ ...claim, if_epoch: 1n })).toThrow("if_epoch");
  expect(() => calls.encodeRoleClaimRequest({ ...claim, mode: "hard", if_epoch: 0n })).toThrow(
    "if_epoch"
  );
  expect(() => calls.encodeRoleClaimRequest({ ...claim, role: "\ud800" })).toThrow();
  expect(() => calls.encodeRoleClaimAnswer({ result: "held", holder_epoch: 0n })).toThrow();
  expect(() => calls.encodeRoleCatchupAnswer(page([copy, copy]))).toThrow("copy 1");
  expect(() => calls.encodeRoleCatchupAnswer(page([{ ...copy, seq: 2n ** 53n }]))).toThrow();
});
