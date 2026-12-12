import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import {
  CATCHUP_REFUSAL_CODES,
  CATCHUP_RESPONSE_THRESHOLD_SETTING,
  CATCHUP_SESSION_EXPORTS,
  CATCHUP_VERBS,
  catchupDeadLetterDedupeKey,
  catchupReplaySubject,
} from "./envoy-catchup";
import { decodeCatchup, encodeCatchup } from "./envoy-catchup-codec";
import {
  CATCHUP_SHAPES,
  CATCHUP_VERB_TYPES,
  CATCHUP_WIRE_TYPES,
  type CatchupFieldType,
  type CatchupShape,
  type CatchupWireTypeName,
} from "./envoy-catchup-shapes";
import { daemonReadSubject, sessionServiceSubject } from "./envoy-native-subjects";

// The committed vectors of every catch-up wire type, packages/envoy/listenerwire/testdata/catchup/,
// which the Go codec runs too (listenerwire/catchup_live_test.go). A valid value decodes, encodes
// to the exact text both encoders write for it (`encoded` when the value is not that text itself)
// and decodes again to the same value; a refused one is refused.

interface VectorRow {
  name: string;
  value: string;
  encoded?: string;
}

interface Vectors {
  type: string;
  valid: VectorRow[];
  refused: VectorRow[];
  builders?: { fn: string; args: string[]; want: string | null }[];
}

function vectors(type: string): Vectors {
  return JSON.parse(
    readFileSync(
      path.join(import.meta.dir, `../../envoy/listenerwire/testdata/catchup/${type}.json`),
      "utf8"
    )
  ) as Vectors;
}

const BUILDERS: Record<string, (args: string[]) => string> = {
  CatchupReplaySubject: ([identity = ""]) => catchupReplaySubject(identity),
  CatchupDeadLetterDedupeKey: ([sid = "", ctx = "", digest = ""]) =>
    catchupDeadLetterDedupeKey(sid, ctx, digest),
};

for (const type of CATCHUP_WIRE_TYPES) {
  test(`every committed ${type} vector round-trips, and each refused one is refused`, () => {
    const file = vectors(type);
    expect(file.type).toBe(type);
    expect(file.valid.length).toBeGreaterThan(0);
    expect(file.refused.length).toBeGreaterThan(0);
    for (const row of file.valid) {
      const decoded = decodeCatchup(type as CatchupWireTypeName, row.value);
      const encoded = encodeCatchup(type as CatchupWireTypeName, decoded);
      expect({ name: row.name, encoded }).toEqual({
        name: row.name,
        encoded: row.encoded ?? row.value,
      });
      expect<unknown>(decodeCatchup(type as CatchupWireTypeName, encoded)).toEqual(decoded);
    }
    for (const row of file.refused) {
      expect(() => decodeCatchup(type as CatchupWireTypeName, row.value), row.name).toThrow();
    }
    for (const row of file.builders ?? []) {
      const build = BUILDERS[row.fn];
      if (build === undefined) throw new Error(`no builder ${row.fn}`);
      if (row.want === null) {
        expect(() => build(row.args), `${row.fn}(${row.args.join(", ")})`).toThrow();
      } else {
        expect(build(row.args)).toBe(row.want);
      }
    }
  });
}

test("each object a field names is a shape, and each shape is reached from a wire type", () => {
  const shapes = CATCHUP_SHAPES as Record<string, CatchupShape>;
  const reached = new Set<string>();
  const visit = (name: string) => {
    if (reached.has(name)) return;
    const shape = shapes[name];
    if (shape === undefined) throw new Error(`no shape ${name}`);
    reached.add(name);
    for (const field of shape.fields) {
      const type: CatchupFieldType = field.type.of === "list" ? field.type.item : field.type;
      if (type.of === "object") visit(type.shape);
    }
  };
  for (const type of CATCHUP_WIRE_TYPES) visit(type);
  expect([...reached].sort()).toEqual(Object.keys(shapes).sort());
});

test("the verbs are one closed list, each with a request and an answer no other verb names", () => {
  expect(new Set(CATCHUP_VERBS).size).toBe(CATCHUP_VERBS.length);
  expect(Object.keys(CATCHUP_VERB_TYPES).sort()).toEqual([...CATCHUP_VERBS].sort());
  const named = Object.values(CATCHUP_VERB_TYPES).flat();
  expect(new Set(named).size).toBe(named.length);
  for (const name of named) expect(CATCHUP_WIRE_TYPES as readonly string[]).toContain(name);
});

/** Whether `pattern` covers `subject` under NATS wildcard rules. */
function covers(pattern: string, subject: string): boolean {
  const patternTokens = pattern.split(".");
  const tokens = subject.split(".");
  for (const [i, token] of patternTokens.entries()) {
    if (token === ">") return i === patternTokens.length - 1 && tokens.length > i;
    if (i >= tokens.length || (token !== "*" && token !== tokens[i])) return false;
  }
  return tokens.length === patternTokens.length;
}

test("the session export covers every session verb and neither the daemon's read nor the replay", () => {
  expect(CATCHUP_SESSION_EXPORTS).toHaveLength(1);
  const [exported] = CATCHUP_SESSION_EXPORTS;
  if (exported === undefined) throw new Error("no session export");
  expect(exported.response_threshold_setting).toBe(CATCHUP_RESPONSE_THRESHOLD_SETTING);
  for (const verb of CATCHUP_VERBS) {
    expect(covers(exported.subject, sessionServiceSubject(verb, "ses_a", "f".repeat(64)))).toBe(
      true
    );
  }
  for (const subject of [
    daemonReadSubject("infra"),
    catchupReplaySubject("operator-1"),
    "envoy.catchup.v1.tail.daemon.infra.x",
    "envoy.catchup.v1.read.operator.ses_a.x",
  ]) {
    expect({ subject, covered: covers(exported.subject, subject) }).toEqual({
      subject,
      covered: false,
    });
  }
});

test("every refusal code is carried by an answer vector, and only codes of the closed list are", () => {
  const carried = new Set<string>();
  for (const type of CATCHUP_WIRE_TYPES.filter((name) => name.endsWith("Answer"))) {
    for (const row of vectors(type).valid) {
      const decoded = decodeCatchup(type, row.value) as { refusal?: { code: string } };
      if (decoded.refusal !== undefined) carried.add(decoded.refusal.code);
    }
  }
  expect([...carried].sort()).toEqual([...CATCHUP_REFUSAL_CODES].sort());
});
