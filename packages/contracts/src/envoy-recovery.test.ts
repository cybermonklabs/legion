import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import {
  CATCHUP_BUCKET_RECOVERY_RECORD_MAX_BYTES,
  CATCHUP_RECOVERY_ID_MAX_BYTES,
  CATCHUP_RECOVERY_METADATA_PREFIX,
  CATCHUP_RECOVERY_RECORD_MAX_BYTES,
} from "./envoy-catchup";
import {
  type CatchupRecoveryRecord,
  decodeCatchup,
  decodeCatchupRecoveryRecord,
  encodeCatchup,
} from "./envoy-catchup-codec";
import { isStreamId, JSON_SEQUENCE_MAX, STREAM_ID_MAX_BYTES } from "./envoy-native-frames";

function vectors<T>(name: string): T {
  return JSON.parse(
    readFileSync(
      path.join(import.meta.dir, `../../envoy/listenerwire/testdata/catchup/${name}.json`),
      "utf8"
    )
  ) as T;
}

test("a recovery record keeps the unversioned fan-out form", () => {
  const text =
    '{"recovery_id":"restore-1","previous_stream_id":"old","stream_id":"new","restored_through":40}';
  expect(encodeCatchup("CatchupRecoveryRecord", decodeCatchup("CatchupRecoveryRecord", text))).toBe(
    text
  );
});

interface ChainRow {
  name: string;
  stream: string;
  identity: string;
  metadata: Record<string, string>;
  restore?: {
    RecoveryID: string;
    From: string;
    To: string;
    RestoredThrough: number;
    Epoch?: number;
    SyncCompleted?: boolean;
    ReplacedStreamID?: string;
    LandedThrough?: number;
    StartedAt?: string;
    ChainCut?: boolean;
  };
}

// The Go walk consumes this same metadata, including its two-restore history and bucket facts.
// TypeScript checks each entry through the public key-aware decoder, not a second schema.
test("the shared chain metadata decodes through the stream-specific recovery contract", () => {
  const file = vectors<{ valid: ChainRow[]; refused: ChainRow[] }>("RecoveryChain");
  for (const row of file.valid) {
    for (const [key, text] of Object.entries(row.metadata)) {
      if (!key.startsWith(CATCHUP_RECOVERY_METADATA_PREFIX)) continue;
      const record = decodeCatchupRecoveryRecord(row.stream, key, text);
      expect(key).toBe(CATCHUP_RECOVERY_METADATA_PREFIX + record.stream_id);
      if (record.stream_id !== row.identity || row.restore === undefined) continue;
      expect(record.recovery_id).toBe(row.restore.RecoveryID);
      expect(record.previous_stream_id).toBe(row.restore.From);
      expect(record.restored_through).toBe(row.restore.RestoredThrough);
      if ("epoch" in record) {
        expect<unknown>(record.epoch).toBe(row.restore.Epoch);
        expect<unknown>(record.sync_completed).toBe(row.restore.SyncCompleted);
        expect<unknown>(record.replaced_stream_id).toBe(row.restore.ReplacedStreamID);
        expect<unknown>(record.landed_through).toBe(row.restore.LandedThrough);
        expect<unknown>(record.started_at).toBe(row.restore.StartedAt);
        expect<unknown>(record.chain_cut).toBe(row.restore.ChainCut);
      }
    }
  }
  // Current identity belongs to the Go chain constructor, not the per-entry TypeScript decoder.
  for (const row of file.refused.filter((row) => isStreamId(row.identity))) {
    for (const [key, text] of Object.entries(row.metadata)) {
      expect(() => decodeCatchupRecoveryRecord(row.stream, key, text), row.name).toThrow();
    }
  }
});

/** The bucket's fields after the four of each stream's record, each at its longest: false is the
 *  longer boolean. */
const LONGEST_BUCKET_FACTS = {
  epoch: JSON_SEQUENCE_MAX,
  sync_completed: false,
  replaced_stream_id: "r".repeat(STREAM_ID_MAX_BYTES),
  landed_through: JSON_SEQUENCE_MAX,
  started_at: "2999-12-31T23:59:59.999999999Z",
  chain_cut: false,
};

type BoundaryRow = {
  name: string;
  unit: string;
  repeat: number;
} & ({ valid: true; encoded_bytes: number } | { valid: false });

test("shared recovery Unicode and escaping boundaries use UTF-8 bytes and the real encoders", () => {
  const file = vectors<{ valid: BoundaryRow[]; refused: BoundaryRow[] }>("RecoveryBoundaries");
  for (const row of [...file.valid, ...file.refused]) {
    const record: CatchupRecoveryRecord = {
      recovery_id: row.unit.repeat(row.repeat),
      previous_stream_id: "a".repeat(STREAM_ID_MAX_BYTES),
      stream_id: "b".repeat(STREAM_ID_MAX_BYTES),
      restored_through: JSON_SEQUENCE_MAX,
    };
    if (!row.valid) {
      expect(() => encodeCatchup("CatchupRecoveryRecord", record), row.name).toThrow();
      continue;
    }
    const text = encodeCatchup("CatchupRecoveryRecord", record);
    expect(Buffer.byteLength(text), row.name).toBe(row.encoded_bytes);
    expect(decodeCatchup("CatchupRecoveryRecord", text)).toEqual(record);
    for (const sync of [false, true]) {
      const bucket = { ...record, ...LONGEST_BUCKET_FACTS, sync_completed: sync };
      const encoded = encodeCatchup("CatchupBucketRecoveryRecord", bucket);
      expect(Buffer.byteLength(encoded)).toBe(
        row.encoded_bytes +
          CATCHUP_BUCKET_RECOVERY_RECORD_MAX_BYTES -
          CATCHUP_RECOVERY_RECORD_MAX_BYTES -
          (sync ? 1 : 0)
      );
      expect(decodeCatchup("CatchupBucketRecoveryRecord", encoded)).toEqual(bucket);
    }
  }
});

test("the largest recovery records encode to their stated canonical maxima", () => {
  const record: CatchupRecoveryRecord = {
    recovery_id: '"'.repeat(CATCHUP_RECOVERY_ID_MAX_BYTES),
    previous_stream_id: "a".repeat(STREAM_ID_MAX_BYTES),
    stream_id: "b".repeat(STREAM_ID_MAX_BYTES),
    restored_through: JSON_SEQUENCE_MAX,
  };
  const ordinary = encodeCatchup("CatchupRecoveryRecord", record);
  expect(Buffer.byteLength(ordinary)).toBe(CATCHUP_RECOVERY_RECORD_MAX_BYTES);
  const bucket = encodeCatchup("CatchupBucketRecoveryRecord", {
    ...record,
    ...LONGEST_BUCKET_FACTS,
  });
  expect(Buffer.byteLength(bucket)).toBe(CATCHUP_BUCKET_RECOVERY_RECORD_MAX_BYTES);
  console.info(
    `recovery encoded maxima: ordinary=${Buffer.byteLength(ordinary)}, bucket=false:${Buffer.byteLength(bucket)}, bucket=true:${Buffer.byteLength(bucket) - 1}`
  );
  // No new whole-record input limit: whitespace and ignored extension fields remain compatible.
  expect(decodeCatchup("CatchupRecoveryRecord", `${" ".repeat(1000)}${ordinary}`)).toEqual(record);
  expect(() =>
    encodeCatchup("CatchupRecoveryRecord", { ...record, stream_id: `${record.stream_id}x` })
  ).toThrow();
  expect(() =>
    encodeCatchup("CatchupRecoveryRecord", {
      ...record,
      previous_stream_id: `${record.previous_stream_id}x`,
    })
  ).toThrow();
  expect(() =>
    encodeCatchup("CatchupRecoveryRecord", { ...record, restored_through: JSON_SEQUENCE_MAX + 1 })
  ).toThrow();
});

test("an ordinary recovery encoder refuses bucket-only facts before projecting fields", () => {
  const record: CatchupRecoveryRecord = {
    recovery_id: "r",
    previous_stream_id: "old",
    stream_id: "new",
    restored_through: 1,
  };
  for (const facts of [{ epoch: 1 }, { sync_completed: false }]) {
    const ordinaryWithBucketFacts = { ...record, ...facts };
    expect(() => encodeCatchup("CatchupRecoveryRecord", ordinaryWithBucketFacts)).toThrow();
  }
});
