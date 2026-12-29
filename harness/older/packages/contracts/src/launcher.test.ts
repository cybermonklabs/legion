import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import type { z } from "zod";
import * as launcher from "./launcher.generated";

interface Line {
  readonly name: string;
  readonly reader: string;
  readonly is: string;
  readonly line: unknown;
  readonly reads?: unknown;
}

interface Refused {
  readonly name: string;
  readonly reader: string;
  readonly line: unknown;
}

interface Definition {
  readonly $ref?: string;
  readonly const?: unknown;
  readonly enum?: readonly unknown[];
  readonly items?: Definition;
  readonly oneOf?: readonly Definition[];
  readonly properties?: Readonly<Record<string, Definition>>;
}

function readJson<T>(file: string): T {
  return JSON.parse(readFileSync(path.join(import.meta.dir, "..", file), "utf8")) as T;
}

const { lines, refused } = readJson<{ lines: Line[]; refused: Refused[] }>(
  "fixtures/launcher/lines.json"
);
const { $defs: definitions } = readJson<{ $defs: Record<string, Definition> }>(
  "schemas/launcher.schema.json"
);

function readerOf(name: string): z.ZodType {
  const reader = (Reflect.get(launcher, `Launcher${name}Schema`) ??
    Reflect.get(launcher, `Acp${name}Schema`)) as z.ZodType | undefined;
  if (reader === undefined) throw new Error(`@legion/contracts/launcher has no reader for ${name}`);
  return reader;
}

function nameOf(ref: string): string {
  return ref.slice("#/$defs/".length);
}

function membersOf(name: string): string[] {
  const members = definitions[name]?.oneOf;
  return members === undefined ? [name] : members.map(({ $ref }) => nameOf($ref ?? ""));
}

describe("the example lines", () => {
  test.each(lines)("$reader: $name", ({ reader, is, line, reads }) => {
    expect(readerOf(reader).parse(line)).toStrictEqual(reads ?? line);
    expect(membersOf(reader).filter((name) => readerOf(name).safeParse(line).success)).toEqual([
      is,
    ]);
  });

  test.each(refused)("$reader refuses $name", ({ reader, line }) => {
    expect(readerOf(reader).safeParse(line).success).toBe(false);
  });

  test("need each field that the shortest example of a shape has", () => {
    const cuts = new Map<string, { reader: string; line: unknown }[]>();
    const cut = (shape: string, reader: string, object: object, put: (rest: object) => unknown) => {
      const fields = Object.entries(object);
      if (fields.length >= (cuts.get(shape)?.length ?? Number.POSITIVE_INFINITY)) return;
      cuts.set(
        shape,
        fields.map((field) => ({
          reader,
          line: put(Object.fromEntries(fields.filter((other) => other !== field))),
        }))
      );
    };
    for (const { reader, is, line, reads } of lines) {
      const whole = (reads ?? line) as object;
      cut(is, reader, whole, (rest) => rest);
      for (const [key, value] of Object.entries(whole)) {
        if (typeof value !== "object" || Array.isArray(value)) continue;
        cut(`${is}.${key}`, reader, value, (rest) => ({ ...whole, [key]: rest }));
      }
    }
    const all = [...cuts.values()].flat();
    expect(all.length).toBeGreaterThan(0);
    expect(all.filter(({ reader, line }) => readerOf(reader).safeParse(line).success)).toEqual([]);
  });

  test("hold every field and every word of the schema", () => {
    const seen = new Set<string>();
    const visit = (at: string, definition: Definition, value: unknown): void => {
      if (definition.$ref !== undefined) {
        const name = nameOf(definition.$ref);
        visit(name, definitions[name] ?? {}, value);
      } else if (definition.oneOf !== undefined) {
        const member = definition.oneOf.find(
          ({ $ref }) => readerOf(nameOf($ref ?? "")).safeParse(value).success
        );
        if (member !== undefined) visit(at, member, value);
      } else if (definition.enum !== undefined) {
        seen.add(`${at} = ${value}`);
      } else if (definition.items !== undefined) {
        for (const item of value as unknown[]) visit(at, definition.items, item);
      } else if (definition.properties !== undefined) {
        for (const [key, member] of Object.entries(value as object)) {
          seen.add(`${at}.${key}`);
          visit(`${at}.${key}`, definition.properties[key] ?? {}, member);
        }
      }
    };
    for (const { is, line, reads } of lines) {
      visit(is, { $ref: `#/$defs/${is}` }, reads ?? line);
    }
    const all = Object.entries(definitions).flatMap(([name, definition]) => [
      ...Object.keys(definition.properties ?? {}).map((key) => `${name}.${key}`),
      ...(definition.enum ?? []).map((word) => `${name} = ${word}`),
    ]);
    expect(all.length).toBeGreaterThan(0);
    expect(all.filter((name) => !seen.has(name))).toEqual([]);
  });
});
