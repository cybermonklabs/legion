import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { Ajv2020 } from "ajv/dist/2020";

import { segmentOf } from "./endpoint";

export interface OpenApiOperation {
  parameters?: readonly {
    readonly in?: string;
    readonly name?: string;
    readonly required?: boolean;
  }[];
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
    readonly methods: ReadonlySet<string>;
  }[];
}

export function readDocument(file: string): OpenApiDocument {
  const path = fileURLToPath(new URL(`../../../contracts/generated/${file}`, import.meta.url));
  return JSON.parse(readFileSync(path, "utf8")) as OpenApiDocument;
}

export function routeTable(document: OpenApiDocument): RouteTable["routes"] {
  return Object.entries(document.paths).map(([route, item]) => ({
    methods: new Set(Object.keys(item ?? {}).map((method) => method.toLowerCase())),
    route,
    segments: route.split("/"),
  }));
}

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

export function mediaTypeOf(contentType: string): string {
  return (contentType.split(";")[0] ?? "").trim().toLowerCase();
}

export function isJsonMediaType(media: string): boolean {
  return media === "application/json" || media.endsWith("+json");
}

function declaredRange(declared: readonly string[], media: string): string | undefined {
  const lower = new Map(declared.map((range) => [range.toLowerCase(), range]));
  const family = `${media.split("/")[0] ?? ""}/*`;
  return lower.get(media) ?? lower.get(family) ?? lower.get("*/*");
}

export function underRoot(path: string, root: string): boolean {
  const given = path.split("/").map(segmentOf);
  const wanted = root.split("/");
  return given.length >= wanted.length && wanted.every((part, index) => given[index] === part);
}

const DISPATCH_CONTRACTS = [
  { file: "dispatch-api-v1/openapi.json", id: "dispatch", root: "/api/v1" },
  { file: "dispatch-api-v2/openapi.json", id: "dispatch-v2", root: "/api/v2" },
] as const;

export function coveredByContract(path: string): boolean {
  return DISPATCH_CONTRACTS.some(({ root }) => underRoot(path, root));
}

export interface ContractDocument {
  readonly id: string;
  readonly root: string;
  readonly document: OpenApiDocument;
}

type OffContract = (
  method: string,
  path: string,
  status: number,
  body: unknown,
  contentType?: string,
  responseCode?: "default"
) => string | undefined;

export function contractReader(documents: readonly ContractDocument[]): OffContract {
  const ajv = new Ajv2020({ allErrors: false, strict: false, validateFormats: false });
  const contracts = documents.map((given) => {
    ajv.addSchema({ $id: given.id, ...given.document });
    return { ...given, routes: routeTable(given.document) };
  });
  return (method, path, status, body, contentType = "application/json", responseCode) => {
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
    const code =
      responseCode ?? (declared[String(status)] === undefined ? "default" : String(status));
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

export function offContract(
  method: string,
  path: string,
  status: number,
  body: unknown,
  contentType?: string,
  responseCode?: "default"
): string | undefined {
  dispatchReader ??= contractReader(
    DISPATCH_CONTRACTS.map(({ file, id, root }) => ({ document: readDocument(file), id, root }))
  );
  return dispatchReader(method, path, status, body, contentType, responseCode);
}
