import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { isJson } from "@legion/test-fixtures/contracts";
import { Ajv2020, type ErrorObject } from "ajv/dist/2020";
import fc from "fast-check";
import { callOf, type FakeDispatchOptions, fakeDispatchFetch } from "../fake-dispatch";
import { answersOf, instance, type Schema } from "../route-answers";
import { answerFor } from "./answer-for";

/**
 * R44, row N-7112-3 of `rows.json`: the v1 fake's old `answerFor` (`answer-for.ts`) beside its
 * replacement, the fake's `answerFor` rewritten on `answer` of `@legion/test-fixtures/contracts`,
 * reached through `fakeDispatchFetch`. An input is a call and the options the fake answers it
 * under. The recorded inputs come first: each route table a test passed to `fakeDispatchFetch` or
 * `startFakeDispatch` at the merge base (`recorded-routes.json`), with each call those tests made
 * of it, a call to each pathname it names that none of them called, and a call to one it does not
 * name. Then come the 1,000 calls fast-check makes from seed 6472: a method and a pathname of an
 * /api/v1 operation, its parameters filled, which the route table names or does not; a query; a
 * canned answer the operation's declared answer takes or refuses; and now and then a handler.
 * Each answer is compared by its status, its `content-type` and its body bytes. Where the row's
 * reading of the document demands a difference (`demands` of `ALLOWED`), the replacement's answer
 * must be that difference, so an answer equal to the old copy's fails there; elsewhere any
 * difference fails. Either failure names the input. Whether a difference is demanded rests on the
 * row's own reading of the document (`verdictOf`), never on what the replacement answers, so a
 * fault of the replacement cannot also excuse the output it changes.
 */

const SEED = 6472;
const GENERATED = 1_000;
const BASE = "http://dispatch.test";
/** The pathname each recorded table's extra call asks for, which no table names. */
const UNNAMED = "/api/v1/issues/UNNAMED-1";
const METHODS = ["GET", "POST", "PUT", "PATCH", "DELETE"] as const;

interface Operations {
  readonly [method: string]: {
    readonly responses?: {
      readonly [status: string]: { readonly content?: { readonly [mediaType: string]: unknown } };
    };
  };
}

/** The /api/v1 document both copies' answers are read against: the one the fake reads. */
const DOCUMENT = JSON.parse(
  readFileSync(
    path.resolve(import.meta.dir, "../../../contracts/generated/dispatch-api-v1/openapi.json"),
    "utf8"
  )
) as { readonly paths: { readonly [template: string]: Operations } };

/** A handler's answer, held as data so that a named input prints it. */
interface HandlerAnswer {
  readonly status: number;
  readonly contentType: string;
  readonly body: string;
}

/** One input: a call, and the route table and handler the fake answers it under. */
interface Input {
  readonly name: string;
  readonly method: string;
  /** The call's pathname and query. */
  readonly path: string;
  readonly routes: Readonly<Record<string, unknown>>;
  readonly handler?: HandlerAnswer;
}

function optionsOf(input: Input): FakeDispatchOptions {
  const { handler } = input;
  if (handler === undefined) return { routes: input.routes };
  return {
    handler: () =>
      new Response(handler.body, {
        headers: { "content-type": handler.contentType },
        status: handler.status,
      }),
    routes: input.routes,
  };
}

interface RecordedTable {
  readonly tests: readonly string[];
  readonly calls: readonly { readonly method: string; readonly path: string }[];
  readonly routes: Readonly<Record<string, unknown>>;
}

const RECORDED_FILE = JSON.parse(
  readFileSync(path.join(import.meta.dir, "recorded-routes.json"), "utf8")
) as { readonly tables: readonly RecordedTable[] };
const RECORDED = RECORDED_FILE.tables;

/** The recorded inputs: each table's recorded calls; a call to each pathname it names that no
 * recorded call asked for, with the first method the document declares there; and a call to
 * `UNNAMED`. */
function recordedInputs(): Input[] {
  return RECORDED.flatMap((table, index) => {
    const called = new Set(table.calls.map((call) => new URL(call.path, BASE).pathname));
    const calls = [
      ...table.calls,
      ...Object.keys(table.routes)
        .filter((pathname) => !called.has(pathname))
        .map((pathname) => ({
          method: METHODS.find((method) => templateOf(method, pathname) !== undefined) ?? "GET",
          path: pathname,
        })),
      { method: "GET", path: UNNAMED },
    ];
    return calls.map((call) => ({
      name: `recorded table ${index} (${table.tests.join(", ")}): ${call.method} ${call.path}`,
      method: call.method,
      path: call.path,
      routes: table.routes,
    }));
  });
}

/** The status the row says a route of `method` on `template` answers with: 200 where its
 * operation declares one, else the operation's lowest 2xx. */
function declaredStatus(method: string, template: string): number {
  const responses = DOCUMENT.paths[template]?.[method.toLowerCase()]?.responses ?? {};
  const statuses = Object.keys(responses)
    .filter((code) => /^2\d\d$/.test(code))
    .map(Number)
    .sort((a, b) => a - b);
  return statuses.includes(200) ? 200 : (statuses[0] ?? 200);
}

/** The media types the operation of `method` on `template` declares at `status`. */
function mediaTypes(method: string, template: string, status: number): string[] {
  const response = DOCUMENT.paths[template]?.[method.toLowerCase()]?.responses?.[String(status)];
  return Object.keys(response?.content ?? {});
}

/** What `instance` writes of `schema` to `extent`, or nothing where the schema holds a union
 * below its top, which an instance does not write. */
function written(schema: Schema, extent: "least" | "most"): unknown[] {
  try {
    return [instance(schema, extent)];
  } catch {
    return [];
  }
}

/** An operation of the document, with the canned answers its declared status takes as the
 * generator writes them: no body (`null`) where that status declares no content; the least and
 * the most answer of each branch of a JSON answer, where `instance` writes it; and a text where
 * it declares another media type. An operation none of those reach starts from `{}`. */
interface Operation {
  readonly method: string;
  readonly template: string;
  readonly answers: readonly unknown[];
}

function answersTaken(method: string, template: string): unknown[] {
  const status = declaredStatus(method, template);
  const types = mediaTypes(method, template, status);
  if (types.length === 0) return [null];
  const answers: unknown[] = [];
  if (types.includes("application/json")) {
    let branches: readonly { readonly status: number; readonly schema: Schema }[] = [];
    try {
      branches = answersOf(`${method} ${template}`);
    } catch {
      // Another 2xx of the operation declares no JSON body, which answersOf does not read.
    }
    for (const branch of branches) {
      if (branch.status !== status) continue;
      answers.push(...written(branch.schema, "least"), ...written(branch.schema, "most"));
    }
  }
  if (types.some((type) => type !== "application/json")) answers.push("a canned answer's text");
  return answers.length === 0 ? [{}] : answers;
}

const OPERATIONS: readonly Operation[] = Object.entries(DOCUMENT.paths).flatMap(
  ([template, operations]) =>
    METHODS.filter((method) => method.toLowerCase() in operations).map((method) => ({
      method,
      template,
      answers: answersTaken(method, template),
    }))
);

const PARAMETERS = Math.max(
  ...Object.keys(DOCUMENT.paths).map((template) => template.split("{").length - 1)
);

/** How a generated canned answer is changed from one the operation takes. */
const MUTATIONS = ["none", "another type", "a member dropped", "a member of another type"] as const;
type Mutation = (typeof MUTATIONS)[number];

/** A value of another JSON type than `value`'s. */
function otherTyped(value: unknown): unknown {
  if (typeof value === "string") return 7;
  if (typeof value === "number") return "7";
  if (typeof value === "boolean") return "true";
  if (value === null) return 7;
  return "a text";
}

/** `taken` changed by `mutation`, at its `pick`th member: of the answer, or of its first item
 * where the answer is a list. `taken` itself is left as it is. */
function mutated(taken: unknown, mutation: Mutation, pick: number): unknown {
  const value = structuredClone(taken);
  if (mutation === "none") return value;
  if (mutation === "another type") {
    if (value === null) return { unexpected: true };
    return typeof value === "object" ? 7 : { text: value };
  }
  const target = Array.isArray(value) ? value[0] : value;
  if (typeof target !== "object" || target === null || Array.isArray(target)) return value;
  const record = target as Record<string, unknown>;
  const keys = Object.keys(record);
  const key = keys[pick % Math.max(keys.length, 1)];
  if (key === undefined) return value;
  if (mutation === "a member dropped") delete record[key];
  else record[key] = otherTyped(record[key]);
  return value;
}

/** A parameter's value: one segment, never a literal segment of the document, whose segments are
 * lower-case words. */
const PARAMETER = fc
  .tuple(fc.constantFrom("LEG", "INFRA", "ACME", "x", "p"), fc.integer({ min: 1, max: 9_999 }))
  .map(([prefix, number]) => `${prefix}-${number}`);

const QUERY = fc.option(
  fc
    .array(
      fc.tuple(
        fc.constantFrom("limit", "since", "planned_or_rated", "q", "cursor"),
        fc.stringMatching(/^[a-z0-9]{0,8}$/)
      ),
      { minLength: 1, maxLength: 3 }
    )
    .map((pairs) => `?${new URLSearchParams(pairs).toString()}`),
  { nil: "" }
);

const HANDLER = fc.record({
  status: fc.constantFrom(200, 201, 400, 401, 404, 409, 500, 502),
  contentType: fc.constantFrom("application/json", "text/html", "text/plain;charset=utf-8"),
  body: fc.constantFrom(
    '{"code":"INTERNAL","error":"database is down"}',
    "<html><body><h1>502 Bad Gateway</h1></body></html>",
    "",
    "not json"
  ),
});

const CALL = fc.record({
  operation: fc.constantFrom(...OPERATIONS),
  parameters: fc.array(PARAMETER, { minLength: PARAMETERS, maxLength: PARAMETERS }),
  named: fc.oneof(
    { weight: 5, arbitrary: fc.constant(true) },
    { weight: 1, arbitrary: fc.constant(false) }
  ),
  answer: fc.nat(),
  mutation: fc.constantFrom<Mutation>(...MUTATIONS, "none"),
  member: fc.nat(),
  query: QUERY,
  // One call in six has a handler, which the fake consults before its routes.
  handler: fc.oneof(
    { weight: 5, arbitrary: fc.constant(undefined) },
    { weight: 1, arbitrary: HANDLER }
  ),
});

/** The 1,000 inputs seed 6472 gives. */
function generatedInputs(): Input[] {
  return fc.sample(CALL, { seed: SEED, numRuns: GENERATED }).map((drawn, index) => {
    const { operation } = drawn;
    let filled = 0;
    const pathname = operation.template.replace(
      /\{[^}]+\}/g,
      () => drawn.parameters[filled++] ?? "P-1"
    );
    const canned = mutated(
      operation.answers[drawn.answer % operation.answers.length],
      drawn.mutation,
      drawn.member
    );
    return {
      name: `generated ${index} (fast-check seed ${SEED}): ${operation.method} ${pathname}${drawn.query}`,
      method: operation.method,
      path: pathname + drawn.query,
      routes: { [drawn.named ? pathname : `${pathname}-elsewhere`]: canned },
      ...(drawn.handler === undefined ? {} : { handler: drawn.handler }),
    };
  });
}

/** Whether `part`, a segment of a document's template, is a parameter, such as `{key}`. */
const isParameter = (part: string) => part.startsWith("{") && part.endsWith("}");

/** Of two templates one pathname matches, the one with a literal segment where the other has a
 * parameter, at the first segment where they differ in that. */
function literalFirst(one: string, other: string): string {
  const theirs = other.split("/");
  for (const [index, part] of one.split("/").entries()) {
    const parameter = isParameter(part);
    if (parameter !== isParameter(theirs[index] ?? "")) return parameter ? other : one;
  }
  throw new Error(`the document declares ${one} and ${other}, which no call tells apart`);
}

/** The template of the document that a call of `method` to `pathname` is on: of the templates
 * that declare the method and match the pathname segment by segment (a literal segment only
 * itself, a parameter any segment that is not empty), the `literalFirst` one. */
function templateOf(method: string, pathname: string): string | undefined {
  const segments = pathname.split("/");
  let chosen: string | undefined;
  for (const [template, operations] of Object.entries(DOCUMENT.paths)) {
    const parts = template.split("/");
    const matches =
      method.toLowerCase() in operations &&
      parts.length === segments.length &&
      parts.every((part, index) =>
        isParameter(part) ? segments[index] !== "" : part === segments[index]
      );
    if (matches) chosen = chosen === undefined ? template : literalFirst(chosen, template);
  }
  return chosen;
}

function isDate(value: string): boolean {
  const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(value);
  if (match === null) return false;
  const [year, month, day] = match.slice(1).map(Number) as [number, number, number];
  const leap = year % 4 === 0 && (year % 100 !== 0 || year % 400 === 0);
  const days = [31, leap ? 29 : 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31][month - 1];
  return days !== undefined && day >= 1 && day <= days;
}

/** RFC 3339's date-time, whose `T` a reader may also take as `t` or a space. */
const DATE_TIME = /^(.{10})[Tt ](\d{2}):(\d{2}):(\d{2})(?:\.\d+)?(?:[Zz]|[+-](\d{2}):(\d{2}))$/;

function isDateTime(value: string): boolean {
  const match = DATE_TIME.exec(value);
  if (match === null) return false;
  const [, date = "", hour, minute, second, offsetHour = "0", offsetMinute = "0"] = match;
  return (
    isDate(date) &&
    Number(hour) <= 23 &&
    Number(minute) <= 59 &&
    Number(second) <= 60 &&
    Number(offsetHour) <= 23 &&
    Number(offsetMinute) <= 59
  );
}

/** The formats the document's answers name: `date-time`, checked as JSON Schema 2020-12 checks
 * it, and OpenAPI's number and encoding formats, which take any value, as the readers' checks
 * take them (docs/contracts.md). Ajv holds no check of a format it is not given. */
const FORMATS = {
  base64: true,
  "date-time": isDateTime,
  double: true,
  float: true,
  int32: true,
  int64: true,
} as const;

/** Where the row's Ajv holds the document, so each `$ref` of a schema resolves within it. */
const DOCUMENT_ID = "urn:sameoutput:dispatch-api-v1";

const AJV = new Ajv2020({
  allErrors: true,
  strict: false,
  // Ajv takes every value of a format it holds no check of, and only warns: the row fails instead.
  logger: {
    log: console.log,
    warn: (...message: unknown[]) => {
      throw new Error(message.join(" "));
    },
    error: console.error,
  },
});
for (const [name, check] of Object.entries(FORMATS)) AJV.addFormat(name, check);
AJV.addSchema({ ...DOCUMENT, $id: DOCUMENT_ID });

/** The reference the row's Ajv reads the document's schema at `tokens` by; each token escapes `~`
 * and `/` as a JSON pointer's does (RFC 6901). */
function schemaAt(tokens: readonly string[]): string {
  const escaped = tokens.map((token) => token.replaceAll("~", "~0").replaceAll("/", "~1"));
  return `${DOCUMENT_ID}#/${escaped.join("/")}`;
}

/** What the replacement's failure holds where it names a member `error` finds at fault: the
 * member's place, where it is below the answer's top, and, quoted as Ajv quotes it, the name of a
 * member that a closed object does not declare or that a required one lacks. */
function membersNamed(error: ErrorObject): string[] {
  const named = error.params.missingProperty ?? error.params.additionalProperty;
  return [
    ...(error.instancePath === "" ? [] : [error.instancePath]),
    ...(typeof named === "string" ? [`'${named}'`] : []),
  ];
}

/** Nothing where `declared`, the answer of `mediaType` at `at` in the document, takes `canned`;
 * else each member the replacement's failure must name. A JSON type takes the JSON value the
 * canned answer is, and any other type only a text; each holds it to the schema the type
 * declares, if it declares one. */
function faultsOf(
  at: readonly string[],
  declared: unknown,
  mediaType: string,
  canned: unknown
): string[] | undefined {
  if (!isJson(mediaType) && typeof canned !== "string") return [];
  const declaresSchema = typeof declared === "object" && declared !== null && "schema" in declared;
  if (!declaresSchema) return undefined;
  const validate = AJV.getSchema(schemaAt([...at, "schema"]));
  if (validate === undefined) throw new Error(`the document holds no schema at ${at.join(" ")}`);
  return validate(canned) ? undefined : (validate.errors ?? []).flatMap(membersNamed);
}

/** What the row reads of an input before either copy answers it, from the document alone and
 * never through the helper the replacement answers with. A call the route table answers has its
 * `route`: the call, the status the row says its operation declares, whether that status declares
 * content, the canned answer, and either the first of the status's media types, in sorted order,
 * that takes the canned answer, none where the status declares no content, or `refused`, where
 * the document does not take it: each member the replacement's failure must name, none where the
 * fault is the whole answer or the call's operation. A handler's call and a call to a pathname no
 * route names have none. */
interface Verdict {
  readonly route?: {
    readonly call: string;
    readonly status: number;
    readonly content: boolean;
    readonly canned: unknown;
    readonly mediaType?: string;
    readonly refused?: readonly string[];
  };
}

function verdictOf(input: Input): Verdict {
  if (input.handler !== undefined) return {};
  const pathname = new URL(input.path, BASE).pathname;
  const canned = input.routes[pathname];
  if (canned === undefined) return {};
  const call = `${input.method} ${pathname}`;
  const template = templateOf(input.method, pathname);
  if (template === undefined) {
    return { route: { call, status: 200, content: false, canned, refused: [] } };
  }
  const operation = input.method.toLowerCase();
  const status = declaredStatus(input.method, template);
  const response = DOCUMENT.paths[template]?.[operation]?.responses?.[String(status)];
  const types = Object.keys(response?.content ?? {}).sort();
  const route = { call, status, content: types.length > 0, canned };
  if (response === undefined) return { route: { ...route, refused: [] } };
  if (types.length === 0) return { route: canned === null ? route : { ...route, refused: [] } };
  if (canned === null) return { route: { ...route, refused: [] } };
  const refused: string[] = [];
  for (const mediaType of types) {
    const at = ["paths", template, operation, "responses", String(status), "content", mediaType];
    const faults = faultsOf(at, response.content?.[mediaType], mediaType, canned);
    if (faults === undefined) return { route: { ...route, mediaType } };
    refused.push(...faults);
  }
  return { route: { ...route, refused } };
}

/** An answer as the row compares it: its status, its `content-type` and its body bytes (base64);
 * or the failure of the call. */
type Outcome =
  | { readonly status: number; readonly contentType: string | null; readonly bytes: string }
  | { readonly failed: string };

async function outcomeOf(answering: () => Promise<Response>): Promise<Outcome> {
  try {
    const response = await answering();
    return {
      status: response.status,
      contentType: response.headers.get("content-type"),
      bytes: Buffer.from(await response.arrayBuffer()).toString("base64"),
    };
  } catch (error) {
    return { failed: error instanceof Error ? error.message : String(error) };
  }
}

const answered = (outcome: Outcome) => ("status" in outcome ? outcome : undefined);

/** A difference the row demands: the findings and the requirement it names, the inputs it changes,
 * whether the row's reading of the document demands it where the old copy gave `old`, and whether
 * the replacement's answer `now` is that difference (asked only where it is demanded). */
interface AllowedDifference {
  readonly names: readonly string[];
  readonly inputs: string;
  readonly demands: (verdict: Verdict, old: Outcome) => boolean;
  readonly allows: (verdict: Verdict, old: Outcome, now: Outcome) => boolean;
}

/** The findings and the requirement row N-7112-3 names for its differences. */
const ROW_NAMES = ["F-contracts-233", "F-contracts-234", "R12"];
const NAMES = ["F-contracts-233", "F-contracts-234", "R12 (dispatch://INFRA-7112/spec#b-r12)"];

/** Every difference row N-7112-3 allows. Each names a finding or a requirement, or the test
 * fails. */
const ALLOWED: readonly AllowedDifference[] = [
  {
    names: NAMES,
    inputs:
      "a call to a route whose operation declares no 200, with a canned answer its declared status takes: the old copy answered it with 200, and the replacement with the declared status, 201 with the same body, or 204 with no body",
    demands: ({ route }, old) =>
      route !== undefined &&
      route.refused === undefined &&
      route.status !== 200 &&
      answered(old)?.status === 200,
    allows: ({ route }, old, now) => {
      const before = answered(old);
      const after = answered(now);
      if (route === undefined || before === undefined || after?.status !== route.status) {
        return false;
      }
      return route.content
        ? after.contentType === before.contentType && after.bytes === before.bytes
        : after.contentType === null && after.bytes === "";
    },
  },
  {
    names: NAMES,
    inputs:
      "a call to a route whose canned answer the schema of its declared status refuses, or that is no operation the document declares: the old copy sent it with 200, and the replacement fails the call, naming the route and the member",
    demands: ({ route }, old) => route?.refused !== undefined && answered(old)?.status === 200,
    allows: ({ route }, _old, now) =>
      route?.refused !== undefined &&
      "failed" in now &&
      now.failed.includes(route.call) &&
      (route.refused.length === 0 || route.refused.some((member) => now.failed.includes(member))),
  },
  {
    names: NAMES,
    inputs:
      "a call to a route whose operation declares a media type that is not JSON, as text/event-stream for GET /api/v1/going/requests/{id}/stream, with a canned text that type takes: the old copy sent the text JSON-encoded with 200 and application/json, and the replacement sends the text's own bytes with the declared status and that media type",
    demands: ({ route }, old) => {
      const before = answered(old);
      if (route === undefined || route.refused !== undefined) return false;
      const { canned, mediaType } = route;
      if (mediaType === undefined || isJson(mediaType) || typeof canned !== "string") return false;
      // An outcome holds its bytes as base64.
      return (
        before?.status === 200 &&
        before.contentType === "application/json;charset=utf-8" &&
        before.bytes === Buffer.from(JSON.stringify(canned)).toString("base64")
      );
    },
    allows: ({ route }, _old, now) => {
      const after = answered(now);
      return (
        route !== undefined &&
        typeof route.canned === "string" &&
        after?.status === route.status &&
        after.contentType === route.mediaType &&
        after.bytes === Buffer.from(route.canned).toString("base64")
      );
    },
  },
];

/** `text` opens with a requirement (R12) or a finding (F-contracts-233). */
const NAMES_A_REQUIREMENT = /^(R\d+|F-[a-z]+-\d+)\b/;

/** What each input gave: none where both copies answered alike and no difference is demanded,
 * else the index of the demanded difference the replacement gave, or why it gave none. */
interface Compared {
  readonly input: Input;
  readonly verdict: Verdict;
  readonly allowed?: number;
  readonly failure?: string;
}

function shown(outcome: Outcome): string {
  if ("failed" in outcome) return `a failure: ${outcome.failed}`;
  const body = Buffer.from(outcome.bytes, "base64").toString("utf8");
  return `${outcome.status} (${outcome.contentType ?? "no content-type"}) ${JSON.stringify(body.slice(0, 200))}`;
}

/** The row's judgement of `input`, whose verdict is `verdict`, where the old copy answered `old`
 * and the replacement `now`. */
function judged(input: Input, verdict: Verdict, old: Outcome, now: Outcome): Compared {
  const demanded = ALLOWED.flatMap((difference, index) =>
    difference.demands(verdict, old) ? [index] : []
  );
  if (demanded.length === 0 && Bun.deepEquals(old, now)) return { input, verdict };
  const allowed = demanded.find((index) => ALLOWED[index]?.allows(verdict, old, now));
  if (allowed !== undefined) return { input, verdict, allowed };
  const answers = `the old copy answered ${shown(old)}, and the replacement ${shown(now)}`;
  return {
    input,
    verdict,
    failure:
      demanded.length === 0
        ? `${input.name}: ${answers}; no allowed difference allows that`
        : `${input.name}: ${answers}; the row demands ${demanded.map((index) => ALLOWED[index]?.inputs).join("; or ")}`,
  };
}

async function compared(input: Input): Promise<Compared> {
  const verdict = verdictOf(input);
  const url = `${BASE}${input.path}`;
  const old = await outcomeOf(() =>
    answerFor(optionsOf(input), callOf(url, { method: input.method }))
  );
  const now = await outcomeOf(() =>
    fakeDispatchFetch(optionsOf(input)).fetchImpl(url, { method: input.method })
  );
  return judged(input, verdict, old, now);
}

describe("the old answerFor of row N-7112-3", () => {
  test("each allowed difference names the finding or the requirement of its row, and the inputs it changes", () => {
    for (const difference of ALLOWED) {
      expect(difference.names.length, difference.inputs).toBeGreaterThan(0);
      for (const name of difference.names) {
        expect(name, difference.inputs).toMatch(NAMES_A_REQUIREMENT);
        expect(ROW_NAMES, difference.inputs).toContain(name.split(" ")[0]);
      }
      expect(difference.inputs).not.toBe("");
    }
  });

  test("the recorded tables name no pathname the extra call asks for", () => {
    for (const table of RECORDED) expect(Object.keys(table.routes)).not.toContain(UNNAMED);
  });

  test("an answer equal to the old copy's fails where the row demands a difference", () => {
    const [input] = recordedInputs();
    if (input === undefined) throw new Error("no recorded input");
    const json = "application/json;charset=utf-8";
    const old = (body: string): Outcome => ({
      status: 200,
      contentType: json,
      bytes: Buffer.from(body).toString("base64"),
    });
    const route = { call: "GET /api/v1/comments/3f0c8a52", content: true };
    const demanding: [Verdict, Outcome][] = [
      [{ route: { ...route, status: 201, canned: { a: 1 }, mediaType: json } }, old('{"a":1}')],
      [{ route: { ...route, status: 200, canned: { a: 1 }, refused: [] } }, old('{"a":1}')],
      [
        { route: { ...route, status: 200, canned: "data: x\n\n", mediaType: "text/event-stream" } },
        old(JSON.stringify("data: x\n\n")),
      ],
    ];
    for (const [index, [verdict, before]] of demanding.entries()) {
      expect(ALLOWED[index]?.demands(verdict, before), ALLOWED[index]?.inputs).toBe(true);
      const { failure } = judged(input, verdict, before, before);
      expect(failure, ALLOWED[index]?.inputs).toContain(`${input.name}: the old copy answered`);
      expect(failure, ALLOWED[index]?.inputs).toContain("the row demands");
    }
  });

  test("the replacement answers each recorded input as the old copy did, but where a difference is allowed", async () => {
    const inputs = recordedInputs();
    const results = await Promise.all(inputs.map(compared));
    expect(
      results.map(({ failure }) => failure).filter((failure) => failure !== undefined)
    ).toEqual([]);
    expect(results.length).toBeGreaterThan(RECORDED.length);
  });

  test("the replacement answers each of the 1,000 inputs of seed 6472 as the old copy did, but where a difference is allowed", async () => {
    const inputs = generatedInputs();
    expect(inputs.length).toBe(GENERATED);
    const results = await Promise.all(inputs.map(compared));
    expect(
      results.map(({ failure }) => failure).filter((failure) => failure !== undefined)
    ).toEqual([]);
    // The seed reaches every kind of call the row names: a handler's, one to a pathname no route
    // names, a route answered alike, and each allowed difference.
    expect(results.some(({ input }) => input.handler !== undefined)).toBe(true);
    expect(results.some(({ input, verdict }) => !input.handler && !verdict.route)).toBe(true);
    expect(results.some(({ verdict, allowed }) => verdict.route && allowed === undefined)).toBe(
      true
    );
    for (const [index, difference] of ALLOWED.entries()) {
      expect(
        results.some((result) => result.allowed === index),
        difference.inputs
      ).toBe(true);
    }
  });
});
