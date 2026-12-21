import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { Ajv2020 } from "ajv/dist/2020";
import type { RouteSchema } from "../__tests__/route-schema";

function fixture<T>(name: string): T {
  return JSON.parse(
    readFileSync(new URL(`./__fixtures__/${name}.json`, import.meta.url), "utf8")
  ) as T;
}

function validator(base: RouteSchema, components = base.components) {
  const root = base.schema;
  if (root === null || typeof root !== "object" || Array.isArray(root)) {
    throw new Error(`${base.route} has no response schema`);
  }
  const ajv = new Ajv2020({ allErrors: true, strict: true, validateFormats: false });
  ajv.addVocabulary(["components"]);
  return ajv.compile({ ...root, components });
}

function withoutStatus(value: unknown): unknown {
  if (value === null || typeof value !== "object") return value;
  if (Array.isArray(value)) return value.map(withoutStatus);
  return Object.fromEntries(
    Object.entries(value).map(([key, fields]) =>
      key === "issue" && fields !== null && typeof fields === "object" && "status" in fields
        ? [key, Object.fromEntries(Object.entries(fields).filter(([name]) => name !== "status"))]
        : [key, withoutStatus(fields)]
    )
  );
}

function responseShape(value: unknown): unknown {
  if (value === null) return null;
  if (Array.isArray(value)) return value.map(responseShape);
  if (typeof value !== "object") return typeof value;
  return Object.fromEntries(
    Object.entries(value).map(([key, fields]) => [key, responseShape(fields)])
  );
}

const cases = [
  { component: "InboxIssue", name: "inbox", route: "GET /api/v1/inbox" },
  { component: "OpenAskIssue", name: "replies", route: "GET /api/v1/me/replies" },
] as const;

for (const { component, name, route } of cases) {
  describe(route, () => {
    for (const trees of [false, true]) {
      test(`the base client reads the new answer ${trees ? "with" : "without"} trees`, () => {
        const base = fixture<RouteSchema>(`${name}-read-v1-at-8d64c09a`);
        expect(base.route).toBe(route);
        const answer = fixture<unknown>(`${name}-read-v1-head${trees ? "-trees" : ""}`);
        const validate = validator(base);
        expect(validate(answer), JSON.stringify(validate.errors)).toBe(true);
        if (!trees) {
          const oldAnswer = fixture<unknown>(`${name}-read-v1-base`);
          expect(responseShape(withoutStatus(answer))).toEqual(responseShape(oldAnswer));
        }
        // Closing just the issue component must see the new field. This would not fail if the
        // recorded answer had no issue or if the validator never reached that component.
        const issues = base.components.schemas[component];
        if (issues === null || typeof issues !== "object" || Array.isArray(issues)) {
          throw new Error(`${route} has no ${component} schema`);
        }
        const closed = validator(base, {
          schemas: {
            ...base.components.schemas,
            [component]: { ...issues, additionalProperties: false },
          },
        });
        expect(closed(answer)).toBe(false);
        expect(closed.errors).toContainEqual(
          expect.objectContaining({
            instancePath: expect.stringMatching(/\/issue$/),
            keyword: "additionalProperties",
            params: { additionalProperty: "status" },
          })
        );
      });
    }
  });
}
