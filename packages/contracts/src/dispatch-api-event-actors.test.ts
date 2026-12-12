import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { z } from "zod";
import sites from "../fixtures/dispatch-event-actors.json";
import * as api from "./dispatch-api";

/**
 * Every place a `DispatchEvent` payload holds a session a reader may not see, read from the
 * written payload schemas themselves, since the OpenAPI documents type `Event.payload` as `{}`.
 * `fixtures/dispatch-event-actors.json` holds the list, and Dispatch's payload mask reads the
 * same list (`deliverymask.EventActorSites`, which `TestTheEventActorSitesAreTheContracts` holds
 * to this file), so a payload field added here that carries an actor fails this test until the
 * file names it, and then fails the Go test until the mask covers it.
 *
 * A site is one of four kinds:
 *   - `actor`: an `ActorSchema`, whose session the mask reduces to its kind and id;
 *   - `act`: an `ActorActSchema` outside an actor, whose session the mask reduces to `session`;
 *   - `role_holder`: an `IssueRoleHolderRecordSchema`, which the mask leaves out of its list;
 *   - `session_title`: an `ActorOriginSchema` outside an actor, a title no actor carries.
 * A path names each member from the payload's root, with `[]` for each element of an array and
 * `{}` for each value of a record.
 */

type Kind = "actor" | "act" | "role_holder" | "session_title";

interface Site {
  readonly path: string;
  readonly kind: Kind;
}

const SOURCE = import.meta.dir;
const UNION_OPENS = "export type DispatchEvent =";
const UNION_CLOSES = 'export type EventType = DispatchEvent["type"];';

/** Each event type of the `DispatchEvent` union, with the payload type its member names, read
 *  from the union's own text, as `dispatch-api-payloads.test.ts` reads its payload set. A member
 *  whose payload is an object written in the union itself names `null`. */
function unionMembers(): Map<string, string | null> {
  const events = readFileSync(path.join(SOURCE, "dispatch-api-events.ts"), "utf8").replace(
    /\s+/g,
    " "
  );
  const opens = events.indexOf(UNION_OPENS);
  const closes = events.indexOf(UNION_CLOSES, opens);
  if (opens < 0 || closes < 0) {
    throw new Error(
      `the DispatchEvent union no longer runs from "${UNION_OPENS}" to "${UNION_CLOSES}"`
    );
  }
  const members = new Map<string, string | null>();
  for (const match of events
    .slice(opens, closes)
    .matchAll(/readonly type: "([a-z_.]+)"; readonly payload: ([A-Za-z0-9_]+|\{)/g)) {
    const payload = match[2] as string;
    members.set(match[1] as string, payload === "{" ? null : payload);
  }
  return members;
}

/** The payloads no schema of this package writes: the project row the route table owns
 *  (`dispatch-api-payloads.test.ts`, TABLE_PAYLOAD_TYPES), which holds no actor in either OpenAPI
 *  document, and `project.controller_changed`'s object of two session ids and a time, written in
 *  the union. */
const SCHEMALESS: Record<string, string> = {
  "project.created": "the project row of the route table, which holds no actor",
  "project.updated": "the project row of the route table, which holds no actor",
  "project.controller_changed": "an object of two session ids and a time, written in the union",
};

/** The def types that hold no schema of their own, so the walk ends there. */
const LEAVES: Record<string, true> = {
  string: true,
  number: true,
  int: true,
  boolean: true,
  bigint: true,
  symbol: true,
  null: true,
  undefined: true,
  void: true,
  never: true,
  any: true,
  unknown: true,
  date: true,
  enum: true,
  literal: true,
  file: true,
  nan: true,
  template_literal: true,
  transform: true,
  custom: true,
};

/** The schema that writes payload type `name`: `Written<name>Schema` where the package reads the
 *  payload a second way, else `<name>Schema` (`dispatch-api-payloads.test.ts` holds that rule). */
function writtenSchema(name: string): z.ZodType | undefined {
  const exported: Record<string, unknown> = api;
  for (const candidate of [exported[`Written${name}Schema`], exported[`${name}Schema`]]) {
    if (candidate instanceof z.ZodType) {
      return candidate;
    }
  }
  return undefined;
}

function member(at: string, name: string): string {
  return at === "" ? name : `${at}.${name}`;
}

/** Every site schema holds below at, each found at its path. A schema the walk cannot read into
 *  fails, so a container zod adds later is read before its sites can be missed. */
function walk(schema: z.ZodType, at: string, found: Site[], stack: Set<z.ZodType>): void {
  if (schema === api.ActorSchema) {
    found.push({ path: at, kind: "actor" });
    return;
  }
  if (schema === api.ActorActSchema) {
    found.push({ path: at, kind: "act" });
    return;
  }
  if (schema === api.IssueRoleHolderRecordSchema) {
    found.push({ path: at, kind: "role_holder" });
    return;
  }
  if (schema === api.ActorOriginSchema) {
    found.push({ path: member(at, "session_title"), kind: "session_title" });
    return;
  }
  if (stack.has(schema)) {
    return;
  }
  stack.add(schema);
  if (schema instanceof z.ZodObject) {
    for (const [name, value] of Object.entries(schema.shape)) {
      if (value instanceof z.ZodType) walk(value, member(at, name), found, stack);
    }
  } else if (schema instanceof z.ZodArray) {
    walkChild(schema.element, `${at}[]`, found, stack);
  } else if (schema instanceof z.ZodRecord) {
    walkChild(schema.valueType, `${at}{}`, found, stack);
  } else if (schema instanceof z.ZodTuple) {
    for (const item of schema._zod.def.items) {
      if (item instanceof z.ZodType) walk(item, `${at}[]`, found, stack);
    }
  } else if (
    schema instanceof z.ZodOptional ||
    schema instanceof z.ZodExactOptional ||
    schema instanceof z.ZodNullable ||
    schema instanceof z.ZodReadonly ||
    schema instanceof z.ZodDefault ||
    schema instanceof z.ZodPrefault ||
    schema instanceof z.ZodNonOptional ||
    schema instanceof z.ZodCatch ||
    schema instanceof z.ZodLazy
  ) {
    const inner: unknown = schema.unwrap();
    if (inner instanceof z.ZodType) walk(inner, at, found, stack);
  } else if (schema instanceof z.ZodUnion) {
    for (const option of schema.options) {
      if (option instanceof z.ZodType) walk(option, at, found, stack);
    }
  } else if (schema instanceof z.ZodIntersection) {
    for (const side of [schema._zod.def.left, schema._zod.def.right]) {
      if (side instanceof z.ZodType) walk(side, at, found, stack);
    }
  } else if (schema instanceof z.ZodPipe) {
    for (const side of [schema.in, schema.out]) {
      if (side instanceof z.ZodType) walk(side, at, found, stack);
    }
  } else if (LEAVES[schema._zod.def.type] !== true) {
    throw new Error(`the walk reads no ${schema._zod.def.type} schema, at "${at}"`);
  }
  stack.delete(schema);
}

/** Walks a child that zod types as its core schema. Every schema of this package is a classic
 *  `ZodType`, so any other child fails rather than taking its sites out of the list. */
function walkChild(child: unknown, at: string, found: Site[], stack: Set<z.ZodType>): void {
  if (!(child instanceof z.ZodType)) {
    throw new Error(`the walk reads no schema that is not a classic zod schema, at "${at}"`);
  }
  walk(child, at, found, stack);
}

/** The sites of every event type whose written payload holds one, each type's in path order. */
function derivedSites(): Record<string, Site[]> {
  const derived: Record<string, Site[]> = {};
  for (const [type, payload] of [...unionMembers()].sort(([a], [b]) => a.localeCompare(b))) {
    if (type in SCHEMALESS) {
      continue;
    }
    if (payload === null) {
      throw new Error(`${type} writes its payload in the union: name it in SCHEMALESS with why`);
    }
    const schema = writtenSchema(payload);
    if (schema === undefined) {
      throw new Error(`${type} carries ${payload}, which no exported schema writes`);
    }
    const found: Site[] = [];
    walk(schema, "", found, new Set());
    const unique = [...new Map(found.map((site) => [`${site.kind} ${site.path}`, site])).values()];
    if (unique.length > 0) {
      derived[type] = unique.sort(
        (a, b) => a.path.localeCompare(b.path) || a.kind.localeCompare(b.kind)
      );
    }
  }
  return derived;
}

test("the event actor sites are every actor, act, role holder and session title a written payload holds", () => {
  expect(derivedSites()).toEqual(sites as Record<string, Site[]>);
});

test("each schemaless payload is a member of the union", () => {
  const members = unionMembers();
  for (const [type, why] of Object.entries(SCHEMALESS)) {
    expect(members.has(type), `${type} (${why}) is a member of the DispatchEvent union`).toBe(true);
  }
});
