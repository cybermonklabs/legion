import { utf8Bytes } from "./dispatch-text-rules";
import { jsonMembers } from "./envoy-native-context-records";
import { parseCanonicalTime } from "./envoy-native-frames";
import { bodyText, RecordReader } from "./envoy-native-record-reader";
import { JETSTREAM_DIRECT_GET_PREFIX, KV_STREAM_PREFIX } from "./envoy-native-subjects";

export const LEGACY_RELAY_RETIREMENT_BUCKET = "envoy_retirements";
export const LEGACY_RELAY_RETIREMENT_STREAM = `${KV_STREAM_PREFIX}${LEGACY_RELAY_RETIREMENT_BUCKET}`;
export const LEGACY_RELAY_RETIREMENT_KEY = "legacy-relay";
export const LEGACY_RELAY_RETIREMENT_MAX_BYTES = 256;
export const LEGACY_RELAY_RETIREMENT_VERSION = 1;

/**
 * The semantic fields and compact wire members, in encoder order, from which gen-go.ts writes
 * listenerwire/retirements_generated.go's declarations and field tables.
 * Version 1 is {"v":1,"s":stack,"g":grant_revision,"r":last_restart_at,"w":wait_ended_at,
 * "b":{"n":name,"r":release,"i":image}}, with no whitespace and JSON.stringify escaping.
 * Every member is required; no duplicate or unknown member is accepted at either depth.
 * Times are canonical RFC 3339 UTC strings with up to nine fraction digits and no trailing zero,
 * other than Go's zero time, and wait_ended_at cannot precede last_restart_at.
 * Text is nonempty well-formed Unicode without Unicode control characters (Cc).
 * The complete UTF-8 encoding, including JSON syntax and escapes, fits 256 bytes; no field is cut
 * or replaced by a digest. A different field set or interpretation requires a new version.
 *
 * This complete public tagged-image example occupies 213 UTF-8 bytes:
 * {"v":1,"s":"example/prod","g":"0123456789abcdef0123456789abcdef01234567","r":"2026-12-26T03:00:00Z","w":"2026-12-26T04:00:00Z","b":{"n":"auth-retirement","r":"v1.2.3","i":"ghcr.io/example/demo:v1.2.3-retirement"}}
 * The shared vectors append 43 ASCII image-tag bytes to reach 256 and refuse a 44-byte suffix.
 * This public example establishes no production-value fit and sets no operator wait duration.
 */
export const LEGACY_RELAY_RETIREMENT_FIELDS = {
  LegacyRelayRetirementBuild: [
    { name: "name", go: "Name", wire: "n", kind: "text" },
    { name: "release", go: "Release", wire: "r", kind: "text" },
    { name: "image", go: "Image", wire: "i", kind: "text" },
  ],
  LegacyRelayRetirementRecord: [
    { name: "stack", go: "Stack", wire: "s", kind: "text" },
    { name: "grant_revision", go: "GrantRevision", wire: "g", kind: "text" },
    { name: "last_restart_at", go: "LastRestartAt", wire: "r", kind: "time" },
    { name: "wait_ended_at", go: "WaitEndedAt", wire: "w", kind: "time" },
    { name: "build", go: "Build", wire: "b", kind: "build" },
  ],
} as const;

type RetirementField = {
  readonly name: string;
  readonly go: string;
  readonly wire: string;
  readonly kind: "text" | "time" | "build";
};

type RetirementValue<F extends readonly RetirementField[]> = {
  [Field in F[number] as Field["name"]]: Field["kind"] extends "build"
    ? LegacyRelayRetirementBuild
    : string;
};

export type LegacyRelayRetirementBuild = RetirementValue<
  typeof LEGACY_RELAY_RETIREMENT_FIELDS.LegacyRelayRetirementBuild
>;

export type LegacyRelayRetirementRecord = RetirementValue<
  typeof LEGACY_RELAY_RETIREMENT_FIELDS.LegacyRelayRetirementRecord
>;

function members(reader: RecordReader, raw: string): Map<string, string> {
  const values = new Map<string, string>();
  for (const member of jsonMembers(raw)) {
    if (values.has(member.name)) reader.fail(`repeated member ${member.name}`);
    values.set(member.name, member.value);
  }
  return values;
}

function readFields(
  reader: RecordReader,
  fields: readonly RetirementField[],
  wire: boolean,
  raw?: string
): Record<string, unknown> {
  const values = raw === undefined ? undefined : members(reader, raw);
  const out: Record<string, unknown> = {};
  for (const field of fields) {
    const key = wire ? field.wire : field.name;
    switch (field.kind) {
      case "text":
        out[field.name] = reader.text(key, LEGACY_RELAY_RETIREMENT_MAX_BYTES, true);
        break;
      case "time":
        out[field.name] = reader.time(key);
        break;
      case "build": {
        const nested = reader.object(key);
        const build = LEGACY_RELAY_RETIREMENT_FIELDS.LegacyRelayRetirementBuild;
        nested.keys(build.map((item) => (wire ? item.wire : item.name)));
        out[field.name] = readFields(nested, build, wire, values?.get(key));
        break;
      }
    }
  }
  return out;
}

function checkOrder(reader: RecordReader, record: LegacyRelayRetirementRecord): void {
  const restart = parseCanonicalTime(record.last_restart_at);
  const waitEnd = parseCanonicalTime(record.wait_ended_at);
  if (restart === undefined || waitEnd === undefined || waitEnd < restart) {
    reader.fail("wait_ended_at precedes last_restart_at");
  }
}

function wireFields(
  value: Record<string, unknown>,
  fields: readonly RetirementField[]
): Record<string, unknown> {
  const out: Record<string, unknown> = {};
  for (const field of fields) {
    out[field.wire] =
      field.kind === "build"
        ? wireFields(
            value[field.name] as Record<string, unknown>,
            LEGACY_RELAY_RETIREMENT_FIELDS.LegacyRelayRetirementBuild
          )
        : value[field.name];
  }
  return out;
}

/** Encodes all semantic fields in the compact versioned layout, refusing any invalid or oversize record. */
export function encodeLegacyRelayRetirementRecord(record: LegacyRelayRetirementRecord): string {
  const reader = RecordReader.of("legacy relay retirement", record);
  const fields = LEGACY_RELAY_RETIREMENT_FIELDS.LegacyRelayRetirementRecord;
  reader.keys(fields.map((field) => field.name));
  const value = readFields(reader, fields, false) as LegacyRelayRetirementRecord;
  checkOrder(reader, value);
  const encoded = JSON.stringify({
    v: LEGACY_RELAY_RETIREMENT_VERSION,
    ...wireFields(value, fields),
  });
  if (utf8Bytes(encoded) > LEGACY_RELAY_RETIREMENT_MAX_BYTES) {
    reader.fail(`an encoding longer than ${LEGACY_RELAY_RETIREMENT_MAX_BYTES} bytes`);
  }
  return encoded;
}

/** Decodes exactly one supported complete record; the raw UTF-8 byte bound includes whitespace and escapes. */
export function decodeLegacyRelayRetirementRecord(
  body: string | Uint8Array
): LegacyRelayRetirementRecord {
  const what = "legacy relay retirement";
  const reader = RecordReader.parse(what, body, LEGACY_RELAY_RETIREMENT_MAX_BYTES);
  const fields = LEGACY_RELAY_RETIREMENT_FIELDS.LegacyRelayRetirementRecord;
  reader.keys(["v", ...fields.map((field) => field.wire)]);
  reader.version(LEGACY_RELAY_RETIREMENT_VERSION);
  const record = readFields(
    reader,
    fields,
    true,
    bodyText(what, body)
  ) as LegacyRelayRetirementRecord;
  checkOrder(reader, record);
  return record;
}

/** The one subject-form direct get of the legacy relay key, with no stream or key option. */
export function legacyRelayRetirementDirectGetSubject(): string {
  return `${JETSTREAM_DIRECT_GET_PREFIX}${LEGACY_RELAY_RETIREMENT_STREAM}.$KV.${LEGACY_RELAY_RETIREMENT_BUCKET}.${LEGACY_RELAY_RETIREMENT_KEY}`;
}
