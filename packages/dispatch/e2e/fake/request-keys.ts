import {
  CHECK_STATES_UNSETTLED,
  IDEMPOTENCY_KEY_HEADER,
  IDEMPOTENCY_KEY_IN_FLIGHT,
  JSON_REQUEST_MAX_BYTES,
} from "@legion/contracts/dispatch-api-constants";
import { IDEMPOTENCY_KEY_PATTERN } from "@legion/contracts/dispatch-api-limits";

import {
  type OpenApiDocument,
  type OpenApiOperation,
  type RouteTable,
  readDocument,
  routeOf,
  routeTable,
} from "./contract";

const UNSTORED_CONFLICTS: ReadonlySet<string> = new Set([
  "STALE_EPOCH",
  "PARENT_CONTENDED",
  IDEMPOTENCY_KEY_IN_FLIGHT,
  "ANCHOR_MISSING",
]);

export const V1_UNKEYED_WRITES: Readonly<Record<string, true>> = {
  "POST /api/v1/delivery-rank": true,
  "POST /api/v1/projects/{key}/delivery-rank": true,
};

const RELEASED_REFUSALS: Readonly<Record<string, true>> = {
  "POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert": true,
  "POST /api/v1/issues/{key}/constraints": true,
  "POST /api/v1/issues/{key}/nodes/{id}/findings": true,
  "POST /api/v1/issues/{key}/nodes/{id}/pointers": true,
  "POST /api/v1/issues/{key}/nodes/{id}/settle": true,
  "POST /api/v1/issues/{key}/nodes/{id}/state": true,
  "POST /api/v1/issues/{key}/risks": true,
  "POST /api/v2/issues/{key}/constraints": true,
  "POST /api/v2/issues/{key}/lenses": true,
  "POST /api/v2/issues/{key}/node-operations": true,
  "POST /api/v2/issues/{key}/nodes/{id}/findings": true,
  "POST /api/v2/issues/{key}/nodes/{id}/pointers": true,
  "POST /api/v2/issues/{key}/risks": true,
  "PUT /api/v2/issues/{key}/nodes/{id}/state": true,
};

export const OWN_BODY_LIMITS: Readonly<Record<string, true>> = {
  "POST /api/v1/agents/{session_id}/artifacts": true,
  "POST /api/v1/issues/{key}/artifacts": true,
  "POST /api/v1/issues/{key}/handoffs/{phase}": true,
  "POST /api/v1/markdown/file-round-trip": true,
  "POST /api/v1/markdown/round-trip": true,
  "POST /api/v1/projects/{key}/artifacts": true,
  "POST /api/v2/agents/{session_id}/artifacts": true,
  "POST /api/v2/issues/{key}/artifacts": true,
  "POST /api/v2/issues/{key}/handoffs": true,
  "POST /api/v2/issues/{key}/notice-comments": true,
  "POST /api/v2/markdown-file-round-trips": true,
  "POST /api/v2/markdown-round-trips": true,
  "POST /api/v2/projects/{key}/artifacts": true,
  "PUT /api/v2/issues/{key}/runs/{run}/launches/{number}": true,
  "PUT /api/v2/issues/{key}/runs/{run}/reports": true,
};

const MOUNTS = [
  { file: "dispatch-openapi.json", root: "/api/v1" },
  { file: "dispatch-openapi-v2.json", root: "/api/v2" },
  { file: "dispatch-openapi-internal.json", root: "/api/internal" },
] as const;

interface Mount extends RouteTable {
  readonly root: string;
  readonly document: OpenApiDocument;
}

let mounts: readonly Mount[] | undefined;

export interface MountedRoute {
  readonly name: string;
  readonly pattern: string;
  readonly values: readonly string[];
  readonly keyed: boolean;
  readonly keyAsSent: boolean;
  readonly bodyLimit: number | undefined;
  readonly problem: boolean;
  readonly keyRequired: boolean;
  readonly decodesJson: boolean;
}

function byteString(raw: string): string | undefined {
  if (/%(?![0-9A-Fa-f]{2})/u.test(raw)) return undefined;
  return raw.replace(/%([0-9A-Fa-f]{2})/gu, (_, hex: string) =>
    String.fromCharCode(Number.parseInt(hex, 16))
  );
}

function requestContent(operation: OpenApiOperation | undefined): object {
  const body = operation?.requestBody;
  if (typeof body !== "object" || body === null || !("content" in body)) return {};
  return typeof body.content === "object" && body.content !== null ? body.content : {};
}

export function mountedRoute(method: string, path: string): MountedRoute | undefined {
  mounts ??= MOUNTS.map(({ file, root }) => {
    const document = readDocument(file);
    return { document, root, routes: routeTable(document) };
  });
  const mount = mounts.find(({ root }) => path === root || path.startsWith(`${root}/`));
  if (mount === undefined) return undefined;
  const lower = method.toLowerCase();
  const pattern = routeOf(mount, path, lower);
  if (pattern === undefined) return undefined;
  const name = `${method} ${pattern}`;
  const operation = mount.document.paths[pattern]?.[lower];
  const keyParameter = (operation?.parameters ?? []).find(
    (parameter) => parameter.in === "header" && parameter.name === IDEMPOTENCY_KEY_HEADER
  );
  const problem = Object.hasOwn(
    operation?.responses?.default?.content ?? {},
    "application/problem+json"
  );
  const keyAsSent = mount.root !== "/api/v1";
  const given = path.split("/");
  return {
    bodyLimit: Object.hasOwn(OWN_BODY_LIMITS, name) ? undefined : JSON_REQUEST_MAX_BYTES,
    decodesJson: problem && Object.hasOwn(requestContent(operation), "application/json"),
    keyRequired: keyParameter?.required === true,
    keyAsSent,
    keyed: keyAsSent
      ? keyParameter !== undefined
      : (method === "POST" || method === "PATCH") && !Object.hasOwn(V1_UNKEYED_WRITES, name),
    name,
    pattern,
    problem,
    values: pattern.split("/").flatMap((segment, index) => {
      if (!segment.startsWith("{")) return [];
      const raw = given[index] ?? "";
      return [byteString(raw) ?? raw];
    }),
  };
}

export interface ParsedKey {
  readonly logical: string;
  readonly echo: string;
}

const BLANK_EDGES = /^[ \t]+|[ \t]+$/gu;
const GO_SPACE_EDGES = /^[\t\n\v\f\r \u0085\u00A0]+|[\t\n\v\f\r \u0085\u00A0]+$/gu;

export function keyOf(header: string, asSent: boolean): ParsedKey | undefined {
  const bare = header.replace(asSent ? BLANK_EDGES : GO_SPACE_EDGES, "");
  const logical =
    bare.length >= 2 && bare.startsWith('"') && bare.endsWith('"') ? bare.slice(1, -1) : bare;
  if (!IDEMPOTENCY_KEY_PATTERN.test(logical)) return undefined;
  return { echo: asSent ? header : logical, logical };
}

function queryOf(search: string): string {
  const values = new Map<string, string[]>();
  for (const pair of search.replace(/^\?/u, "").split("&")) {
    if (pair === "" || pair.includes(";")) continue;
    const at = pair.indexOf("=");
    const name = byteString((at === -1 ? pair : pair.slice(0, at)).replaceAll("+", " "));
    const value = byteString((at === -1 ? "" : pair.slice(at + 1)).replaceAll("+", " "));
    if (name === undefined || value === undefined) continue;
    values.set(name, [...(values.get(name) ?? []), value]);
  }
  return JSON.stringify(
    [...values].sort(([left], [right]) => (left < right ? -1 : left > right ? 1 : 0))
  );
}

const TOKEN = /^[!#$%&'*+\-.^_`|~0-9A-Za-z]+$/u;
const MEDIA_TYPE = /^[!#$%&'*+\-.^_`|~0-9A-Za-z]+(\/[!#$%&'*+\-.^_`|~0-9A-Za-z]+)?$/u;
const PARAMETER =
  /^\s*;\s*([!#$%&'*+\-.^_`|~0-9A-Za-z]+)\s*=\s*("(?:[^"\\]|\\.)*"|[!#$%&'*+\-.^_`|~0-9A-Za-z]+)/u;

export function mediaTypeKey(contentType: string): string {
  const raw = contentType.replace(GO_SPACE_EDGES, "");
  const semicolon = raw.indexOf(";");
  const type = (semicolon === -1 ? raw : raw.slice(0, semicolon)).trim().toLowerCase();
  if (!MEDIA_TYPE.test(type)) return raw;
  const parameters = new Map<string, string>();
  let rest = semicolon === -1 ? "" : raw.slice(semicolon);
  while (rest.trim() !== "" && rest.trim() !== ";") {
    const found = PARAMETER.exec(rest);
    const [whole = "", name = "", value = ""] = found ?? [];
    const decoded = value.startsWith('"')
      ? value.slice(1, -1).replace(/\\([()<>@,;:\\"/[\]?=])/gu, "$1")
      : value;
    const held = parameters.get(name.toLowerCase());
    if (found === null || (held !== undefined && held !== decoded)) return raw;
    parameters.set(name.toLowerCase(), decoded);
    rest = rest.slice(whole.length);
  }
  parameters.delete("boundary");
  const written = [...parameters]
    .sort(([left], [right]) => (left < right ? -1 : 1))
    .map(([name, value]) =>
      TOKEN.test(value) ? `${name}=${value}` : `${name}="${value.replace(/(["\\])/gu, "\\$1")}"`
    );
  return [type, ...written].join("; ");
}

export function fingerprint(
  method: string,
  route: MountedRoute,
  search: string,
  contentType: string,
  body: Buffer | null
): string {
  const fields = [
    method,
    route.pattern,
    ...route.values,
    queryOf(search),
    mediaTypeKey(contentType),
  ];
  return `${JSON.stringify(fields)}\n${body?.toString("base64") ?? ""}`;
}

export function storedAnswer(
  route: MountedRoute,
  status: number,
  code: string | undefined
): boolean {
  if (status >= 400 && status < 500 && Object.hasOwn(RELEASED_REFUSALS, route.name)) return false;
  if (status === 403) return code !== "ISSUE_CREATE_SCOPE_REQUIRED";
  if (status === 409 && code !== undefined && UNSTORED_CONFLICTS.has(code)) return false;
  if (status === 503) return code === CHECK_STATES_UNSETTLED;
  return status < 500 && status !== 401 && status !== 408 && status !== 429;
}

export type Claim<A> =
  | { readonly kind: "run"; settle(answer: A | undefined, landed: boolean): void }
  | { readonly kind: "in flight" }
  | { readonly kind: "reused" }
  | { readonly kind: "committed"; readonly method: string; readonly path: string }
  | { readonly kind: "replay"; readonly answer: A };

interface Held<A> {
  readonly digest: string;
  readonly method: string;
  readonly path: string;
  answer?: A;
  committed?: true;
}

export class RequestKeys<A> {
  readonly #held = new Map<string, Held<A>>();

  claim(owner: string, key: string, digest: string, method: string, path: string): Claim<A> {
    const name = `${owner}\n${key}`;
    const held = this.#held.get(name);
    if (held !== undefined) {
      if (held.digest !== digest) return { kind: "reused" };
      if (held.answer !== undefined) return { answer: held.answer, kind: "replay" };
      if (held.committed) return { kind: "committed", method: held.method, path: held.path };
      return { kind: "in flight" };
    }
    const claimed: Held<A> = { digest, method, path };
    this.#held.set(name, claimed);
    return {
      kind: "run",
      settle: (answer, landed) => {
        if (answer !== undefined) claimed.answer = answer;
        else if (landed) claimed.committed = true;
        else this.#held.delete(name);
      },
    };
  }
}
