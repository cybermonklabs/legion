import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { Ajv2020, type ErrorObject } from "ajv/dist/2020";

import { type OpenApiDocument, type RouteSchema, routeSchema } from "../__tests__/route-schema";

function json<T>(path: string): T {
  return JSON.parse(readFileSync(new URL(path, import.meta.url), "utf8")) as T;
}

type Json = RouteSchema["schema"];

const ADDED: Record<"v1" | "v2", Readonly<Record<string, readonly string[]>>> = {
  v1: { MyAnswerRow: ["event_id", "through_token", "waiting_on_person", "project", "root"] },
  v2: {},
};

function closedSchema(value: Json): Json {
  if (value === null || typeof value !== "object") return value;
  if (Array.isArray(value)) return value.map(closedSchema);
  const out: Record<string, Json> = {};
  for (const [key, member] of Object.entries(value as Record<string, Json>)) {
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
const ROWS = { v1: "rows", v2: "items" } as const;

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
      for (const row of rows) {
        for (const property of ADDED.v1.MyAnswerRow ?? []) {
          expect(row).not.toHaveProperty(property);
        }
      }
    }
  });

  test("the head's recorded answer is an answer of the head's own schema", () => {
    const head = routeSchema(HEAD_SCHEMA[version], BASE[version].route);
    expect(errorsUnder(head, HEAD_ANSWERS[version])).toEqual([]);
  });

  test("the merge base's schema parses the head's recorded answer", () => {
    expect(errorsUnder(BASE[version], HEAD_ANSWERS[version])).toEqual([]);
  });

  test("the merge base's schema refuses the answer with a property renamed, naming it", () => {
    const changed = renamed(HEAD_ANSWERS[version], ROWS[version], "ask_id", "ask");
    expect(errorsUnder(BASE[version], changed)).toEqual([
      `/${ROWS[version]}/1 must have required property 'ask_id'`,
      `/${ROWS[version]}/1 must NOT have additional properties`,
    ]);
  });

  test("the merge base's schema refuses the answer with an optional property renamed", () => {
    const changed = renamed(HEAD_ANSWERS[version], ROWS[version], "answer", "answers");
    expect(errorsUnder(BASE[version], changed)).toEqual([
      `/${ROWS[version]}/1 must NOT have additional properties`,
    ]);
  });
});
