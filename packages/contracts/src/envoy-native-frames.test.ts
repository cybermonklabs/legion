import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { PROJECT_KEY_PATTERN } from "./dispatch-tools-constants";
import {
  type CoveredCopyState,
  currentHistorySeq,
  gapDigest,
  gapLossRecordKey,
  gapRangeDigest,
  SEQUENCE_MAX,
} from "./envoy-native-digest";
import {
  buildFanoutMarkerHeader,
  buildServiceFrame,
  type CatchupGap,
  copyHeaderFits,
  copyHeaderMaxBytes,
  decodeCatchupGap,
  decodeFrame,
  encodeStoredReadPage,
  FANOUT_COPY_HEADER_BASE_BYTES,
  FANOUT_COPY_TTL,
  FANOUT_MSG_ID_PREFIX,
  type FanoutMarkerInput,
  type FanoutMarkerKind,
  type FrameRefusal,
  fanoutCopyHeaderMaxBytes,
  fanoutMarkerId,
  formatMailboxPredecessor,
  formatNatsTimeStamp,
  headerBlockBytes,
  isGapContextHeader,
  isGapLossHeader,
  JETSTREAM_HEADER_MAX_BYTES,
  MAILBOX_PREDECESSOR_HEADER,
  MAILBOX_PREDECESSOR_TIME_MAX_MS,
  mailboxMaxMsgSize,
  NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES,
  PROJECT_KEY_MAX_BYTES,
  parseMailboxPredecessor,
  parseNatsTimeStamp,
  REPUBLISH_HEADER_GROWTH_BYTES,
  ROLE_COPY_HEADER_MAX_BYTES,
  ROLE_SERVICE_FRAME_HEADER_MAX_BYTES,
  republishedFrameMaxBytes,
  SESSION_CONTEXTS_HEADER,
  SESSION_CONTEXTS_MAX_IDS,
  SESSION_SERVICE_FRAME_HEADER_BASE_BYTES,
  type ServiceFrameInput,
  STORED_READ_PAGE_METADATA_MAX_BYTES,
  type StoredReadPage,
  serviceFrameHeaderMaxBytes,
  serviceFrameMaxBytes,
  storedReadItemBytes,
  storedReadItemMaxBytes,
  storedReadPageBudgetBytes,
  storedReadPageTake,
} from "./envoy-native-frames";
import {
  ENVOY_NATIVE_SESSION_ID_MAX_BYTES,
  mailboxFenceSubject,
  sessionMailboxSubject,
} from "./envoy-native-subjects";
import { SUBJECT_MAX_BYTES } from "./subject";

// fixtures/envoy-native/frames.json and fixtures/envoy-native/budgets.json, which the Go twin runs
// too (packages/envoy/listenerwire/native/frames_vectors_test.go and budgets_vectors_test.go), so
// the two frame builders, decoders, gap digests and budgets cannot drift apart. A vector's
// sequences are decimal strings, since a JSON number holds no 64-bit sequence exactly.
function read<T>(name: string): T {
  return JSON.parse(
    readFileSync(path.join(import.meta.dir, `../fixtures/envoy-native/${name}`), "utf8")
  ) as T;
}

type Pair = [string, string];
type StoredVector = { subject: string; sequence: string; stored_at_ns: string; headers: Pair[] };
type BuildVector = {
  name: string;
  input: {
    kind: "catchup" | "role";
    stored: StoredVector;
    read_stream_id: string;
    request_id?: string;
    last_sequence?: string;
    retention_gap?: boolean;
    withheld?: boolean;
    holder?: string;
    holder_generation?: string;
    holder_epoch?: string;
  };
  headers?: Pair[];
  refused?: FrameRefusal;
};
type GapVector = { name: string; role_mailbox_subject: string; mailbox_stream_id: string };
/** A fan-out marker's builder input as a vector writes it, each sequence a decimal string. */
type FanoutMarkerVector = {
  kind: string;
  mailbox_subject: string;
  mailbox_stream_id: string;
  source_stream_id?: string;
  source_seq?: string;
  registration_origin?: string;
  registration_revision?: string;
  notifications_stream_id?: string;
  recovery_id?: string;
  gap_stream_id?: string;
  gap_first_seq?: string;
  gap_context?: string;
  gap_loss?: string;
  fence_partition: string;
  fence_seq: string;
  expected_seq?: string;
  nonce?: string;
};

const frames = read<{
  builds: BuildVector[];
  decodes: { name: string; headers: Pair[]; frame?: unknown; refused?: FrameRefusal }[];
  same_gap_digest: string[][];
  distinct_gap_digests: string[][];
  gap_digests: (GapVector & { covered_seq: string; digest: string })[];
  range_digests: (GapVector & { from: string; through: string; digest?: string; refused?: true })[];
  current_history: (GapVector & {
    covered: {
      seq: string;
      copy: CoveredCopyState;
      recovered_through?: string;
      lost_marker_seq?: string;
    };
    current_seq?: string;
    digest?: string;
    refused?: true;
  })[];
  catchup_gaps: { name: string; gap: string; decoded?: unknown; refused?: true }[];
  gap_marker_headers: { name: string; header: string; value: string; ok: boolean }[];
  gap_loss_record_keys: { name: string; loss: string; key?: string; refused?: true }[];
  session_service_frame_header_base_bytes: number;
  role_service_frame_header_max_bytes: number;
  service_frame_header_bounds: { context_cap: number; service_frame_header_max_bytes: number }[];
  fanout_markers: {
    name: string;
    input: FanoutMarkerVector;
    id: string;
    headers: Pair[];
    republish: Pair[];
    frame: unknown;
  }[];
  fanout_marker_ids: { name: string; input: FanoutMarkerVector; id: string }[];
  fanout_marker_refusals: { name: string; input: FanoutMarkerVector }[];
  fanout_marker_frame_refusals: {
    name: string;
    marker: string;
    headers: Pair[];
    refused: FrameRefusal;
  }[];
  mailbox_predecessors: {
    name: string;
    value: string;
    seq?: string;
    unix_ms?: string;
    refused?: true;
  }[];
}>("frames.json");

const budgets = read<{
  fanout_copy_header_base_bytes: number;
  role_copy_header_max_bytes: number;
  session_contexts_max_ids: number;
  copy_header_bounds: {
    context_cap: number;
    fanout_copy_header_max_bytes: number;
    copy_header_max_bytes: number;
    service_frame_header_max_bytes: number;
  }[];
  republish_header_growth_bytes: number;
  session_service_frame_header_base_bytes: number;
  role_service_frame_header_max_bytes: number;
  jetstream_header_max_bytes: number;
  stored_read_page_metadata_max_bytes: number;
  header_blocks: {
    name: string;
    context_cap: number;
    headers: Pair[];
    bytes: number;
    fits: boolean;
  }[];
  stages: {
    source_limit: number;
    context_cap: number;
    mailbox_max_msg_size: number;
    republished_frame_max_bytes: number;
    service_frame_max_bytes: number;
    stored_read_item_max_bytes: number;
    stored_read_page_budget_bytes: number;
  }[];
  largest_source_limits: {
    budget: string;
    context_cap?: number;
    source_limit: number;
    bytes: number;
  }[];
  pages: {
    name: string;
    page: {
      stream_id: string;
      messages: { seq: string; subject: string; stored_at_ns: string; envelope_base64: string }[];
      next_seq: string;
      gap: { kind: CatchupGap["kind"]; first_seq: string } | null;
      bound_ended: boolean;
    };
    encoded: string;
    item_bytes: number[];
  }[];
  takes: {
    name: string;
    item_bytes: number[];
    budget_bytes: number;
    max_items: number;
    taken: number;
  }[];
}>("budgets.json");

// A decoded value as a vector writes it: each bigint a decimal string.
function asVector(value: unknown): unknown {
  return JSON.parse(
    JSON.stringify(value, (_key, item) => (typeof item === "bigint" ? item.toString() : item))
  );
}

function serviceFrameInput(vector: BuildVector): ServiceFrameInput {
  const { input } = vector;
  const stored = {
    subject: input.stored.subject,
    sequence: BigInt(input.stored.sequence),
    storedAtNs: BigInt(input.stored.stored_at_ns),
    headers: input.stored.headers,
  };
  if (input.kind === "catchup") {
    return {
      kind: "catchup",
      stored,
      readStreamId: input.read_stream_id,
      requestId: input.request_id as string,
      lastSequence: BigInt(input.last_sequence as string),
      retentionGap: input.retention_gap === true,
      withheld: input.withheld === true,
    };
  }
  return {
    kind: "role",
    stored,
    readStreamId: input.read_stream_id,
    holder: input.holder as string,
    holderGeneration: BigInt(input.holder_generation as string),
    holderEpoch: BigInt(input.holder_epoch as string),
    withheld: input.withheld === true,
  };
}

/** A vector's fan-out marker input in the builder's own spelling, each sequence a bigint. A kind
 *  the builder does not take is handed to it as it stands, for it to refuse. */
function fanoutMarkerInput(vector: FanoutMarkerVector): FanoutMarkerInput {
  const seq = (text: string | undefined) => (text === undefined ? undefined : BigInt(text));
  return {
    kind: vector.kind as FanoutMarkerKind,
    mailboxSubject: vector.mailbox_subject,
    mailboxStreamId: vector.mailbox_stream_id,
    sourceStreamId: vector.source_stream_id,
    sourceSeq: seq(vector.source_seq),
    registrationOrigin: vector.registration_origin,
    registrationRevision: seq(vector.registration_revision),
    notificationsStreamId: vector.notifications_stream_id,
    recoveryId: vector.recovery_id,
    gapStreamId: vector.gap_stream_id,
    gapFirstSeq: seq(vector.gap_first_seq),
    gapContext: vector.gap_context,
    gapLoss: vector.gap_loss,
    fencePartition: BigInt(vector.fence_partition),
    fenceSeq: BigInt(vector.fence_seq),
    expectedSeq: seq(vector.expected_seq),
    nonce: vector.nonce,
  };
}

/** The `Nats-Msg-Id` fan-out stores a marker of `id` under, with `:<nonce>` on a re-store. */
function msgIdOf(id: string, nonce: string | undefined): string {
  return `${FANOUT_MSG_ID_PREFIX}${id}${nonce === undefined ? "" : `:${nonce}`}`;
}

/** `headers` without `Envoy-Source-Stream-Id` and `Envoy-Source-Seq`. */
function withoutSourceLines(headers: readonly Pair[]): Pair[] {
  return headers.filter(
    ([name]) => name !== "Envoy-Source-Stream-Id" && name !== "Envoy-Source-Seq"
  );
}

/** How many context ids a header block's `Envoy-Session-Contexts` names, 0 for none. */
function contextIdsOf(headers: readonly Pair[]): number {
  const value = headers.find(([name]) => name === SESSION_CONTEXTS_HEADER)?.[1];
  return value === undefined ? 0 : value.split(",").length;
}

function gapDigestOf(name: string): string {
  const vector = frames.decodes.find((candidate) => candidate.name === name);
  const result = decodeFrame(vector?.headers ?? []);
  if (
    !result.ok ||
    result.value.item.type !== "gap" ||
    result.value.item.gap.digest === undefined
  ) {
    throw new Error(`${name} decodes to no role gap`);
  }
  return result.value.item.gap.digest;
}

function base64Bytes(text: string): Uint8Array {
  return Uint8Array.from(atob(text), (character) => character.charCodeAt(0));
}

// Each section held at least this many rows when this was written: a read that finds a handful,
// or none, passes while covering nothing.
const least = {
  builds: 31,
  decodes: 124,
  gap_digests: 5,
  range_digests: 8,
  current_history: 9,
  catchup_gaps: 17,
  gap_marker_headers: 14,
  gap_loss_record_keys: 5,
  fanout_markers: 8,
  fanout_marker_ids: 36,
  fanout_marker_refusals: 43,
  fanout_marker_frame_refusals: 3,
} as const;

for (const [section, count] of Object.entries(least)) {
  test(`the shared frame fixture's ${section} section holds its rows`, () => {
    expect(frames[section as keyof typeof least].length).toBeGreaterThanOrEqual(count);
  });
}

describe("buildServiceFrame", () => {
  for (const vector of frames.builds) {
    test(`${vector.name}: ${vector.refused ? "refused" : "built byte for byte"}`, () => {
      const result = buildServiceFrame(serviceFrameInput(vector));
      if (vector.refused !== undefined) {
        expect(result).toEqual({ ok: false, refusal: vector.refused });
        return;
      }
      expect(result).toEqual({ ok: true, value: vector.headers ?? [] });
      const headers = vector.headers as Pair[];
      // A frame keeps the bound of the cap its copy's Envoy-Session-Contexts was written under.
      expect(headerBlockBytes(headers)).toBeLessThanOrEqual(
        serviceFrameHeaderMaxBytes(Math.max(contextIdsOf(headers), 1))
      );
      // The stamp is the read stream's, never the stored copy's.
      expect(headers).toContainEqual(["Envoy-Mailbox-Stream-Id", vector.input.read_stream_id]);
      const decoded = decodeFrame(headers);
      expect(decoded.ok).toBe(true);
      if (decoded.ok && vector.input.kind === "role") {
        const stored = vector.input.stored.headers.find(
          ([name]) => name === "Envoy-Role-Predecessor"
        );
        expect(decoded.value.last_sequence.toString()).toBe(stored?.[1] as string);
      }
      if (decoded.ok && vector.input.withheld === true) {
        // A withheld item stands as a gap at its copy's sequence and carries none of the copy's
        // own headers.
        expect(decoded.value.item).toEqual({
          type: "gap",
          gap: { kind: "withheld", first_seq: BigInt(vector.input.stored.sequence) },
        });
        expect(decoded.value).not.toHaveProperty("gap_before");
        const names = headers.map(([name]) => name);
        for (const name of [
          "Envoy-Publication-Digest",
          "Envoy-Origin-Subject",
          "Envoy-Origin-Project",
          "Envoy-Source-Stream-Id",
          "Envoy-Source-Seq",
          "Envoy-Session-Contexts",
        ]) {
          expect(names).not.toContain(name);
        }
      }
    });
  }

  test("the largest service frames are exactly the stated bounds, under JetStream's header limit", () => {
    expect(SESSION_SERVICE_FRAME_HEADER_BASE_BYTES).toBe(
      frames.session_service_frame_header_base_bytes
    );
    expect(ROLE_SERVICE_FRAME_HEADER_MAX_BYTES).toBe(frames.role_service_frame_header_max_bytes);
    for (const bound of frames.service_frame_header_bounds) {
      expect(serviceFrameHeaderMaxBytes(bound.context_cap)).toBe(
        bound.service_frame_header_max_bytes
      );
      expect(bound.service_frame_header_max_bytes).toBeLessThanOrEqual(JETSTREAM_HEADER_MAX_BYTES);
    }
    const built = frames.builds.flatMap((vector) =>
      vector.headers === undefined ? [] : [vector.headers]
    );
    // The largest frame of a role copy carries no contexts; the largest of a session copy but its
    // contexts line carries the read's retention gap and is exactly the base, which counts both of
    // its headers; the largest of a session copy at a cap of 64 is the base and the contexts line
    // of 64 ids, over the role frame's maximum.
    const role = built.filter((headers) => contextIdsOf(headers) === 0);
    expect(Math.max(...role.map(headerBlockBytes))).toBe(ROLE_SERVICE_FRAME_HEADER_MAX_BYTES);
    const sessionBase = built
      .filter((headers) => contextIdsOf(headers) > 0)
      .map((headers) => headers.filter(([name]) => name !== SESSION_CONTEXTS_HEADER));
    expect(Math.max(...sessionBase.map(headerBlockBytes))).toBe(
      SESSION_SERVICE_FRAME_HEADER_BASE_BYTES
    );
    const session = built.filter((headers) => contextIdsOf(headers) === 64);
    expect(session.length).toBeGreaterThanOrEqual(1);
    for (const headers of session) {
      expect(headerBlockBytes(headers)).toBe(serviceFrameHeaderMaxBytes(64));
      expect(serviceFrameHeaderMaxBytes(64)).toBe(
        SESSION_SERVICE_FRAME_HEADER_BASE_BYTES +
          SESSION_CONTEXTS_HEADER.length +
          2 +
          (65 * 64 - 1) +
          2
      );
      expect(serviceFrameHeaderMaxBytes(64)).toBeGreaterThan(ROLE_SERVICE_FRAME_HEADER_MAX_BYTES);
    }
  });
});

describe("decodeFrame", () => {
  for (const vector of frames.decodes) {
    test(`${vector.name}: ${vector.refused ? `refused, ${vector.refused.reason} ${vector.refused.header}` : "decoded"}`, () => {
      const result = decodeFrame(vector.headers);
      if (vector.refused !== undefined) {
        expect(result).toEqual({ ok: false, refusal: vector.refused });
        return;
      }
      expect(result.ok).toBe(true);
      if (!result.ok) return;
      expect(asVector(result.value)).toEqual(vector.frame);
      // In the vector's field order too: a frame gives the read's retention gap before its copy.
      expect(JSON.stringify(asVector(result.value))).toBe(JSON.stringify(vector.frame));
      // A gap carries nothing a reader could take for a handled message.
      if (result.value.item.type === "gap") {
        expect(result.value.item).not.toHaveProperty("copy");
        expect(result.value.item.gap).not.toHaveProperty("publication_digest");
      }
    });
  }
});

describe("Envoy-Mailbox-Predecessor", () => {
  for (const vector of frames.mailbox_predecessors) {
    test(`${vector.name} is ${vector.refused ? "refused" : "read and written back"}`, () => {
      const parsed = parseMailboxPredecessor(vector.value);
      if (vector.refused) {
        expect(parsed).toBeUndefined();
        return;
      }
      expect(parsed).toEqual({
        seq: BigInt(vector.seq ?? ""),
        unixMs: BigInt(vector.unix_ms ?? ""),
      });
      if (parsed !== undefined) expect(formatMailboxPredecessor(parsed)).toBe(vector.value);
    });
  }

  test("its longest line is 63 bytes, and the writer refuses what the parser refuses", () => {
    const longest = formatMailboxPredecessor({
      seq: SEQUENCE_MAX,
      unixMs: BigInt(MAILBOX_PREDECESSOR_TIME_MAX_MS),
    });
    expect(`${MAILBOX_PREDECESSOR_HEADER}: ${longest}\r\n`.length).toBe(63);
    expect(() => formatMailboxPredecessor({ seq: 0n, unixMs: 0n })).toThrow(RangeError);
    expect(() => formatMailboxPredecessor({ seq: SEQUENCE_MAX + 1n, unixMs: 0n })).toThrow(
      RangeError
    );
    expect(() => formatMailboxPredecessor({ seq: 1n, unixMs: -1n })).toThrow(RangeError);
    expect(() =>
      formatMailboxPredecessor({ seq: 1n, unixMs: BigInt(MAILBOX_PREDECESSOR_TIME_MAX_MS) + 1n })
    ).toThrow(RangeError);
  });

  for (const name of [
    "a republished frame of a session copy, carrying the stored copy's Nats-TTL: 72h",
    "a republished registration marker",
    "a republished term marker",
    "a republished stream_replaced gap marker",
  ]) {
    test(`${name} decodes as the same frame with the header and without it, as a write on a subject that holds no message is stored`, () => {
      const vector = frames.decodes.find((candidate) => candidate.name === name);
      if (vector?.frame === undefined) throw new Error(`no decode vector named ${name}`);
      const sequence = vector.headers.find(([header]) => header === "Nats-Sequence")?.[1];
      if (sequence === undefined) throw new Error(`${name} carries no Nats-Sequence`);
      expect(vector.headers.map(([header]) => header)).not.toContain(MAILBOX_PREDECESSOR_HEADER);
      for (const headers of [
        vector.headers,
        [...vector.headers, [MAILBOX_PREDECESSOR_HEADER, `${BigInt(sequence) - 1n} 1797048000123`]],
      ] as const) {
        const result = decodeFrame(headers);
        expect(result.ok).toBe(true);
        if (!result.ok) return;
        expect(asVector(result.value)).toEqual(vector.frame);
      }
    });
  }
});

describe("a session catch-up frame's retention gap", () => {
  test("is built after the copy's headers and decoded before the copy, first_seq its own sequence", () => {
    const vector = frames.builds.find(
      (candidate) =>
        candidate.input.retention_gap === true &&
        candidate.headers !== undefined &&
        candidate.input.stored.sequence === "42"
    );
    if (vector?.headers === undefined) throw new Error("no build vector of a retention gap frame");
    const sequence = vector.input.stored.sequence;
    expect(vector.headers.slice(-2)).toEqual([
      ["Envoy-Gap-Kind", "retention"],
      ["Envoy-Gap-First-Seq", sequence],
    ]);
    const decoded = decodeFrame(vector.headers);
    if (!decoded.ok) throw new Error(`refused: ${JSON.stringify(decoded.refusal)}`);
    expect(decoded.value.gap_before).toEqual({ kind: "retention", first_seq: BigInt(sequence) });
    expect(decoded.value.item.type).toBe("copy");
    const fields = Object.keys(decoded.value);
    expect(fields.indexOf("gap_before")).toBe(fields.indexOf("item") - 1);
  });
});

// The fan-out marker vectors, which the Go twin runs in TestFanoutMarkerHeaderVectors
// (fanout_marker_vectors_test.go).
describe("buildFanoutMarkerHeader", () => {
  for (const vector of frames.fanout_markers) {
    test(`${vector.name} is built byte for byte and decodes as its kind's marker`, () => {
      const input = fanoutMarkerInput(vector.input);
      const headers = buildFanoutMarkerHeader(input);
      expect(headers).toEqual(vector.headers);
      expect(fanoutMarkerId(input)).toBe(vector.id);
      // The block opens with the lines buildFanoutCopyHeader opens a copy with, a term marker's
      // condition on its own mailbox subject in place of the fence's.
      const condition: [string, string][] =
        input.kind === "term"
          ? [
              ["Nats-Expected-Last-Subject-Sequence", vector.input.expected_seq ?? "0"],
              ["Nats-Expected-Last-Subject-Sequence-Subject", vector.input.mailbox_subject],
            ]
          : [
              ["Nats-Expected-Last-Subject-Sequence", vector.input.fence_seq],
              [
                "Nats-Expected-Last-Subject-Sequence-Subject",
                mailboxFenceSubject(Number(vector.input.fence_partition)),
              ],
            ];
      expect(headers.slice(0, 4)).toEqual([
        ["Nats-TTL", FANOUT_COPY_TTL],
        ["Nats-Msg-Id", msgIdOf(vector.id, vector.input.nonce)],
        ...condition,
      ]);
      expect(copyHeaderFits(headerBlockBytes(headers), 1)).toBe(true);

      const result = decodeFrame([...vector.headers, ...vector.republish]);
      if (!result.ok) throw new Error(`refused: ${JSON.stringify(result.refusal)}`);
      expect(asVector(result.value)).toEqual(vector.frame);
      const { item } = result.value;
      if (input.kind === "registration") {
        expect(item).toEqual({
          type: "marker",
          marker: "registration",
          marker_source: {
            stream_id: input.sourceStreamId as string,
            seq: input.sourceSeq as bigint,
          },
        });
      } else if (input.kind === "rebuild_complete" || input.kind === "term") {
        expect(item).toEqual({ type: "marker", marker: input.kind });
      } else if (input.kind === "context_unknown") {
        expect(item).toEqual({
          type: "gap",
          gap: { kind: "context_unknown", context: input.gapContext, loss: input.gapLoss },
        });
      } else {
        expect(item).toEqual({ type: "gap", gap: { kind: input.kind } });
      }
    });
  }

  test("every kind of marker fan-out writes has a vector", () => {
    expect(new Set(frames.fanout_markers.map((vector) => vector.input.kind))).toEqual(
      new Set([
        "registration",
        "rebuild_complete",
        "term",
        "retention",
        "stream_replaced",
        "repository_withheld",
        "context_unknown",
      ])
    );
  });

  for (const vector of frames.fanout_marker_ids) {
    test(`${vector.name} has its committed id`, () => {
      const input = fanoutMarkerInput(vector.input);
      expect(fanoutMarkerId(input)).toBe(vector.id);
      expect(buildFanoutMarkerHeader(input)[1]).toEqual([
        "Nats-Msg-Id",
        msgIdOf(vector.id, vector.input.nonce),
      ]);
    });
  }

  test("two markers share an id exactly when they differ only in fence, expected sequence, mailbox stream identity and nonce", () => {
    const ids = new Map<string, string>();
    for (const vector of frames.fanout_marker_ids) {
      const { fence_partition, fence_seq, expected_seq, mailbox_stream_id, nonce, ...read } =
        vector.input;
      const key = JSON.stringify(read);
      expect({ name: vector.name, id: ids.get(key) ?? vector.id }).toEqual({
        name: vector.name,
        id: vector.id,
      });
      ids.set(key, vector.id);
    }
    expect(new Set(ids.values()).size).toBe(ids.size);
  });

  for (const vector of frames.fanout_marker_refusals) {
    test(`${vector.name} is refused`, () => {
      expect(() => buildFanoutMarkerHeader(fanoutMarkerInput(vector.input))).toThrow();
    });
  }

  for (const vector of frames.fanout_marker_frame_refusals) {
    test(`${vector.name} is refused for its source alone, ${vector.refused.reason} ${vector.refused.header}`, () => {
      expect(decodeFrame(vector.headers)).toEqual({ ok: false, refusal: vector.refused });
      const base = frames.fanout_markers.find((marker) => marker.name === vector.marker);
      if (base === undefined) throw new Error(`no fan-out marker vector ${vector.marker}`);
      expect(withoutSourceLines(vector.headers)).toEqual(
        withoutSourceLines([...base.headers, ...base.republish])
      );
    });
  }

  // The largest legal context_unknown marker, built with the real builder: the longest session
  // mailbox subject, a fence partition and sequence at 20 digits, a re-store nonce, the longest
  // mailbox stream identity, and Envoy-Gap-Context and Envoy-Gap-Loss at their 64 characters,
  // stored with the Envoy-Mailbox-Predecessor line at its longest that fan-out writes beside the
  // builder's lines. Its header block keeps the copy header bound of the smallest context cap, so
  // with any body up to the least source limit it fits ENVOY_MAILBOXES' max_msg_size as
  // mailboxMaxMsgSize states it; republished, and in a catch-up frame that carries both of its
  // headers, it keeps those frames' bounds too.
  test("the largest context_unknown marker fits ENVOY_MAILBOXES' max_msg_size with both its headers", () => {
    const mailboxSubject = sessionMailboxSubject(
      "s".repeat(ENVOY_NATIVE_SESSION_ID_MAX_BYTES),
      "f".repeat(64)
    );
    const headers = buildFanoutMarkerHeader({
      kind: "context_unknown",
      mailboxSubject,
      mailboxStreamId: "s".repeat(64),
      gapContext: "e".repeat(64),
      gapLoss: "d".repeat(64),
      fencePartition: SEQUENCE_MAX,
      fenceSeq: SEQUENCE_MAX,
      nonce: "c".repeat(32),
    });
    expect(headers.slice(-3)).toEqual([
      ["Envoy-Gap-Kind", "context_unknown"],
      ["Envoy-Gap-Context", "e".repeat(64)],
      ["Envoy-Gap-Loss", "d".repeat(64)],
    ]);
    const stored = [
      ...headers,
      [
        MAILBOX_PREDECESSOR_HEADER,
        formatMailboxPredecessor({
          seq: SEQUENCE_MAX - 1n,
          unixMs: BigInt(MAILBOX_PREDECESSOR_TIME_MAX_MS),
        }),
      ],
    ] as const;
    const bytes = headerBlockBytes(stored);
    const sourceLimit = NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES;
    expect(bytes).toBeLessThanOrEqual(copyHeaderMaxBytes(1));
    expect(bytes + sourceLimit).toBeLessThanOrEqual(mailboxMaxMsgSize(sourceLimit, 1));

    const sequence = SEQUENCE_MAX;
    const storedAtNs = 2n ** 63n - 1n;
    const republished = [
      ...stored,
      ["Nats-Stream", "ENVOY_MAILBOXES"],
      ["Nats-Subject", mailboxSubject],
      ["Nats-Sequence", sequence.toString()],
      ["Nats-Time-Stamp", formatNatsTimeStamp(storedAtNs)],
      ["Nats-Last-Sequence", (sequence - 1n).toString()],
    ] as const;
    const decoded = decodeFrame(republished);
    if (!decoded.ok) throw new Error(`refused: ${JSON.stringify(decoded.refusal)}`);
    expect(decoded.value.item).toEqual({
      type: "gap",
      gap: { kind: "context_unknown", context: "e".repeat(64), loss: "d".repeat(64) },
    });
    expect(headerBlockBytes(republished) + sourceLimit).toBeLessThanOrEqual(
      republishedFrameMaxBytes(sourceLimit, 1)
    );
    const frame = buildServiceFrame({
      kind: "catchup",
      stored: { subject: mailboxSubject, sequence, storedAtNs, headers: stored },
      readStreamId: "s".repeat(64),
      requestId: "b".repeat(32),
      lastSequence: sequence - 1n,
    });
    if (!frame.ok) throw new Error(`refused: ${JSON.stringify(frame.refusal)}`);
    expect(frame.value.slice(-2)).toEqual([
      ["Envoy-Gap-Context", "e".repeat(64)],
      ["Envoy-Gap-Loss", "d".repeat(64)],
    ]);
    expect(headerBlockBytes(frame.value)).toBeLessThanOrEqual(serviceFrameHeaderMaxBytes(1));
  });
});

describe("GapDigest", () => {
  for (const names of frames.same_gap_digest) {
    test(`one message under two gap kinds has one digest: ${names.join(", ")}`, () => {
      expect(new Set(names.map(gapDigestOf)).size).toBe(1);
    });
  }

  for (const names of frames.distinct_gap_digests) {
    test(`gaps of different messages and descriptors have different digests: ${names.length} gaps`, () => {
      expect(new Set(names.map(gapDigestOf)).size).toBe(names.length);
    });
  }

  for (const vector of frames.gap_digests) {
    test(`${vector.name} has its committed scalar digest`, () => {
      expect(
        gapDigest(vector.role_mailbox_subject, vector.mailbox_stream_id, BigInt(vector.covered_seq))
      ).toBe(vector.digest);
    });
  }

  for (const vector of frames.range_digests) {
    test(`${vector.name} ${vector.refused ? "is refused" : "has its committed range digest"}`, () => {
      const digest = () =>
        gapRangeDigest(
          vector.role_mailbox_subject,
          vector.mailbox_stream_id,
          BigInt(vector.from),
          BigInt(vector.through)
        );
      if (vector.refused) {
        expect(digest).toThrow(RangeError);
      } else {
        expect(digest()).toBe(vector.digest as string);
      }
    });
  }

  for (const vector of frames.current_history) {
    test(vector.name, () => {
      const { covered } = vector;
      const seq = () =>
        currentHistorySeq({
          seq: BigInt(covered.seq),
          copy: covered.copy,
          ...(covered.recovered_through === undefined
            ? {}
            : { recoveredThrough: BigInt(covered.recovered_through) }),
          ...(covered.lost_marker_seq === undefined
            ? {}
            : { lostMarkerSeq: BigInt(covered.lost_marker_seq) }),
        });
      if (vector.refused) {
        expect(seq).toThrow(RangeError);
        return;
      }
      expect(seq().toString()).toBe(vector.current_seq as string);
      expect(gapDigest(vector.role_mailbox_subject, vector.mailbox_stream_id, seq())).toBe(
        vector.digest as string
      );
    });
  }

  test("every gap digest differs from every other and from every publication digest", () => {
    const digest = read<{ publication_digests: { digest: string }[] }>("digest.json");
    const gaps = [
      ...frames.gap_digests.map((vector) => vector.digest),
      ...frames.range_digests.flatMap((vector) =>
        vector.digest === undefined ? [] : [vector.digest]
      ),
    ];
    expect(new Set(gaps).size).toBe(gaps.length);
    for (const publication of digest.publication_digests) {
      expect(gaps).not.toContain(publication.digest);
    }
  });
});

// The two headers a context_unknown marker alone carries, each exactly 64 lowercase hexadecimal
// characters, which the Go twin runs in TestGapMarkerHeaderVectors (frames_vectors_test.go).
describe("Envoy-Gap-Context and Envoy-Gap-Loss", () => {
  for (const vector of frames.gap_marker_headers) {
    test(`${vector.header}: ${vector.name} is ${vector.ok ? "taken" : "refused"}`, () => {
      const valid = vector.header === "Envoy-Gap-Context" ? isGapContextHeader : isGapLossHeader;
      expect(valid(vector.value)).toBe(vector.ok);
    });
  }

  test("each header has a taken and a refused vector", () => {
    for (const header of ["Envoy-Gap-Context", "Envoy-Gap-Loss"]) {
      const rows = frames.gap_marker_headers.filter((vector) => vector.header === header);
      expect(new Set(rows.map((vector) => vector.ok))).toEqual(new Set([true, false]));
    }
  });
});

// The loss form of a gap report's record key, which the Go twin runs in TestGapLossRecordKeyVectors
// (frames_vectors_test.go): every mailbox's marker of one loss gives one key, and a later loss of
// the same context another.
describe("gapLossRecordKey", () => {
  for (const vector of frames.gap_loss_record_keys) {
    test(`${vector.name} ${vector.refused ? "is refused" : "has its committed key"}`, () => {
      if (vector.refused) {
        expect(() => gapLossRecordKey(vector.loss)).toThrow(TypeError);
        return;
      }
      expect(gapLossRecordKey(vector.loss)).toBe(vector.key as string);
    });
  }

  test("the markers of one loss in two mailboxes give one key, and their ids differ", () => {
    const markers = frames.fanout_markers.filter(
      (vector) => vector.input.kind === "context_unknown"
    );
    expect(markers.length).toBeGreaterThanOrEqual(2);
    expect(new Set(markers.map((vector) => vector.input.mailbox_subject)).size).toBe(
      markers.length
    );
    expect(new Set(markers.map((vector) => vector.id)).size).toBe(markers.length);
    const keys = markers.map((vector) => {
      const result = decodeFrame([...vector.headers, ...vector.republish]);
      if (
        !result.ok ||
        result.value.item.type !== "gap" ||
        result.value.item.gap.loss === undefined
      ) {
        throw new Error(`${vector.name} decodes to no context_unknown gap`);
      }
      return gapLossRecordKey(result.value.item.gap.loss);
    });
    expect(new Set(keys).size).toBe(1);
  });
});

describe("decodeCatchupGap", () => {
  for (const vector of frames.catchup_gaps) {
    test(`${vector.name} is ${vector.refused ? "refused" : "taken"}`, () => {
      const gap = decodeCatchupGap(vector.gap);
      if (vector.refused) {
        expect(gap).toBeUndefined();
      } else {
        expect(asVector(gap)).toEqual(vector.decoded);
      }
    });
  }
});

describe("Nats-Time-Stamp", () => {
  test("is written as NATS writes a republish's, and read back only in that form", () => {
    for (const [ns, text] of [
      [0n, "1970-01-01T00:00:00Z"],
      [1765492620123400000n, "2025-12-11T22:37:00.1234Z"],
      [1709210096000000001n, "2024-02-29T12:34:56.000000001Z"],
      [2n ** 63n - 1n, "2262-04-11T23:47:16.854775807Z"],
    ] as const) {
      expect(formatNatsTimeStamp(ns)).toBe(text);
      expect(parseNatsTimeStamp(text)).toBe(ns);
    }
    for (const text of [
      "2025-12-11T22:37:00.10Z",
      "2025-12-11T22:37:00.Z",
      "2025-02-29T00:00:00Z",
      "2025-12-11T24:00:00Z",
      "2025-12-11T22:37:60Z",
      "1969-12-31T23:59:59Z",
      "2262-04-11T23:47:16.854775808Z",
      "2025-12-11t22:37:00Z",
    ]) {
      expect(parseNatsTimeStamp(text)).toBeUndefined();
    }
  });
});

describe("the stage budgets", () => {
  test("hold the committed bounds, every header block under JetStream's header limit", () => {
    expect(FANOUT_COPY_HEADER_BASE_BYTES).toBe(budgets.fanout_copy_header_base_bytes);
    expect(ROLE_COPY_HEADER_MAX_BYTES).toBe(budgets.role_copy_header_max_bytes);
    expect(SESSION_CONTEXTS_MAX_IDS).toBe(budgets.session_contexts_max_ids);
    expect(REPUBLISH_HEADER_GROWTH_BYTES).toBe(budgets.republish_header_growth_bytes);
    expect(SESSION_SERVICE_FRAME_HEADER_BASE_BYTES).toBe(
      budgets.session_service_frame_header_base_bytes
    );
    expect(ROLE_SERVICE_FRAME_HEADER_MAX_BYTES).toBe(budgets.role_service_frame_header_max_bytes);
    expect(JETSTREAM_HEADER_MAX_BYTES).toBe(budgets.jetstream_header_max_bytes);
    expect(STORED_READ_PAGE_METADATA_MAX_BYTES).toBe(budgets.stored_read_page_metadata_max_bytes);
    expect(budgets.copy_header_bounds.map((bound) => bound.context_cap)).toContain(
      SESSION_CONTEXTS_MAX_IDS
    );
    for (const bound of budgets.copy_header_bounds) {
      expect(fanoutCopyHeaderMaxBytes(bound.context_cap)).toBe(bound.fanout_copy_header_max_bytes);
      expect(copyHeaderMaxBytes(bound.context_cap)).toBe(bound.copy_header_max_bytes);
      expect(serviceFrameHeaderMaxBytes(bound.context_cap)).toBe(
        bound.service_frame_header_max_bytes
      );
      expect(
        copyHeaderMaxBytes(bound.context_cap) + REPUBLISH_HEADER_GROWTH_BYTES
      ).toBeLessThanOrEqual(JETSTREAM_HEADER_MAX_BYTES);
    }
    // One id more than the largest cap would carry the republished copy past the limit.
    expect(() => fanoutCopyHeaderMaxBytes(SESSION_CONTEXTS_MAX_IDS + 1)).toThrow(RangeError);
    expect(() => fanoutCopyHeaderMaxBytes(0)).toThrow(RangeError);
    expect(
      fanoutCopyHeaderMaxBytes(SESSION_CONTEXTS_MAX_IDS) + 65 + REPUBLISH_HEADER_GROWTH_BYTES
    ).toBeGreaterThan(JETSTREAM_HEADER_MAX_BYTES);
  });

  for (const block of budgets.header_blocks) {
    test(`${block.name} ${block.fits ? "fits" : "fails"} the copy header bound of a context cap of ${block.context_cap}`, () => {
      expect(headerBlockBytes(block.headers)).toBe(block.bytes);
      expect(copyHeaderFits(block.bytes, block.context_cap)).toBe(block.fits);
    });
  }

  for (const stage of budgets.stages) {
    test(`a source limit of ${stage.source_limit} bytes and a context cap of ${stage.context_cap} give each stage its committed budget`, () => {
      expect(mailboxMaxMsgSize(stage.source_limit, stage.context_cap)).toBe(
        stage.mailbox_max_msg_size
      );
      expect(republishedFrameMaxBytes(stage.source_limit, stage.context_cap)).toBe(
        stage.republished_frame_max_bytes
      );
      expect(serviceFrameMaxBytes(stage.source_limit, stage.context_cap)).toBe(
        stage.service_frame_max_bytes
      );
      expect(storedReadItemMaxBytes(stage.source_limit)).toBe(stage.stored_read_item_max_bytes);
      expect(storedReadPageBudgetBytes(stage.source_limit)).toBe(
        stage.stored_read_page_budget_bytes
      );
    });
  }

  // A JavaScript number holds every whole number only up to JSON_SEQUENCE_MAX, so each budget
  // refuses a source limit whose budget passes it, as Go's does, rather than round where Go is
  // exact. Each budget has a vector at the largest limit it takes at caps of 1 and 64, or one
  // vector, which names no cap, where it reads none; that limit plus one is refused.
  const budgetFunctions: Record<
    string,
    {
      readonly budget: (sourceLimit: number, contextCap: number) => number;
      readonly caps: number[];
    }
  > = {
    mailbox_max_msg_size: { budget: mailboxMaxMsgSize, caps: [1, 64] },
    republished_frame_max_bytes: { budget: republishedFrameMaxBytes, caps: [1, 64] },
    service_frame_max_bytes: { budget: serviceFrameMaxBytes, caps: [1, 64] },
    stored_read_item_max_bytes: { budget: (limit) => storedReadItemMaxBytes(limit), caps: [0] },
    stored_read_page_budget_bytes: {
      budget: (limit) => storedReadPageBudgetBytes(limit),
      caps: [0],
    },
  };
  test("each budget has a largest source limit at each cap it reads", () => {
    const covered: Record<string, number[]> = {};
    for (const vector of budgets.largest_source_limits) {
      covered[vector.budget] = [...(covered[vector.budget] ?? []), vector.context_cap ?? 0];
    }
    expect(covered).toEqual(
      Object.fromEntries(Object.entries(budgetFunctions).map(([name, { caps }]) => [name, caps]))
    );
  });
  for (const vector of budgets.largest_source_limits) {
    const cap = vector.context_cap ?? 0;
    const at = vector.context_cap === undefined ? "" : ` at a context cap of ${cap}`;
    test(`${vector.budget}${at} takes a source limit of ${vector.source_limit} bytes, to ${vector.bytes}, and refuses one byte more`, () => {
      const entry = budgetFunctions[vector.budget];
      if (entry === undefined) throw new Error(`no budget function ${vector.budget}`);
      expect(entry.budget(vector.source_limit, cap)).toBe(vector.bytes);
      expect(() => entry.budget(vector.source_limit + 1, cap)).toThrow(RangeError);
    });
  }

  for (const vector of budgets.pages) {
    test(`${vector.name} is encoded byte for byte`, () => {
      const page: StoredReadPage = {
        stream_id: vector.page.stream_id,
        messages: vector.page.messages.map((message) => ({
          seq: BigInt(message.seq),
          subject: message.subject,
          stored_at_ns: BigInt(message.stored_at_ns),
          envelope: base64Bytes(message.envelope_base64),
        })),
        next_seq: BigInt(vector.page.next_seq),
        gap:
          vector.page.gap === null
            ? null
            : { kind: vector.page.gap.kind, first_seq: BigInt(vector.page.gap.first_seq) },
        bound_ended: vector.page.bound_ended,
      };
      expect(encodeStoredReadPage(page)).toBe(vector.encoded);
      expect(page.messages.map(storedReadItemBytes)).toEqual(vector.item_bytes);
    });
  }

  for (const vector of budgets.takes) {
    test(`${vector.name}: ${vector.taken} taken`, () => {
      expect(storedReadPageTake(vector.item_bytes, vector.budget_bytes, vector.max_items)).toBe(
        vector.taken
      );
    });
  }

  // The item bound is the codec's own: an envelope at the source limit and a subject at the
  // subject bound whose every byte takes JSON's longest escape encode to exactly the bound, and a
  // page of the longest metadata and that item fills the page budget exactly.
  test("a page holding one source of the largest admitted size is exactly the page budget", () => {
    const sourceLimit = 65537;
    const item = {
      seq: 2n ** 53n - 1n,
      subject: "\u0001".repeat(SUBJECT_MAX_BYTES),
      stored_at_ns: 1765492620123456789n,
      envelope: new Uint8Array(sourceLimit),
    };
    expect(storedReadItemBytes(item)).toBe(storedReadItemMaxBytes(sourceLimit));
    const page = encodeStoredReadPage({
      stream_id: "s".repeat(64),
      messages: [item],
      next_seq: 2n ** 53n - 1n,
      gap: { kind: "stream_replaced", first_seq: 2n ** 53n - 1n },
      bound_ended: false,
    });
    expect(page.length).toBe(storedReadPageBudgetBytes(sourceLimit));
    expect(
      storedReadPageTake([storedReadItemBytes(item)], storedReadPageBudgetBytes(sourceLimit), 100)
    ).toBe(1);
  });

  test("the longest project key is PROJECT_KEY_PATTERN's", () => {
    expect(PROJECT_KEY_PATTERN.test(`A${"9".repeat(PROJECT_KEY_MAX_BYTES - 1)}`)).toBe(true);
    expect(PROJECT_KEY_PATTERN.test(`A${"9".repeat(PROJECT_KEY_MAX_BYTES)}`)).toBe(false);
  });
});

describe("a frame built from a stored copy", () => {
  test("carries none of the copy's publish headers and no Envoy- header the contract does not name", () => {
    const vector = frames.builds.find((candidate) =>
      candidate.input.stored.headers.some(([name]) => name === "Envoy-Keep-For")
    );
    if (vector === undefined) throw new Error("no build vector of a copy carrying Envoy-Keep-For");
    const built = buildServiceFrame(serviceFrameInput(vector));
    if (!built.ok) throw new Error(`${vector.name} is refused: ${JSON.stringify(built.refusal)}`);
    for (const name of [
      "Nats-TTL",
      "Nats-Msg-Id",
      "Nats-Expected-Last-Subject-Sequence",
      "Envoy-Keep-For",
    ]) {
      expect(built.value.map(([header]) => header)).not.toContain(name);
    }
  });
});
