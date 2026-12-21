// The Ajv setup of the reader checks (docs/contracts.md, "Readers check what they read"):
// gen-reader.ts compiles an entry's check.js with it, and contracts-ajv.test.ts holds it.
//
// Ajv2020 in strict mode, with `discriminator` and ajv-formats. The formats int32, int64, float,
// double and base64 take any value. The OpenAPI document's own keys, each `x-` key the document
// holds, `example` and `xml` are vocabulary: so strict mode takes the whole document as one
// resource, and `x-extensible-enum` checks nothing beyond the schema's `type: string`.
//
// The document is added as two resources. One is the document as the writer emits it, and a
// request is checked against it. The other is the document opened, with every
// `additionalProperties: false` removed at every depth, and an answer, a message, an event, a
// frame, a record or a file is checked against it. So a component that a request and an answer
// share stays strict in the request, and takes a member it does not know in the answer.
import { Ajv2020 } from "ajv/dist/2020";
import standaloneCode from "ajv/dist/standalone";
import addFormats from "ajv-formats";

/** The keys of an OpenAPI document that are no JSON Schema keyword, which strict mode refuses
 * unless they are vocabulary. */
const OPENAPI_KEYS = [
  "openapi",
  "info",
  "paths",
  "components",
  "servers",
  "tags",
  "security",
  "webhooks",
  "jsonSchemaDialect",
  "externalDocs",
];

/** The annotations an OpenAPI schema may carry that JSON Schema 2020-12 does not name. */
const ANNOTATIONS = ["example", "xml"];

/** The OpenAPI formats a reader takes any value of: a JSON number is a TypeScript number, and an
 * encoding is the writer's to keep. */
const ANY_VALUE_FORMATS = ["int32", "int64", "float", "double", "base64"];

/** The schemas of an entry's document its readers check (the register's `checks`). */
export interface Checks {
  answers: string[];
  requests: string[];
}

/** The `$id` of the document as emitted and of the document opened. */
export interface Resources {
  document: string;
  answers: string;
}

/** Each `x-` key `value` holds, at any depth, read from the document rather than from a list. */
function extensionKeys(value: unknown, into = new Set<string>()): Set<string> {
  if (Array.isArray(value)) for (const item of value) extensionKeys(item, into);
  else if (value !== null && typeof value === "object") {
    for (const [key, item] of Object.entries(value)) {
      if (key.startsWith("x-")) into.add(key);
      extensionKeys(item, into);
    }
  }
  return into;
}

/** `value` with every `additionalProperties: false` removed, at every depth. */
export function opened(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(opened);
  if (value === null || typeof value !== "object") return value;
  return Object.fromEntries(
    Object.entries(value)
      .filter(([key, item]) => !(key === "additionalProperties" && item === false))
      .map(([key, item]) => [key, opened(item)])
  );
}

/** The pointer of the component schema `name` in the resource `resource`. */
export function componentRef(resource: string, name: string): string {
  return `${resource}#/components/schemas/${name}`;
}

/** The command's Ajv for the OpenAPI document `document` of the entry `id`, which it holds as two
 * resources: `urn:contracts:<id>`, the document as emitted, and `urn:contracts:<id>:answers`, the
 * document opened. A compile refuses a schema strict mode refuses, naming the keyword. A `type`
 * that lists several types is JSON Schema 2020-12, as OpenAPI 3.1 writes it (a block attribute's
 * value is a string or an integer), so strict mode takes it (allowUnionTypes). */
export function readerAjv(id: string, document: object): { ajv: Ajv2020; resources: Resources } {
  const ajv = new Ajv2020({
    strict: true,
    allowUnionTypes: true,
    discriminator: true,
    code: { source: true, esm: true },
  });
  addFormats(ajv);
  for (const format of ANY_VALUE_FORMATS) ajv.addFormat(format, true);
  ajv.addVocabulary([...OPENAPI_KEYS, ...ANNOTATIONS, ...[...extensionKeys(document)].sort()]);
  const resources = { document: `urn:contracts:${id}`, answers: `urn:contracts:${id}:answers` };
  ajv.addSchema({ ...document, $id: resources.document });
  ajv.addSchema({ ...(opened(document) as object), $id: resources.answers });
  return { ajv, resources };
}

/** The guard of the answer schema `name`, and of the request schema `name`, as check.js exports
 * them and index.ts re-exports them. */
export const answerGuard = (name: string) => `is${name}`;
export const requestGuard = (name: string) => `isRequest${name}`;

/** The standalone ES module of `checks` over the entry `id`'s OpenAPI document: an answer guard
 * of each answer schema, compiled from the document opened, and a request guard of each request
 * schema, compiled from the document as emitted. A name the document has no component schema of
 * throws, naming it. */
export function compileChecks(id: string, document: object, checks: Checks): string {
  const components: unknown = Reflect.get(Reflect.get(document, "components") ?? {}, "schemas");
  const missing = [...checks.answers, ...checks.requests].filter(
    (name) => components === null || typeof components !== "object" || !(name in components)
  );
  if (missing.length > 0) {
    throw new Error(
      `${id}: its checks name ${missing.join(", ")}, which its document holds no component schema of`
    );
  }
  const { ajv, resources } = readerAjv(id, document);
  return standaloneCode(ajv, {
    ...Object.fromEntries(
      checks.answers.map((name) => [answerGuard(name), componentRef(resources.answers, name)])
    ),
    ...Object.fromEntries(
      checks.requests.map((name) => [requestGuard(name), componentRef(resources.document, name)])
    ),
  });
}
