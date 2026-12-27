import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import {
  BadPublicationIdError,
  decodeEndAnswered,
  decodeFanoutFence,
  decodeFanoutIdentityRecord,
  decodeHeld,
  decodeIdentityRecord,
  decodeLaneMessage,
  decodeMarkCopy,
  decodeMarkEnd,
  decodeMarkHeld,
  decodeMarkRecord,
  decodeMarkSource,
  decodeMarksReconciled,
  decodeMarksRepair,
  decodeMarksRepairPartition,
  decodeMoveBackReply,
  decodeMoveBackRequest,
  decodeReconcileGen,
  decodeWakeKeyValue,
  END_ANSWERED_MAX_BYTES,
  encodeEndAnswered,
  encodeFanoutFence,
  encodeFanoutIdentityRecord,
  encodeHeld,
  encodeIdentityRecord,
  encodeLaneMessage,
  encodeMarkCopy,
  encodeMarkEnd,
  encodeMarkHeld,
  encodeMarkRecord,
  encodeMarkSource,
  encodeMarksReconciled,
  encodeMarksRepair,
  encodeMarksRepairPartition,
  encodeMoveBackReply,
  encodeMoveBackRequest,
  encodeReconcileGen,
  encodeWakeKeyValue,
  endKey,
  FANOUT_IDENTITY_RECORD_MAX_BYTES,
  HELD_MAX_BYTES,
  IDENTITY_RECORD_MAX_BYTES,
  LANE_MESSAGE_MAX_BYTES,
  type LaneMsgIdKind,
  laneMsgId,
  MARK_COPY_MAX_BYTES,
  MARK_END_MAX_BYTES,
  MARK_HELD_MAX_BYTES,
  MARK_RECORD_MAX_BYTES,
  MARK_SOURCE_MAX_BYTES,
  MARK_WIRE_TYPES,
  MARKS_FANOUT_FENCE_MAX_BYTES,
  MARKS_RECONCILED_MAX_BYTES,
  MARKS_REPAIR_MAX_BYTES,
  MARKS_REPAIR_PARTITION_MAX_BYTES,
  type MarkRecord,
  type MarkSource,
  type MarkWireType,
  MOVE_BACK_REPLY_MAX_BYTES,
  MOVE_BACK_REQUEST_MAX_BYTES,
  markRecordVisibility,
  markSubject,
  parseEndKey,
  parseLaneMsgId,
  parseMarkSubject,
  RECONCILE_GEN_MAX_BYTES,
  roleNoneWaitsMsgId,
  roleRestoreWakeMsgId,
  roleUnmatchedWakeMsgId,
  roleWakeMsgId,
  WAKE_KEY_VALUE_MAX_BYTES,
} from "./envoy-native-marks";
import { textBytes } from "./envoy-native-text";
import { type VectorSplice, vectorBody } from "./envoy-native-vectors.test-support";

interface Row {
  readonly name: string;
  readonly encoded?: string;
  readonly hex?: string;
  readonly subject?: string;
  readonly largest?: true;
  readonly splice?: VectorSplice;
  readonly reason?: string;
  readonly field?: string;
  readonly error?: string;
  readonly wake_field?: string;
}

interface RoleLaneIdRow {
  readonly name: string;
  readonly key: string;
  readonly operation: "nonewaits" | "wake" | "unmatched" | "restore";
  readonly session: string;
  readonly lane: string;
  readonly n: number;
  readonly order?: number;
  readonly lease_stream_id?: string;
  readonly oldest_publication_digest?: string;
  readonly interval_index?: number;
  readonly id: string;
  readonly distinct_from?: string;
}

interface Vectors {
  readonly types: Record<string, { readonly valid: Row[]; readonly refused: Row[] }>;
  readonly lane_msg_ids: {
    readonly name: string;
    readonly key: string;
    readonly kind: LaneMsgIdKind;
    readonly inputs: string[];
    readonly id: string;
    readonly distinct_from?: string;
  }[];
  readonly lane_msg_id_refused: { readonly name: string; readonly id: string }[];
  readonly role_lane_msg_ids: RoleLaneIdRow[];
  readonly role_lane_msg_id_refused: {
    readonly name: string;
    readonly from: string;
    readonly change: Partial<RoleLaneIdRow>;
  }[];
  readonly mark_subjects: {
    readonly valid: { readonly subject: string; readonly owner: string; readonly sid: string }[];
    readonly refused: { readonly name: string; readonly subject: string }[];
  };
  readonly end_keys: {
    readonly valid: {
      readonly key: string;
      readonly owner: string;
      readonly sid: string;
      readonly operator: boolean;
    }[];
    readonly refused: { readonly name: string; readonly key: string }[];
  };
}

const FILL = /\{\{([^{}]+?)\*(\d+)\}\}/gu;

const vectors = JSON.parse(
  readFileSync(path.join(import.meta.dir, "../fixtures/envoy-native/marks.json"), "utf8").replace(
    FILL,
    (_, unit: string, count: string) => unit.repeat(Number(count))
  )
) as Vectors;

function hexBytes(hex: string): Uint8Array {
  return Uint8Array.from(hex.match(/../g) ?? [], (pair) => Number.parseInt(pair, 16));
}

function bytesHex(bytes: Uint8Array): string {
  return Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("");
}

function body(row: Row): string | Uint8Array {
  return row.hex === undefined ? vectorBody(row.encoded ?? "", row.splice) : hexBytes(row.hex);
}

interface Codec {
  readonly maxBytes: number;
  readonly decode: (row: Row) => unknown;
  readonly encode: (value: unknown, row: Row) => string | Uint8Array;
}

function sourceOf(value: unknown, row: Row): MarkSource {
  const route = parseMarkSubject(row.subject ?? "");
  return { ...(value as MarkSource), owner: route?.owner ?? "", sid: route?.sid ?? "" };
}

const CODECS: Record<MarkWireType, Codec> = {
  MarkSource: {
    maxBytes: MARK_SOURCE_MAX_BYTES,
    decode: (row) => decodeMarkSource(row.subject ?? "", body(row)),
    encode: (value, row) => encodeMarkSource(sourceOf(value, row)),
  },
  MarkRecord: {
    maxBytes: MARK_RECORD_MAX_BYTES,
    decode: (row) => decodeMarkRecord(body(row)),
    encode: (value) => encodeMarkRecord(value as never),
  },
  MarkCopy: {
    maxBytes: MARK_COPY_MAX_BYTES,
    decode: (row) => decodeMarkCopy(body(row)),
    encode: (value) => encodeMarkCopy(value as never),
  },
  MarkEnd: {
    maxBytes: MARK_END_MAX_BYTES,
    decode: (row) => decodeMarkEnd(body(row)),
    encode: (value) => encodeMarkEnd(value as never),
  },
  EndAnswered: {
    maxBytes: END_ANSWERED_MAX_BYTES,
    decode: (row) => decodeEndAnswered(body(row)),
    encode: (value) => encodeEndAnswered(value as never),
  },
  LaneMessage: {
    maxBytes: LANE_MESSAGE_MAX_BYTES,
    decode: (row) => decodeLaneMessage(body(row)),
    encode: (value) => encodeLaneMessage(value as never),
  },
  MarkHeld: {
    maxBytes: MARK_HELD_MAX_BYTES,
    decode: (row) => decodeMarkHeld(body(row)),
    encode: (value) => encodeMarkHeld(value as never),
  },
  Held: {
    maxBytes: HELD_MAX_BYTES,
    decode: (row) => decodeHeld(body(row)),
    encode: (value) => encodeHeld(value as never),
  },
  IdentityRecord: {
    maxBytes: IDENTITY_RECORD_MAX_BYTES,
    decode: (row) => decodeIdentityRecord(body(row)),
    encode: (value) => encodeIdentityRecord(value as never),
  },
  FanoutIdentityRecord: {
    maxBytes: FANOUT_IDENTITY_RECORD_MAX_BYTES,
    decode: (row) => decodeFanoutIdentityRecord(body(row)),
    encode: (value) => encodeFanoutIdentityRecord(value as never),
  },
  MarksReconciled: {
    maxBytes: MARKS_RECONCILED_MAX_BYTES,
    decode: (row) => decodeMarksReconciled(body(row)),
    encode: (value) => encodeMarksReconciled(value as never),
  },
  ReconcileGen: {
    maxBytes: RECONCILE_GEN_MAX_BYTES,
    decode: (row) => decodeReconcileGen(body(row)),
    encode: (value) => encodeReconcileGen(value as never),
  },
  FanoutFence: {
    maxBytes: MARKS_FANOUT_FENCE_MAX_BYTES,
    decode: (row) => decodeFanoutFence(body(row)),
    encode: (value) => encodeFanoutFence(value as never),
  },
  WakeKeyValue: {
    maxBytes: WAKE_KEY_VALUE_MAX_BYTES,
    decode: (row) => decodeWakeKeyValue(body(row) as Uint8Array),
    encode: (value) => encodeWakeKeyValue(value as never),
  },
  MarksRepairPartition: {
    maxBytes: MARKS_REPAIR_PARTITION_MAX_BYTES,
    decode: (row) => decodeMarksRepairPartition(body(row)),
    encode: (value) => encodeMarksRepairPartition(value as never),
  },
  MarksRepair: {
    maxBytes: MARKS_REPAIR_MAX_BYTES,
    decode: (row) => decodeMarksRepair(body(row)),
    encode: (value) => encodeMarksRepair(value as never),
  },
  MoveBackRequest: {
    maxBytes: MOVE_BACK_REQUEST_MAX_BYTES,
    decode: (row) => decodeMoveBackRequest(body(row)),
    encode: (value) => encodeMoveBackRequest(value as never),
  },
  MoveBackReply: {
    maxBytes: MOVE_BACK_REPLY_MAX_BYTES,
    decode: (row) => decodeMoveBackReply(body(row)),
    encode: (value) => encodeMoveBackReply(value as never),
  },
};

function encodedText(encoded: string | Uint8Array): string {
  return typeof encoded === "string" ? encoded : bytesHex(encoded);
}

function rowText(row: Row): string {
  return row.hex ?? row.encoded ?? "";
}

const ENCODER_WRITES: Partial<Record<MarkWireType, readonly string[]>> = {
  MarkSource: ["v", "kind"],
  MarkEnd: ["v"],
  EndAnswered: ["v"],
  LaneMessage: ["v"],
  MoveBackRequest: ["op"],
};

function refusedValue(type: MarkWireType, row: Row): unknown {
  if (row.hex !== undefined || row.splice !== undefined || row.encoded === undefined) {
    return undefined;
  }
  if ((ENCODER_WRITES[type] ?? []).some((field) => row.reason === `missing field ${field}`)) {
    return undefined;
  }
  let value: Record<string, unknown>;
  try {
    value = JSON.parse(row.encoded);
  } catch {
    return undefined;
  }
  if (type === "Held" && Object.keys(value).length === 0) return undefined;
  if (row.subject === undefined) return value;
  if (parseMarkSubject(row.subject) === undefined || "owner" in value || "sid" in value) {
    return undefined;
  }
  return value;
}

function sizeOf(row: Row): number {
  return row.hex === undefined ? textBytes(row.encoded ?? "").length : row.hex.length / 2;
}

describe("TestEveryMarkVectorRoundTrips", () => {
  test("marks.json holds one table for each type of MARK_WIRE_TYPES, each with valid and refused rows", () => {
    expect(Object.keys(vectors.types).sort()).toEqual([...MARK_WIRE_TYPES].sort());
    for (const type of MARK_WIRE_TYPES) {
      expect(vectors.types[type]?.valid.length ?? 0).toBeGreaterThan(0);
      expect(vectors.types[type]?.refused.length ?? 0).toBeGreaterThan(0);
    }
  });

  for (const type of MARK_WIRE_TYPES) {
    const table = vectors.types[type] ?? { valid: [], refused: [] };
    const codec = CODECS[type];

    describe(type, () => {
      for (const row of table.valid) {
        test(`valid: ${row.name}`, () => {
          const decoded = codec.decode(row);
          expect(encodedText(codec.encode(decoded, row))).toBe(rowText(row));
        });
      }
      for (const row of table.refused) {
        test(`refused at decode: ${row.name}`, () => {
          let refusal: unknown;
          try {
            codec.decode(row);
          } catch (error) {
            refusal = error;
          }
          if (!(refusal instanceof Error)) throw new Error(`taken: ${row.name}`);
          expect(refusal.message).toContain(row.reason ?? "");
          expect(refusal.message).toContain(row.field ?? "");
          if (row.error === "bad_publication_id") {
            expect(refusal).toBeInstanceOf(BadPublicationIdError);
          } else {
            expect(refusal).not.toBeInstanceOf(BadPublicationIdError);
          }
        });
        const value = refusedValue(type, row);
        if (value !== undefined) {
          test(`refused at encode: ${row.name}`, () => {
            if (row.reason === undefined) {
              expect(() => codec.encode(value, row)).toThrow();
            } else {
              expect(() => codec.encode(value, row)).toThrow(row.reason);
            }
          });
        }
      }
    });
  }

  describe("a current ended state holds the record's N", () => {
    const row = vectors.types.MarkRecord?.valid.find(
      (candidate) => candidate.name === "an ended mark with its snapshot"
    );
    const record = JSON.parse(row?.encoded ?? "") as MarkRecord;
    if (!("ended" in record.state)) throw new Error("the valid row holds no ended state");
    const ended = record.state.ended;

    for (const endCase of ["a", "b", "c", "m"] as const) {
      for (const endedN of [2, 4]) {
        const mismatched: MarkRecord = {
          ...record,
          state: { ended: { ...ended, case: endCase, n: endedN } },
        };
        const copy = { record: mismatched };

        test(`case ${endCase}, ended N ${endedN}: refused at record decode`, () => {
          expect(() => decodeMarkRecord(JSON.stringify(mismatched))).toThrow("state.ended.n");
        });

        test(`case ${endCase}, ended N ${endedN}: refused at record encode`, () => {
          expect(() => encodeMarkRecord(mismatched)).toThrow("state.ended.n");
        });

        test(`case ${endCase}, ended N ${endedN}: refused at copy decode`, () => {
          expect(() => decodeMarkCopy(JSON.stringify(copy))).toThrow("state.ended.n");
        });

        test(`case ${endCase}, ended N ${endedN}: refused at copy encode`, () => {
          expect(() => encodeMarkCopy(copy)).toThrow("state.ended.n");
        });
      }
    }
  });

  test("a publication_id that is not 32 lowercase hexadecimal characters keeps the subject's owner and session and the body's other fields", () => {
    const rows = vectors.types.MarkSource?.refused.filter(
      (row) => row.error === "bad_publication_id"
    );
    expect(rows?.length ?? 0).toBeGreaterThanOrEqual(4);
    for (const row of rows ?? []) {
      let refusal: unknown;
      try {
        CODECS.MarkSource.decode(row);
      } catch (error) {
        refusal = error;
      }
      if (!(refusal instanceof BadPublicationIdError)) {
        throw new Error(`${row.name}: refused as ${String(refusal)}`);
      }
      const sent = JSON.parse(row.encoded ?? "{}") as Pick<
        MarkSource,
        "actor" | "n" | "binding_generation" | "host"
      >;
      expect(refusal.owner).toBe("legion");
      expect(refusal.sid).toBe("ses_mark_a");
      expect(refusal.mark).toEqual({
        actor: sent.actor,
        n: sent.n,
        binding_generation: sent.binding_generation,
        host: sent.host,
      });
    }
  });

  test("an encoder refuses a text with no UTF-8 encoding", () => {
    const record = decodeMarkRecord(vectors.types.MarkRecord?.valid[0]?.encoded ?? "");
    expect(() => encodeMarkRecord({ ...record, title: "a\ud800b" })).toThrow();
    const source = decodeMarkSource(
      vectors.types.MarkSource?.valid[0]?.subject ?? "",
      vectors.types.MarkSource?.valid[0]?.encoded ?? ""
    );
    expect(() => encodeMarkSource({ ...source, host: "\udc00" })).toThrow();
  });

  test("an encoder refuses a wake-key that is not 32 bytes", () => {
    for (const length of [0, 31, 33]) {
      expect(() =>
        encodeWakeKeyValue({ key: new Uint8Array(length), first_wake_owed: true })
      ).toThrow();
    }
  });

  test("each LaneMsgID form gives its vector's id at its inputs, which ParseLaneMsgID reads back", () => {
    expect(vectors.lane_msg_ids.length).toBeGreaterThanOrEqual(11);
    const ids = new Map<string, string>();
    for (const row of vectors.lane_msg_ids) {
      const id = laneMsgId(hexBytes(row.key), row.kind, row.inputs);
      expect([row.name, id]).toEqual([row.name, row.id]);
      expect(parseLaneMsgId(id)).toEqual({ kind: row.kind, part: id.split(":")[2] });
      ids.set(row.name, id);
    }
    const pairs = vectors.lane_msg_ids.filter((row) => row.distinct_from !== undefined);
    expect(pairs.length).toBeGreaterThanOrEqual(2);
    for (const row of pairs) {
      expect(ids.has(row.distinct_from ?? "")).toBe(true);
      expect(ids.get(row.name)).not.toBe(ids.get(row.distinct_from ?? ""));
    }
    for (const row of vectors.lane_msg_id_refused) {
      expect([row.name, parseLaneMsgId(row.id)]).toEqual([row.name, undefined]);
    }
  });

  test("ParseMarkSubject takes the owner form alone", () => {
    for (const row of vectors.mark_subjects.valid) {
      expect(parseMarkSubject(row.subject)).toEqual({ owner: row.owner, sid: row.sid });
      expect(markSubject(row.owner, row.sid)).toBe(row.subject);
    }
    for (const row of vectors.mark_subjects.refused) {
      expect([row.name, parseMarkSubject(row.subject)]).toEqual([row.name, undefined]);
    }
  });

  test("ParseEndKey takes an owner's end key and an operator's", () => {
    for (const row of vectors.end_keys.valid) {
      expect(parseEndKey(row.key)).toEqual({
        owner: row.owner,
        sid: row.sid,
        operator: row.operator,
      });
      expect(endKey(row.owner, row.sid, row.operator)).toBe(row.key);
    }
    for (const row of vectors.end_keys.refused) {
      expect([row.name, parseEndKey(row.key)]).toEqual([row.name, undefined]);
    }
  });
});

describe("TestMarkRecordMaxBytesIsTheLargestVector", () => {
  for (const type of MARK_WIRE_TYPES) {
    test(`${type}'s MaxBytes is its largest vector's size`, () => {
      const valid = vectors.types[type]?.valid ?? [];
      const largest = valid.filter((row) => row.largest === true);
      expect(largest.length).toBe(1);
      expect(sizeOf(largest[0] as Row)).toBe(CODECS[type].maxBytes);
      for (const row of valid) expect(sizeOf(row)).toBeLessThanOrEqual(CODECS[type].maxBytes);
    });
  }
});

describe("TestAnOwnerFormWakeNamesOnlyTheSessionAndTime", () => {
  const rows = vectors.types.LaneMessage?.refused.filter((row) => row.wake_field !== undefined);

  test("a wake naming a position, a project or a role, or any other field, is refused", () => {
    expect(rows?.map((row) => row.wake_field).sort()).toEqual(
      ["contexts", "position", "project", "role"].sort()
    );
    for (const row of rows ?? []) {
      expect(() => CODECS.LaneMessage.decode(row)).toThrow(row.wake_field);
    }
  });

  test("a wake decodes to its session and oldest waiting time alone", () => {
    const row = vectors.types.LaneMessage?.valid.find((r) => r.encoded?.includes("marked_mail"));
    expect(decodeLaneMessage(row?.encoded ?? "")).toEqual({
      marked_mail: { session: "ses_mark_a", oldest_waiting_at: "2026-12-24T10:00:00.123456789Z" },
    });
  });
});

describe("TestARecordWithNoVisibilityReadsUnknown", () => {
  const rows = vectors.types.MarkRecord?.valid ?? [];

  test("a record with no visibility decodes, reads unknown and encodes with none", () => {
    const row = rows.find((r) => !r.encoded?.includes('"visibility"')) as Row;
    const record: MarkRecord = decodeMarkRecord(row.encoded ?? "");
    expect(record.visibility).toBeUndefined();
    expect(markRecordVisibility(record)).toEqual({ unknown: {} });
    expect(encodeMarkRecord(record)).toBe(row.encoded ?? "");
  });

  test("an empty project list reads as an empty list, never as unknown", () => {
    const row = rows.find((r) => r.encoded?.includes('"visibility":{"projects":[]}')) as Row;
    expect(markRecordVisibility(decodeMarkRecord(row.encoded ?? ""))).toEqual({ projects: [] });
  });
});

function roleId(row: RoleLaneIdRow): string {
  const key = hexBytes(row.key);
  switch (row.operation) {
    case "nonewaits":
      return roleNoneWaitsMsgId(
        key,
        row.session,
        row.lane,
        row.n,
        row.order as number,
        row.lease_stream_id as string
      );
    case "wake":
      return roleWakeMsgId(
        key,
        row.session,
        row.lane,
        row.n,
        row.oldest_publication_digest as string
      );
    case "unmatched":
      return roleUnmatchedWakeMsgId(key, row.session, row.lane, row.n);
    case "restore":
      return roleRestoreWakeMsgId(key, row.session, row.lane, row.n, row.interval_index as number);
  }
}

describe("TestRoleOwnerLaneMessages", () => {
  for (const row of vectors.types.LaneMessage?.valid ?? []) {
    const { v: _, ...message } = JSON.parse(row.encoded ?? "");
    if (!("nonewaits" in message || "wake" in message)) continue;
    test(row.name, () => {
      expect(decodeLaneMessage(body(row))).toEqual(message);
    });
  }

  for (const row of vectors.role_lane_msg_ids) {
    test(row.name, () => {
      const id = roleId(row);
      const kind = row.operation === "nonewaits" ? "nonewaits" : "wake";
      expect(id).toBe(row.id);
      expect(parseLaneMsgId(id)).toEqual({ kind, part: row.id.split(":")[2] });
      if (row.distinct_from !== undefined) {
        const other = vectors.role_lane_msg_ids.find(
          (candidate) => candidate.name === row.distinct_from
        );
        expect(other).toBeDefined();
        expect(id).not.toBe(roleId(other as RoleLaneIdRow));
      }
    });
  }

  for (const row of vectors.role_lane_msg_id_refused) {
    test(row.name, () => {
      const from = vectors.role_lane_msg_ids.find((candidate) => candidate.name === row.from);
      expect(from).toBeDefined();
      expect(() => roleId({ ...from, ...row.change } as RoleLaneIdRow)).toThrow();
    });
  }
});
