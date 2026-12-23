import { readFileSync } from "node:fs";

type Json = null | boolean | number | string | readonly Json[] | { readonly [key: string]: Json };

export interface OpenApiDocument {
  readonly components: { readonly schemas: Readonly<Record<string, Json>> };
  readonly paths: Readonly<
    Record<
      string,
      Readonly<
        Record<
          string,
          {
            readonly responses?: Readonly<
              Record<string, { readonly content?: Record<string, { readonly schema?: Json }> }>
            >;
          }
        >
      >
    >
  >;
}

export interface RouteSchema {
  readonly route: string;
  readonly status: string;
  readonly schema: Json;
  readonly components: { readonly schemas: Readonly<Record<string, Json>> };
}

const COMPONENT_REF = "#/components/schemas/";

function refsIn(value: Json, into: Set<string>): void {
  if (value === null || typeof value !== "object") return;
  if (Array.isArray(value)) {
    for (const item of value) refsIn(item, into);
    return;
  }
  for (const [key, member] of Object.entries(value as Record<string, Json>)) {
    if (key === "$ref" && typeof member === "string" && member.startsWith(COMPONENT_REF)) {
      into.add(member.slice(COMPONENT_REF.length));
    } else {
      refsIn(member, into);
    }
  }
}

export function routeSchema(document: OpenApiDocument, route: string, status = "200"): RouteSchema {
  const [method = "", path = ""] = route.split(" ");
  const schema =
    document.paths[path]?.[method.toLowerCase()]?.responses?.[status]?.content?.["application/json"]
      ?.schema;
  if (schema === undefined) throw new Error(`${route} declares no JSON answer for ${status}`);
  const reached = new Set<string>();
  const pending = new Set<string>();
  refsIn(schema, pending);
  for (const name of pending) {
    pending.delete(name);
    if (reached.has(name)) continue;
    const component = document.components.schemas[name];
    if (component === undefined) throw new Error(`${route} reaches ${name}, which is no component`);
    reached.add(name);
    refsIn(component, pending);
  }
  const schemas: Record<string, Json> = {};
  for (const name of [...reached].sort()) schemas[name] = document.components.schemas[name] ?? null;
  return { components: { schemas }, route, schema, status };
}

if (import.meta.main) {
  const [file, route] = process.argv.slice(2);
  if (file === undefined || route === undefined) {
    process.stderr.write(
      "usage: bun web/src/__tests__/route-schema.ts <openapi.json> '<METHOD path>'\n"
    );
    process.exit(2);
  }
  const document = JSON.parse(readFileSync(file, "utf8")) as OpenApiDocument;
  process.stdout.write(`${JSON.stringify(routeSchema(document, route), null, 2)}\n`);
}
