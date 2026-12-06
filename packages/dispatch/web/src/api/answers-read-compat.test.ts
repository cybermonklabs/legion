/**
 * Reading (2) of dispatch://INFRA-8121/verification `c-done-server`: a client deployed before
 * INFRA-8121 still reads the head's answers read. The head's recorded answers
 * (`packages/contracts/fixtures/dispatch-api/my-answers-head.json` for `/api/v1`,
 * `my-answers-head-v2.json` for `/api/v2`) are held to the merge base's schema of each route,
 * which `__tests__/route-schema.ts` took from `8added0b` with only the components the route
 * reaches (`__fixtures__/answers-read-*-at-8added0b.json`, whose head says how to write them
 * again). A property the head renamed would leave the base schema's required one missing, and
 * the last row holds the check to failing on exactly that.
 */
import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { Ajv2020, type ErrorObject } from "ajv/dist/2020";

import { type OpenApiDocument, type RouteSchema, routeSchema } from "../__tests__/route-schema";

function json<T>(path: string): T {
  return JSON.parse(readFileSync(new URL(path, import.meta.url), "utf8")) as T;
}

const BASE = {
  v1: json<RouteSchema>("./__fixtures__/answers-read-v1-at-8added0b.json"),
  v2: json<RouteSchema>("./__fixtures__/answers-read-v2-at-8added0b.json"),
};
const HEAD_ANSWERS = {
  v1: json<Record<string, unknown>>(
    "../../../../contracts/fixtures/dispatch-api/my-answers-head.json"
  ),
  v2: json<Record<string, unknown>>(
    "../../../../contracts/fixtures/dispatch-api/my-answers-head-v2.json"
  ),
};
const HEAD_SCHEMA = {
  v1: json<OpenApiDocument>("../../../../contracts/schemas/dispatch-openapi.json"),
  v2: json<OpenApiDocument>("../../../../contracts/schemas/dispatch-openapi-v2.json"),
};
/** Where each read keeps its rows. */
const ROWS = { v1: "rows", v2: "items" } as const;

/** Each way `answer` is not an answer the route's schema in `extract` declares, as Ajv words it:
 *  every keyword the extract uses is one Ajv knows, so strict mode refuses none silently. */
function errorsUnder(extract: RouteSchema, answer: unknown): string[] {
  const ajv = new Ajv2020({ allErrors: true, strict: true, validateFormats: false });
  ajv.addVocabulary(["components"]);
  ajv.addSchema({ $id: "route", components: extract.components });
  const { schema } = extract;
  if (schema === null || typeof schema !== "object" || !("$ref" in schema)) {
    throw new Error(`${extract.route}'s answer schema is no $ref`);
  }
  const root = String(schema.$ref);
  const validate = ajv.compile({ $ref: `route${root}` });
  if (validate(answer)) return [];
  return (validate.errors ?? []).map(
    (error: ErrorObject) => `${error.instancePath || "/"} ${error.message ?? error.keyword}`
  );
}

/** `answer` with the property `from` of its second row named `to`. */
function renamed(answer: Record<string, unknown>, rows: string, from: string, to: string) {
  const list = [...(answer[rows] as Record<string, unknown>[])];
  const { [from]: value, ...rest } = list[1] ?? {};
  list[1] = { ...rest, [to]: value };
  return { ...answer, [rows]: list };
}

describe.each(["v1", "v2"] as const)("the %s answers read", (version) => {
  test("the head's recorded answer holds the properties this issue adds", () => {
    const rows = HEAD_ANSWERS[version][ROWS[version]] as Record<string, unknown>[];
    expect(rows.length).toBeGreaterThan(0);
    // The v1 read carries the token, the event id and who the ask waits on; the v2 read carries
    // the act on the answer. Either way the recorded rows are the ones this issue reads.
    const token = rows.find((row) => {
      if (version === "v1") return row.through_token !== undefined;
      const answer = row.answer;
      return answer !== null && typeof answer === "object" && "act" in answer;
    });
    expect(token).toBeDefined();
  });

  test("the head's recorded answer is an answer of the head's own schema", () => {
    const head = routeSchema(HEAD_SCHEMA[version], BASE[version].route);
    expect(errorsUnder(head, HEAD_ANSWERS[version])).toEqual([]);
  });

  test("the merge base's schema parses the head's recorded answer", () => {
    expect(errorsUnder(BASE[version], HEAD_ANSWERS[version])).toEqual([]);
  });

  // The control: renaming a property of the answer is the change a deployed client cannot read,
  // and the merge base's schema names it: the base's required `ask_id` is missing, and the v2
  // row, which takes no property it does not declare, also refuses the new name.
  test("the merge base's schema refuses the answer with a property renamed, naming it", () => {
    const changed = renamed(HEAD_ANSWERS[version], ROWS[version], "ask_id", "ask");
    expect(errorsUnder(BASE[version], changed)).toEqual([
      `/${ROWS[version]}/1 must have required property 'ask_id'`,
      ...(version === "v2" ? [`/${ROWS[version]}/1 must NOT have additional properties`] : []),
    ]);
  });
});
