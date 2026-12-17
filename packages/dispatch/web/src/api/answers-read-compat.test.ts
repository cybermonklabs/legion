/**
 * Reading (2) of dispatch://INFRA-8121/verification `c-done-server`: a client deployed before
 * INFRA-8121 still reads the head's answers read. The head's recorded answers
 * (`packages/contracts/fixtures/dispatch-api/my-answers-head.json` for `/api/v1`,
 * `my-answers-head-v2.json` for `/api/v2`) are held to the merge base's schema of each route,
 * which `__tests__/route-schema.ts` took from `8added0b` with only the components the route
 * reaches (`__fixtures__/answers-read-*-at-8added0b.json`, whose head says how to write them
 * again). The base schema is held closed: each object takes the properties it declares and the
 * ones INFRA-8121 adds (`ADDED`), which a deployed client ignores, and no other. A property the
 * head renamed is then one the base does not declare, and a renamed required one is missing too:
 * the last two rows hold the check to failing on exactly that, for a required property and for an
 * optional one.
 */
import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { Ajv2020, type ErrorObject } from "ajv/dist/2020";

import { type OpenApiDocument, type RouteSchema, routeSchema } from "../__tests__/route-schema";

function json<T>(path: string): T {
  return JSON.parse(readFileSync(new URL(path, import.meta.url), "utf8")) as T;
}

type Json = RouteSchema["schema"];

/** Each read's properties added since the merge base, by the component that gains them:
 *  INFRA-8121's answer marks and issue context on /api/v1, and on /api/v2 the project and
 *  whole-tree root #6467 serves there. A client deployed before reads none of them, so ignores
 *  them. Any other property the base does not declare is one the head renamed, or added without
 *  naming it here. */
const ADDED: Record<"v1" | "v2", Readonly<Record<string, readonly string[]>>> = {
  v1: { MyAnswerRow: ["event_id", "through_token", "waiting_on_person", "project", "root"] },
  v2: { MyAnswerRow: ["project", "root"] },
};

/** The answer marks only /api/v1 carries. */
const V1_ONLY_MARKS = ["event_id", "through_token", "waiting_on_person"] as const;

/** `value` with every object schema in it, at any depth, that leaves `additionalProperties`
 *  unsaid taking no property it does not declare. */
function closedSchema(value: Json): Json {
  if (value === null || typeof value !== "object") return value;
  if (Array.isArray(value)) return value.map(closedSchema);
  const out: Record<string, Json> = {};
  for (const [key, member] of Object.entries(value as Record<string, Json>)) {
    // `properties` maps each name to its schema: each schema is closed, never the map.
    out[key] =
      key === "properties" && member !== null && typeof member === "object"
        ? Object.fromEntries(
            Object.entries(member as Record<string, Json>).map(([name, schema]) => [
              name,
              closedSchema(schema),
            ])
          )
        : closedSchema(member);
  }
  if ("properties" in out && !("additionalProperties" in out)) out.additionalProperties = false;
  return out;
}

/** The merge base's `extract` closed (`closedSchema`), with `added` declared on each component
 *  that gains them, as any value. */
function closedBase(
  extract: RouteSchema,
  added: Readonly<Record<string, readonly string[]>>
): RouteSchema {
  const schemas: Record<string, Json> = {};
  for (const [name, component] of Object.entries(extract.components.schemas)) {
    const closed = closedSchema(component) as Record<string, Json>;
    const names = added[name] ?? [];
    schemas[name] =
      names.length === 0
        ? closed
        : {
            ...closed,
            properties: {
              ...(closed.properties as Record<string, Json>),
              ...Object.fromEntries(names.map((property) => [property, true])),
            },
          };
  }
  return { ...extract, components: { schemas } };
}

const BASE = {
  v1: closedBase(json<RouteSchema>("./__fixtures__/answers-read-v1-at-8added0b.json"), ADDED.v1),
  v2: closedBase(json<RouteSchema>("./__fixtures__/answers-read-v2-at-8added0b.json"), ADDED.v2),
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
    if (version === "v1") {
      expect(
        rows.some((row) => typeof row.project === "string" && typeof row.root === "string")
      ).toBe(true);
    } else {
      // The v2 read carries the project and whole-tree root, but none of the answer marks.
      for (const row of rows) {
        for (const property of V1_ONLY_MARKS) {
          expect(row).not.toHaveProperty(property);
        }
      }
      expect(
        rows.some((row) => typeof row.project === "string" && typeof row.root === "string")
      ).toBe(true);
    }
  });

  test("the head's recorded answer is an answer of the head's own schema", () => {
    const head = routeSchema(HEAD_SCHEMA[version], BASE[version].route);
    expect(errorsUnder(head, HEAD_ANSWERS[version])).toEqual([]);
  });

  test("the merge base's schema parses the head's recorded answer", () => {
    expect(errorsUnder(BASE[version], HEAD_ANSWERS[version])).toEqual([]);
  });

  // The control: renaming a property of the answer is the change a deployed client cannot read,
  // and the merge base's schema names it twice: the base's required `ask_id` is missing, and the
  // row, which takes no property the base does not declare, refuses the new name.
  test("the merge base's schema refuses the answer with a property renamed, naming it", () => {
    const changed = renamed(HEAD_ANSWERS[version], ROWS[version], "ask_id", "ask");
    expect(errorsUnder(BASE[version], changed)).toEqual([
      `/${ROWS[version]}/1 must have required property 'ask_id'`,
      `/${ROWS[version]}/1 must NOT have additional properties`,
    ]);
  });

  // The same control for an optional property: a renamed `answer` leaves nothing required
  // missing, so only a property the merge base's schema does not declare can name it.
  test("the merge base's schema refuses the answer with an optional property renamed", () => {
    const changed = renamed(HEAD_ANSWERS[version], ROWS[version], "answer", "answers");
    expect(errorsUnder(BASE[version], changed)).toEqual([
      `/${ROWS[version]}/1 must NOT have additional properties`,
    ]);
  });
});
