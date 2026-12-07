import { describe, expect, test } from "bun:test";
import { mkdirSync, symlinkSync, writeFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { type Declaration, type ScanRequest, scanTypeScript } from "./contracts-scan";

// The TypeScript half of the copy scan (docs/contracts.md, "Copies across languages"), on files
// each row writes. scripts/contracts/scan.test.ts runs the whole scan through
// `bun run contracts:check`.

const scratch = temporaryDirectories("contracts-scan-");

/** Scans `files` in a tree of the row's own; with `zod`, the tree's node_modules holds this
 * package's zod, so the type checker reads zod's types there. */
function scan(files: Record<string, string>, request: Partial<ScanRequest> = {}, zod = false) {
  const root = scratch();
  for (const [path, text] of Object.entries(files)) {
    mkdirSync(dirname(join(root, path)), { recursive: true });
    writeFileSync(join(root, path), text);
  }
  if (zod) {
    mkdirSync(join(root, "node_modules"));
    symlinkSync(resolve(import.meta.dir, "../node_modules/zod"), join(root, "node_modules/zod"));
  }
  return scanTypeScript(root, Object.keys(files).sort(), {
    names: request.names ?? [],
    requirements: request.requirements ?? [],
  });
}

const lines = (...text: string[]) => `${text.join("\n")}\n`;

/** Each declaration of `declarations` at `path`, by symbol, with its members or why they are
 * unknown. */
function shapes(declarations: Declaration[], path: string): Record<string, string[] | string> {
  return Object.fromEntries(
    declarations
      .filter((found) => found.path === path)
      .map((found) => [found.symbol, found.unresolved ?? found.members ?? []])
  );
}

const ANY = { requirements: [[]] };

/** The canonical text of the declaration X of `text`. */
function canonical(text: string, path = "x.ts"): string {
  const found = scan({ [path]: text }, { names: ["X"] }).declarations;
  expect(found).toHaveLength(1);
  return (found[0] as Declaration).canonical;
}

describe("the canonical text of a declaration", () => {
  const same: [string, string, string, string?][] = [
    [
      "an object on one line and on several",
      "const X = z.object({ one: z.string(), two: z.string(), three: z.string() });\n",
      "const X = z.object({\n  one: z.string(),\n  two: z.string(),\n  three: z.string(),\n});\n",
    ],
    [
      "an object with comments",
      "const X = { a: 1, b: 2 };\n",
      "const X = { // note\n  a: 1, /* b */\n  b: 2,\n};\n",
    ],
    [
      "an array and its trailing comma",
      'const X = ["a", "b"];\n',
      'const X = [\n  "a",\n  "b",\n];\n',
    ],
    [
      "a chain broken across lines",
      'const X = z.object({}).strict().describe("x");\n',
      'const X = z\n  .object({})\n  .strict()\n  .describe("x");\n',
    ],
    [
      "a function's block",
      "function X(v: string) { return v.length > 0; }\n",
      "function X(v: string) {\n  return v.length > 0;\n}\n",
    ],
    ["a number's spelling", "const X = 1_000 + 0x10;\n", "const X = 1000 + 16;\n"],
    [
      "a type literal's separators",
      "type X = { a: string, b?: number };\n",
      "type X = {\n  a: string;\n  b?: number;\n};\n",
    ],
    ["a union's leading bar", 'type X = | "a" | "b";\n', 'type X = "a" | "b";\n'],
    [
      "a binding pattern's trailing comma",
      "const X = ({ a, b, }) => a;\n",
      "const X = ({ a, b }) => a;\n",
    ],
    [
      "JSX text reflowed across lines",
      "const X = <p>\n  Hello\n  world\n</p>;\n",
      "const X = <p>Hello world</p>;\n",
      "x.tsx",
    ],
    [
      "an empty JSX expression beside an element, and attribute quotes",
      "const X = <div>{/* c */}<a b='x' /></div>;\n",
      'const X = <div><a b="x" /></div>;\n',
      "x.tsx",
    ],
    [
      "the comment of an empty JSX expression between two texts",
      "const X = <p>Hello{/* c */}world</p>;\n",
      "const X = <p>Hello{/* d */}world</p>;\n",
      "x.tsx",
    ],
  ];
  for (const [name, a, b, path] of same) {
    test(`is the same for ${name}`, () => {
      expect(canonical(a, path)).toBe(canonical(b, path));
    });
  }

  const differ: [string, string, string, string?][] = [
    ["a string's content", 'const X = "a b";\n', 'const X = "a  b";\n'],
    ["a regular expression", "const X = /a b/;\n", "const X = /a  b/;\n"],
    ["a template's line break", "const X = `a\nb`;\n", "const X = `a b`;\n"],
    ["a member's type", "type X = { a: string };\n", "type X = { a: number };\n"],
    ["an array's hole", "const X = [1, ,];\n", "const X = [1,];\n"],
    [
      "JSX text's trailing space",
      "const X = <p>Hello </p>;\n",
      "const X = <p>Hello</p>;\n",
      "x.tsx",
    ],
    [
      "an empty JSX expression between two texts and none",
      "const X = <p>Hello{/* c */}world</p>;\n",
      "const X = <p>Helloworld</p>;\n",
      "x.tsx",
    ],
    ["const and let", "const X = 1;\n", "let X = 1;\n"],
    ["an export", "const X = 1;\n", "export const X = 1;\n"],
  ];
  for (const [name, a, b, path] of differ) {
    test(`tells apart ${name}`, () => {
      expect(canonical(a, path)).not.toBe(canonical(b, path));
    });
  }

  test("prints a declaration of a list of several by itself, with the list's keyword", () => {
    const found = scan({ "x.ts": "export let X = 1, Y = 2;\n" }, { names: ["Y"] }).declarations;
    expect(found.map((one) => one.canonical)).toEqual(["export let Y = 2;"]);
  });
});

describe("the members of a zod object", () => {
  test("follow .extend, .merge, .pick, .omit and spreads of the file's zod objects", () => {
    const found = scan(
      {
        "a.ts": lines(
          'import { z } from "zod";',
          "const Base = z.object({ a: z.string(), b: z.string() });",
          "const Other = z.strictObject({ c: z.string() });",
          "const fields = { d: z.string() };",
          "export const Extended = Base.extend({ e: z.string() }).strict();",
          "export const Merged = Base.merge(Other);",
          "export const Picked = Base.pick({ a: true });",
          "export const Omitted = Base.omit({ a: true });",
          "export const Spread = z.object({ ...Other.shape, ...fields, f: z.string() });"
        ),
      },
      ANY
    );
    expect(shapes(found.declarations, "a.ts")).toEqual({
      Base: ["a", "b"],
      Other: ["c"],
      Extended: ["a", "b", "e"],
      Merged: ["a", "b", "c"],
      Picked: ["a"],
      Omitted: ["b"],
      Spread: ["c", "d", "f"],
    });
  });

  // An alias is read by the binding its scope gives it, never by its spelling in another scope.
  test("reads a name by the binding of its scope", () => {
    const found = scan(
      {
        "a.ts": lines(
          'import { z } from "zod";',
          "const Base = z.number();",
          "export function build() {",
          "  const Base = z.object({ inner: z.string() });",
          "  return Base.extend({ more: z.string() });",
          "}",
          "export const Outer = Base.extend({ outer: z.string() });"
        ),
      },
      { names: ["Outer", "Base"], ...ANY }
    );
    const declarations = found.declarations.filter((one) => one.path === "a.ts");
    expect(declarations.map((one) => [one.symbol, one.category, one.members ?? null])).toEqual([
      ["Base", "ts-zod", null],
      ["Base", "ts-zod", ["inner"]],
      ["build/object", "ts-zod-object", ["inner", "more"]],
      ["Outer", "ts-zod", null],
    ]);
  });

  test("follow the imports of the repository's own modules, a workspace package's among them", () => {
    const found = scan(
      {
        "pkg/package.json": JSON.stringify({
          name: "@fixture/pkg",
          exports: { "./fields": { types: "./src/fields.ts", default: "./dist/fields.js" } },
        }),
        "pkg/src/fields.ts": lines(
          'import { z } from "zod";',
          "export const Fields = z.object({ a: z.string() });"
        ),
        "app/relay.ts": 'export { Fields as Relayed } from "../pkg/src/fields";\n',
        "app/copy.ts": lines(
          'import { Fields } from "@fixture/pkg/fields";',
          'import { Relayed } from "./relay";',
          'import * as all from "../pkg/src/fields";',
          "export const ByPackage = Fields.extend({ b: Fields.shape.a });",
          "export const ByRelay = Relayed.pick({ a: true });",
          "export const ByNamespace = all.Fields.partial();",
          "export const ByShape = z.object({ ...all.Fields.shape });"
        ),
      },
      { names: ["ByNamespace"], ...ANY }
    );
    expect(shapes(found.declarations, "app/copy.ts")).toEqual({
      ByPackage: ["a", "b"],
      ByRelay: ["a"],
      ByNamespace: [],
      ByShape: ["a"],
    });
    expect(found.declarations.find((one) => one.symbol === "ByNamespace")?.category).toBe("ts-zod");
  });

  // The type checker reads zod's types in these trees, and still finds no finite set of names.
  test("are unknown, with why, where neither the syntax nor the type checker reads them", () => {
    const found = scan(
      {
        "a.ts": lines(
          'import { z } from "zod";',
          'import { Missing } from "./nowhere";',
          "declare function shapeOf(): Record<string, z.ZodType>;",
          "declare function tolerant(shape: z.ZodRawShape): z.ZodRawShape;",
          "declare const either: { a: z.ZodString } | { b: z.ZodString };",
          'declare const one: "a" | "b";',
          "declare const any: string;",
          "const Fields = z.object({ a: z.string() });",
          "export const Dynamic = z.object(shapeOf());",
          "export const Projected = z.object(tolerant(Fields.shape));",
          "export const Either = z.object(either);",
          "export const FromMissing = Missing.extend({ a: z.string() });",
          "export const Computed = z.object({ [String(1)]: z.string() });",
          "export const OfUnion = z.object({ [one]: z.string() });",
          "export const OfString = z.object({ [any]: z.string() });"
        ),
      },
      { requirements: [["unknowable"]] },
      true
    );
    const unknown = shapes(found.declarations, "a.ts");
    expect(Object.keys(unknown).sort()).toEqual([
      "Computed",
      "Dynamic",
      "Either",
      "FromMissing",
      "OfString",
      "OfUnion",
      "Projected",
    ]);
    for (const why of Object.values(unknown)) expect(typeof why).toBe("string");
    expect(unknown.FromMissing).toContain("./nowhere");
  });

  // Where the syntax leaves a shape unknown, the type checker reads it where its type is a finite
  // set of names of zod schemas, and a computed key where its type is one string literal; a call
  // of the repository's own function is what the one expression it returns is.
  test("are read from the type checker and from what a function returns, where they are finite", () => {
    const found = scan(
      {
        "a.ts": lines(
          'import { z } from "zod";',
          "declare function shapeOf(): { a: z.ZodString; b: z.ZodNumber };",
          'declare const fields: Record<"c" | "d", z.ZodString>;',
          "declare const Inner: z.ZodObject<{ e: z.ZodString }>;",
          'const key = "f" as const;',
          "const List = z.array(z.object({ g: z.string() }).optional());",
          "function fieldsOf(api: typeof z) {",
          "  return { h: api.string(), i: api.string() };",
          "}",
          "const more = (api: typeof z) => ({ j: api.string() });",
          "export const Typed = z.object(shapeOf());",
          "export const Spread = z.object({ ...fields });",
          "export const Projected = z.object(Inner.shape);",
          "export const Keyed = z.object({ [key]: z.string() });",
          "export const Element = z.object(List.element.unwrap().shape);",
          "export const Returned = z.object({ ...fieldsOf(z), ...more(z) });"
        ),
      },
      ANY,
      true
    );
    expect(shapes(found.declarations, "a.ts")).toEqual({
      Typed: ["a", "b"],
      Spread: ["c", "d"],
      Projected: ["e"],
      Keyed: ["f"],
      "List/object": ["g"],
      Element: ["g"],
      Returned: ["h", "i", "j"],
    });
  });

  test("a chain of another package, or one that reads a parse result, is no zod object", () => {
    const found = scan(
      {
        "a.ts": lines(
          'import { z } from "zod";',
          'import { test } from "@playwright/test";',
          "const Schema = z.object({ a: z.string() });",
          "export const fixture = test.extend({ a: 1 });",
          "export const parsed = Schema.parse({ a: 'x' });",
          "export const ok = Schema.safeParse({}).success;"
        ),
      },
      { names: ["fixture", "parsed", "ok"], ...ANY }
    );
    expect(
      found.declarations.map((one) => [one.symbol, one.category, one.members ?? null])
    ).toEqual([
      ["Schema", "ts-zod", ["a"]],
      ["fixture", "ts-var", null],
      ["parsed", "ts-var", null],
      ["ok", "ts-var", null],
    ]);
  });
});

describe("a locator", () => {
  // A zod object no declaration names is located by the declaration that holds it and the keys
  // between them, and by its place among those of that name: moving its lines changes neither.
  test("names an anonymous zod object by what holds it, and a moved line keeps it", () => {
    const text = lines(
      'import { z } from "zod";',
      "export const routes = {",
      "  list: z.array(z.object({ a: z.string() })),",
      "  pair: z.union([z.object({ a: z.string() }), z.object({ a: z.string() })]),",
      "};"
    );
    const locators = (source: string) =>
      scan({ "a.ts": source }, ANY).declarations.map((one) => [
        one.symbol,
        one.category,
        one.occurrence,
        one.at,
      ]);
    const first = locators(text);
    expect(first).toEqual([
      ["routes/list", "ts-zod-object", 1, "list: z.array(z.object({ a: z.string() })),"],
      [
        "routes/pair",
        "ts-zod-object",
        1,
        "pair: z.union([z.object({ a: z.string() }), z.object({ a: z.string() })]),#1",
      ],
      [
        "routes/pair",
        "ts-zod-object",
        2,
        "pair: z.union([z.object({ a: z.string() }), z.object({ a: z.string() })]),#2",
      ],
    ]);
    expect(locators(`\n\n${text}`)).toEqual(first);
  });

  test("counts a variable's zod object as the variable, once", () => {
    const found = scan(
      { "a.ts": 'import { z } from "zod";\nexport const Copy = z.object({ a: z.string() });\n' },
      { names: ["Copy"], ...ANY }
    );
    expect(found.declarations.map((one) => [one.symbol, one.category])).toEqual([
      ["Copy", "ts-zod"],
    ]);
  });

  test("tells apart declarations of one symbol that share their first line", () => {
    const found = scan(
      {
        "a.test.ts": lines(
          'test("a", () => {',
          "  const event = 1;",
          "});",
          'test("b", () => {',
          "  const event = 1;",
          "});",
          'test("c", () => {',
          "  const event = 2;",
          "});"
        ),
      },
      { names: ["event"] }
    );
    expect(found.declarations.map((one) => [one.at, one.occurrence])).toEqual([
      ["const event = 1;#1", 1],
      ["const event = 1;#2", 2],
      ["const event = 2;", 3],
    ]);
  });

  test("names a file the parser refuses, and its line", () => {
    const found = scan({ "a.ts": "const = ;\n" }, { names: ["X"] });
    expect(found.failures).toEqual([
      expect.objectContaining({ path: "a.ts", line: 1, message: expect.any(String) }),
    ]);
  });
});
