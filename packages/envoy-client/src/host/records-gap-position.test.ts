import { describe, expect, test } from "bun:test";
import {
  type Binding,
  decodeHostRecord,
  type HostRecord,
  hostRecord,
  projectRecords,
} from "./records";
import { savedFollows } from "./saved-follows";

const BINDING: Binding = { sessionId: "gap-schema-test", journalId: "gap-schema-test" };
const NOW = Date.UTC(2026, 11, 28, 0);

function rawRelayPosition(overrides: Record<string, unknown>, id = "raw-position-1"): string {
  return JSON.stringify({
    format: 1,
    required: true,
    ...BINDING,
    id,
    recordedAt: NOW,
    kind: "relay-position",
    payload: {
      consumer: "stream-1",
      sequence: 42,
      follows: { "topic-a": NOW - 1000 },
      ...overrides,
    },
  });
}

describe("relay-position gap field schema validation", () => {
  test("gap_floor, gap_pending and gap_notice_id survive a JSON round-trip through the schema", () => {
    const record = hostRecord(
      BINDING,
      "relay-position",
      {
        consumer: "stream-1",
        sequence: 42,
        follows: { "topic-a": NOW - 1000 },
        gap_floor: 150,
        gap_pending: true,
        waiting_gap: { id: "next-loss", stream: "lost-stream", floor: 300 },
        gap_notice_id: "notice-abc",
      },
      NOW
    );

    const serialized = JSON.stringify(record);
    const projected = projectRecords(BINDING, [serialized]);
    if (projected.kind !== "found") throw new Error(`Expected found, got ${projected.kind}`);

    const { position } = savedFollows(projected.value);
    expect(position).toBeDefined();
    expect(position?.gap_floor).toBe(150);
    expect(position?.gap_pending).toBe(true);
    expect(position?.waiting_gap).toEqual({ id: "next-loss", stream: "lost-stream", floor: 300 });
    expect(position?.gap_notice_id).toBe("notice-abc");
    expect(position?.resume).toEqual({ stream_id: "stream-1", seq: 42 });
  });

  test("gap fields absent when not set on the relay-position record", () => {
    const record = hostRecord(
      BINDING,
      "relay-position",
      { consumer: "stream-2", sequence: 10, follows: { "topic-b": NOW } },
      NOW
    );

    const serialized = JSON.stringify(record);
    const projected = projectRecords(BINDING, [serialized]);
    if (projected.kind !== "found") throw new Error(`Expected found, got ${projected.kind}`);

    const { position } = savedFollows(projected.value);
    expect(position).toBeDefined();
    expect(position?.gap_floor).toBeUndefined();
    expect(position?.gap_pending).toBeUndefined();
    expect(position?.waiting_gap).toBeUndefined();
    expect(position?.gap_notice_id).toBeUndefined();
  });

  test("later relay-position with gap fields replaces earlier one without", () => {
    const first = hostRecord(
      BINDING,
      "relay-position",
      { consumer: "stream-1", sequence: 5, follows: { "topic-a": NOW } },
      NOW,
      "id-first"
    );
    const second = hostRecord(
      BINDING,
      "relay-position",
      {
        consumer: "stream-1",
        sequence: 8,
        follows: { "topic-a": NOW + 1000 },
        gap_floor: 200,
        gap_pending: true,
      },
      NOW + 1000,
      "id-second"
    );

    const lines = [first, second].map((r) => JSON.stringify(r));
    const projected = projectRecords(BINDING, lines);
    if (projected.kind !== "found") throw new Error(`Expected found, got ${projected.kind}`);

    const { position } = savedFollows(projected.value);
    expect(position).toBeDefined();
    expect(position?.gap_floor).toBe(200);
    expect(position?.gap_pending).toBe(true);
    expect(position?.gap_notice_id).toBeUndefined();
  });

  test("gap_floor: string instead of number is rejected as damaged", () => {
    const raw = rawRelayPosition({ gap_floor: "not-a-number" });
    const decoded = decodeHostRecord(raw);
    expect(decoded.kind).toBe("unavailable");
    if (decoded.kind === "unavailable") {
      expect(decoded.reason).toContain("Invalid relay-position host record");
      expect(decoded.damaged).toBe(true);
    }
  });

  test("gap_floor: negative number is rejected as damaged", () => {
    const raw = rawRelayPosition({ gap_floor: -1 });
    const decoded = decodeHostRecord(raw);
    expect(decoded.kind).toBe("unavailable");
    if (decoded.kind === "unavailable") {
      expect(decoded.damaged).toBe(true);
    }
  });

  test("waiting gap with a negative floor is rejected as damaged", () => {
    const raw = rawRelayPosition({ waiting_gap: { id: "next-loss", floor: -1 } });
    const decoded = decodeHostRecord(raw);
    expect(decoded.kind).toBe("unavailable");
    if (decoded.kind === "unavailable") {
      expect(decoded.damaged).toBe(true);
    }
  });

  test("gap_floor: fractional number is rejected as damaged", () => {
    const raw = rawRelayPosition({ gap_floor: 3.14 });
    const decoded = decodeHostRecord(raw);
    expect(decoded.kind).toBe("unavailable");
    if (decoded.kind === "unavailable") {
      expect(decoded.damaged).toBe(true);
    }
  });

  test("gap_pending: number instead of boolean is rejected as damaged", () => {
    const raw = rawRelayPosition({ gap_pending: 1 });
    const decoded = decodeHostRecord(raw);
    expect(decoded.kind).toBe("unavailable");
    if (decoded.kind === "unavailable") {
      expect(decoded.reason).toContain("Invalid relay-position host record");
      expect(decoded.damaged).toBe(true);
    }
  });

  test("gap_notice_id: number instead of string is rejected as damaged", () => {
    const raw = rawRelayPosition({ gap_notice_id: 42 });
    const decoded = decodeHostRecord(raw);
    expect(decoded.kind).toBe("unavailable");
    if (decoded.kind === "unavailable") {
      expect(decoded.reason).toContain("Invalid relay-position host record");
      expect(decoded.damaged).toBe(true);
    }
  });

  test("valid gap fields in raw input are accepted", () => {
    const raw = rawRelayPosition({
      gap_floor: 150,
      gap_pending: true,
      gap_notice_id: "notice-xyz",
    });
    const decoded = decodeHostRecord(raw);
    expect(decoded.kind).toBe("found");
  });

  test("projectRecords returns unavailable for a batch containing an invalid gap_floor", () => {
    const valid = JSON.stringify(
      hostRecord(
        BINDING,
        "relay-position",
        { consumer: "stream-1", sequence: 1, follows: { "topic-a": NOW } },
        NOW,
        "id-valid"
      )
    );
    const invalid = rawRelayPosition({ gap_floor: "corrupted" }, "id-invalid");
    const projected = projectRecords(BINDING, [valid, invalid]);
    expect(projected.kind).toBe("unavailable");
    if (projected.kind === "unavailable") {
      expect(projected.damaged).toBe(true);
    }
  });
});
