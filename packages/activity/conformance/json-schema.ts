/*
 * A reader of the JSON Schemas that `/api/v2/openapi` publishes (draft 2020-12, as `z.toJSONSchema`
 * writes them), so the driver checks an answer against the document the server itself serves
 * (INFRA-2946 R6) instead of against a schema compiled into the driver.
 *
 * It refuses a keyword it does not read, rather than passing the value: a validator that quietly
 * skips `anyOf` or `required` answers "valid" for every answer, and the check would never fail.
 */

import { type Json, pointerOf, readPointer } from "./pointer";

export class SchemaError extends Error {}

export interface SchemaFault {
  pointer: string;
  detail: string;
}

/** Keywords that say nothing about the value. */
const annotations: Record<string, true> = {
  $schema: true,
  $defs: true,
  $id: true,
  $comment: true,
  title: true,
  description: true,
  default: true,
  examples: true,
  deprecated: true,
  readOnly: true,
  writeOnly: true,
  // `format` is an annotation in 2020-12; each format the document uses also carries a `pattern`.
  format: true,
};

const assertions: Record<string, true> = {
  $ref: true,
  type: true,
  enum: true,
  const: true,
  properties: true,
  required: true,
  additionalProperties: true,
  propertyNames: true,
  items: true,
  prefixItems: true,
  minItems: true,
  maxItems: true,
  anyOf: true,
  allOf: true,
  oneOf: true,
  not: true,
  minimum: true,
  maximum: true,
  exclusiveMinimum: true,
  exclusiveMaximum: true,
  minLength: true,
  maxLength: true,
  pattern: true,
  multipleOf: true,
};

const isObject = (value: Json): value is { [member: string]: Json } =>
  typeof value === "object" && value !== null && !Array.isArray(value);

/** JSON Schema's name for the kind of a value. */
function typeOf(value: Json): string {
  if (value === null) return "null";
  if (Array.isArray(value)) return "array";
  return typeof value;
}

interface Check {
  value: Json;
  schema: Json;
  path: readonly (string | number)[];
  document: Json;
  faults: SchemaFault[];
}

function refuse({ path, faults }: Check, detail: string) {
  faults.push({ pointer: pointerOf(path) === "" ? "/" : pointerOf(path), detail });
}

function branch(check: Check, value: Json, schema: Json, step?: string | number): SchemaFault[] {
  const faults: SchemaFault[] = [];
  validateNode({
    value,
    schema,
    path: step === undefined ? check.path : [...check.path, step],
    document: check.document,
    faults,
  });
  return faults;
}

function validateObject(check: Check, schema: { [member: string]: Json }, value: Json) {
  if (!isObject(value)) return;
  const declared = schema.properties;
  const properties = declared !== undefined && isObject(declared) ? declared : {};
  for (const [member, held] of Object.entries(value)) {
    const own = properties[member];
    if (own !== undefined) {
      check.faults.push(...branch(check, held, own, member));
      continue;
    }
    if (schema.additionalProperties === false) {
      refuse(check, `the member ${JSON.stringify(member)} is not in the schema`);
      continue;
    }
    if (schema.additionalProperties !== undefined && schema.additionalProperties !== true)
      check.faults.push(...branch(check, held, schema.additionalProperties, member));
    if (schema.propertyNames !== undefined)
      for (const fault of branch(check, member, schema.propertyNames, member))
        refuse(check, `the member name ${JSON.stringify(member)} ${fault.detail}`);
  }
  if (Array.isArray(schema.required))
    for (const member of schema.required)
      if (typeof member === "string" && !Object.hasOwn(value, member))
        refuse(check, `the member ${JSON.stringify(member)} is required and absent`);
}

function validateArray(check: Check, schema: { [member: string]: Json }, value: Json) {
  if (!Array.isArray(value)) return;
  if (Array.isArray(schema.prefixItems))
    for (const [position, own] of schema.prefixItems.entries()) {
      const item = value[position];
      if (item !== undefined) check.faults.push(...branch(check, item, own, position));
    }
  const from = Array.isArray(schema.prefixItems) ? schema.prefixItems.length : 0;
  if (schema.items !== undefined && schema.items !== true)
    for (const [position, item] of value.entries())
      if (position >= from) check.faults.push(...branch(check, item, schema.items, position));
  if (typeof schema.minItems === "number" && value.length < schema.minItems)
    refuse(check, `the list has ${value.length} items, fewer than ${schema.minItems}`);
  if (typeof schema.maxItems === "number" && value.length > schema.maxItems)
    refuse(check, `the list has ${value.length} items, more than ${schema.maxItems}`);
}

function validateScalar(check: Check, schema: { [member: string]: Json }, value: Json) {
  if (typeof value === "number") {
    if (typeof schema.minimum === "number" && value < schema.minimum)
      refuse(check, `${value} is under the smallest value ${schema.minimum}`);
    if (typeof schema.maximum === "number" && value > schema.maximum)
      refuse(check, `${value} is over the largest value ${schema.maximum}`);
    if (typeof schema.exclusiveMinimum === "number" && value <= schema.exclusiveMinimum)
      refuse(check, `${value} is not over ${schema.exclusiveMinimum}`);
    if (typeof schema.exclusiveMaximum === "number" && value >= schema.exclusiveMaximum)
      refuse(check, `${value} is not under ${schema.exclusiveMaximum}`);
    if (typeof schema.multipleOf === "number" && value % schema.multipleOf !== 0)
      refuse(check, `${value} is no multiple of ${schema.multipleOf}`);
  }
  if (typeof value === "string") {
    if (typeof schema.minLength === "number" && value.length < schema.minLength)
      refuse(check, `the text is shorter than ${schema.minLength}`);
    if (typeof schema.maxLength === "number" && value.length > schema.maxLength)
      refuse(check, `the text is longer than ${schema.maxLength}`);
    if (typeof schema.pattern === "string" && !new RegExp(schema.pattern, "u").test(value))
      refuse(check, `${JSON.stringify(value)} does not match ${schema.pattern}`);
  }
}

function validateNode(check: Check) {
  const { schema, value } = check;
  if (schema === true) return;
  if (schema === false) {
    refuse(check, "no value is valid here");
    return;
  }
  if (!isObject(schema)) throw new SchemaError("a JSON Schema is an object or a boolean");
  for (const keyword of Object.keys(schema))
    if (!Object.hasOwn(annotations, keyword) && !Object.hasOwn(assertions, keyword))
      throw new SchemaError(
        `the published schema uses the keyword ${JSON.stringify(keyword)}, which this reader does not read`
      );

  if (typeof schema.$ref === "string") {
    if (!schema.$ref.startsWith("#/"))
      throw new SchemaError(`this reader resolves only a local $ref, not ${schema.$ref}`);
    const found = readPointer(check.document, schema.$ref.slice(1));
    if (!found.found) throw new SchemaError(`the document has no ${schema.$ref}`);
    check.faults.push(...branch(check, value, found.value));
  }

  const types = typeof schema.type === "string" ? [schema.type] : schema.type;
  if (Array.isArray(types)) {
    const allowed = types.filter((type): type is string => typeof type === "string");
    const held = typeOf(value);
    if (
      !allowed.some((type) =>
        type === "integer"
          ? typeof value === "number" && Number.isInteger(value)
          : type === "number"
            ? held === "number"
            : held === type
      )
    ) {
      refuse(check, `the value is ${held}, not ${allowed.join(" or ")}`);
      return;
    }
  }
  const text = JSON.stringify(value);
  if (Array.isArray(schema.enum) && !schema.enum.some((member) => JSON.stringify(member) === text))
    refuse(check, `${text} is none of the listed values`);
  if (Object.hasOwn(schema, "const") && JSON.stringify(schema.const) !== text)
    refuse(check, `${text} is not ${JSON.stringify(schema.const)}`);
  if (Array.isArray(schema.anyOf)) {
    const tries = schema.anyOf.map((option) => branch(check, value, option));
    if (tries.every((faults) => faults.length > 0))
      refuse(check, `the value matches none of the ${tries.length} forms the schema allows`);
  }
  if (Array.isArray(schema.oneOf)) {
    const matched = schema.oneOf.filter((option) => branch(check, value, option).length === 0);
    if (matched.length !== 1)
      refuse(check, `the value matches ${matched.length} of the schema's forms, not one`);
  }
  if (Array.isArray(schema.allOf))
    for (const option of schema.allOf) check.faults.push(...branch(check, value, option));
  if (schema.not !== undefined && branch(check, value, schema.not).length === 0)
    refuse(check, "the value matches the form the schema refuses");

  validateObject(check, schema, value);
  validateArray(check, schema, value);
  validateScalar(check, schema, value);
}

/** Each way `value` breaks `schema`; `document` resolves every `$ref`. */
export function validate(value: Json, schema: Json, document: Json): SchemaFault[] {
  const faults: SchemaFault[] = [];
  validateNode({ value, schema, path: [], document, faults });
  return faults;
}
