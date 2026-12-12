import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import {
  decodeEnvoyLegacyPosition,
  decodeEnvoyNativePosition,
  decodeEnvoyPresence,
  decodeEnvoyTransfer,
  decodeEnvoyTransferRegistration,
  type EnvoyNativePosition,
  type EnvoyPresence,
  type EnvoyTransferOpen,
  encodeEnvoyNativePosition,
  encodeEnvoyPresence,
  envoyLegacyPositionKey,
  envoyNativePositionKey,
  envoyPresenceKey,
  envoyTransferKey,
  envoyTransitionReason,
  parseEnvoyTransitionReason,
} from "./envoy-native-records";
import { ENVOY_SESSION_MAILBOX_PREFIX, transferKeySubject } from "./envoy-native-subjects";
import { NO_PROJECT } from "./subject";
import { subjectProject } from "./subject-project";

// The record vectors, fixtures/envoy-native/presence.json, position.json and transfer.json, which
// the Go codecs run too (packages/envoy/listenerwire/native's presence_vectors_test.go,
// position_vectors_test.go and transfer_vectors_test.go). Each valid vector's value is the bytes
// Go's encoder writes, which the presence and native position encoders here write too, and its
// record what both decoders read from them.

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
  expect(position.native.length).toBeGreaterThanOrEqual(7);
  expect(position.refused.length).toBeGreaterThanOrEqual(33);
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

// Go's encoding/json, with the HTML escaping its encodeRecord turns off, writes every string a
// record can hold as JSON.stringify does but for U+2028 and U+2029, which it escapes. The valid
// presence vectors hold both, a quote, a backslash, <, > and &, so an encoder that writes any of
// them another way, or a field in another order, misses a vector. A native position's strings
// (stream identities, a mailbox subject of a session id and a context id, an outcome, a time) hold
// none of them; its vectors hold the session id's punctuation, which JSON writes as it is.
test("each presence and native position encodes back to the exact bytes Go's encoder writes", () => {
  for (const written of ["\\u2028", "\\u2029", '\\"', "\\\\", "<", ">", "&"]) {
    expect(
      presence.valid.some((row) => row.value.includes(written)),
      written
    ).toBe(true);
  }
  for (const written of ["-", "/", "_", "="]) {
    expect(
      position.native.some((row) => row.sid?.includes(written) && row.value.includes(row.sid)),
      written
    ).toBe(true);
  }
  for (const row of presence.valid) {
    expect({
      name: row.name,
      encoded: encodeEnvoyPresence(decodeEnvoyPresence(row.value)),
    }).toEqual({ name: row.name, encoded: row.value });
  }
  for (const row of position.native) {
    expect({
      name: row.name,
      encoded: encodeEnvoyNativePosition(decodeEnvoyNativePosition(row.value)),
    }).toEqual({ name: row.name, encoded: row.value });
  }
});

test("an empty layout and an empty accounted_at are left out, as Go's omitempty leaves them out", () => {
  const placed = presence.valid.find(
    (row) => row.value.includes('"tmux_place"') && !row.value.includes('"layout"')
  );
  const unaccounted = position.native.find((row) => !row.value.includes('"accounted_at"'));
  if (placed === undefined || unaccounted === undefined) {
    throw new Error("no presence vector with a place and no layout, or position with no watermark");
  }
  const decoded = decodeEnvoyPresence(placed.value);
  if (decoded.tmux_place === undefined) throw new Error(`${placed.name} holds no tmux place`);
  expect(
    encodeEnvoyPresence({ ...decoded, tmux_place: { ...decoded.tmux_place, layout: "" } })
  ).toBe(placed.value);
  expect(
    encodeEnvoyNativePosition({
      ...decodeEnvoyNativePosition(unaccounted.value),
      accounted_at: "",
    })
  ).toBe(unaccounted.value);
});

// Each encoder decodes what it wrote, as its Go twin does, so it refuses what its decoder refuses
// and no writer stores a record a reader cannot read: a backspace, a form feed and a C1 control
// character, which no text field holds; a lone surrogate, which has no UTF-8 encoding and which Go
// refuses before it writes; a session id holding a line separator, which is white space; and each
// record's own rules.
test("each encoder refuses what its decoder refuses", () => {
  const placed = presence.valid.find((row) => row.value.includes('"tmux_place"'));
  const accounted = position.native.find((row) => row.value.includes('"accounted_at"'));
  if (placed === undefined || accounted === undefined) {
    throw new Error("no presence vector with a place, or position with a watermark");
  }
  const record = decodeEnvoyPresence(placed.value);
  const place = record.tmux_place;
  if (place === undefined) throw new Error(`${placed.name} holds no tmux place`);
  const presences: [string, EnvoyPresence][] = [
    ["a backspace in the title", { ...record, title: "a\bb" }],
    ["a form feed in a window name", { ...record, tmux_place: { ...place, window_name: "a\fb" } }],
    ["a C1 control character in the dir", { ...record, dir: "/home/agent/\u0085legion" }],
    ["a lone surrogate in the title", { ...record, title: "a\ud800" }],
    ["a session id holding a line separator", { ...record, session_id: "ses_\u2028a" }],
    ["a named instance that claims none", { ...record, instance_missing: true }],
    ["a capability that is no capability word", { ...record, capabilities: ["Aside"] }],
    [
      "a window index that is no whole number",
      { ...record, tmux_place: { ...place, window_index: 2.5 } },
    ],
  ];
  for (const [name, refused] of presences) {
    expect(() => encodeEnvoyPresence(refused), name).toThrow(/^presence/);
  }
  const stored = decodeEnvoyNativePosition(accounted.value);
  const mailbox = (sid: string) => `${ENVOY_SESSION_MAILBOX_PREFIX}${sid}.${accounted.ctx}`;
  const positions: [string, EnvoyNativePosition][] = [
    [
      "a session id holding a line separator",
      { ...stored, mailbox_subject: mailbox("ses_\u2028a") },
    ],
    ["a session id holding a backspace", { ...stored, mailbox_subject: mailbox("ses_\ba") }],
    [
      "a session id holding a lone surrogate",
      { ...stored, mailbox_subject: mailbox("ses_\ud800") },
    ],
    ["an accounted_seq above 0 with no accounted_at", { ...stored, accounted_at: undefined }],
    [
      "an accounted_at with trailing fractional zeros",
      { ...stored, accounted_at: "2026-12-11T21:58:03.500Z" },
    ],
    ["a read sequence past 2^53 - 1", { ...stored, read_seq: 2 ** 53 }],
    ["an empty source_stream_id with a source_seq above 0", { ...stored, source_stream_id: "" }],
    ["a source_stream_id with source_seq 0", { ...stored, source_seq: 0 }],
  ];
  for (const [name, refused] of positions) {
    expect(() => encodeEnvoyNativePosition(refused), name).toThrow(/^native position/);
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
