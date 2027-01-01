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
  readonly routes: readonly {
    readonly route: string;
    readonly segments: readonly string[];
    /** The methods the route declares, in lower case. */
    readonly methods: ReadonlySet<string>;
  }[];
}

export function readDocument(file: string): OpenApiDocument {
  const path = fileURLToPath(new URL(`../../../contracts/schemas/${file}`, import.meta.url));
  return JSON.parse(readFileSync(path, "utf8")) as OpenApiDocument;
}

export function routeTable(document: OpenApiDocument): RouteTable["routes"] {
  return Object.entries(document.paths).map(([route, item]) => ({
    methods: new Set(Object.keys(item ?? {}).map((method) => method.toLowerCase())),
    route,
    segments: route.split("/"),
  }));
}

/** A path segment as Go's router compares it with a literal segment: percent-decoded after the
 *  path is split, so `%6fpen` is `open` and `%2F` stays inside its segment. */
function segmentOf(raw: string): string {
  try {
    return decodeURIComponent(raw);
  } catch {
    return raw;
  }
}

/** The templated route `path` is an instance of, or undefined where none is. A `{name}` segment
 *  takes one nonempty path segment; the route with the most literal segments wins, as the most
 *  specific pattern wins in Go's router. Given `method`, only routes that declare it count, so
 *  `PATCH /asks/open` is `PATCH /asks/{id}` even where `GET /asks/open` exists. */
export function routeOf({ routes }: RouteTable, path: string, method?: string): string | undefined {
  const wanted = path.split("/");
  const lower = method?.toLowerCase();
  let best: string | undefined;
  let bestLiterals = -1;
  for (const { route, segments, methods } of routes) {
    if (segments.length !== wanted.length) continue;
    if (lower !== undefined && !methods.has(lower)) continue;
    let literals = 0;
    let matches = true;
    for (const [index, segment] of segments.entries()) {
      const given = segmentOf(wanted[index] ?? "");
      if (segment.startsWith("{") && segment.endsWith("}")) {
        if (given !== "") continue;
        matches = false;
        break;
      }
      if (segment !== given) {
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

export function schemaPointer(
  root: string,
  route: string,
  method: string,
  code: string,
  mediaType = "application/json"
): string {
  return (
    `${root}#/paths/${step(route)}/${method}/responses/${step(code)}` +
    `/content/${step(mediaType)}/schema`
  );
}

/** The media type of a `Content-Type` value, without its parameters, in lower case. */
export function mediaTypeOf(contentType: string): string {
  return (contentType.split(";")[0] ?? "").trim().toLowerCase();
}

/** Whether a body of `media` is JSON: `application/json` or a `+json` type. */
export function isJsonMediaType(media: string): boolean {
  return media === "application/json" || media.endsWith("+json");
}

/** The declared media range that takes `media`, the most specific first: the type itself, then
 *  its family (such as `text/` with a star), then any type. */
function declaredRange(declared: readonly string[], media: string): string | undefined {
  const lower = new Map(declared.map((range) => [range.toLowerCase(), range]));
  const family = `${media.split("/")[0] ?? ""}/*`;
  return lower.get(media) ?? lower.get(family) ?? lower.get("*/*");
}

function underRoot(path: string, root: string): boolean {
  return path === root || path.startsWith(`${root}/`);
}

const DISPATCH_CONTRACTS = [
  { file: "dispatch-openapi.json", id: "dispatch", root: "/api/v1" },
  { file: "dispatch-openapi-v2.json", id: "dispatch-v2", root: "/api/v2" },
] as const;

/** Whether Dispatch's contract covers `path`: each API root and every path under it. */
export function coveredByContract(path: string): boolean {
  return DISPATCH_CONTRACTS.some(({ root }) => underRoot(path, root));
}

export interface ContractDocument {
  readonly id: string;
  /** The API root the document describes, such as `/api/v2`: the root and every path under it. */
  readonly root: string;
  readonly document: OpenApiDocument;
}

type OffContract = (
  method: string,
  path: string,
  status: number,
  body: unknown,
  /** The answer's `Content-Type`; a body goes out as `application/json` unless it names another. */
  contentType?: string
) => string | undefined;

/** The reader of answers against `documents`. A path under no document's root is not checked.
 *  A path no route takes is a draft: the page needs a route the Go route table does not have
 *  yet. A media type the response does not declare, or a declared schema that does not compile,
 *  is off the contract, not a pass. */
export function contractReader(documents: readonly ContractDocument[]): OffContract {
  const ajv = new Ajv2020({ allErrors: false, strict: false, validateFormats: false });
  const contracts = documents.map((given) => {
    ajv.addSchema({ $id: given.id, ...given.document });
    return { ...given, routes: routeTable(given.document) };
  });
  return (method, path, status, body, contentType = "application/json") => {
    const contract = contracts.find(({ root }) => underRoot(path, root));
    if (contract === undefined) return undefined;
    const upper = method.toUpperCase();
    const where = `${upper} ${path} ${status}`;
    const lower = method.toLowerCase();
    const route = routeOf(contract, path, lower);
    if (route === undefined) {
      const other = routeOf(contract, path);
      if (other !== undefined) return `${where}: the contract declares no ${upper} on ${other}`;
      return `${where}: no route of the contract takes this path, so it is a draft route until Dispatch serves it`;
    }
    const operation = contract.document.paths[route]?.[lower];
    if (operation === undefined) return `${where}: the contract declares no ${upper} on ${route}`;
    const declared = operation.responses ?? {};
    const code = declared[String(status)] === undefined ? "default" : String(status);
    if (declared[code] === undefined) {
      return `${where}: the contract declares no ${status} and no default for ${upper} ${route}`;
    }
    const content = declared[code]?.content ?? {};
    const ranges = Object.keys(content);
    if (ranges.length === 0 || status === 204 || status === 304) return undefined;
    if (body === undefined) {
      return `${where}: the contract declares a body (${ranges.join(", ")}) for ${upper} ${route} ${code}, and the answer has none`;
    }
    const media = mediaTypeOf(contentType);
    const range = declaredRange(ranges, media);
    if (range === undefined) {
      return `${where}: the answer is ${media}, and the contract declares ${ranges.join(", ")} for ${upper} ${route} ${code}`;
    }
    if (content[range]?.schema === undefined || !isJsonMediaType(media)) return undefined;
    const pointer = schemaPointer(contract.id, route, lower, code, range);
    let validate: ReturnType<Ajv2020["getSchema"]>;
    try {
      validate = ajv.getSchema(pointer);
    } catch (error) {
      const reason = error instanceof Error ? error.message : String(error);
      return `${where}: the contract's schema at ${pointer} does not compile - ${reason}`;
    }
    if (validate === undefined) return `${where}: the contract holds no schema at ${pointer}`;
    if (validate(body)) return undefined;
    return `${where}: the answer fails the contract's schema - ${ajv.errorsText(validate.errors)}`;
  };
}

let dispatchReader: OffContract | undefined;

/** Why Dispatch's contract does not hold this answer, or undefined where it does or does not
 *  cover the path (`/auth`, the live socket). */
export function offContract(
  method: string,
  path: string,
  status: number,
  body: unknown,
  contentType?: string
): string | undefined {
  dispatchReader ??= contractReader(
    DISPATCH_CONTRACTS.map(({ file, id, root }) => ({ document: readDocument(file), id, root }))
  );
  return dispatchReader(method, path, status, body, contentType);
}
