/**
 * Dispatch's API contract as the tests and the fake read it: the OpenAPI documents the Go route
 * table renders (`packages/contracts/schemas/dispatch-openapi.json` for `/api/v1`,
 * `dispatch-openapi-v2.json` for `/api/v2`; `bun ../contracts/scripts/gen-api.ts` writes them
 * from the committed per-path files). `e2e/stub/recordings-contract.test.ts` checks every
 * committed recording with these readers, and the fake of `server.ts` checks each answer it sends
 * with `offContract`, so both read the contract one way.
 */

import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { Ajv2020 } from "ajv/dist/2020";

export interface OpenApiOperation {
  requestBody?: unknown;
  responses?: Record<string, { content?: Record<string, { schema?: unknown } | undefined> }>;
}

export interface OpenApiDocument {
  components?: { schemas?: Record<string, unknown> };
  paths: Record<string, Record<string, OpenApiOperation | undefined> | undefined>;
}

export interface RouteTable {
  readonly routes: readonly { readonly route: string; readonly segments: readonly string[] }[];
}

export function readDocument(file: string): OpenApiDocument {
  const path = fileURLToPath(new URL(`../../../contracts/schemas/${file}`, import.meta.url));
  return JSON.parse(readFileSync(path, "utf8")) as OpenApiDocument;
}

export function routeTable(document: OpenApiDocument): RouteTable["routes"] {
  return Object.keys(document.paths).map((route) => ({ route, segments: route.split("/") }));
}

/** The templated route `path` is an instance of, or undefined where none is. A `{name}` segment
 *  takes one path segment; the route with the most literal segments wins. */
export function routeOf({ routes }: RouteTable, path: string): string | undefined {
  const wanted = path.split("/");
  let best: string | undefined;
  let bestLiterals = -1;
  for (const { route, segments } of routes) {
    if (segments.length !== wanted.length) continue;
    let literals = 0;
    let matches = true;
    for (const [index, segment] of segments.entries()) {
      if (segment.startsWith("{") && segment.endsWith("}")) continue;
      if (segment !== wanted[index]) {
        matches = false;
        break;
      }
      literals += 1;
    }
    if (matches && literals > bestLiterals) {
      best = route;
      bestLiterals = literals;
    }
  }
  return best;
}

export function step(name: string): string {
  return name.replaceAll("~", "~0").replaceAll("/", "~1");
}

export function schemaPointer(root: string, route: string, method: string, code: string): string {
  return (
    `${root}#/paths/${step(route)}/${method}/responses/${step(code)}` +
    `/content/${step("application/json")}/schema`
  );
}

interface LoadedContract extends RouteTable {
  readonly id: string;
  readonly prefix: string;
  readonly document: OpenApiDocument;
}

let loaded: { readonly ajv: Ajv2020; readonly contracts: readonly LoadedContract[] } | undefined;

function contracts() {
  if (loaded !== undefined) return loaded;
  const ajv = new Ajv2020({ allErrors: false, strict: false, validateFormats: false });
  const read = [
    { file: "dispatch-openapi.json", id: "dispatch", prefix: "/api/v1/" },
    { file: "dispatch-openapi-v2.json", id: "dispatch-v2", prefix: "/api/v2/" },
  ].map(({ file, id, prefix }) => {
    const document = readDocument(file);
    ajv.addSchema({ $id: id, ...document });
    return { document, id, prefix, routes: routeTable(document) };
  });
  loaded = { ajv, contracts: read };
  return loaded;
}

/** Why the contract does not hold this answer, or undefined where it does or does not cover the
 *  path (`/auth`, the live socket). A path no route takes is a draft: the page needs a route the
 *  Go route table does not have yet. */
export function offContract(
  method: string,
  path: string,
  status: number,
  body: unknown
): string | undefined {
  const { ajv, contracts: all } = contracts();
  const contract = all.find(({ prefix }) => path.startsWith(prefix));
  if (contract === undefined) return undefined;
  const upper = method.toUpperCase();
  const where = `${upper} ${path} ${status}`;
  const route = routeOf(contract, path);
  if (route === undefined) {
    return `${where}: no route of the contract takes this path, so it is a draft route until Dispatch serves it`;
  }
  const lower = method.toLowerCase();
  const operation = contract.document.paths[route]?.[lower];
  if (operation === undefined) return `${where}: the contract declares no ${upper} on ${route}`;
  const declared = operation.responses ?? {};
  const code = declared[String(status)] === undefined ? "default" : String(status);
  if (declared[code] === undefined) {
    return `${where}: the contract declares no ${status} and no default for ${upper} ${route}`;
  }
  if (declared[code]?.content?.["application/json"]?.schema === undefined) return undefined;
  const validate = ajv.getSchema(schemaPointer(contract.id, route, lower, code));
  if (validate === undefined || validate(body)) return undefined;
  return `${where}: the answer fails the contract's schema - ${ajv.errorsText(validate.errors)}`;
}
