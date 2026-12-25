import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import {
  decodeFanout,
  encodeFanout,
  FANOUT_SHAPES,
  FANOUT_WIRE_TYPES,
  type FanoutFieldType,
  type FanoutShape,
  type FanoutWireTypeName,
} from "./envoy-fanout";

// The committed vectors of every fan-out record, packages/envoy/listenerwire/testdata/fanout/,
// which the Go codec runs too (listenerwire/fanout_live_test.go). A valid value decodes, encodes to
// the exact text both encoders write for it (`encoded` when the value is not that text itself) and
// decodes again to the same value; a refused one is refused.

interface VectorRow {
  name: string;
  value: string;
  encoded?: string;
}

interface Vectors {
  type: string;
  valid: VectorRow[];
  refused: VectorRow[];
}

function vectors(type: string): Vectors {
  return JSON.parse(
    readFileSync(
      path.join(import.meta.dir, `../../envoy/listenerwire/testdata/fanout/${type}.json`),
      "utf8"
    )
  ) as Vectors;
}

for (const type of FANOUT_WIRE_TYPES) {
  test(`every committed ${type} vector round-trips, and each refused one is refused`, () => {
    const file = vectors(type);
    expect(file.type).toBe(type);
    expect(file.valid.length).toBeGreaterThan(0);
    expect(file.refused.length).toBeGreaterThan(0);
    for (const row of file.valid) {
      const decoded = decodeFanout(type as FanoutWireTypeName, row.value);
      const encoded = encodeFanout(type as FanoutWireTypeName, decoded);
      expect({ name: row.name, encoded }).toEqual({
        name: row.name,
        encoded: row.encoded ?? row.value,
      });
      expect<unknown>(decodeFanout(type as FanoutWireTypeName, encoded)).toEqual(decoded);
    }
    for (const row of file.refused) {
      expect(() => decodeFanout(type as FanoutWireTypeName, row.value), row.name).toThrow();
    }
  });
}

test("a FanoutWake refuses a session id that is not one", () => {
  const wake = (session: string) => ({
    session,
    source_stream_id: "src-1",
    wakes: [{ project: "INFRA", kind: "agent_message" as const, source_seq: 7 }],
  });
  const good = encodeFanout("FanoutWake", wake("ses_A-z/0=9"));
  expect(decodeFanout("FanoutWake", good).session).toBe("ses_A-z/0=9");
  for (const session of ["ses.a1", "ses a1", "ses*", "ses>", "séance", "ses\u0007", ""]) {
    expect(() => encodeFanout("FanoutWake", wake(session)), session).toThrow();
    const value = good.replace('"ses_A-z/0=9"', JSON.stringify(session));
    expect(() => decodeFanout("FanoutWake", value), value).toThrow(/session/);
  }
});

test("a checkpoint's declared partition count survives encoding only from 1 to 256", () => {
  for (const partitions of [1, 256]) {
    const checkpoint = {
      source_stream_id: "src-1",
      source_seq: 0,
      mailbox_stream_id: "mbx-2026a",
      partitions,
    };
    const encoded = encodeFanout("FanoutCheckpoint", checkpoint);
    expect(decodeFanout("FanoutCheckpoint", encoded)).toEqual(checkpoint);
  }
  for (const partitions of [0, 257]) {
    expect(() =>
      encodeFanout("FanoutCheckpoint", {
        source_stream_id: "src-1",
        source_seq: 0,
        mailbox_stream_id: "mbx-2026a",
        partitions,
      })
    ).toThrow();
  }
});

test("each object a field names is a shape, and each shape is reached from a record", () => {
  const shapes = FANOUT_SHAPES as Record<string, FanoutShape>;
  const reached = new Set<string>();
  const visit = (name: string) => {
    if (reached.has(name)) return;
    const shape = shapes[name];
    if (shape === undefined) throw new Error(`no shape ${name}`);
    reached.add(name);
    for (const field of shape.fields) {
      const type: FanoutFieldType = field.type.of === "list" ? field.type.item : field.type;
      if (type.of === "object") visit(type.shape);
    }
  };
  for (const type of FANOUT_WIRE_TYPES) visit(type);
  expect([...reached].sort()).toEqual(Object.keys(shapes).sort());
});
