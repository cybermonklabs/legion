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

// Only a delete answers the contract's `Comment`. Every read answers `CommentWithTrees`, whose
// members beyond it these are.
const READ_OF_A_COMMENT = ["moved"];

const BUS_ONLY: Record<string, readonly string[]> = {
  Ask: ["issue", "document", "last_reply"],
  Comment: READ_OF_A_COMMENT,
};

test("a comment's read declares each field that a delete's answer leaves out", () => {
  expect(declaredFields("CommentWithTrees")).toEqual(expect.arrayContaining(READ_OF_A_COMMENT));
});

describe("a shape spelled twice knows the same fields in both spellings", () => {
  for (const { name, declaredName, schema } of SPELLED_TWICE) {
    const busOnly = BUS_ONLY[name] ?? [];
    const documentOnly = name === "Ask" ? ["waiting_on_person"] : [];
    // If this test fails because it is brittle, delete it.
    test(name, () => {
      const written = fieldsOf(schema);
      expect(written, `${name}Schema's fields are readable`).toBeDefined();
      expect(
        comparedFields(written ?? []).filter((field) => !busOnly.includes(field)),
        `${name}Schema and the contract's ${declaredName} declare the same fields: a field on ` +
          "one side alone is either dropped by the bus or read from something the server never sends"
      ).toEqual(
        comparedFields(declaredFields(declaredName) ?? []).filter(
          (field) => !documentOnly.includes(field)
        )
      );
    });
  }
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

function requiredByTheReader(name: string, declaredName: string, schema: unknown): string[] {
  const object = objectOf(schema);
  const declared = DECLARED[declaredName];
  const required = new Set<string>(Array.isArray(declared?.required) ? declared.required : []);
  const refused: string[] = [];
  for (const [field, written] of Object.entries(object ?? {})) {
    if (!required.has(field) && !takesNothing(written)) refused.push(`${name}.${field}`);
  }
  return refused;
}

describe("a shape spelled twice agrees about which fields may be absent", () => {
  for (const { name, declaredName, schema } of SPELLED_TWICE) {
    test(name, () => {
      const refused = requiredByTheReader(name, declaredName, schema).filter(
        (field) => field !== "Ask.opened_event_id"
      );
      expect(
        refused,
        `${name}Schema requires a field the contract takes as optional, so the bus would refuse ` +
          "a frame the server is allowed to send short"
      ).toEqual([]);
    });
  }
});
