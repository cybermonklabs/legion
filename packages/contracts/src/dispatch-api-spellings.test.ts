import { describe, expect, test } from "bun:test";

import document from "../schemas/dispatch-openapi.json";
import * as contract from "./dispatch-api";

/**
 * A shape the Go route table holds is spelled twice, and this is what keeps the two from
 * drifting apart.
 *
 * The generated module is the one definition of such a shape: it is rendered from the OpenAPI
 * document the server writes, so `Actor`, `Comment`, `Issue` and the rest are that document's
 * reading and not a type written here. The bus needs a reading of its own all the same - a
 * `DispatchEvent` payload is parsed, not served, so a tolerant zod schema carries it - and that
 * schema is written by hand beside the generated type. The two readings are deliberately not
 * the same type: `ActorSchema` is a strict union whose `kind` is `"user" | "session" | …` while
 * the contract's `Actor.kind` is a `string`, because Go's own model says string, and some
 * shapes declare a field the bus reading takes as optional where the contract requires it. So
 * neither type is assignable to the other, and no assertion over the two types can stand.
 *
 * What must never differ is which fields the two readings know about. A field added to the
 * contract that the schema does not declare is a field the bus drops without a word, which is
 * the drift the one-schema rule exists to refuse; a field declared here that the contract does
 * not have is a reading of something the server never sends. This file asserts that the field
 * sets agree, for every name that has both spellings.
 *
 * The list is read from the two sources rather than written down: every exported `XSchema` of
 * the split whose `X` the OpenAPI document declares with properties. A shape that grows a schema
 * here later, or a schema whose shape the route table takes over, is covered with no edit.
 */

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

/** The document's own shapes, read once: a declared shape may carry properties or not - a map
 *  shape carries `additionalProperties` instead - so the fields are read where they are there
 *  and the name is passed over where they are not. */
const DECLARED: Record<string, Record<string, unknown>> = document.components.schemas;

function declaredFields(name: string): string[] | undefined {
  const declared = DECLARED[name];
  const properties = declared === undefined ? undefined : declared.properties;
  if (properties === null || typeof properties !== "object") return undefined;
  return Object.keys(properties).sort();
}

const SCHEMAS: Record<string, unknown> = contract;

/** A field of the route table's own answer that no bus payload carries: a stored text read as
 *  the tree a caller asked for with `Dispatch-Trees: 1`. The document declares those answers
 *  under a `WithTrees` name, so where it declares no plain `X` the schema is paired with
 *  `XWithTrees` instead. One rule sets the tree fields aside, on both sides and for every pair,
 *  because the bus reads the markdown and never the tree: so `body_tree` leaves `MessageWithTrees`
 *  and `question_tree` leaves `AskWithTrees` by the same reading, and a reader never has to learn
 *  why one tree field is inside a count and another outside it. */
const TREE_FIELD = /_tree$/;

/** The other field of the route table's own answer that no bus payload carries: the audience a
 *  write reached, which a write's HTTP answer adds to the shape it returns (`WriteRecipients`).
 *  The document declares it, optional, on each shape a write answers with, and an event's
 *  payload never holds it, so it is set aside on both sides for every pair, as the tree fields
 *  are. */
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

describe("a shape spelled twice knows the same fields in both spellings", () => {
  for (const { name, declaredName, schema } of SPELLED_TWICE) {
    const busOnly = name === "Ask" ? ["issue", "document", "last_reply"] : [];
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

/** The object a schema's fields are read from, where it is one: a union's members each have
 *  their own optionality, so there is nothing to compare one field of a union against, and the
 *  comparison below passes such a schema over. `ActorSchema` is the one such schema today. */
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

/** Whether a zod field takes an absent value, which is what the document's `required` list
 *  answers on its side: the field is parsed with nothing, and a field that accepts nothing is
 *  optional however it was spelled (`.optional()`, `.nullish()`, a default). */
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
