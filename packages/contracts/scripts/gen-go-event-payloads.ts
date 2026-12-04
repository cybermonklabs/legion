import { z } from "zod";
import openapi from "../schemas/dispatch-openapi.json";
import { DISPATCH_EVENT_TYPES, EVENT_PAYLOAD_CONTRACTS, type EventType } from "../src/dispatch-api";

// gen-go's event payload outputs: the payload contract of each event type (EVENT_PAYLOAD_CONTRACTS
// in src/dispatch-api-event-payload-contracts.ts) rendered as one JSON Schema 2020-12 document,
// one $defs entry per type of DISPATCH_EVENT_TYPES and nothing else, which the server's test hook
// that publishes an event of a given type checks a payload against. A zod contract is rendered
// from the schema itself, as gen-go-dispatch-frame.ts renders the frame's shapes; an OpenAPI
// contract is its component of schemas/dispatch-openapi.json, copied with every component it
// refers to under its own $defs, so the document refers to nothing outside itself. A type whose
// contract is the one an earlier type's is (the nine comment.* events and suggestions share one)
// is a $ref to that type's definition, so each shape is written once.

type JsonSchema = { [key: string]: unknown };

const DEFS = "#/$defs/";

const components = openapi.components.schemas as Record<string, JsonSchema>;

function pointer(segment: string) {
  return encodeURIComponent(segment.replaceAll("~", "~0").replaceAll("/", "~1"));
}

/** Every `$ref` under `node`, each passed through `rewrite`, in a copy. */
function rewriteRefs(node: unknown, rewrite: (ref: string) => string): unknown {
  if (Array.isArray(node)) return node.map((item) => rewriteRefs(item, rewrite));
  if (node === null || typeof node !== "object") return node;
  return Object.fromEntries(
    Object.entries(node).map(([key, value]) => [
      key,
      key === "$ref" && typeof value === "string" ? rewrite(value) : rewriteRefs(value, rewrite),
    ])
  );
}

/** A standalone schema, its own refs relative to its root (`#`, `#/$defs/<name>`), moved to
 *  `$defs.<type>` of the document. */
function placed(type: EventType, schema: JsonSchema): JsonSchema {
  const at = `${DEFS}${pointer(type)}`;
  return rewriteRefs(schema, (ref) => {
    if (ref !== "#" && !ref.startsWith("#/")) {
      throw new Error(`${type}'s contract refers outside itself, to ${ref}`);
    }
    return `${at}${ref.slice(1)}`;
  }) as JsonSchema;
}

function zodShape(type: EventType, schema: z.ZodType): JsonSchema {
  const { $schema: _, ...shape } = z.toJSONSchema(schema, {
    io: "input",
    unrepresentable: "throw",
    reused: "inline",
  }) as JsonSchema;
  return placed(type, shape);
}

/** The component `name` as a standalone schema: every component it refers to, at any depth, under
 *  its `$defs`, each ref to a component rewritten to that entry (or to the root, for `name`). */
function openapiShape(type: EventType, name: string): JsonSchema {
  const prefix = "#/components/schemas/";
  const componentOf = (ref: string) => {
    if (!ref.startsWith(prefix)) throw new Error(`${name} refers to ${ref}, not a component`);
    const referred = decodeURIComponent(ref.slice(prefix.length));
    if (components[referred] === undefined)
      throw new Error(`${name} refers to no component ${ref}`);
    return referred;
  };
  const referred = new Set<string>();
  const visit = (node: unknown) => {
    if (Array.isArray(node)) return node.forEach(visit);
    if (node === null || typeof node !== "object") return;
    for (const [key, value] of Object.entries(node)) {
      if (key === "$ref" && typeof value === "string") {
        const component = componentOf(value);
        if (component !== name && !referred.has(component)) {
          referred.add(component);
          visit(components[component]);
        }
      } else {
        visit(value);
      }
    }
  };
  const root = components[name];
  if (root === undefined) throw new Error(`${type}'s contract names no OpenAPI component ${name}`);
  if ("$defs" in root) throw new Error(`the OpenAPI component ${name} carries $defs of its own`);
  visit(root);
  const local = (ref: string) => {
    const component = componentOf(ref);
    return component === name ? "#" : `#/$defs/${pointer(component)}`;
  };
  const shape = rewriteRefs(root, local) as JsonSchema;
  if (referred.size > 0) {
    shape.$defs = Object.fromEntries(
      [...referred]
        .sort()
        .map((component) => [component, rewriteRefs(components[component], local)])
    );
  }
  return placed(type, shape);
}

export function renderEventPayloadsSchema() {
  const firstOf = new Map<unknown, EventType>();
  const defs: Record<string, JsonSchema> = {};
  for (const type of DISPATCH_EVENT_TYPES) {
    const contract = EVENT_PAYLOAD_CONTRACTS[type];
    const identity = "zod" in contract ? contract.zod : `openapi:${contract.openapi}`;
    const first = firstOf.get(identity);
    if (first !== undefined) {
      defs[type] = { $ref: `${DEFS}${pointer(first)}` };
      continue;
    }
    firstOf.set(identity, type);
    defs[type] =
      "zod" in contract ? zodShape(type, contract.zod) : openapiShape(type, contract.openapi);
  }
  return `${JSON.stringify(
    {
      $schema: "https://json-schema.org/draft/2020-12/schema",
      $comment:
        "Generated by scripts/gen-go.ts (gen-go-event-payloads.ts) from EVENT_PAYLOAD_CONTRACTS of src/dispatch-api-event-payload-contracts.ts and the components of schemas/dispatch-openapi.json it names. DO NOT EDIT.",
      $defs: defs,
    },
    null,
    2
  )}\n`;
}

export function renderEventPayloadsSchemaGo(schema: string) {
  if (schema.includes("`")) {
    throw new Error("the event payload schema holds a backtick, which a Go raw string cannot");
  }
  return `// Code generated by packages/contracts/scripts/gen-go.ts (gen-go-event-payloads.ts) from the
// payload contract of each event type (EVENT_PAYLOAD_CONTRACTS in packages/contracts), as
// schemas/dispatch-event-payloads.schema.json is. DO NOT EDIT.

package contracts

// DispatchEventPayloadsSchemaJSON is the JSON Schema (2020-12) of the payload of each event type
// of DispatchEventTypes: its $defs hold one entry per type, keyed by the type, and nothing else.
const DispatchEventPayloadsSchemaJSON = \`${schema.trimEnd()}\`
`;
}
