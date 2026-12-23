/**
 * The schema one route of Dispatch's OpenAPI document declares for its answer, with only the
 * components that schema reaches: what a test needs to hold a recorded answer to the schema of a
 * build it no longer has. `api/answers-read-compat.test.ts` reads the answers read's schema at
 * the merge base of INFRA-8121 from `api/__fixtures__/answers-read-*-at-8added0b.json`, which this
 * file wrote:
 *
 *     dir=$(mktemp -d)
 *     git -C ../.. archive 8added0b | tar -x -C "$dir"
 *     (cd "$dir/packages/envoy" && GOWORK="$dir/go.work" GOTOOLCHAIN=go1.27.3 GOFLAGS= \
 *       go run ./cmd/dispatch openapi --version 1 --out "$dir/v1.json")
 *     bun web/src/__tests__/route-schema.ts "$dir/v1.json" "GET /api/v1/me/answers" > web/src/api/__fixtures__/answers-read-v1-at-8added0b.json
 *
 * Run from `packages/dispatch`; repeat with `--version 2`, `v2.json`, and `GET /api/v2/me/answers`
 * for `answers-read-v2-at-8added0b.json`. The fixture uses that revision's emitter, not the head's.
 */
import { readFileSync } from "node:fs";

type Json = null | boolean | number | string | readonly Json[] | { readonly [key: string]: Json };

/** The parts of an OpenAPI document a route's answer is read from. */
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

/** One route's answer schema, and every component it reaches by `$ref`, by name. */
export interface RouteSchema {
  readonly route: string;
  readonly status: string;
  readonly schema: Json;
  readonly components: { readonly schemas: Readonly<Record<string, Json>> };
}

const COMPONENT_REF = "#/components/schemas/";

/** The component names `value` refers to, at any depth. */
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

/** The JSON answer schema `route` (`"GET /api/v1/me/answers"`) declares for `status`, and the
 *  components it reaches, sorted by name. Throws where the document declares no such answer or
 *  a `$ref` names a component it does not hold. */
export function routeSchema(document: OpenApiDocument, route: string, status = "200"): RouteSchema {
  const [method = "", path = ""] = route.split(" ");
  const schema =
    document.paths[path]?.[method.toLowerCase()]?.responses?.[status]?.content?.["application/json"]
      ?.schema;
  if (schema === undefined) throw new Error(`${route} declares no JSON answer for ${status}`);
  const reached = new Set<string>();
  const pending = new Set<string>();
  refsIn(schema, pending);
  // A Set's iterator also visits what is added while it runs, so this walks every reached name.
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
