import { z } from "zod";
import * as endpoints from "../src/envoy-dispatch-endpoints";
import { goNamedValues, goRegexp, goWord } from "./gen-go-words";

/** The parts of a body that `listenerwire.go` holds already, since a route reads or answers them. */
const HELD = new Set([
  "DirectSend",
  "InterestRow",
  "LiveMoveRegistration",
  "SessionSuccessors",
  "StoppedMoveOwner",
]);

const { StoredEnvelopeSchema, ...exported } = endpoints;

const bodies: readonly (readonly [name: string, schema: z.ZodType])[] = Object.entries(
  exported
).flatMap(([name, value]) =>
  name.endsWith("Schema") ? [[name.slice(0, -"Schema".length), value as z.ZodType] as const] : []
);

// A lazy schema and the schema it builds are two objects that share their internals, and a wrapper
// such as `.nullable()` holds the second.
const names = new Map(
  [["Envelope", StoredEnvelopeSchema] as const, ...bodies].map(([name, schema]) => [
    schema._zod,
    name,
  ])
);

function goName(schema: z.ZodType): string | undefined {
  return names.get(schema._zod);
}

interface Field {
  readonly schema: z.ZodType;
  readonly everywhere: boolean;
}

function objectFields(schema: z.ZodObject): Map<string, Field> {
  return new Map(
    Object.entries(schema.shape).map(([key, value]) => [
      key,
      value instanceof z.ZodOptional
        ? { schema: value.unwrap() as z.ZodType, everywhere: false }
        : { schema: value as z.ZodType, everywhere: true },
    ])
  );
}

function arms(schema: z.ZodDiscriminatedUnion): z.ZodObject[] {
  return schema.options as unknown as z.ZodObject[];
}

/** The fields of a body, a union's being those of all its arms. */
function fieldsOf(schema: z.ZodType): Map<string, Field> {
  if (schema instanceof z.ZodObject) return objectFields(schema);
  if (!(schema instanceof z.ZodDiscriminatedUnion)) {
    throw new Error(`${goName(schema)} is no object and no union of objects`);
  }
  const each = arms(schema).map(objectFields);
  const merged = new Map<string, Field>();
  for (const fields of each) {
    for (const [key, field] of fields) {
      const everywhere = each.every((other) => other.get(key)?.everywhere === true);
      const held = merged.get(key);
      if (held !== undefined && goType(held.schema) !== goType(field.schema)) {
        throw new Error(`${goName(schema)}'s arms hold ${key} as two types`);
      }
      merged.set(key, { schema: field.schema, everywhere });
    }
  }
  return merged;
}

function goType(schema: z.ZodType): string {
  const name = goName(schema);
  if (name !== undefined) return name;
  if (schema instanceof z.ZodNullable) return `*${goType(schema.unwrap() as z.ZodType)}`;
  if (schema instanceof z.ZodArray) return `[]${goType(schema.element as z.ZodType)}`;
  if (schema instanceof z.ZodBoolean || schema instanceof z.ZodLiteral) {
    return schema instanceof z.ZodBoolean || schema.value === false ? "bool" : "string";
  }
  if (schema instanceof z.ZodNumber) return "int64";
  if (schema instanceof z.ZodString || schema instanceof z.ZodEnum) return "string";
  throw new Error(`no Go type for a ${schema.type}`);
}

function goStruct(name: string, schema: z.ZodType): string {
  const lines = [...fieldsOf(schema)].map(([key, { schema: held, everywhere }]) => {
    const pointer = !everywhere && goName(held) !== undefined ? "*" : "";
    return `\t${goWord(key)} ${pointer}${goType(held)} \`json:"${key}${everywhere ? "" : ",omitzero"}"\``;
  });
  return `// ${name} is generated from ${name}Schema.
type ${name} struct {
${lines.join("\n")}
}`;
}

function shapeName(name: string): string {
  return `${name.charAt(0).toLowerCase()}${name.slice(1)}Shape`;
}

function leafLimits(schema: z.ZodType): string[] {
  const { pattern, minLength, minItems, maxItems, minimum } = z.toJSONSchema(schema);
  if (pattern !== undefined && pattern !== endpoints.DISPATCH_ENDPOINT_REQUEST_ID_PATTERN.source) {
    throw new Error(`no Go name for the pattern ${pattern}`);
  }
  if (minimum !== undefined && minimum < 0) {
    throw new Error("an integer names no minimum, and the Go reader takes none below 0");
  }
  const least = minLength ?? minItems ?? minimum ?? 0;
  return [
    ...(pattern === undefined ? [] : ["pattern: dispatchRequestIDPattern"]),
    ...(least === 0 ? [] : [`least: ${least}`]),
    ...(maxItems === undefined ? [] : [`most: ${maxItems}`]),
  ];
}

function shape(schema: z.ZodType): string {
  const name = goName(schema);
  if (name === "Envelope") return "{kind: bodyEnvelope}";
  if (name !== undefined) return shapeName(name);
  return shapeLiteral(schema);
}

function shapeLiteral(schema: z.ZodType): string {
  if (schema instanceof z.ZodNullable) {
    return shapeLiteral(schema.unwrap() as z.ZodType).replace("{", "{null: true, ");
  }
  if (schema instanceof z.ZodLiteral) return words([...schema.values]);
  if (schema instanceof z.ZodEnum) return words(schema.options);
  if (schema instanceof z.ZodBoolean) return "{kind: bodyBoolean}";
  if (schema instanceof z.ZodString || schema instanceof z.ZodNumber) {
    const kind = schema instanceof z.ZodString ? "bodyString" : "bodyInteger";
    return `{${[`kind: ${kind}`, ...leafLimits(schema)].join(", ")}}`;
  }
  if (schema instanceof z.ZodArray) {
    const element = shape(schema.element as z.ZodType);
    const items = `items: &${element.startsWith("{") ? "bodyShape" : ""}${element}`;
    return `{${["kind: bodyArray", ...leafLimits(schema), items].join(", ")}}`;
  }
  if (schema instanceof z.ZodDiscriminatedUnion) {
    return `{kind: bodyUnion, tag: ${JSON.stringify(schema.def.discriminator)}, arms: []bodyShape{\n${arms(
      schema
    )
      .map((arm) => `${shape(arm)},`)
      .join("\n")}\n}}`;
  }
  if (schema instanceof z.ZodObject) {
    const fields = [...objectFields(schema)];
    const required = fields.filter(([, field]) => field.everywhere).map(([key]) => key);
    const closed = schema.def.catchall instanceof z.ZodNever;
    return `{kind: bodyObject,${closed ? " closed: true," : ""} required: []string{${required.map((key) => JSON.stringify(key)).join(", ")}}, fields: map[string]bodyShape{\n${fields
      .map(([key, field]) => `${JSON.stringify(key)}: ${shape(field.schema)},`)
      .join("\n")}\n}}`;
  }
  throw new Error(`no Go shape for a ${schema.type}`);
}

function words(values: readonly unknown[]): string {
  const texts = values.map((value) => JSON.stringify(JSON.stringify(value)));
  return `{kind: bodyWord, words: []string{${texts.join(", ")}}}`;
}

function spaced(name: string): string {
  return name.replace(/([a-z])([A-Z])/g, "$1 $2").toLowerCase();
}

function decoder(name: string): string {
  return `// Decode${name} reads a body that ${name}Schema declares, and refuses any other.
func Decode${name}(raw []byte) (${name}, error) {
	return decodeBody[${name}](${JSON.stringify(spaced(name))}, ${shapeName(name)}, raw)
}`;
}

export function renderEnvoyDispatchEndpointsGo(): string {
  const written = bodies.filter(([name]) => !HELD.has(name));
  const read = written.filter(([name]) => /(Request|Answer)$/.test(name));
  return `// Code generated by packages/contracts/scripts/gen-go.ts (gen-go-envoy-dispatch-endpoints.ts) from
// src/envoy-dispatch-endpoints.ts. DO NOT EDIT.

package listenerwire

import "regexp"

// Why an endpoint for Dispatch answers unavailable: its bound of requests in flight is full, a store
// or the message bus failed it, the copy it reads is refilling, or the answer is past the message
// size that NATS takes. Generated from DISPATCH_ENDPOINT_UNAVAILABLE_REASONS.
const (
${goNamedValues("DispatchUnavailable", endpoints.DISPATCH_ENDPOINT_UNAVAILABLE_REASONS)}
)

// DispatchRetryAfterMs is the retry_after_ms of each unavailable. Generated from
// DISPATCH_ENDPOINT_RETRY_AFTER_MS.
const DispatchRetryAfterMs = ${endpoints.DISPATCH_ENDPOINT_RETRY_AFTER_MS}

// UnfollowTopicsMax is the most topics one follow removal names. Generated from UNFOLLOW_TOPICS_MAX.
const UnfollowTopicsMax = ${endpoints.UNFOLLOW_TOPICS_MAX}

// Who asks for a follow removal. Generated from UNFOLLOW_ASKERS.
const (
${goNamedValues("UnfollowAsker", endpoints.UNFOLLOW_ASKERS)}
)

// The words a resolve reads for, each a form of its own. Generated from RESOLVE_READS.
const (
${goNamedValues("ResolveRead", endpoints.RESOLVE_READS)}
)

// The states of a session that a resolve for the word send answers. Generated from
// RESOLVED_SESSION_STATES.
const (
${goNamedValues("Resolved", endpoints.RESOLVED_SESSION_STATES)}
)

// The outcomes of an answer of an endpoint for Dispatch. Generated from each answer's outcomes.
const (
${goNamedValues("DispatchOutcome", outcomes())}
)

// dispatchRequestIDPattern is a request's id. Generated from DISPATCH_ENDPOINT_REQUEST_ID_PATTERN.
var dispatchRequestIDPattern = ${goRegexp(endpoints.DISPATCH_ENDPOINT_REQUEST_ID_PATTERN)}

${written.map(([name, schema]) => goStruct(name, schema)).join("\n\n")}

${read.map(([name]) => decoder(name)).join("\n\n")}

${bodies.map(([name, schema]) => `var ${shapeName(name)} = bodyShape${shapeLiteral(schema)}`).join("\n\n")}
`;
}

function outcomes(): string[] {
  const found = new Set<string>();
  for (const { answer } of Object.values(endpoints.DISPATCH_ENDPOINT_BODIES)) {
    for (const arm of arms(answer as unknown as z.ZodDiscriminatedUnion)) {
      found.add((arm.shape.outcome as z.ZodLiteral<string>).value);
    }
  }
  return [...found];
}
