import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import {
  decodeEnvoyLegacyPosition,
  decodeEnvoyNativePosition,
  decodeEnvoyPresence,
  decodeEnvoyTransfer,
  decodeEnvoyTransferRegistration,
  type EnvoyTransferOpen,
  envoyLegacyPositionKey,
  envoyNativePositionKey,
  envoyPresenceKey,
  envoyTransferKey,
  envoyTransitionReason,
  parseEnvoyTransitionReason,
} from "./envoy-native-records";
import { transferKeySubject } from "./envoy-native-subjects";
import { NO_PROJECT } from "./subject";
import { subjectProject } from "./subject-project";

// The record vectors, fixtures/envoy-native/presence.json, position.json and transfer.json, which
// the Go codecs run too (packages/envoy/listenerwire/native's presence_vectors_test.go,
// position_vectors_test.go and transfer_vectors_test.go). Each valid vector's value is the bytes
// Go's encoder writes, and its record what both decoders read from them.

interface Valid {
  name: string;
  sid?: string;
  ctx?: string;
  key: string;
  value: string;
  record: Record<string, unknown>;
}

interface Refused {
  kind?: string;
  name: string;
  value: string;
}

function vectors<T>(name: string): T {
  return JSON.parse(
    readFileSync(path.join(import.meta.dir, `../fixtures/envoy-native/${name}.json`), "utf8")
  ) as T;
}

const presence = vectors<{ valid: Valid[]; refused: Refused[] }>("presence");
const position = vectors<{ legacy: Valid[]; native: Valid[]; refused: Refused[] }>("position");
const transfer = vectors<{
  valid: Valid[];
  refused: Refused[];
  reasons: { reason: string; transfer_id: string | null }[];
  registration: { from: string; value: string; refused: Refused[] };
}>("transfer");

// Each section held at least this many rows when this was written: a read that finds a handful,
// or none, passes while covering nothing.
test("the shared record vectors hold every section", () => {
  expect(presence.valid.length).toBeGreaterThanOrEqual(4);
  expect(presence.refused.length).toBeGreaterThanOrEqual(22);
  expect(position.legacy.length).toBeGreaterThanOrEqual(2);
  expect(position.native.length).toBeGreaterThanOrEqual(4);
  expect(position.refused.length).toBeGreaterThanOrEqual(24);
  expect(transfer.valid.length).toBeGreaterThanOrEqual(7);
  expect(transfer.refused.length).toBeGreaterThanOrEqual(40);
  expect(transfer.reasons.length).toBeGreaterThanOrEqual(7);
  expect(transfer.registration.refused.length).toBeGreaterThanOrEqual(3);
});

test("each presence decodes to its record under its key, and a missing instance id stays missing", () => {
  const keys = new Set<string>();
  for (const row of presence.valid) {
    const decoded = decodeEnvoyPresence(row.value);
    expect<unknown>({ name: row.name, decoded }).toEqual({ name: row.name, decoded: row.record });
    const key = envoyPresenceKey(decoded.session_id, decoded.client_instance_id);
    expect({ name: row.name, key }).toEqual({ name: row.name, key: row.key });
    expect(keys.has(key)).toBe(false);
    keys.add(key);
  }
  for (const row of presence.refused) {
    expect(() => decodeEnvoyPresence(row.value), row.name).toThrow();
  }
});

test("each position decodes to its record, every sequence in its own field", () => {
  for (const row of position.legacy) {
    expect<unknown>({ name: row.name, decoded: decodeEnvoyLegacyPosition(row.value) }).toEqual({
      name: row.name,
      decoded: row.record,
    });
    expect(envoyLegacyPositionKey(row.sid ?? "")).toBe(row.key);
  }
  for (const row of position.native) {
    expect<unknown>({ name: row.name, decoded: decodeEnvoyNativePosition(row.value) }).toEqual({
      name: row.name,
      decoded: row.record,
    });
    expect(envoyNativePositionKey(row.sid ?? "", row.ctx ?? "")).toBe(row.key);
  }
  for (const row of position.refused) {
    const decode = row.kind === "legacy" ? decodeEnvoyLegacyPosition : decodeEnvoyNativePosition;
    expect(() => decode(row.value), row.name).toThrow();
  }
});

test("each transfer state decodes to its record under the session's own key, and each refusal is refused", () => {
  for (const row of transfer.valid) {
    expect<unknown>({ name: row.name, decoded: decodeEnvoyTransfer(row.value) }).toEqual({
      name: row.name,
      decoded: row.record,
    });
    const sid = row.sid ?? "";
    expect(envoyTransferKey(sid)).toBe(row.key);
    const subject = transferKeySubject(sid);
    expect(subject).toBe(`$KV.envoy_transfers.${row.key}`);
    expect(subjectProject(subject)).toEqual({ project: NO_PROJECT, repo: "", ok: true });
  }
  for (const row of transfer.refused) {
    expect(() => decodeEnvoyTransfer(row.value), row.name).toThrow();
  }
});

test("a transition reason names its transfer, and any other form names none", () => {
  for (const row of transfer.reasons) {
    expect({ reason: row.reason, id: parseEnvoyTransitionReason(row.reason) ?? null }).toEqual({
      reason: row.reason,
      id: row.transfer_id,
    });
    if (row.transfer_id !== null) expect(envoyTransitionReason(row.transfer_id)).toBe(row.reason);
  }
});

test("the registration that activates an open transfer copies its id, start, floor_unknown and followed subjects", () => {
  const open = transfer.valid
    .map((row) => decodeEnvoyTransfer(row.value))
    .find((decoded): decoded is EnvoyTransferOpen => decoded.state === transfer.registration.from);
  if (open === undefined) throw new Error(`no ${transfer.registration.from} transfer vector`);
  expect(decodeEnvoyTransferRegistration(transfer.registration.value)).toEqual({
    transfer_id: open.transfer_id,
    start: open.start,
    floor_unknown: open.floor_unknown,
    followed: open.followed,
  });
  for (const row of transfer.registration.refused) {
    expect(() => decodeEnvoyTransferRegistration(row.value), row.name).toThrow();
  }
});
