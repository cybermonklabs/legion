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
          {
            readonly parameters?: readonly { readonly in: string; readonly name: string }[];
            readonly responses: Readonly<Record<string, Schema>>;
            readonly requestBody?: Schema;
            readonly description?: string;
            readonly "x-refusal-codes"?: Readonly<Record<string, unknown>>;
          }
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

function holding(id: string, held: OpenApiDocument): Version {
  const ajv = new Ajv2020({ allErrors: true, strict: false, validateFormats: false });
  ajv.addSchema({ $id: id, ...held });
  return { id, document: held, ajv };
}

const V1 = holding("dispatch", document);

let v2: Version | undefined;

function versionOf(route: string): Version {
  const [, path = ""] = route.split(" ");
  if (!path.startsWith("/api/v2/")) return V1;
  v2 ??= holding(
    "dispatch-v2",
    JSON.parse(
      readFileSync(
        new URL("../../contracts/schemas/dispatch-openapi-v2.json", import.meta.url),
        "utf8"
      )
    ) as OpenApiDocument
  );
  return v2;
}

function resolved(schema: Schema, held = document): Schema {
  const ref = schema["$ref"];
  if (typeof ref !== "string") return schema;
  const name = ref.replace("#/components/schemas/", "");
  const target = held.components.schemas[name];
  if (target === undefined) throw new Error(`the document holds no schema ${ref}`);
  return resolved(target, held);
}

export type Extent = "least" | "most";

const MOST_DEPTH = 6;

function stringOf(schema: Schema): string {
  if (Array.isArray(schema["enum"])) return String(schema["enum"][0]);
  switch (schema["format"]) {
    case "date-time":
      return "2026-11-17T01:00:00Z";
    case "uuid":
      return "00000000-0000-4000-8000-000000000001";
    case "email":
      return "ada@example.com";
    case "uri":
      return "https://example.org/";
    default:
      return "x".repeat(
        typeof schema["minLength"] === "number" ? Math.max(schema["minLength"], 1) : 1
      );
  }
}

export function instance(
  raw: Schema,
  extent: Extent,
  depth: number,
  held: OpenApiDocument
): unknown {
  const schema = resolved(raw, held);
  if ("const" in schema) return schema["const"];
  const branches = (schema["anyOf"] ?? schema["oneOf"]) as Schema[] | undefined;
  if (branches !== undefined) {
    if (
      extent === "least" &&
      branches.some((branch) => resolved(branch, held)["type"] === "null")
    ) {
      return null;
    }
    const values = branchesOf(schema, held);
    if (values.length > 1) {
      throw new Error(
        `a union of ${values.length} branches below an answer's members: an instance writes one of them, and answersOf splits only the top and its members`
      );
    }
    return values[0] === undefined ? null : instance(values[0], extent, depth, held);
  }
  if (Array.isArray(schema["allOf"])) {
    return Object.assign(
      {},
      ...(schema["allOf"] as Schema[]).map((part) => instance(part, extent, depth, held) as object)
    );
  }
  const types = Array.isArray(schema["type"]) ? (schema["type"] as string[]) : [schema["type"]];
  if (extent === "least" && types.includes("null")) return null;
  const type =
    types.find((name) => name !== "null") ?? (schema["properties"] ? "object" : undefined);
  switch (type) {
    case "object": {
      const required = new Set((schema["required"] as string[] | undefined) ?? []);
      const properties = (schema["properties"] ?? {}) as Record<string, Schema>;
      const out: Record<string, unknown> = {};
      for (const [name, member] of Object.entries(properties)) {
        const wanted = required.has(name) || (extent === "most" && depth < MOST_DEPTH);
        if (wanted)
          out[name] = instance(member, required.has(name) ? extent : "most", depth + 1, held);
      }
      if (extent === "most" && typeof schema["additionalProperties"] === "object") {
        out["k"] = instance(schema["additionalProperties"] as Schema, extent, depth + 1, held);
      }
      return out;
    }
    case "array":
      return extent === "least" || depth >= MOST_DEPTH
        ? []
        : [instance((schema["items"] ?? {}) as Schema, extent, depth + 1, held)];
    case "string":
      return stringOf(schema);
    case "integer":
    case "number": {
      const minimum = typeof schema["minimum"] === "number" ? schema["minimum"] : 1;
      return typeof schema["exclusiveMinimum"] === "number"
        ? schema["exclusiveMinimum"] + 1
        : minimum;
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
  const schema = (answer?.["content"] as Record<string, { schema: Schema }> | undefined)?.[
    mediaTypeOf(route, status)
  ]?.schema;
  if (schema === undefined) throw new Error(`${route} declares no JSON body for ${status}`);
  return schema;
}

export function readsKey(route: string): boolean {
  return (operationOf(route).operation.parameters ?? []).some(
    (parameter) => parameter.in === "header" && parameter.name === "Idempotency-Key"
  );
}

function memberBranches(part: Schema, held: OpenApiDocument): Schema[] {
  const schema = resolved(part, held);
  const properties = (schema["properties"] ?? {}) as Record<string, Schema>;
  const union = Object.entries(properties).find(
    ([, member]) => branchesOf(member, held).length > 1
  );
  if (union === undefined) return [part];
  const [name, member] = union;
  const { anyOf, oneOf } = resolved(member, held);
  const nulls = ((anyOf ?? oneOf) as Schema[]).filter(
    (branch) => resolved(branch, held)["type"] === "null"
  );
  return branchesOf(member, held).flatMap((branch) =>
    memberBranches(
      { ...schema, properties: { ...properties, [name]: { anyOf: [branch, ...nulls] } } },
      held
    )
  );
}

export interface DeclaredAnswer {
  readonly status: number;
  readonly branch: number;
  readonly schema: Schema;
  readonly held: OpenApiDocument;
}

export function answersOf(route: string, component?: string): DeclaredAnswer[] {
  const { document: held } = versionOf(route);
  const out: DeclaredAnswer[] = [];
  const { responses } = operationOf(route).operation;
  const declared = Object.keys(responses).filter(
    (status) => status.startsWith("2") && responses[status]?.["content"] !== undefined
  );
  for (const status of declared.map(Number)) {
    const schema = answerSchema(route, status);
    const top = resolved(schema, held);
    const branches = (top["anyOf"] ?? top["oneOf"]) as Schema[] | undefined;
    const parts = (branches ?? [schema]).flatMap((part) =>
      memberBranches(part, held).map((schema) => ({ schema, ref: part["$ref"] }))
    );
    for (const [branch, { schema, ref }] of parts.entries()) {
      if (component !== undefined && ref !== `#/components/schemas/${component}`) continue;
      out.push({ status, branch, schema, held });
    }
  }
  return out;
}

export function milestonePatchBody(
  { schema, held }: DeclaredAnswer,
  extent: Extent,
  key: string,
  id: string,
  fields: { readonly name?: string } | null
): Record<string, unknown> {
  const milestone = {
    ...(instance({ $ref: "#/components/schemas/MilestoneRead" }, extent, 0, held) as object),
    id,
    ...(fields?.name === undefined ? {} : { name: fields.name }),
  };
  const change =
    fields === null
      ? milestone
      : {
          ...milestone,
          created: extent === "least",
          ...(extent === "most" ? { dropped_tasks: ["T1"] } : {}),
        };
  return {
    ...(instance(schema, extent, 0, held) as object),
    key,
    milestones: fields === null ? [] : [milestone],
    milestones_change: { [id]: change },
  };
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
  const creates = ({ status }: DeclaredAnswer) => Number(status === 201);
  const answer = answersOf(route).sort((one, other) => creates(other) - creates(one))[branch];
  if (answer === undefined) return undefined;
  return { status: answer.status, body: instance(answer.schema, "least", 0, answer.held) };
}

function schemaErrors(route: string, part: string, media: string, value: unknown): string[] {
  const version = versionOf(route);
  const { method, path } = operationOf(route);
  const [pointer, type] = [path, media].map((segment) =>
    segment.replaceAll("~", "~0").replaceAll("/", "~1")
  );
  const validate = version.ajv.getSchema(
    `${version.id}#/paths/${pointer}/${method}/${part}/content/${type}/schema`
  );
  if (validate === undefined) throw new Error(`Ajv holds no schema of ${route} ${part}`);
  if (validate(value)) return [];
  return (validate.errors ?? []).map((error) => `${error.instancePath || "/"} ${error.message}`);
}

export function answerErrors(route: string, status: number, body: unknown): string[] {
  answerSchema(route, status);
  return schemaErrors(route, `responses/${status}`, mediaTypeOf(route, status), body);
}

export function refusesWith(route: string, codes: readonly string[]): boolean {
  const refusals = operationOf(route).operation["x-refusal-codes"] ?? {};
  return codes.some((code) => code in refusals);
}

export function descriptionOf(route: string): string {
  return operationOf(route).operation.description ?? "";
}

export function requestErrors(
  route: string,
  query: Iterable<string>,
  body: unknown
): readonly string[] {
  const { parameters = [], requestBody } = operationOf(route).operation;
  const named = parameters.filter((parameter) => parameter.in === "query").map(({ name }) => name);
  const errors = [...query]
    .filter((name) => !named.includes(name))
    .map((name) => `query ${name} is not declared`);
  if (requestBody === undefined) {
    return body === undefined ? errors : [...errors, "the route takes no body"];
  }
  const schema = (requestBody["content"] as Record<string, { schema: Schema }>)["application/json"]
    ?.schema;
  if (schema === undefined) throw new Error(`${route} declares no JSON request body`);
  const stray = undeclaredMember(schema, body, "", versionOf(route).document);
  return [
    ...errors,
    ...(stray === undefined ? [] : [`body ${stray} is not declared`]),
    ...schemaErrors(route, "requestBody", "application/json", body),
  ];
}

function branchesOf(raw: Schema, held = document): Schema[] {
  const schema = resolved(raw, held);
  const branches = (schema["anyOf"] ?? schema["oneOf"]) as Schema[] | undefined;
  if (branches === undefined) return [schema];
  return branches
    .filter((branch) => resolved(branch, held)["type"] !== "null")
    .flatMap((branch) => branchesOf(branch, held));
}

function objectParts(branch: Schema | undefined, held: OpenApiDocument): Schema[] {
  if (branch === undefined) return [];
  const schema = resolved(branch, held);
  if (Array.isArray(schema["allOf"])) {
    return (schema["allOf"] as Schema[]).flatMap((part) => objectParts(part, held));
  }
  return [schema];
}

function declaredIn(parts: readonly Schema[], name: string): Schema | undefined {
  return parts
    .map((part) => (part["properties"] as Record<string, Schema> | undefined)?.[name])
    .find((declared) => declared !== undefined);
}

function branchFor(raw: Schema, value: unknown, held: OpenApiDocument): Schema | undefined {
  const branches = branchesOf(raw, held);
  if (branches.length <= 1) return branches[0];
  const fits = branches.find((branch) => undeclaredIn(branch, value, "", held) === undefined);
  if (fits !== undefined) return fits;
  const own =
    typeof value === "object" && value !== null && !Array.isArray(value) ? Object.keys(value) : [];
  const declared = branches.map((branch) => {
    const parts = objectParts(branch, held);
    return own.filter((name) => declaredIn(parts, name) !== undefined).length;
  });
  return branches[declared.indexOf(Math.max(...declared))];
}

function laidOver(raw: Schema, members: unknown, held: OpenApiDocument): unknown {
  if (typeof members !== "object" || members === null) return members;
  const parts = objectParts(branchFor(raw, members, held), held);
  if (Array.isArray(members)) {
    const items = parts.find((part) => part["items"] !== undefined)?.["items"] as
      | Schema
      | undefined;
    return items === undefined ? members : members.map((member) => laidOver(items, member, held));
  }
  const out: Record<string, unknown> = Object.assign(
    {},
    ...parts.map((part) => instance({ ...part, type: "object" }, "least", 0, held) as object)
  );
  for (const [name, value] of Object.entries(members)) {
    const member = declaredIn(parts, name);
    out[name] = member === undefined ? value : laidOver(member, value, held);
  }
  return out;
}

function undeclaredMember(
  raw: Schema,
  value: unknown,
  at: string,
  held: OpenApiDocument
): string | undefined {
  return undeclaredIn(branchFor(raw, value, held), value, at, held);
}

function undeclaredIn(
  branch: Schema | undefined,
  value: unknown,
  at: string,
  held: OpenApiDocument
): string | undefined {
  const parts = objectParts(branch, held);
  if (Array.isArray(value)) {
    const items = parts.find((part) => part["items"] !== undefined)?.["items"] as
      | Schema
      | undefined;
    if (items === undefined) return undefined;
    for (const [index, item] of value.entries()) {
      const found = undeclaredMember(items, item, `${at}.${index}`, held);
      if (found !== undefined) return found;
    }
    return undefined;
  }
  if (typeof value !== "object" || value === null) return undefined;
  const open = parts.some(
    (part) =>
      part["properties"] === undefined ||
      (part["additionalProperties"] !== undefined && part["additionalProperties"] !== false)
  );
  if (open) return undefined;
  for (const [name, member] of Object.entries(value)) {
    const path = at === "" ? name : `${at}.${name}`;
    const declared = declaredIn(parts, name);
    if (declared === undefined) return path;
    const found = undeclaredMember(declared, member, path, held);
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
  const held = versionOf(route).document;
  const schema = answerSchema(route, declared);
  const stray = undeclaredMember(schema, members, "", held);
  if (stray !== undefined) {
    throw new Error(`a stub's answer to ${route} names ${stray}, which the route does not declare`);
  }
  const answer = laidOver(schema, members, held);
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
