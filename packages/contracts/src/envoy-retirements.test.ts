import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { textBytes } from "./envoy-native-text";
import { type VectorSplice, vectorBody } from "./envoy-native-vectors.test-support";
import {
  decodeLegacyRelayRetirementRecord,
  encodeLegacyRelayRetirementRecord,
  type LegacyRelayRetirementRecord,
} from "./envoy-retirements";

interface Replacement {
  at: string;
  with: string;
}

interface Valid {
  name: string;
  value: string;
  encoded?: string;
  bytes: number;
  record: LegacyRelayRetirementRecord;
}

interface Refused {
  name: string;
  value?: string;
  replace?: Replacement[];
  splice?: VectorSplice;
  bytes?: number;
}

interface Vectors {
  valid: Valid[];
  refused: Refused[];
}

const vectors = JSON.parse(
  readFileSync(
    new URL(
      "../../envoy/listenerwire/testdata/retirements/LegacyRelayRetirementRecord.json",
      import.meta.url
    ),
    "utf8"
  )
) as Vectors;

function requireValid(name: string): Valid {
  const row = vectors.valid.find((entry) => entry.name === name);
  if (row === undefined) throw new Error(`missing valid vector ${name}`);
  return row;
}

function refusedBody(row: Refused): string | Uint8Array {
  let text = row.value ?? requireValid("complete public tagged image example").value;
  for (const replacement of row.replace ?? []) {
    if (!text.includes(replacement.at)) throw new Error(`${row.name}: missing replacement marker`);
    text = text.replace(replacement.at, replacement.with);
  }
  return vectorBody(text, row.splice);
}

test("retirement vectors preserve every complete field and the exact shared wire bytes", () => {
  for (const row of vectors.valid) {
    expect(textBytes(row.value).length, row.name).toBe(row.bytes);
    expect(decodeLegacyRelayRetirementRecord(row.value), row.name).toEqual(row.record);
    expect(decodeLegacyRelayRetirementRecord(textBytes(row.value)), row.name).toEqual(row.record);
    const encoded = encodeLegacyRelayRetirementRecord(row.record);
    expect(encoded, row.name).toBe(row.encoded ?? row.value);
    expect(decodeLegacyRelayRetirementRecord(encoded), row.name).toEqual(row.record);
  }
});

test("retirement decoding refuses every malformed and over-bound shared vector", () => {
  for (const row of vectors.refused) {
    const body = refusedBody(row);
    if (row.bytes !== undefined) {
      expect(typeof body === "string" ? textBytes(body).length : body.length, row.name).toBe(
        row.bytes
      );
    }
    expect(() => decodeLegacyRelayRetirementRecord(body), row.name).toThrow();
  }
});

test("retirement encoding refuses invalid text in every field without replacing it", () => {
  const record = requireValid("complete public tagged image example").record;
  for (const invalid of [
    "",
    "a\u0000b",
    "a\u001fb",
    "a\u007fb",
    "a\u0085b",
    "a\u009fb",
    "a\ud800b",
    "a\udfffb",
  ]) {
    for (const field of ["stack", "grant_revision"] as const) {
      expect(
        () => encodeLegacyRelayRetirementRecord({ ...record, [field]: invalid }),
        field
      ).toThrow();
    }
    for (const field of ["name", "release", "image"] as const) {
      expect(
        () =>
          encodeLegacyRelayRetirementRecord({
            ...record,
            build: { ...record.build, [field]: invalid },
          }),
        field
      ).toThrow();
    }
  }
});

test("retirement encoding refuses missing, unknown and mistyped semantic fields", () => {
  const record = requireValid("complete public tagged image example").record;
  for (const field of ["stack", "grant_revision", "last_restart_at", "wait_ended_at", "build"]) {
    const missing: Record<string, unknown> = { ...record };
    delete missing[field];
    expect(
      () => encodeLegacyRelayRetirementRecord(missing as LegacyRelayRetirementRecord),
      field
    ).toThrow();
    for (const wrong of [null, 1, true, [], {}]) {
      expect(
        () =>
          encodeLegacyRelayRetirementRecord({
            ...record,
            [field]: wrong,
          } as LegacyRelayRetirementRecord),
        field
      ).toThrow();
    }
  }
  for (const field of ["name", "release", "image"]) {
    const missing: Record<string, unknown> = { ...record.build };
    delete missing[field];
    expect(
      () =>
        encodeLegacyRelayRetirementRecord({
          ...record,
          build: missing,
        } as LegacyRelayRetirementRecord),
      field
    ).toThrow();
    for (const wrong of [null, 1, true, [], {}]) {
      expect(
        () =>
          encodeLegacyRelayRetirementRecord({
            ...record,
            build: { ...record.build, [field]: wrong },
          } as LegacyRelayRetirementRecord),
        field
      ).toThrow();
    }
  }
  expect(() =>
    encodeLegacyRelayRetirementRecord({ ...record, extra: "x" } as LegacyRelayRetirementRecord)
  ).toThrow();
  expect(() =>
    encodeLegacyRelayRetirementRecord({
      ...record,
      build: { ...record.build, extra: "x" },
    } as LegacyRelayRetirementRecord)
  ).toThrow();
});

test("retirement encoders enforce canonical UTC time, nanosecond ordering and the complete byte bound", () => {
  const record = requireValid("complete public tagged image example").record;
  for (const field of ["last_restart_at", "wait_ended_at"] as const) {
    for (const invalid of [
      "",
      "0001-01-01T00:00:00Z",
      "2026-02-30T03:00:00Z",
      "2026-12-26T03:00:00+00:00",
      "2026-12-26T03:00:00.100Z",
      "2026-12-26T03:00:00.1234567890Z",
    ]) {
      expect(
        () => encodeLegacyRelayRetirementRecord({ ...record, [field]: invalid }),
        field
      ).toThrow();
    }
  }
  expect(() =>
    encodeLegacyRelayRetirementRecord({
      ...record,
      last_restart_at: "2026-12-26T03:00:00.000000002Z",
      wait_ended_at: "2026-12-26T03:00:00.000000001Z",
    })
  ).toThrow();

  const asciiBoundary = requireValid("exactly 256 encoded bytes with complete image tag");
  expect(encodeLegacyRelayRetirementRecord(asciiBoundary.record)).toBe(asciiBoundary.value);
  expect(() =>
    encodeLegacyRelayRetirementRecord({
      ...asciiBoundary.record,
      build: { ...asciiBoundary.record.build, image: `${asciiBoundary.record.build.image}3` },
    })
  ).toThrow();

  const utf8Boundary = requireValid("exactly 256 UTF-8 bytes rather than characters");
  expect(encodeLegacyRelayRetirementRecord(utf8Boundary.record)).toBe(utf8Boundary.value);
  expect([...utf8Boundary.value].length).toBeLessThan(256);
  expect(() =>
    encodeLegacyRelayRetirementRecord({
      ...utf8Boundary.record,
      stack: `${utf8Boundary.record.stack}c`,
    })
  ).toThrow();

  const escapedBoundary = requireValid(
    "JSON escaping reaches exactly 256 bytes without changing the source string"
  );
  expect(encodeLegacyRelayRetirementRecord(escapedBoundary.record)).toBe(escapedBoundary.value);
  expect(() =>
    encodeLegacyRelayRetirementRecord({
      ...escapedBoundary.record,
      build: {
        ...escapedBoundary.record.build,
        image: escapedBoundary.record.build.image.replace('67"', '678"'),
      },
    })
  ).toThrow();
});
