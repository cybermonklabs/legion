import { readFileSync } from "node:fs";
import { Ajv2020 } from "ajv/dist/2020";

export type Schema = { readonly [member: string]: unknown };

interface OpenApiDocument {
  readonly components: { readonly schemas: Readonly<Record<string, Schema>> };
  readonly paths: Readonly<
    Record<
      string,
      Readonly<
        Record<
          string,
          { readonly responses: Readonly<Record<string, Schema>>; readonly requestBody?: Schema }
        >
      >
    >
  >;
}

const checkoutDocument = JSON.parse(
  readFileSync(new URL("../../contracts/schemas/dispatch-openapi.json", import.meta.url), "utf8")
) as OpenApiDocument;

const answeredAsACommentReply = checkoutDocument.paths["/api/v1/comments/{id}/reply"];
if (answeredAsACommentReply === undefined) {
  throw new Error("the document holds no path /api/v1/comments/{id}/reply");
}
const document: OpenApiDocument = {
  ...checkoutDocument,
  paths: {
    "/api/v1/comments/{id}/direct-replies": answeredAsACommentReply,
    ...checkoutDocument.paths,
  },
};

interface Version {
  readonly id: string;
  readonly document: OpenApiDocument;
  readonly ajv: Ajv2020;
}

const COMPONENTS = "#/components/schemas/";
const V2_ID = "dispatch-v2";

function holding(id: string, held: OpenApiDocument): Version {
  const ajv = new Ajv2020({ allErrors: true, strict: false, validateFormats: false });
  ajv.addSchema({ $id: id, ...held });
  return { id, document: held, ajv };
}

const V1 = holding("dispatch", document);

let v2: Version | undefined;

function versionTwo(): Version {
  v2 ??= holding(
    V2_ID,
    JSON.parse(
      readFileSync(
        new URL("../../contracts/schemas/dispatch-openapi-v2.json", import.meta.url),
        "utf8"
      ).replaceAll(`"${COMPONENTS}`, `"${V2_ID}${COMPONENTS}`)
    ) as OpenApiDocument
  );
  return v2;
}

function versionOf(route: string): Version {
  const [, path = ""] = route.split(" ");
  return path.startsWith("/api/v2/") ? versionTwo() : V1;
}

function resolved(schema: Schema): Schema {
  const ref = schema.$ref;
  if (typeof ref !== "string") return schema;
  const [version = "", name = ""] = ref.split(COMPONENTS);
  const held = version === V2_ID ? versionTwo().document : document;
  const target = held.components.schemas[name];
  if (target === undefined) throw new Error(`the document holds no schema ${ref}`);
  return resolved(target);
}

export type Extent = "least" | "most";

const MOST_DEPTH = 6;

function stringOf(schema: Schema): string {
  if (Array.isArray(schema.enum)) return String(schema.enum[0]);
  switch (schema.format) {
    case "date-time":
      return "2026-11-17T01:00:00Z";
    case "uuid":
      return "00000000-0000-4000-8000-000000000001";
    case "email":
      return "ada@example.com";
    case "uri":
      return "https://example.org/";
    default:
      return "x".repeat(typeof schema.minLength === "number" ? Math.max(schema.minLength, 1) : 1);
  }
}

export function instance(raw: Schema, extent: Extent, depth = 0): unknown {
  const schema = resolved(raw);
  if ("const" in schema) return schema.const;
  const branches = (schema.anyOf ?? schema.oneOf) as Schema[] | undefined;
  if (branches !== undefined) {
    if (extent === "least" && branches.some((branch) => resolved(branch).type === "null")) {
      return null;
    }
    const values = branchesOf(schema);
    if (values.length > 1) {
      throw new Error(
        `a union of ${values.length} branches below an answer's members: an instance writes one of them, and answersOf splits only the top and its members`
      );
    }
    return values[0] === undefined ? null : instance(values[0], extent, depth);
  }
  if (Array.isArray(schema.allOf)) {
    return Object.assign(
      {},
      ...(schema.allOf as Schema[]).map((part) => instance(part, extent, depth) as object)
    );
  }
  const types = Array.isArray(schema.type) ? (schema.type as string[]) : [schema.type];
  if (extent === "least" && types.includes("null")) return null;
  const type = types.find((name) => name !== "null") ?? (schema.properties ? "object" : undefined);
  switch (type) {
    case "object": {
      const required = new Set((schema.required as string[] | undefined) ?? []);
      const properties = (schema.properties ?? {}) as Record<string, Schema>;
      const out: Record<string, unknown> = {};
      for (const [name, member] of Object.entries(properties)) {
        const wanted = required.has(name) || (extent === "most" && depth < MOST_DEPTH);
        if (wanted) out[name] = instance(member, required.has(name) ? extent : "most", depth + 1);
      }
      if (extent === "most" && typeof schema.additionalProperties === "object") {
        out.k = instance(schema.additionalProperties as Schema, extent, depth + 1);
      }
      return out;
    }
    case "array":
      return extent === "least" || depth >= MOST_DEPTH
        ? []
        : [instance((schema.items ?? {}) as Schema, extent, depth + 1)];
    case "string":
      return stringOf(schema);
    case "integer":
    case "number": {
      const minimum = typeof schema.minimum === "number" ? schema.minimum : 1;
      return typeof schema.exclusiveMinimum === "number" ? schema.exclusiveMinimum + 1 : minimum;
    }
    case "boolean":
      return extent === "most";
    default:
      return {};
  }
}

function operationOf(route: string) {
  const [method, path] = route.split(" ") as [string, string];
  const operation = versionOf(route).document.paths[path]?.[method.toLowerCase()];
  if (operation === undefined) throw new Error(`the document holds no operation ${route}`);
  return { method: method.toLowerCase(), path, operation };
}

const PROBLEM = "application/problem+json";

function mediaTypeOf(route: string, status: number): string {
  return versionOf(route) !== V1 && status >= 400 ? PROBLEM : "application/json";
}

function answerSchema(route: string, status: number): Schema {
  const answer = operationOf(route).operation.responses[String(status)];
  const schema = (answer?.content as Record<string, { schema: Schema }> | undefined)?.[
    mediaTypeOf(route, status)
  ]?.schema;
  if (schema === undefined) throw new Error(`${route} declares no JSON body for ${status}`);
  return schema;
}

function memberBranches(raw: Schema): Schema[] {
  const schema = resolved(raw);
  const properties = (schema.properties ?? {}) as Record<string, Schema>;
  for (const [name, member] of Object.entries(properties)) {
    const branches = branchesOf(member);
    if (branches.length < 2) continue;
    return branches.flatMap((branch) =>
      memberBranches({ ...schema, properties: { ...properties, [name]: branch } })
    );
  }
  return [raw];
}

export function answersOf(route: string): { status: number; branch: number; schema: Schema }[] {
  const out: { status: number; branch: number; schema: Schema }[] = [];
  const declared = Object.keys(operationOf(route).operation.responses).filter((status) =>
    status.startsWith("2")
  );
  for (const status of declared.map(Number)) {
    const schema = answerSchema(route, status);
    const top = resolved(schema);
    const branches = (top.anyOf ?? top.oneOf) as Schema[] | undefined;
    for (const [branch, part] of (branches ?? [schema]).flatMap(memberBranches).entries()) {
      out.push({ status, branch, schema: part });
    }
  }
  return out;
}

export function onRoute(template: string, path: string): boolean {
  const wanted = template.split("/");
  const got = path.split("/");
  return (
    wanted.length === got.length &&
    wanted.every((segment, index) => segment.startsWith("{") || segment === got[index])
  );
}

export function routeOf(method: string, path: string): string | undefined {
  const literal = (template: string) =>
    template.split("/").filter((segment) => !segment.startsWith("{")).length;
  const templates = Object.entries(versionOf(`${method} ${path}`).document.paths)
    .filter(
      ([template, operations]) => onRoute(template, path) && method.toLowerCase() in operations
    )
    .map(([template]) => template)
    .sort((a, b) => literal(b) - literal(a));
  return templates[0] === undefined ? undefined : `${method.toUpperCase()} ${templates[0]}`;
}

export function leastAnswerFor(
  method: string,
  path: string,
  branch = 0
): { readonly status: number; readonly body: unknown } | undefined {
  const route = routeOf(method, path);
  if (route === undefined) return undefined;
  const answer = answersOf(route)[branch];
  if (answer === undefined) return undefined;
  return { status: answer.status, body: instance(answer.schema, "least") };
}

export function answerErrors(route: string, status: number, body: unknown): string[] {
  const version = versionOf(route);
  answerSchema(route, status);
  const { method, path } = operationOf(route);
  const [pointer, type] = [path, mediaTypeOf(route, status)].map((segment) =>
    segment.replaceAll("~", "~0").replaceAll("/", "~1")
  );
  const validate = version.ajv.getSchema(
    `${version.id}#/paths/${pointer}/${method}/responses/${status}/content/${type}/schema`
  );
  if (validate === undefined) throw new Error(`Ajv holds no schema of ${route} ${status}`);
  if (validate(body)) return [];
  return (validate.errors ?? []).map((error) => `${error.instancePath || "/"} ${error.message}`);
}

function branchesOf(raw: Schema): Schema[] {
  const schema = resolved(raw);
  const branches = (schema.anyOf ?? schema.oneOf) as Schema[] | undefined;
  if (branches === undefined) return [schema];
  return branches
    .filter((branch) => resolved(branch).type !== "null")
    .flatMap((branch) => branchesOf(branch));
}

function objectParts(branch: Schema | undefined): Schema[] {
  if (branch === undefined) return [];
  const schema = resolved(branch);
  if (Array.isArray(schema.allOf)) return (schema.allOf as Schema[]).flatMap(objectParts);
  return [schema];
}

function declaredIn(parts: readonly Schema[], name: string): Schema | undefined {
  return parts
    .map((part) => (part.properties as Record<string, Schema> | undefined)?.[name])
    .find((declared) => declared !== undefined);
}

function branchFor(raw: Schema, value: unknown): Schema | undefined {
  const branches = branchesOf(raw);
  if (branches.length <= 1) return branches[0];
  const fits = branches.find((branch) => undeclaredIn(branch, value, "") === undefined);
  if (fits !== undefined) return fits;
  const own =
    typeof value === "object" && value !== null && !Array.isArray(value) ? Object.keys(value) : [];
  const declared = branches.map((branch) => {
    const parts = objectParts(branch);
    return own.filter((name) => declaredIn(parts, name) !== undefined).length;
  });
  return branches[declared.indexOf(Math.max(...declared))];
}

function laidOver(raw: Schema, members: unknown): unknown {
  if (typeof members !== "object" || members === null || Array.isArray(members)) return members;
  const parts = objectParts(branchFor(raw, members));
  const out: Record<string, unknown> = Object.assign(
    {},
    ...parts.map((part) => instance({ ...part, type: "object" }, "least") as object)
  );
  for (const [name, value] of Object.entries(members)) {
    const member = declaredIn(parts, name);
    out[name] = member === undefined ? value : laidOver(member, value);
  }
  return out;
}

function undeclaredMember(raw: Schema, value: unknown, at: string): string | undefined {
  return undeclaredIn(branchFor(raw, value), value, at);
}

function undeclaredIn(branch: Schema | undefined, value: unknown, at: string): string | undefined {
  const parts = objectParts(branch);
  if (Array.isArray(value)) {
    const items = parts.find((part) => part.items !== undefined)?.items as Schema | undefined;
    if (items === undefined) return undefined;
    for (const [index, item] of value.entries()) {
      const found = undeclaredMember(items, item, `${at}.${index}`);
      if (found !== undefined) return found;
    }
    return undefined;
  }
  if (typeof value !== "object" || value === null) return undefined;
  const open = parts.some(
    (part) =>
      part.properties === undefined ||
      (part.additionalProperties !== undefined && part.additionalProperties !== false)
  );
  if (open) return undefined;
  for (const [name, member] of Object.entries(value)) {
    const path = at === "" ? name : `${at}.${name}`;
    const declared = declaredIn(parts, name);
    if (declared === undefined) return path;
    const found = undeclaredMember(declared, member, path);
    if (found !== undefined) return found;
  }
  return undefined;
}

export function routeAnswer<T = Record<string, unknown>>(
  route: string,
  members: Record<string, unknown>,
  status?: number
): T {
  const statuses = [...new Set(answersOf(route).map((answer) => answer.status))];
  const declared = status ?? (statuses.length === 1 ? statuses[0] : undefined);
  if (declared === undefined) {
    throw new Error(
      `${route} declares the 2xx statuses ${statuses.join(", ")}: name the one served`
    );
  }
  const schema = answerSchema(route, declared);
  const stray = undeclaredMember(schema, members, "");
  if (stray !== undefined) {
    throw new Error(`a stub's answer to ${route} names ${stray}, which the route does not declare`);
  }
  const answer = laidOver(schema, members);
  const errors = answerErrors(route, declared, answer);
  if (errors.length > 0) {
    throw new Error(
      `a stub's ${declared} answer to ${route} is not one it declares: ${errors.join("; ")}`
    );
  }
  return answer as T;
}

export function problemAnswer(
  status: number,
  refusal: { readonly code: string; readonly error: string; readonly [member: string]: unknown }
): Response {
  return Response.json(
    { type: "about:blank", title: "Refused", status, detail: refusal.error, ...refusal },
    { status, headers: { "Content-Type": PROBLEM } }
  );
}
