import { describe, expect, test } from "bun:test";
import { z } from "zod";
import { DISPATCH_EVENT_TYPES, EVENT_PAYLOAD_CONTRACTS, type EventType } from "./dispatch-api";

/**
 * The payload contract of each event type, which the server's test hook checks a published
 * payload against (`POST /api/v1/events/_test/publish`): one contract for each type of
 * `DISPATCH_EVENT_TYPES`, rendered by `scripts/gen-go.ts` into
 * `schemas/dispatch-event-payloads.schema.json`, and one payload of each type in
 * `fixtures/event-payloads.json`, which the server's hook test publishes too.
 */

interface Fixture {
  readonly type: string;
  readonly source: string;
  readonly payload: Record<string, unknown>;
}

const FIXTURES: readonly Fixture[] = await Bun.file(
  new URL("../fixtures/event-payloads.json", import.meta.url)
).json();

const schema: z.core.JSONSchema.JSONSchema = await Bun.file(
  new URL("../schemas/dispatch-event-payloads.schema.json", import.meta.url)
).json();

function fixtureOf(type: EventType): Fixture {
  const fixture = FIXTURES.find((entry) => entry.type === type);
  if (fixture === undefined) throw new Error(`fixtures/event-payloads.json holds no ${type}`);
  return fixture;
}

/** The rendered schema's definition of `type`, read by zod's own reader of JSON Schema: the
 *  reading an OpenAPI contract has in this package, which holds no zod schema of it. */
function renderedContract(type: EventType): z.ZodType {
  return z.fromJSONSchema({ ...schema, $ref: `#/$defs/${type}` });
}

describe("the payload contract of each event type", () => {
  test("every contract type has one payload contract", () => {
    expect(DISPATCH_EVENT_TYPES.length).toBeGreaterThan(0);
    expect(Object.keys(EVENT_PAYLOAD_CONTRACTS).sort()).toEqual([...DISPATCH_EVENT_TYPES]);
  });

  test("each fixture payload is read by its type's contract", () => {
    expect(FIXTURES.map((entry) => entry.type).sort()).toEqual([...DISPATCH_EVENT_TYPES]);
    const refused = DISPATCH_EVENT_TYPES.flatMap((type) => {
      const { source, payload } = fixtureOf(type);
      expect(source, `${type} names its source`).not.toBe("");
      const contract = EVENT_PAYLOAD_CONTRACTS[type];
      const read = ("zod" in contract ? contract.zod : renderedContract(type)).safeParse(payload);
      return read.success ? [] : [`${type}: ${z.prettifyError(read.error)}`];
    });
    expect(refused).toEqual([]);
  });

  test("a payload with a member of the wrong type is refused", () => {
    const comment = EVENT_PAYLOAD_CONTRACTS["comment.created"];
    if (!("zod" in comment)) throw new Error("comment.created's contract is a zod schema");
    const body = comment.zod.safeParse({ ...fixtureOf("comment.created").payload, body: 42 });
    expect(body.success).toBe(false);
    expect(body.error?.issues.map((issue) => issue.path)).toEqual([["body"]]);

    const project = EVENT_PAYLOAD_CONTRACTS["project.created"];
    if (!("openapi" in project)) throw new Error("project.created's contract is an OpenAPI one");
    const name = renderedContract("project.created").safeParse({
      ...fixtureOf("project.created").payload,
      name: 42,
    });
    expect(name.success).toBe(false);
    expect(name.error?.issues.map((issue) => issue.path)).toEqual([["name"]]);
  });

  test("the rendered schema holds one definition for each contract type", () => {
    expect(schema.$schema).toBe("https://json-schema.org/draft/2020-12/schema");
    expect(Object.keys(schema.$defs ?? {}).sort()).toEqual([...DISPATCH_EVENT_TYPES]);
  });
});
