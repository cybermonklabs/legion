import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { utf8Bytes } from "./dispatch-text-rules";
import { JSON_SEQUENCE_MAX, STREAM_ID_MAX_BYTES } from "./envoy-native-frames";
import {
  decodeEnvoyPresence,
  ENVOY_PRESENCE_LIMITS,
  ENVOY_PRESENCE_MAX_BYTES,
  type EnvoyPresence,
  type EnvoyPresenceMail,
  encodeEnvoyPresence,
  envoyPresenceKey,
  registrationStream,
} from "./envoy-native-records";
import { ENVOY_NATIVE_SESSION_ID_MAX_BYTES } from "./envoy-native-subjects";
import { textBytes } from "./envoy-native-text";
import { refusalOf, type VectorSplice, vectorBody } from "./envoy-native-vectors.test-support";

interface Valid {
  name: string;
  sid?: string;
  key: string;
  value: string;
  record: Record<string, unknown>;
}

interface Refused {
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

const presence = vectors<{
  valid: Valid[];
  mail: Valid[];
  unknown_fields: Omit<Valid, "key">[];
  refused: Refused[];
  mail_ignored: { name: string; mail: string }[];
}>("presence");

const streams = vectors<{
  registration_streams: { name: string; identity: string; registration_stream: string }[];
  registration_stream_identity_refused: { name: string; identity: string }[];
}>("context-records");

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

test("a registration's stream is the digest of its log's identity", () => {
  expect(
    streams.registration_streams.map((row) => ({
      ...row,
      registration_stream: registrationStream(row.identity),
    }))
  ).toEqual(streams.registration_streams);
  expect(streams.registration_streams.map((row) => row.identity.length)).toEqual(
    expect.arrayContaining([1, STREAM_ID_MAX_BYTES])
  );
  for (const row of streams.registration_stream_identity_refused) {
    expect(() => registrationStream(row.identity), row.name).toThrow();
  }
  expect(streams.registration_stream_identity_refused.map((row) => row.identity.length)).toContain(
    STREAM_ID_MAX_BYTES + 1
  );
});

test("each presence encodes back to the exact bytes Go's encoder writes", () => {
  for (const written of ["\\u2028", "\\u2029", '\\"', "\\\\", "<", ">", "&"]) {
    expect(
      presence.valid.some((row) => row.value.includes(written)),
      written
    ).toBe(true);
  }
  for (const row of [...presence.valid, ...presence.mail]) {
    expect({
      name: row.name,
      encoded: encodeEnvoyPresence(decodeEnvoyPresence(row.value)),
    }).toEqual({ name: row.name, encoded: row.value });
  }
});

test("an empty machine_label and layout are left out, as Go's omitempty leaves them out", () => {
  const placed = presence.valid.find(
    (row) => row.value.includes('"tmux_place"') && !row.value.includes('"layout"')
  );
  if (placed === undefined) throw new Error("no presence vector with a place and no layout");
  const decoded = decodeEnvoyPresence(placed.value);
  if (decoded.tmux_place === undefined) throw new Error(`${placed.name} holds no tmux place`);
  expect(
    encodeEnvoyPresence({
      ...decoded,
      machine_label: "",
      tmux_place: { ...decoded.tmux_place, layout: "" },
    })
  ).toBe(placed.value);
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

test("the presence encoder refuses what its decoder refuses", () => {
  const placed = presence.valid.find((row) => row.value.includes('"tmux_place"'));
  if (placed === undefined) throw new Error("no presence vector with a place");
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
});
