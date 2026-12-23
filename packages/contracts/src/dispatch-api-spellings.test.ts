import { describe, expect, test } from "bun:test";

import document from "../schemas/dispatch-openapi.json";
import * as contract from "./dispatch-api";

function fieldsOf(schema: unknown, seen = new Set<unknown>()): Set<string> | undefined {
  if (schema === null || typeof schema !== "object" || seen.has(schema)) return undefined;
  seen.add(schema);
  const held = "_def" in schema ? schema._def : "def" in schema ? schema.def : undefined;
  if (held === null || typeof held !== "object") return undefined;
  const def: Record<string, unknown> = { ...held };
  const type = def.type ?? def.typeName;
  if (type === "object" || type === "ZodObject") {
    const shape = typeof def.shape === "function" ? def.shape() : def.shape;
    if (shape === null || typeof shape !== "object") return undefined;
    return new Set(Object.keys(shape));
  }
  if (type === "union" || type === "ZodUnion" || type === "discriminated_union") {
    const fields = new Set<string>();
    const options = Array.isArray(def.options) ? def.options : [];
    for (const option of options) {
      for (const field of fieldsOf(option, seen) ?? []) fields.add(field);
    }
    return fields;
  }
  for (const key of ["innerType", "in", "out", "element", "schema"]) {
    const inner = def[key];
    if (inner === undefined) continue;
    const fields = fieldsOf(inner, seen);
    if (fields !== undefined) return fields;
  }
  return undefined;
}

const DECLARED: Record<string, Record<string, unknown>> = document.components.schemas;

function declaredFields(name: string): string[] | undefined {
  const declared = DECLARED[name];
  const properties = declared === undefined ? undefined : declared.properties;
  if (properties === null || typeof properties !== "object") return undefined;
  return Object.keys(properties).sort();
}

const SCHEMAS: Record<string, unknown> = contract;

const TREE_FIELD = /_tree$/;

const WRITE_ANSWER_FIELD = "write_recipients";

function declaredNameOf(name: string): string | undefined {
  if (declaredFields(name) !== undefined) return name;
  const withTrees = `${name}WithTrees`;
  return declaredFields(withTrees) === undefined ? undefined : withTrees;
}

function comparedFields(fields: Iterable<string>): string[] {
  return [...fields]
    .filter((field) => !TREE_FIELD.test(field) && field !== WRITE_ANSWER_FIELD)
    .sort();
}

const SPELLED_TWICE = Object.entries(SCHEMAS)
  .filter(([name]) => name.endsWith("Schema"))
  .map(([name, schema]) => ({ name: name.slice(0, -"Schema".length), schema }))
  .map(({ name, schema }) => ({ name, schema, declaredName: declaredNameOf(name) }))
  .filter((pair): pair is { name: string; schema: unknown; declaredName: string } => {
    return pair.declaredName !== undefined;
  })
  .sort((left, right) => left.name.localeCompare(right.name));

function fieldDifferences(name: string, declaredName: string, schema: unknown): string[] {
  const written = comparedFields(fieldsOf(schema) ?? []);
  const declared = comparedFields(declaredFields(declaredName) ?? []);
  return [
    ...written.filter((field) => !declared.includes(field)).map((f) => `${name}.${f} (schema)`),
    ...declared.filter((field) => !written.includes(field)).map((f) => `${name}.${f} (document)`),
  ];
}

const FIELD_DIFFERENCES = SPELLED_TWICE.map(({ name, declaredName, schema }) =>
  fieldDifferences(name, declaredName, schema)
);

const COUNTED_PAIR = "Ask";

const ONE_SIDED_FIELDS = 4;

describe("a shape spelled twice knows the same fields in both spellings", () => {
  for (const { name, declaredName, schema } of SPELLED_TWICE) {
    if (name === COUNTED_PAIR) continue;
    test(name, () => {
      const written = fieldsOf(schema);
      expect(written, `${name}Schema's fields are readable`).toBeDefined();
      expect(
        comparedFields(written ?? []),
        `${name}Schema and the contract's ${declaredName} declare the same fields: a field on ` +
          "one side alone is either dropped by the bus or read from something the server never sends"
      ).toEqual(comparedFields(declaredFields(declaredName) ?? []));
    });
  }

  test(`${ONE_SIDED_FIELDS} fields are known to one spelling alone`, () => {
    const oneSided = FIELD_DIFFERENCES.flat();
    expect(oneSided.length, `the fields measured on one side alone: ${oneSided.join(", ")}`).toBe(
      ONE_SIDED_FIELDS
    );
  });
});

function objectOf(schema: unknown, seen = new Set<unknown>()): Record<string, unknown> | undefined {
  if (schema === null || typeof schema !== "object" || seen.has(schema)) return undefined;
  seen.add(schema);
  const held = "_def" in schema ? schema._def : "def" in schema ? schema.def : undefined;
  if (held === null || typeof held !== "object") return undefined;
  const def: Record<string, unknown> = { ...held };
  const type = def.type ?? def.typeName;
  if (type === "object" || type === "ZodObject") {
    const shape = typeof def.shape === "function" ? def.shape() : def.shape;
    return shape === null || typeof shape !== "object" ? undefined : { ...shape };
  }
  for (const key of ["innerType", "in", "out", "element", "schema"]) {
    const inner = def[key];
    if (inner === undefined) continue;
    const object = objectOf(inner, seen);
    if (object !== undefined) return object;
  }
  return undefined;
}

function takesNothing(field: unknown): boolean {
  if (field === null || typeof field !== "object" || !("safeParse" in field)) return false;
  const parse = field.safeParse;
  if (typeof parse !== "function") return false;
  const answer: unknown = parse.call(field, undefined);
  return answer !== null && typeof answer === "object" && "success" in answer
    ? answer.success === true
    : false;
}

function optionalityDifferences(
  name: string,
  declaredName: string,
  schema: unknown
): { tolerated: string[]; refused: string[] } {
  const object = objectOf(schema);
  const declared = DECLARED[declaredName];
  const required = new Set<string>(Array.isArray(declared?.required) ? declared.required : []);
  const tolerated: string[] = [];
  const refused: string[] = [];
  for (const [field, written] of Object.entries(object ?? {})) {
    const optionalHere = takesNothing(written);
    if (optionalHere && required.has(field)) tolerated.push(`${name}.${field}`);
    if (!optionalHere && !required.has(field)) refused.push(`${name}.${field}`);
  }
  return { tolerated, refused };
}

const DIFFERENCES = SPELLED_TWICE.map(({ name, declaredName, schema }) =>
  optionalityDifferences(name, declaredName, schema)
);

const TOLERATED_ABSENCES = 27;

const REQUIRED_OF_AN_OPTIONAL = 1;

describe("a shape spelled twice agrees about which fields may be absent", () => {
  for (const [index, { name, declaredName, schema }] of SPELLED_TWICE.entries()) {
    if (name === COUNTED_PAIR) continue;
    test(name, () => {
      const { refused } = DIFFERENCES[index] ?? optionalityDifferences(name, declaredName, schema);
      expect(
        refused,
        `${name}Schema requires a field the contract takes as optional, so the bus would refuse ` +
          "a frame the server is allowed to send short"
      ).toEqual([]);
    });
  }

  test(`${TOLERATED_ABSENCES} fields the contract requires are optional to the bus`, () => {
    const tolerated = DIFFERENCES.flatMap((difference) => difference.tolerated);
    expect(tolerated.length, `the fields measured: ${tolerated.join(", ")}`).toBe(
      TOLERATED_ABSENCES
    );
  });

  test(`${REQUIRED_OF_AN_OPTIONAL} fields the bus requires are optional to the contract`, () => {
    const refused = DIFFERENCES.flatMap((difference) => difference.refused);
    expect(refused.length, `the fields measured: ${refused.join(", ")}`).toBe(
      REQUIRED_OF_AN_OPTIONAL
    );
  });
});

const HAND_COMPOSITIONS = [
  { name: "Ask", declaredName: "AskWithTrees", schema: contract.AskSchema },
  { name: "Message", declaredName: "MessageWithTrees", schema: contract.MessageSchema },
];

function readsAClosedSet(field: unknown, seen = new Set<unknown>()): boolean {
  if (field === null || typeof field !== "object" || seen.has(field)) return false;
  seen.add(field);
  const held = "_def" in field ? field._def : "def" in field ? field.def : undefined;
  if (held === null || typeof held !== "object") return false;
  const def: Record<string, unknown> = { ...held };
  const type = def.type ?? def.typeName;
  if (type === "enum" || type === "ZodEnum" || type === "literal" || type === "ZodLiteral") {
    return true;
  }
  if (type === "union" || type === "ZodUnion") {
    const options = Array.isArray(def.options) ? def.options : [];
    return options.length > 0 && options.every((option) => readsAClosedSet(option, seen));
  }
  for (const key of ["innerType", "in", "out", "element", "schema"]) {
    if (def[key] !== undefined && readsAClosedSet(def[key], seen)) return true;
  }
  return false;
}

function handCompositionDifferences(name: string, declaredName: string, schema: unknown): string[] {
  const object = objectOf(schema) ?? {};
  const declared = DECLARED[declaredName];
  const properties: Record<string, unknown> =
    declared !== undefined &&
    typeof declared.properties === "object" &&
    declared.properties !== null
      ? (declared.properties as Record<string, unknown>)
      : {};
  const required = new Set<string>(Array.isArray(declared?.required) ? declared.required : []);
  const differences: string[] = [];
  for (const [field, written] of Object.entries(object)) {
    if (takesNothing(written) && required.has(field)) {
      differences.push(`${name}.${field} (the bus tolerates its absence)`);
      continue;
    }
    const property = properties[field];
    const declaresAnySpelling =
      property !== null &&
      typeof property === "object" &&
      (property as Record<string, unknown>).type === "string" &&
      (property as Record<string, unknown>).enum === undefined;
    if (declaresAnySpelling && readsAClosedSet(written)) {
      differences.push(`${name}.${field} (the bus reads a closed set)`);
    }
  }
  return differences.sort();
}

const HAND_COMPOSITION_DIFFERENCES = HAND_COMPOSITIONS.flatMap(({ name, declaredName, schema }) =>
  handCompositionDifferences(name, declaredName, schema)
);

const HAND_COMPOSITION_FIELDS = 9;

describe("a row written out by hand carries the tolerance it was written for", () => {
  test(`${HAND_COMPOSITION_FIELDS} fields of Ask and Message are read differently by the bus`, () => {
    expect(
      HAND_COMPOSITION_DIFFERENCES.length,
      `the fields measured: ${HAND_COMPOSITION_DIFFERENCES.join(", ")}`
    ).toBe(HAND_COMPOSITION_FIELDS);
  });
});

test("MessageDelivery writes withdrawn_at and still reads a delivery from before the field", () => {
  expect(declaredFields("MessageDelivery")).toContain("withdrawn_at");
  const delivery = {
    message_id: "11111111-1111-4111-8111-111111111111",
    attempt: 1,
    delivery: "steer",
    session_id: "ses_one",
    state: "sent",
    envelope_id: "env-1",
    error: null,
    reply_id: null,
    created_at: "2026-12-01T00:00:00Z",
  };
  const withdrawnAt = "2026-12-01T00:00:01Z";
  expect(contract.MessageDeliverySchema.parse(delivery)).not.toHaveProperty("withdrawn_at");
  expect(
    contract.MessageDeliverySchema.parse({ ...delivery, withdrawn_at: withdrawnAt }).withdrawn_at
  ).toBe(withdrawnAt);
});
