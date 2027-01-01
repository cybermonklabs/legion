import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { utf8Bytes } from "./dispatch-text-rules";
import { JSON_SEQUENCE_MAX, STREAM_ID_MAX_BYTES } from "./envoy-native-frames";
import {
  decodeEnvoyLegacyPosition,
  decodeEnvoyNativePosition,
  decodeEnvoyPresence,
  ENVOY_PRESENCE_LIMITS,
  ENVOY_PRESENCE_MAX_BYTES,
  type EnvoyNativePosition,
  type EnvoyPresence,
  type EnvoyPresenceMail,
  encodeEnvoyNativePosition,
  encodeEnvoyPresence,
  envoyLegacyPositionKey,
  envoyNativePositionKey,
  envoyPredecessorProgressKey,
  envoyPresenceKey,
  legacyPositionKeySubject,
  nativePositionDirectGetSubject,
  nativePositionKeySubject,
  predecessorProgressKeySubject,
  registrationStream,
} from "./envoy-native-records";
import {
  ENVOY_NATIVE_SESSION_ID_MAX_BYTES,
  ENVOY_SESSION_MAILBOX_PREFIX,
} from "./envoy-native-subjects";
import { textBytes } from "./envoy-native-text";
import { refusalOf, type VectorSplice, vectorBody } from "./envoy-native-vectors.test-support";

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
  splice?: VectorSplice;
  reason?: string;
}

function vectors<T>(name: string): T {
  return JSON.parse(
    readFileSync(path.join(import.meta.dir, `../fixtures/envoy-native/${name}.json`), "utf8")
  ) as T;
}

interface NativeKey {
  name: string;
  sid: string;
  ctx: string;
  key: string;
  subject: string;
  direct_get: string;
}

interface PredecessorKey {
  name: string;
  sid: string;
  ctx: string;
  predecessor: string;
  key: string;
  subject: string;
}

const presence = vectors<{
  valid: Valid[];
  mail: Valid[];
  unknown_fields: Omit<Valid, "key">[];
  refused: Refused[];
  mail_ignored: { name: string; mail: string }[];
}>("presence");

const position = vectors<{
  legacy: Valid[];
  native: Valid[];
  refused: Refused[];
  registration_stream_refused: Refused[];
  registration_streams: { name: string; identity: string; registration_stream: string }[];
  registration_stream_identity_refused: { name: string; identity: string }[];
  native_keys: NativeKey[];
  native_key_refused: { name: string; sid: string; ctx: string }[];
  legacy_key_refused: { name: string; sid: string }[];
  predecessor_keys: PredecessorKey[];
  predecessor_keys_distinct: string[][];
  predecessor_key_refused: Omit<PredecessorKey, "key" | "subject">[];
}>("position");

test("each presence decodes to its record under its key, and a missing instance id stays missing", () => {
  const keys = new Set<string>();
  for (const row of [...presence.valid, ...presence.mail]) {
    const decoded = decodeEnvoyPresence(row.value);
    expect<unknown>({ name: row.name, decoded }).toEqual({ name: row.name, decoded: row.record });
    expect<unknown>({ name: row.name, decoded: decodeEnvoyPresence(textBytes(row.value)) }).toEqual(
      { name: row.name, decoded: row.record }
    );
    const key = envoyPresenceKey(decoded.session_id, decoded.client_instance_id);
    expect({ name: row.name, key }).toEqual({ name: row.name, key: row.key });
    expect(keys.has(key)).toBe(false);
    keys.add(key);
  }
  for (const row of presence.refused) {
    const body = vectorBody(row.value, row.splice);
    expect(
      refusalOf(() => decodeEnvoyPresence(body)),
      row.name
    ).toEndWith(row.reason ?? "");
  }
});

test("a field that a presence, its tmux place or its mail does not name is ignored", () => {
  for (const row of presence.unknown_fields) {
    for (const body of [row.value, textBytes(row.value)]) {
      expect<unknown>({ name: row.name, decoded: decodeEnvoyPresence(body) }).toEqual({
        name: row.name,
        decoded: row.record,
      });
    }
  }
});

test("a mail that breaks a rule is left out whole, and its presence reads and encodes as with none", () => {
  const [sound] = presence.valid;
  if (sound === undefined) throw new Error("no presence vector");
  for (const row of presence.mail_ignored) {
    const decoded = decodeEnvoyPresence(`${sound.value.slice(0, -1)},"mail":${row.mail}}`);
    expect<unknown>({ name: row.name, decoded }).toEqual({ name: row.name, decoded: sound.record });
    expect({ name: row.name, encoded: encodeEnvoyPresence(decoded) }).toEqual({
      name: row.name,
      encoded: sound.value,
    });
  }
});

test("the largest presence, with mail of the most mailboxes, has the exported maximum and reads back", () => {
  const limits = ENVOY_PRESENCE_LIMITS;
  const wide = (bytes: number) => '"'.repeat(bytes);
  const largest: EnvoyPresence = {
    protocol: 1,
    session_id: "s".repeat(ENVOY_NATIVE_SESSION_ID_MAX_BYTES),
    client_instance_id: wide(limits.client_instance_id),
    instance_missing: false,
    plugin: wide(limits.plugin),
    plugin_version: wide(limits.plugin_version),
    machine_id: wide(limits.machine_id),
    host: wide(limits.host),
    machine_label: wide(limits.machine_label),
    dir: wide(limits.dir),
    title: wide(limits.title),
    capabilities: Array.from({ length: limits.capabilities }, () => "z".repeat(limits.capability)),
    tmux_place: {
      socket: wide(limits.tmux_name),
      server_pid: wide(limits.tmux_name),
      session_name: wide(limits.tmux_name),
      window_id: wide(limits.tmux_name),
      window_index: limits.tmux_index,
      window_name: wide(limits.tmux_name),
      pane_id: wide(limits.tmux_name),
      pane_index: limits.tmux_index,
      layout: wide(limits.tmux_layout),
      zoomed: false,
    },
    mail: {
      mailbox_id: "m".repeat(limits.mail_identity),
      at_host: Object.fromEntries(
        Array.from({ length: limits.mailboxes }, (_, i) => [
          `${i}`.padStart(limits.mail_session, "0"),
          JSON_SEQUENCE_MAX,
        ])
      ),
    },
  };
  const encoded = encodeEnvoyPresence(largest);
  expect(utf8Bytes(encoded)).toBe(ENVOY_PRESENCE_MAX_BYTES);
  expect(decodeEnvoyPresence(encoded)).toEqual(largest);
});

test("each position decodes to its record, every sequence in its own field", () => {
  for (const row of position.legacy) {
    for (const body of [row.value, textBytes(row.value)]) {
      expect<unknown>({ name: row.name, decoded: decodeEnvoyLegacyPosition(body) }).toEqual({
        name: row.name,
        decoded: row.record,
      });
    }
    expect(envoyLegacyPositionKey(row.sid ?? "")).toBe(row.key);
  }
  for (const row of position.native) {
    for (const body of [row.value, textBytes(row.value)]) {
      expect<unknown>({ name: row.name, decoded: decodeEnvoyNativePosition(body) }).toEqual({
        name: row.name,
        decoded: row.record,
      });
    }
    expect(envoyNativePositionKey(row.sid ?? "", row.ctx ?? "")).toBe(row.key);
  }
  for (const row of position.refused) {
    const decode = row.kind === "legacy" ? decodeEnvoyLegacyPosition : decodeEnvoyNativePosition;
    const body = vectorBody(row.value, row.splice);
    expect(
      refusalOf(() => decode(body)),
      row.name
    ).toEndWith(row.reason ?? "");
  }
});

test("a native position key is n.<pkey>, 94 bytes as a subject and 140 as a direct get", () => {
  const built = position.native_keys.map((row) => ({
    name: row.name,
    key: envoyNativePositionKey(row.sid, row.ctx),
    subject: nativePositionKeySubject(row.sid, row.ctx),
    direct_get: nativePositionDirectGetSubject(row.sid, row.ctx),
  }));
  for (const row of built) {
    expect({
      name: row.name,
      n: row.key.startsWith("n."),
      subject: row.subject.length,
      direct_get: row.direct_get.length,
    }).toEqual({ name: row.name, n: true, subject: 94, direct_get: 140 });
  }
  expect(new Set(built.map((row) => row.key)).size).toBe(built.length);
  expect(built).toEqual(
    position.native_keys.map(({ name, key, subject, direct_get }) => ({
      name,
      key,
      subject,
      direct_get,
    }))
  );
  expect([...new Set(position.native_keys.map((row) => row.sid.length))]).toEqual(
    expect.arrayContaining([1, 254, ENVOY_NATIVE_SESSION_ID_MAX_BYTES])
  );
  for (const row of position.native_key_refused) {
    expect(() => envoyNativePositionKey(row.sid, row.ctx), row.name).toThrow();
    expect(() => nativePositionKeySubject(row.sid, row.ctx), row.name).toThrow();
    expect(() => nativePositionDirectGetSubject(row.sid, row.ctx), row.name).toThrow();
  }
  for (const row of position.legacy_key_refused) {
    expect(() => envoyLegacyPositionKey(row.sid), row.name).toThrow();
    expect(() => legacyPositionKeySubject(row.sid), row.name).toThrow();
  }
  for (const row of position.legacy) {
    expect(legacyPositionKeySubject(row.sid ?? "")).toBe(`$KV.envoy_session_positions.${row.key}`);
  }
});

test("each native position decodes its registration_stream, and a malformed one is refused", () => {
  expect(
    position.registration_streams.map(({ name, identity }) => ({
      name,
      registration_stream: registrationStream(identity),
    }))
  ).toEqual(
    position.registration_streams.map(({ name, registration_stream }) => ({
      name,
      registration_stream,
    }))
  );
  expect(position.registration_streams.map((row) => row.identity.length)).toEqual(
    expect.arrayContaining([1, STREAM_ID_MAX_BYTES])
  );
  for (const row of position.registration_stream_identity_refused) {
    expect(() => registrationStream(row.identity), row.name).toThrow();
  }
  expect(position.registration_stream_identity_refused.map((row) => row.identity.length)).toContain(
    STREAM_ID_MAX_BYTES + 1
  );
  const built = new Set(
    position.registration_streams.map((row) => registrationStream(row.identity))
  );
  let firstRegistrations = 0;
  let laterRegistrations = 0;
  for (const row of position.native) {
    const decoded = decodeEnvoyNativePosition(row.value);
    expect<unknown>({ name: row.name, stream: decoded.registration_stream }).toEqual({
      name: row.name,
      stream: row.record.registration_stream,
    });
    expect(decoded.registration_stream).toMatch(/^[0-9a-f]{64}$/);
    expect(decoded.registration_stream).not.toBe(decoded.source_stream_id);
    expect({ name: row.name, built: built.has(decoded.registration_stream) }).toEqual({
      name: row.name,
      built: true,
    });
    if (decoded.outcome === "registered") {
      if (decoded.source_stream_id === "") firstRegistrations++;
      else laterRegistrations++;
    }
  }
  expect(firstRegistrations).toBeGreaterThan(0);
  expect(laterRegistrations).toBeGreaterThan(0);
  for (const row of position.registration_stream_refused) {
    expect(() => decodeEnvoyNativePosition(row.value), row.name).toThrow(/registration_stream/);
  }
});

test("a predecessor-progress key is p.<pred>, 94 bytes as a subject, apart for each triple", () => {
  const keyOf = new Map<string, string>();
  for (const row of position.predecessor_keys) {
    const key = envoyPredecessorProgressKey(row.sid, row.ctx, row.predecessor);
    const subject = predecessorProgressKeySubject(row.sid, row.ctx, row.predecessor);
    expect({ name: row.name, p: key.startsWith("p."), bytes: subject.length }).toEqual({
      name: row.name,
      p: true,
      bytes: 94,
    });
    keyOf.set(row.name, key);
  }
  for (const names of position.predecessor_keys_distinct) {
    const keys = names.map((name) => keyOf.get(name));
    expect(keys).not.toContain(undefined);
    expect({ names, distinct: new Set(keys).size }).toEqual({ names, distinct: names.length });
  }
  for (const row of position.predecessor_keys) {
    expect({
      name: row.name,
      key: keyOf.get(row.name),
      subject: predecessorProgressKeySubject(row.sid, row.ctx, row.predecessor),
    }).toEqual({ name: row.name, key: row.key, subject: row.subject });
  }
  const pairs = new Set(
    position.predecessor_keys.map((row) => `${row.sid.length}:${row.predecessor.length}`)
  );
  const sizes = [1, 254, ENVOY_NATIVE_SESSION_ID_MAX_BYTES];
  for (const successor of sizes) {
    for (const predecessor of sizes) expect(pairs).toContain(`${successor}:${predecessor}`);
  }
  for (const row of position.predecessor_key_refused) {
    expect(
      () => envoyPredecessorProgressKey(row.sid, row.ctx, row.predecessor),
      row.name
    ).toThrow();
    expect(
      () => predecessorProgressKeySubject(row.sid, row.ctx, row.predecessor),
      row.name
    ).toThrow();
  }
});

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
  for (const row of [...presence.valid, ...presence.mail]) {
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

test("an empty machine_label, layout and accounted_at are left out, as Go's omitempty leaves them out", () => {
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
    encodeEnvoyPresence({
      ...decoded,
      machine_label: "",
      tmux_place: { ...decoded.tmux_place, layout: "" },
    })
  ).toBe(placed.value);
  expect(
    encodeEnvoyNativePosition({
      ...decodeEnvoyNativePosition(unaccounted.value),
      accounted_at: "",
    })
  ).toBe(unaccounted.value);
});

test("a mail whose fields are undefined is written as the empty one", () => {
  const empty = presence.mail.find((row) => row.value.endsWith(',"mail":{}}'));
  if (empty === undefined) throw new Error("no presence vector with an empty mail");
  const mail = { mailbox_id: undefined, at_host: undefined };
  expect(encodeEnvoyPresence({ ...decodeEnvoyPresence(empty.value), mail })).toBe(empty.value);
});

test("the presence encoder refuses a mail that its decoder would leave out", () => {
  const [sound] = presence.valid;
  if (sound === undefined) throw new Error("no presence vector");
  const record = decodeEnvoyPresence(sound.value);
  const mails: [string, EnvoyPresenceMail][] = [
    ["a copy under no mailbox identity", { at_host: { ses_a: 1 } }],
    ["an empty mailbox identity", { mailbox_id: "" }],
    ["a mailbox identity holding a slash", { mailbox_id: "m/1" }],
    ["the copy 0 beside a sound one", { mailbox_id: "m1", at_host: { ses_a: 3, ses_b: 0 } }],
    ["a copy that is no whole number", { mailbox_id: "m1", at_host: { ses_a: 1.5 } }],
    ["a copy that is no number", { mailbox_id: "m1", at_host: { ses_a: Number.NaN } }],
    ["the copy 2^53", { mailbox_id: "m1", at_host: { ses_a: 2 ** 53 } }],
    ["a session holding a dot", { mailbox_id: "m1", at_host: { "ses.a": 1 } }],
    [
      "65 mailboxes",
      {
        mailbox_id: "m1",
        at_host: Object.fromEntries(Array.from({ length: 65 }, (_, i) => [`ses_${i}`, 1])),
      },
    ],
  ];
  for (const [name, mail] of mails) {
    expect(() => encodeEnvoyPresence({ ...record, mail }), name).toThrow(/^presence mail/);
  }
});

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
    ["a machine label past its bound", { ...record, machine_label: "b".repeat(254) }],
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
