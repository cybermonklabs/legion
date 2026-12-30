import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import type { HeartbeatMail, HeartbeatMailRequest } from "./envoy-native-heartbeat";
import {
  decodeHeartbeatAnswer,
  decodeHeartbeatRequest,
  decodeReadServiceRecord,
  encodeHeartbeatAnswer,
  encodeHeartbeatRequest,
  encodeReadServiceRecord,
} from "./envoy-native-heartbeat";
import { ENVOY_HEARTBEAT_VERB, sessionServiceSubject } from "./envoy-native-subjects";
import { readNativeJson, textBytes } from "./envoy-native-text";
import { refusalOf, type VectorSplice, vectorBody } from "./envoy-native-vectors.test-support";

interface VectorTable {
  valid: { name: string; value: string; encoded?: string }[];
  refused: { name: string; value: string; splice?: VectorSplice; reason: string }[];
  mail_faults?: { name: string; value: string; reason: string }[];
}

type Body = string | Uint8Array;

const vectors = JSON.parse(
  readFileSync(path.join(import.meta.dir, "../fixtures/envoy-native/heartbeat.json"), "utf8")
) as {
  subject: { session: string; context: string; subject: string };
  requests: VectorTable;
  read_service: VectorTable;
  answers: VectorTable & { read_only: { name: string; value: string; code: string }[] };
};
const { session } = vectors.subject;
const request_id = "0123456789abcdef0123456789abcdef";

test("a heartbeat goes to the subject of its session and context", () => {
  const { context, subject } = vectors.subject;
  expect(sessionServiceSubject(ENVOY_HEARTBEAT_VERB, session, context)).toBe(subject);
});

const CODECS = {
  "heartbeat request": {
    table: vectors.requests,
    decode: (body: Body) => decodeHeartbeatRequest(body, session),
    roundTrip: (body: Body) => encodeHeartbeatRequest(decodeHeartbeatRequest(body, session)),
  },
  "heartbeat answer": {
    table: vectors.answers,
    decode: decodeHeartbeatAnswer,
    roundTrip: (body: Body) => encodeHeartbeatAnswer(decodeHeartbeatAnswer(body)),
  },
  "read service record": {
    table: vectors.read_service,
    decode: decodeReadServiceRecord,
    roundTrip: (body: Body) => encodeReadServiceRecord(decodeReadServiceRecord(body)),
  },
};

for (const [type, { table, decode, roundTrip }] of Object.entries(CODECS)) {
  describe(type, () => {
    for (const row of table.valid) {
      test(`reads ${row.name}`, () => {
        const want = row.encoded ?? row.value;
        expect(roundTrip(row.value)).toBe(want);
        expect(roundTrip(textBytes(row.value))).toBe(want);
      });
    }
    for (const row of table.refused) {
      test(`refuses ${row.name}`, () => {
        const bodies = row.splice
          ? [vectorBody(row.value, row.splice)]
          : [row.value, textBytes(row.value)];
        for (const body of bodies) {
          const refusal = refusalOf(() => decode(body));
          expect(refusal).toStartWith(type);
          expect(row.reason).not.toBe("");
          expect(refusal).toContain(row.reason);
        }
      });
    }
  });
}

for (const [type, table, decode, encode] of [
  [
    "request",
    vectors.requests,
    (body: Body) => decodeHeartbeatRequest(body, session),
    encodeHeartbeatRequest,
  ],
  ["answer", vectors.answers, decodeHeartbeatAnswer, encodeHeartbeatAnswer],
] as const) {
  for (const row of table.mail_faults ?? []) {
    test(`keeps the ${type} presence for ${row.name}`, () => {
      const decoded = decode(row.value);
      expect(decode(textBytes(row.value))).toEqual(decoded);
      const part = ("result" in decoded ? decoded.result : decoded) as {
        mail?: unknown;
        mail_fault?: string;
      };
      expect(part.mail).toBeUndefined();
      expect(part.mail_fault).toContain(row.reason);
      const input = JSON.parse(row.value);
      expect(
        "result" in decoded ? decoded.result.presence : "presence" in decoded && decoded.presence
      ).toEqual(input.result?.presence ?? input.presence);
      expect(() => encode(decoded as never)).toThrow(/mail/);
    });
  }
}

test("mail encoders refuse malformed fields before a fault is decoded", () => {
  for (const [table, encode] of [
    [vectors.requests, (input: never) => encodeHeartbeatRequest(input)],
    [vectors.answers, (input: never) => encodeHeartbeatAnswer(input)],
  ] as const) {
    for (const row of table.mail_faults ?? []) {
      const input = readNativeJson(row.value) as Record<string, unknown>;
      const part = (input.result ?? input) as Record<string, unknown>;
      if (part.mail && typeof part.mail === "object") {
        const mail = part.mail as Record<string, unknown>;
        for (const key of ["at_host", "newest", "taken_off"]) {
          const value = mail[key];
          if (value && typeof value === "object" && !Array.isArray(value)) {
            mail[key] = new Map(
              Object.entries(value).map(([name, value]) => [
                name,
                key !== "taken_off" && typeof value === "number" && Number.isInteger(value)
                  ? BigInt(value)
                  : value,
              ])
            );
          }
        }
      }
      expect(() => encode(input as never)).toThrow();
    }
  }
});

function plainRequest() {
  const [row] = vectors.requests.valid;
  if (row === undefined) throw new Error("the vectors have no valid request");
  return decodeHeartbeatRequest(row.value, session);
}

test("mail encoders refuse faults and fields of the other state", () => {
  const request = plainRequest();
  const known: HeartbeatMail = {
    state: "known",
    mailbox_id: "m",
    log_id: "l",
    list_seq: null,
    list_write: null,
    list_read: false,
    newest: new Map(),
    taken_off: new Map(),
    gaps: false,
    given_again: false,
    replaces_wanted: false,
  };
  const answer = (mail: HeartbeatMail) =>
    encodeHeartbeatAnswer({ request_id, result: { presence: "stands", mail } });
  for (const field of [
    { mailbox_id: "m" },
    { log_id: "l" },
    { list_seq: null },
    { list_write: null },
    { list_read: false },
    { newest: new Map() },
    { taken_off: new Map() },
    { gaps: false },
    { given_again: false },
    { replaces_wanted: false },
  ]) {
    expect(() => answer({ state: "unknown", retry_after_ms: 1, ...field })).toThrow();
  }
  expect(() => answer({ ...known, retry_after_ms: 1 } as HeartbeatMail)).toThrow();
  expect(() => answer({ ...known, newest: new Map([["bad.session", 0n]]) })).toThrow();
  expect(() => answer({ ...known, newest: new Map([["ses_a", -1n]]) })).toThrow();
  expect(() => answer({ ...known, list_seq: 0n, list_write: "4f".repeat(16) })).toThrow(/list_seq/);
  // @ts-expect-error the number and the write of a list are null together
  expect(() => answer({ ...known, list_write: "4f".repeat(16) })).toThrow(/only one/);
  // @ts-expect-error the number and the write of a list are null together
  expect(() => answer({ ...known, list_seq: 1n })).toThrow(/only one/);
  expect(() => answer({ ...known, list_seq: 1n, list_write: "4F".repeat(16) })).toThrow(
    /list_write/
  );
  expect(() => answer({ ...known, gaps_full: true } as never)).toThrow(/gaps_full/);
  expect(() => answer({ state: "unknown", retry_after_ms: 1, gaps_full: true })).not.toThrow();
  expect(() => answer({ state: "unknown", retry_after_ms: 0 })).toThrow();
  expect(() => encodeHeartbeatRequest({ ...request, mail_fault: "" } as never)).toThrow();
  expect(() =>
    encodeHeartbeatAnswer({ request_id, result: { presence: "stands", mail_fault: "" } })
  ).toThrow();
  expect(() => encodeHeartbeatRequest({ request_id, end: "i1", mail: {} } as never)).toThrow();
  for (const mail of [
    { mailbox_id: "m" },
    { at_host: new Map([["ses_a", 1n]]) },
    { mailbox_id: "m", at_host: new Map([["ses_a", 0n]]) },
    { mailbox_id: "m", at_host: new Map([["ses_a", 9007199254740992n]]) },
    { mailbox_id: "m", at_host: new Map([["bad.session", 1n]]) },
  ]) {
    expect(() =>
      encodeHeartbeatRequest({ ...request, mail: mail as HeartbeatMailRequest } as never)
    ).toThrow();
  }
});

test("mail encoders sort maps supplied by a caller", () => {
  const request = plainRequest();
  if (!("presence" in request)) throw new Error("the vector has no presence");
  expect(
    encodeHeartbeatRequest({
      ...request,
      mail: {
        mailbox_id: "m",
        at_host: new Map([
          ["ses_b", 7n],
          ["ses_a", 3n],
        ]),
      },
    })
  ).toEndWith('"mail":{"mailbox_id":"m","at_host":{"ses_a":3,"ses_b":7}}}');
  expect(
    encodeHeartbeatAnswer({
      request_id,
      result: {
        presence: "stands",
        mail: {
          state: "known",
          mailbox_id: "m",
          log_id: "l",
          list_seq: null,
          list_write: null,
          list_read: false,
          newest: new Map([
            ["ses_b", 1n],
            ["ses_a", 0n],
          ]),
          taken_off: new Map([
            ["z", ["z"]],
            ["a", ["a"]],
          ]),
          gaps: true,
          given_again: false,
          replaces_wanted: true,
        },
      },
    })
  ).toBe(
    '{"request_id":"0123456789abcdef0123456789abcdef","result":{"presence":"stands","mail":{"state":"known","mailbox_id":"m","log_id":"l","list_seq":null,"list_write":null,"list_read":false,"newest":{"ses_a":0,"ses_b":1},"taken_off":{"a":["a"],"z":["z"]},"gaps":true,"given_again":false,"replaces_wanted":true}}}'
  );
});

test("mail decoders keep distinct flags and host sequences", () => {
  const request = decodeHeartbeatRequest(
    '{"request_id":"0123456789abcdef0123456789abcdef","presence":{"protocol":1,"session_id":"ses_a","client_instance_id":"i1","instance_missing":false,"plugin":"p","plugin_version":"1","machine_id":"","host":"h","dir":"/","title":"","capabilities":[]},"mail":{"mailbox_id":"m","at_host":{"ses_a":48213,"ses_b":48210}}}',
    session
  );
  expect("presence" in request && request.mail).toEqual({
    mailbox_id: "m",
    at_host: new Map([
      ["ses_a", 48213n],
      ["ses_b", 48210n],
    ]),
  });
  const answer = decodeHeartbeatAnswer(
    '{"request_id":"0123456789abcdef0123456789abcdef","result":{"presence":"stands","mail":{"state":"known","mailbox_id":"m","log_id":"l","list_seq":90211,"list_write":"4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f","list_read":true,"newest":{"ses_a":48213},"taken_off":{},"gaps":false,"given_again":false,"replaces_wanted":true}}}'
  );
  expect("result" in answer && answer.result.mail).toEqual({
    state: "known",
    mailbox_id: "m",
    log_id: "l",
    list_seq: 90211n,
    list_write: "4f".repeat(16),
    list_read: true,
    newest: new Map([["ses_a", 48213n]]),
    taken_off: new Map(),
    gaps: false,
    given_again: false,
    replaces_wanted: true,
  });
});

for (const row of vectors.answers.read_only) {
  test(`reads and does not write ${row.name}`, () => {
    const answer = decodeHeartbeatAnswer(row.value);
    expect(answer).toEqual({ request_id, refusal: { code: row.code } });
    expect(() => encodeHeartbeatAnswer(answer)).toThrow(/^heartbeat answer: code/);
  });
}

test("each encoder refuses a value its decoder refuses", () => {
  for (const encode of [
    () => encodeHeartbeatRequest({ request_id: "x", end: "i1" }),
    () => encodeHeartbeatRequest({ request_id, end: "" }),
    () => encodeHeartbeatRequest({ request_id, end: "\ud800" }),
    () => encodeReadServiceRecord({ since: "2026-12-27T22:30:00Z" }),
    () => encodeReadServiceRecord({ since: "2026-12-27", previous: "2026-12-27T23:30:00Z" }),
    () => encodeHeartbeatAnswer({ request_id: "x", result: { presence: "stands" } }),
    () => encodeHeartbeatAnswer({ request_id, refusal: { code: "unavailable" } }),
    () =>
      encodeHeartbeatAnswer({ request_id, refusal: { code: "unavailable", retry_after_ms: 0 } }),
    () =>
      encodeHeartbeatAnswer({ request_id, refusal: { code: "bad_request", retry_after_ms: 1 } }),
    () =>
      encodeHeartbeatAnswer({
        request_id,
        result: { presence: "stands" },
        refusal: { code: "bad_request" },
      }),
  ]) {
    expect(encode).toThrow(/^(heartbeat (request|answer)|read service record)/);
  }
});
