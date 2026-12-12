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
    targets: request.targets,
    listed: request.listed,
  });
}

const lines = (...text: string[]) => `${text.join("\n")}\n`;

/** The named and anonymous zod objects at `path`, with their members or the reason those members
 * are dynamic or unresolved. Literal and combined-call candidates are asserted separately. */
function shapes(declarations: Declaration[], path: string): Record<string, string[] | string> {
  return Object.fromEntries(
    declarations
      .filter(
        (found) =>
          found.path === path && !["ts-schema-literal", "ts-builder-call"].includes(found.category)
      )
      .map((found) => [found.symbol, found.unresolved ?? found.builder ?? found.members ?? []])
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

describe("schema factory resolution", () => {
  test("keeps nested inline functions distinct from recursion", () => {
    const found = scan(
      {
        "caller.ts": lines(
          'import { z } from "zod";',
          "export const Made = (() => (() => (() => z.object({ id: z.string() }))())())();"
        ),
      },
      { names: ["Made"], ...ANY }
    );
    expect(
      found.declarations.find((one) => one.path === "caller.ts" && one.symbol === "Made")?.category
    ).toBe("ts-zod");
  });

  test("follows a named function exported as default", () => {
    const found = scan(
      {
        "factory.ts": lines(
          'import { z } from "zod";',
          "export default function make() { return z.object({ id: z.string() }); }"
        ),
        "caller.ts": lines('import make from "./factory";', "export const Made = make();"),
      },
      { names: ["Made"], ...ANY }
    );
    expect(
      found.declarations.find((one) => one.path === "caller.ts" && one.symbol === "Made")?.category
    ).toBe("ts-zod");
  });

  test("searches sibling star exports after a shared module", () => {
    const found = scan(
      {
        "common.ts": "export const other = 1;",
        "left.ts": 'export * from "./common";',
        "right.ts": lines('export * from "./common";', 'export * from "./implementation";'),
        "implementation.ts": lines(
          'import { z } from "zod";',
          "export const Shape = z.object({ id: z.string() });"
        ),
        "index.ts": lines('export * from "./left";', 'export * from "./right";'),
        "caller.ts": lines('import { Shape } from "./index";', "export const Made = Shape;"),
      },
      { names: ["Made"], ...ANY }
    );
    expect(
      found.declarations.find((one) => one.path === "caller.ts" && one.symbol === "Made")?.category
    ).toBe("ts-zod");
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
      ["Outer/literal", "ts-schema-literal", ["outer"]],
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

  const workspaceExports: [string, Record<string, string | null>, string | null][] = [
    [
      "prefer a workspace export pattern's longest prefix when listed later, even with a shorter key",
      { "./*.schema.test": "./broad/*.schema.test.ts", "./features/*": "./prefix/*.ts" },
      "prefix",
    ],
    [
      "prefer a workspace export pattern's longest prefix when listed first, even with a shorter key",
      { "./features/*": "./prefix/*.ts", "./*.schema.test": "./broad/*.schema.test.ts" },
      "prefix",
    ],
    [
      "prefer a workspace export pattern's longer suffix with equal prefixes when listed later",
      { "./features/*": "./prefix/*.ts", "./features/*.schema.test": "./suffix/*.ts" },
      "suffix",
    ],
    [
      "prefer a workspace export pattern's longer suffix with equal prefixes when listed first",
      { "./features/*.schema.test": "./suffix/*.ts", "./features/*": "./prefix/*.ts" },
      "suffix",
    ],
    [
      "follow an exact workspace export over a wildcard null when listed later",
      { "./features/*.schema.test": null, "./features/object.schema.test": "./exact.ts" },
      "exact",
    ],
    [
      "follow an exact workspace export over a wildcard null when listed first",
      { "./features/object.schema.test": "./exact.ts", "./features/*.schema.test": null },
      "exact",
    ],
    [
      "leave a workspace import unresolved when a narrower null is listed after a broad export",
      { "./*": "./broad/*.ts", "./features/*.schema.test": null },
      null,
    ],
    [
      "leave a workspace import unresolved when a narrower null is listed before a broad export",
      { "./features/*.schema.test": null, "./*": "./broad/*.ts" },
      null,
    ],
  ];
  for (const [name, exports, member] of workspaceExports) {
    test(name, () => {
      const found = scan(
        {
          "pkg/package.json": JSON.stringify({ name: "@fixture/pkg", exports }),
          "pkg/broad/features/object.schema.test.ts": lines(
            'import { z } from "zod";',
            "export const Fields = z.object({ broad: z.string() });"
          ),
          "pkg/prefix/object.schema.test.ts": lines(
            'import { z } from "zod";',
            "export const Fields = z.object({ prefix: z.string() });"
          ),
          "pkg/suffix/object.ts": lines(
            'import { z } from "zod";',
            "export const Fields = z.object({ suffix: z.string() });"
          ),
          "pkg/exact.ts": lines(
            'import { z } from "zod";',
            "export const Fields = z.object({ exact: z.string() });"
          ),
          "app/copy.ts": lines(
            'import { z } from "zod";',
            'import { Fields } from "@fixture/pkg/features/object.schema.test";',
            "export const Copy = Fields.extend({ local: z.string() });"
          ),
        },
        { names: ["Copy"], ...ANY }
      );
      if (member === null) {
        const copy = found.declarations.find(
          (one) => one.path === "app/copy.ts" && one.symbol === "Copy"
        );
        expect(copy?.unresolved).toContain("@fixture/pkg/features/object.schema.test");
      } else {
        expect(shapes(found.declarations, "app/copy.ts")).toEqual({ Copy: [member, "local"] });
      }
    });
  }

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
  // set of names of zod schemas, and a computed key where its type is one property-name literal; a call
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
      ["routes/literal", "ts-schema-literal", 1, "export const routes = {"],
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

describe("listed declarations", () => {
  const header = 'import { z } from "zod";';

  test("retains nonmatching nested Zod objects only at the listed path and symbol", () => {
    const source = lines(
      header,
      "export const Rows = {",
      " copy: z.looseObject({ wa: z.string(), wb: z.string(), wc: z.string() }),",
      " other: z.object({ wa: z.string() }),",
      "};",
      "const plain = { wa: 1 };",
      "const fake = { object: () => 1 };",
      "export const Impostor = { copy: fake.object() };"
    );
    const files = { "a.ts": source, "other/a.ts": source };
    const request = { requirements: [["wa", "wb", "wc", "carries_version"]] };
    const found = scan(
      files,
      {
        ...request,
        listed: [
          { path: "a.ts", symbol: "Rows/copy" },
          { path: "a.ts", symbol: "Rows/copy/literal" },
          { path: "a.ts", symbol: "plain/literal" },
          { path: "a.ts", symbol: "Impostor/copy" },
        ],
      },
      true
    );
    expect(found.failures).toEqual([]);
    expect(found.declarations).toEqual([
      expect.objectContaining({
        path: "a.ts",
        symbol: "Rows/copy",
        category: "ts-zod-object",
        members: ["wa", "wb", "wc"],
        occurrence: 1,
        at: "copy: z.looseObject({ wa: z.string(), wb: z.string(), wc: z.string() }),",
        canonical: "z.looseObject({ wa: z.string(), wb: z.string(), wc: z.string() })",
      }),
    ]);
    expect(found.declarations[0]?.unresolved).toBeUndefined();
    expect(scan(files, request, true).declarations).toEqual([]);
  });

  for (const [proof, value] of [
    ["syntax-proven", "z.string()"],
    ["checker-dependent", "text()"],
  ]) {
    for (const requirements of [[["wa", "wb", "carries_version"]], []]) {
      test(`retains every ${proof} prunable literal with ${requirements.length === 0 ? "empty" : "nonmatching"} requirements`, () => {
        const firstLine = `export const fields = [{ wa: ${value} }, { wb: ${value}.optional() }];`;
        const source = lines(
          header,
          "const text = () => z.string();",
          firstLine,
          `const unlisted = { wa: ${value} };`
        );
        const found = scan(
          { "a.ts": source, "other.ts": source },
          { requirements, listed: [{ path: "a.ts", symbol: "fields/literal" }] },
          true
        );
        expect(found.failures).toEqual([]);
        expect(
          found.declarations.map(
            ({ path, symbol, category, members, optionalMembers, occurrence, at, unresolved }) => ({
              path,
              symbol,
              category,
              members,
              optionalMembers,
              occurrence,
              at,
              unresolved,
            })
          )
        ).toEqual([
          {
            path: "a.ts",
            symbol: "fields/literal",
            category: "ts-schema-literal",
            members: ["wa"],
            optionalMembers: [],
            occurrence: 1,
            at: `${firstLine}#1`,
            unresolved: undefined,
          },
          {
            path: "a.ts",
            symbol: "fields/literal",
            category: "ts-schema-literal",
            members: ["wb"],
            optionalMembers: ["wb"],
            occurrence: 2,
            at: `${firstLine}#2`,
            unresolved: undefined,
          },
        ]);
      });
    }
  }

  for (const requirements of [[["op", "wa", "carries_version"]], []]) {
    test(`retains listed builder calls with ${requirements.length === 0 ? "empty" : "nonmatching"} requirements without reviving replaced literals`, () => {
      const found = scan(
        {
          "builder.ts": lines(
            header,
            "export function build(shape: z.ZodRawShape) {",
            " return z.object({ op: z.string(), ...shape });",
            "}"
          ),
          "caller.ts": lines(
            header,
            'import { build } from "./builder";',
            "export const result = build({ wa: z.string().optional() });",
            "const unlisted = build({ wb: z.string() });"
          ),
        },
        {
          requirements,
          listed: [
            { path: "caller.ts", symbol: "result/call" },
            { path: "caller.ts", symbol: "result/literal" },
          ],
        },
        true
      );
      expect(found.failures).toEqual([]);
      const caller = found.declarations.filter((one) => one.path === "caller.ts");
      expect(caller).toEqual([
        expect.objectContaining({
          symbol: "result/call",
          category: "ts-builder-call",
          members: ["op", "wa"],
          optionalMembers: ["wa"],
          occurrence: 1,
          at: "export const result = build({ wa: z.string().optional() });",
          unresolved: undefined,
        }),
      ]);
      expect(JSON.parse(caller[0]?.canonical ?? "{}")).toEqual({
        call: expect.any(String),
        builder: expect.any(String),
        members: ["op", "wa"],
        literals: [expect.any(String)],
      });
    });
  }

  test("resolves listed-only builder calls through imported and aliased literals", () => {
    const found = scan(
      {
        "tsconfig.json": JSON.stringify({
          compilerOptions: {
            target: "ES2022",
            module: "ESNext",
            moduleResolution: "Bundler",
            types: [],
          },
        }),
        "builder.ts": lines(
          header,
          "export function build(shape: z.ZodRawShape) {",
          " return z.object({ op: z.string(), ...shape });",
          "}"
        ),
        "fields.ts": lines(
          header,
          "const text = () => z.string();",
          "export const fields = { wa: text(), wb: text().optional() };",
          "export const known = { wc: text() };"
        ),
        "caller.ts": lines(
          header,
          'import { build } from "./builder";',
          'import { fields, known } from "./fields";',
          "const alias = fields;",
          "export const Built = build(fields);",
          "export const Aliased = build(alias);",
          "export const Known = build(known);"
        ),
      },
      {
        requirements: [],
        listed: [
          { path: "caller.ts", symbol: "Built/call" },
          { path: "caller.ts", symbol: "Aliased/call" },
        ],
      },
      true
    );
    expect(found.failures).toEqual([]);
    expect(found.declarations.filter((one) => one.path === "fields.ts")).toEqual([]);
    const caller = found.declarations.filter((one) => one.path === "caller.ts");
    expect(
      caller.map(({ symbol, category, members, optionalMembers, occurrence, at, unresolved }) => ({
        symbol,
        category,
        members,
        optionalMembers,
        occurrence,
        at,
        unresolved,
      }))
    ).toEqual([
      {
        symbol: "Built/call",
        category: "ts-builder-call",
        members: ["op", "wa", "wb"],
        optionalMembers: ["wb"],
        occurrence: 1,
        at: "export const Built = build(fields);",
        unresolved: undefined,
      },
      {
        symbol: "Aliased/call",
        category: "ts-builder-call",
        members: ["op", "wa", "wb"],
        optionalMembers: ["wb"],
        occurrence: 1,
        at: "export const Aliased = build(alias);",
        unresolved: undefined,
      },
    ]);
    const [built, aliased] = caller.map((one) => JSON.parse(one.canonical));
    expect(built.members).toEqual(["op", "wa", "wb"]);
    expect(aliased.literals).toEqual(built.literals);
    expect(built.literals).toHaveLength(1);
  });

  test("retains both nested occurrences when only one still matches a requirement", () => {
    const found = scan(
      {
        "a.ts": lines(
          header,
          "export const Rows = {",
          " copy: z.union([",
          "  z.object({",
          "   wa: z.string(),",
          "  }),",
          "  z.object({",
          "   wb: z.string(),",
          "  }),",
          " ]),",
          "};"
        ),
      },
      { requirements: [["wa"]], listed: [{ path: "a.ts", symbol: "Rows/copy" }] },
      true
    );
    expect(found.failures).toEqual([]);
    expect(
      found.declarations.map(({ symbol, members, occurrence, at }) => ({
        symbol,
        members,
        occurrence,
        at,
      }))
    ).toEqual([
      { symbol: "Rows/copy", members: ["wa"], occurrence: 1, at: "z.object({#1" },
      { symbol: "Rows/copy", members: ["wb"], occurrence: 2, at: "z.object({#2" },
    ]);
  });

  test("collects listed named declarations without broadening the name rule", () => {
    const source = "export type Retired = { previous: string };\n";
    const found = scan(
      { "a.ts": source, "b.ts": source },
      { listed: [{ path: "a.ts", symbol: "Retired" }] }
    );
    expect(found.declarations).toEqual([
      expect.objectContaining({ path: "a.ts", symbol: "Retired", category: "ts-type" }),
    ]);
    expect(scan({ "a.ts": source }).declarations).toEqual([]);
  });
});

describe("runtime builders and schema literals", () => {
  const header = 'import { z } from "zod";\n';

  test("reports a parameter-derived builder and reads the caller's schema literal", () => {
    const found = scan(
      {
        "a.ts":
          header +
          [
            "function build(shape: z.ZodRawShape) { const selected = shape; return z.object(selected); }",
            "build({ wa: z.string(), wb: z.string().optional() });",
            "build({ wa: z.string() });",
          ].join("\n"),
      },
      { requirements: [["wa", "wb"]] },
      true
    );
    expect(found.declarations.filter((one) => one.builder)).toHaveLength(1);
    const literals = found.declarations.filter((one) => one.category === "ts-schema-literal");
    expect(literals).toHaveLength(1);
    expect(literals[0]?.members).toEqual(["wa", "wb"]);
    expect(literals[0]?.optionalMembers).toEqual(["wb"]);
    expect(literals[0]?.name).toBeUndefined();
  });

  test("reads SchemaApi callback literals and a runtime-selected spec builder", () => {
    const found = scan(
      {
        "a.ts":
          header +
          [
            "interface SchemaNode { optional(): SchemaNode; nullable(): SchemaNode; describe(s: string): SchemaNode }",
            "interface SchemaApi { string(): SchemaNode; number(): SchemaNode }",
            "interface ToolSpec { arguments(schema: SchemaApi): Readonly<Record<string, SchemaNode>> }",
            "const specs: ToolSpec[] = [{ arguments: (schema) => ({ wa: schema.string(), wb: schema.number().optional() }) }];",
            "declare const choose: number;",
            "const spec = specs[choose];",
            "export const Selected = z.object(spec.arguments(z));",
          ].join("\n"),
      },
      { requirements: [["wa", "wb"]] },
      true
    );
    expect(found.declarations.filter((one) => one.builder)).toHaveLength(1);
    expect(found.declarations.filter((one) => one.category === "ts-schema-literal")).toEqual([
      expect.objectContaining({ members: ["wa", "wb"], optionalMembers: ["wb"] }),
    ]);
  });

  test("proves runtime-selected generic factories without exempting fixed or opaque callees", () => {
    const found = scan(
      {
        "specs.ts": lines(
          "interface SchemaNode<E> { optional(): E; nullable(): E; describe(text: string): E }",
          "interface SchemaApi<E extends SchemaNode<E>> { string(): E; number(): E }",
          "type Shape<E extends SchemaNode<E>> = Readonly<Record<string, E>>;",
          "interface ToolSpec { name: string; arguments: <E extends SchemaNode<E>>(schema: SchemaApi<E>) => Shape<E> }",
          "declare function extra<E extends SchemaNode<E>>(schema: SchemaApi<E>): Shape<E>;",
          "export const specs = [",
          ' { name: "first", arguments: (schema) => ({ va: schema.string(), vb: schema.string(), vc: schema.number() }) },',
          ' { name: "second", arguments: (schema) => ({ wa: schema.string(), wb: schema.number(), wc: schema.string().optional(), ...extra(schema) }) },',
          "] as const satisfies readonly ToolSpec[];"
        ),
        "a.ts":
          header +
          lines(
            'import { specs } from "./specs";',
            'const selected = specs.find((candidate) => candidate.name === "second")!;',
            "declare const choose: number;",
            "export const Found = z.object(selected.arguments(z as never) as unknown as z.ZodRawShape);",
            "export const Chosen = z.object(specs[choose].arguments(z as never) as unknown as z.ZodRawShape);",
            "export const Fixed = z.object(specs[1].arguments(z as never) as unknown as z.ZodRawShape);",
            "export const At = z.object(specs.at(1)!.arguments(z as never) as unknown as z.ZodRawShape);",
            "const pinned = { factory: specs[1].arguments };",
            "const [, { arguments: factory }] = specs;",
            "export const Property = z.object(pinned.factory(z as never) as unknown as z.ZodRawShape);",
            "export const Destructured = z.object(factory(z as never) as unknown as z.ZodRawShape);",
            "declare function opaque(): (typeof specs)[number];",
            "export const Opaque = z.object(opaque().arguments(z as never) as unknown as z.ZodRawShape);",
            "const registry = { find(predicate: (candidate: (typeof specs)[number]) => boolean) { return opaque(); } };",
            'const custom = registry.find((candidate) => candidate.name === "second");',
            "export const Custom = z.object(custom.arguments(z as never) as unknown as z.ZodRawShape);"
          ),
      },
      {
        requirements: [
          ["va", "vb", "vc"],
          ["wa", "wb", "wc"],
        ],
      },
      true
    );
    expect(
      found.declarations
        .filter((one) => one.path === "a.ts")
        .map((one) => [
          one.symbol,
          {
            builder: one.builder !== undefined,
            unresolved: one.unresolved !== undefined,
            members: one.members,
          },
        ])
    ).toEqual([
      ["Found", { builder: true, unresolved: false, members: [] }],
      ["Chosen", { builder: true, unresolved: false, members: [] }],
      ...["Fixed", "At", "Property", "Destructured", "Opaque", "Custom"].map((symbol) => [
        symbol,
        { builder: false, unresolved: true, members: undefined },
      ]),
    ]);
    expect(
      found.declarations
        .filter((one) => one.category === "ts-schema-literal")
        .map((one) => ({
          path: one.path,
          members: one.members,
          optionalMembers: one.optionalMembers,
          builder: one.builder !== undefined,
          unresolved: one.unresolved !== undefined,
        }))
    ).toEqual([
      {
        path: "specs.ts",
        members: ["va", "vb", "vc"],
        optionalMembers: [],
        builder: false,
        unresolved: false,
      },
      {
        path: "specs.ts",
        members: ["wa", "wb", "wc"],
        optionalMembers: ["wc"],
        builder: false,
        unresolved: true,
      },
    ]);
  });

  test("reads a fixed array position as its element, while a run-time choice is a builder", () => {
    const found = scan(
      {
        "a.ts":
          header +
          [
            "declare function opaque(): z.ZodRawShape;",
            "const shapes = [opaque()];",
            "const first = 0;",
            "export const Indexed = z.object(shapes[0]);",
            "export const Bound = z.object(shapes[first]);",
            "export const At = z.object(shapes.at(0)!);",
            "const finite = [{ wa: z.string(), wb: z.string() }] as const;",
            "export const Finite = z.object(finite[0]);",
            "function pick(shape: z.ZodRawShape) { const list = [shape]; return z.object(list[0]); }",
            "declare const choose: number;",
            "export const Chosen = z.object(shapes[choose]);",
            "export const Found = z.object(shapes.find((shape) => Object.keys(shape).length > 0)!);",
          ].join("\n"),
      },
      { requirements: [["wa", "wb"]] },
      true
    );
    const by = (symbol: string) => found.declarations.find((one) => one.symbol === symbol);
    for (const symbol of ["Indexed", "Bound", "At"]) {
      expect(by(symbol)?.builder).toBeUndefined();
      expect(by(symbol)?.unresolved).toEqual(expect.any(String));
    }
    expect(by("Finite")?.members).toEqual(["wa", "wb"]);
    expect(by("Finite")?.builder).toBeUndefined();
    expect(by("Finite")?.unresolved).toBeUndefined();
    expect(by("pick/object")?.builder).toBe("shape depends on parameter shape");
    for (const symbol of ["Chosen", "Found"]) {
      expect(by(symbol)?.builder).toBe("shape comes from a run-time selected spec");
      expect(by(symbol)?.unresolved).toBeUndefined();
    }
  });

  test("reads the origin of the selected value, never of an unselected sibling", () => {
    const both = (name: string, body: (first: string, second: string) => string) => [
      `export function ${name}Opaque(shape: z.ZodRawShape) { ${body("opaque()", "shape")} }`,
      `export function ${name}Parameter(shape: z.ZodRawShape) { ${body("shape", "opaque()")} }`,
    ];
    const found = scan(
      {
        "a.ts":
          header +
          [
            "declare function opaque(): z.ZodRawShape;",
            ...both(
              "tuple",
              (a, b) => `const options = [${a}, ${b}] as const; return z.object(options[0]);`
            ),
            ...both(
              "alias",
              (a, b) =>
                `const options = [${b}, ${a}]; const alias = options; const second = 1; return z.object(alias[second]);`
            ),
            ...both(
              "atEnd",
              (a, b) => `const options = [${b}, ${a}]; return z.object(options.at(-1)!);`
            ),
            ...both(
              "destructured",
              (a, b) => `const [, chosen] = [${b}, ${a}] as const; return z.object(chosen);`
            ),
            ...both(
              "nested",
              (a, b) =>
                `const { inner: [chosen] } = { inner: [${a}, ${b}] }; return z.object(chosen);`
            ),
            ...both(
              "property",
              (a, b) => `const box = { chosen: ${a}, other: ${b} }; return z.object(box.chosen);`
            ),
            ...both(
              "key",
              (a, b) => `const box = { other: ${b}, chosen: ${a} }; return z.object(box["chosen"]);`
            ),
            "export function shorthand(shape: z.ZodRawShape) { const box = { other: opaque(), shape }; return z.object(box.shape); }",
            "export function argument({ shape }: { shape: z.ZodRawShape }) { return z.object(shape); }",
            "export function dynamic(shape: z.ZodRawShape, index: number) { const options = [opaque(), shape]; return z.object(options[index]); }",
          ].join("\n"),
      },
      ANY,
      true
    );
    const kinds = Object.fromEntries(
      found.declarations.map((one) => [
        one.symbol.replace(/\/object$/, ""),
        one.builder ?? (one.unresolved === undefined ? "resolved" : "unresolved"),
      ])
    );
    const parameter = "shape depends on parameter shape";
    expect(kinds).toEqual({
      tupleOpaque: "unresolved",
      tupleParameter: parameter,
      aliasOpaque: "unresolved",
      aliasParameter: parameter,
      atEndOpaque: "unresolved",
      atEndParameter: parameter,
      destructuredOpaque: "unresolved",
      destructuredParameter: parameter,
      nestedOpaque: "unresolved",
      nestedParameter: parameter,
      propertyOpaque: "unresolved",
      propertyParameter: parameter,
      keyOpaque: "unresolved",
      keyParameter: parameter,
      shorthand: parameter,
      argument: "shape depends on a destructured parameter",
      dynamic: "shape comes from a run-time selected spec",
    });
  });

  test("combines a caller literal with the members the builder itself declares", () => {
    const found = scan(
      {
        "a.ts":
          header +
          [
            "const operation = (op: string, shape: z.ZodRawShape) => z.strictObject({ op: z.literal(op), ...shape });",
            'operation("send", { wa: z.string(), wb: z.string().optional() });',
          ].join("\n"),
      },
      { requirements: [["op", "wa", "wb"]] },
      true
    );
    const calls = found.declarations.filter((one) => one.category === "ts-builder-call");
    expect(calls).toHaveLength(1);
    expect(calls[0]?.members).toEqual(["op", "wa", "wb"]);
    expect(calls[0]?.optionalMembers).toEqual(["wb"]);
    expect(found.declarations.filter((one) => one.category === "ts-schema-literal")).toHaveLength(
      0
    );
    expect(found.declarations.filter((one) => one.builder)).toEqual([
      expect.objectContaining({ members: ["op"], unresolved: undefined }),
    ]);
  });

  test("keeps generic loose-object builder calls and their chained members separate", () => {
    const found = scan(
      {
        "a.ts":
          header +
          lines(
            "const own = { op: z.string() };",
            "const shape = { wrong: z.string() };",
            "function build<Shape extends Record<string, z.ZodType>>(shape: Shape) {",
            " return z.looseObject({ ...shape, ...own });",
            "}",
            "const first = build({ wa: z.string(), wb: z.string().optional() });",
            "const second = build({ ga: z.string(), gb: z.string().optional() });",
            "export const Rows = {",
            " first: first.extend({ wc: z.string() }),",
            " second: second.extend({ gc: z.string() }),",
            "};"
          ),
      },
      {
        requirements: [
          ["op", "wa", "wb"],
          ["op", "ga", "gb"],
        ],
      },
      true
    );
    expect(found.failures).toEqual([]);
    expect(found.declarations.filter((one) => one.builder)).toEqual([
      expect.objectContaining({ symbol: "build/object", members: ["op"], unresolved: undefined }),
    ]);
    expect(found.declarations.filter((one) => one.category === "ts-builder-call")).toEqual([
      expect.objectContaining({
        symbol: "first/call",
        members: ["op", "wa", "wb"],
        optionalMembers: ["wb"],
      }),
      expect.objectContaining({
        symbol: "second/call",
        members: ["op", "ga", "gb"],
        optionalMembers: ["gb"],
      }),
    ]);
    expect(found.declarations.filter((one) => one.category === "ts-zod-object")).toEqual([
      expect.objectContaining({ symbol: "build/object" }),
      expect.objectContaining({ symbol: "Rows/first", members: ["wa", "wb", "op", "wc"] }),
      expect.objectContaining({ symbol: "Rows/second", members: ["ga", "gb", "op", "gc"] }),
    ]);
    expect(found.declarations.filter((one) => one.unresolved)).toEqual([]);
  });

  test("reads finite loose-builder arguments without accepting opaque or unknown spreads", () => {
    const found = scan(
      {
        "a.ts":
          header +
          lines(
            "declare function finite(): { wa: z.ZodString; wb: z.ZodString };",
            "declare function opaque(): z.ZodRawShape;",
            "declare const unknownShape: z.ZodRawShape;",
            "const own = { op: z.string() };",
            "function build<Shape extends Record<string, z.ZodType>>(shape: Shape) {",
            " return z.looseObject({ ...shape, ...own });",
            "}",
            "export const Finite = z.looseObject(finite());",
            "export const FiniteBuilt = build(finite()).extend({ extra: z.string() });",
            "export const Opaque = z.looseObject(opaque());",
            "export const Unknown = build(unknownShape).extend({ extra: z.string() });",
            "export const Mixed = build({ wa: z.string(), ...opaque() }).extend({ extra: z.string() });",
            "function pair(ignored: unknown, shape: z.ZodRawShape) { return z.looseObject({ ...shape, ...own }); }",
            "declare const arguments_: unknown[];",
            "export const Spread = pair(...arguments_, { wa: z.string(), wb: z.string() }).extend({ extra: z.string() });",
            "function opaqueOwn<Shape extends Record<string, z.ZodType>>(shape: Shape) { return z.looseObject({ ...shape, ...opaque() }); }",
            "export const OpaqueOwn = opaqueOwn({ wa: z.string(), wb: z.string() }).extend({ extra: z.string() });"
          ),
      },
      { requirements: [["wa", "wb"]] },
      true
    );
    expect(found.failures).toEqual([]);
    for (const [symbol, members] of [
      ["Finite", ["wa", "wb"]],
      ["FiniteBuilt", ["wa", "wb", "op", "extra"]],
    ] as const) {
      const declaration = found.declarations.find((one) => one.symbol === symbol);
      expect(declaration?.members).toEqual([...members]);
      expect(declaration?.builder).toBeUndefined();
      expect(declaration?.unresolved).toBeUndefined();
    }
    for (const symbol of ["Opaque", "Unknown", "Mixed", "Spread", "OpaqueOwn"]) {
      const declaration = found.declarations.find((one) => one.symbol === symbol);
      expect(declaration?.unresolved).toEqual(expect.any(String));
      expect(declaration?.builder).toBeUndefined();
    }
  });

  // Mutation and reassignment cross the binding boundary, unlike read-only const aliases.
  // The caller remains unresolved, never finite with the caller's members alone.
  for (const [change, before, returned] of [
    ["mutates its parameter", "shape.wc = z.string();", "shape"],
    ["reassigns its parameter", "shape = { ...shape, wc: z.string() };", "shape"],
    ["mutates an alias of its parameter", "const alias = shape; alias.wc = z.string();", "alias"],
  ] as const) {
    test(`leaves the caller of a builder that ${change} unresolved`, () => {
      const found = scan(
        {
          "a.ts":
            header +
            lines(
              "type Shape = Record<string, z.ZodType>;",
              `function changed(shape: Shape) { ${before} return z.looseObject(${returned}); }`,
              "function direct(shape: Shape) { return z.looseObject(shape); }",
              "export const Changed = changed({ wa: z.string() }).extend({ extra: z.string() });",
              "export const Direct = direct({ wa: z.string() }).extend({ extra: z.string() });"
            ),
        },
        { requirements: [["wa", "extra"]] },
        true
      );
      expect(found.failures).toEqual([]);
      const by = (symbol: string) => found.declarations.find((one) => one.symbol === symbol);
      expect(by("Direct")?.members).toEqual(["wa", "extra"]);
      expect(by("Changed")?.members).toBeUndefined();
      expect(by("Changed")?.unresolved).toEqual(expect.any(String));
    });
  }

  for (const [change, before, returned] of [
    ["mutates its parameter", "shape.wc = z.string();", "shape"],
    ["reassigns its parameter", "shape = { ...shape, wc: z.string() };", "shape"],
    ["mutates an alias", "const alias = shape; alias.wc = z.string();", "alias"],
    ["mutates in a const initializer", "const ignored = (shape.wc = z.string());", "shape"],
    ["calls an opaque const initializer", "const ignored = alter(shape);", "shape"],
  ] as const) {
    test(`keeps own-member builder callers unresolved when it ${change}`, () => {
      const found = scan(
        {
          "a.ts":
            header +
            lines(
              "type Shape = Record<string, z.ZodType>;",
              "declare function alter(shape: Shape): void;",
              `function changed(shape: Shape) { ${before} return z.looseObject({ op: z.string(), ...${returned} }); }`,
              "const fields = { alias: z.string().optional() };",
              "export const Plain = changed({ wa: z.string() });",
              "changed({ bare: z.string() });",
              "export const Aliased = changed(fields);",
              "export const Chained = changed({ wa: z.string() }).extend({ extra: z.string() });"
            ),
        },
        ANY,
        true
      );
      expect(found.failures).toEqual([]);
      const calls = found.declarations.filter((one) => one.category === "ts-builder-call");
      expect(calls.map((one) => one.symbol)).toEqual([
        "Plain/call",
        "/call",
        "Aliased/call",
        "Chained/call",
      ]);
      for (const call of calls) {
        expect(call.builder).toBeUndefined();
        expect(call.members).toBeUndefined();
        expect(call.optionalMembers).toBeUndefined();
        expect(call.unresolved).toEqual(expect.any(String));
      }
      const chained = found.declarations.find((one) => one.symbol === "Chained");
      expect(chained).toBeDefined();
      expect(chained?.members).toBeUndefined();
      expect(chained?.unresolved).toEqual(expect.any(String));
      const literals = found.declarations.filter((one) => one.category === "ts-schema-literal");
      expect(literals).toEqual(
        expect.arrayContaining([
          expect.objectContaining({ symbol: "Plain/literal", members: ["wa"] }),
          expect.objectContaining({ symbol: "/literal", members: ["bare"] }),
          expect.objectContaining({
            symbol: "fields/literal",
            members: ["alias"],
            optionalMembers: ["alias"],
          }),
          expect.objectContaining({ symbol: "Chained/literal", members: ["wa"] }),
        ])
      );
    });
  }

  // Shape-return helpers use the same binding boundary as object builders. Mutation of a
  // parameter or its alias cannot prove provenance through the returned value.
  for (const [change, body, builder] of [
    [
      "returns its parameter",
      "return shape;",
      "shape returned by selected: shape depends on parameter shape",
    ],
    [
      "reassigns its parameter",
      "shape = { wa: z.string(), wb: z.string(), wc: z.string() }; return shape;",
      undefined,
    ],
    ["mutates its parameter", "shape.wc = z.string(); return shape;", undefined],
    [
      "mutates an alias of its parameter",
      "const alias = shape; alias.wc = z.string(); return alias;",
      undefined,
    ],
  ] as const) {
    test(`reads the shape returned by a function that ${change}`, () => {
      const found = scan(
        {
          "a.ts":
            header +
            lines(
              "type Shape = Record<string, z.ZodType>;",
              `function selected(shape: Shape) { ${body} }`,
              "export function Bad(shape: Shape) { return z.looseObject(selected(shape)); }"
            ),
        },
        { names: ["Bad"], requirements: [["wa", "wb", "wc"]] },
        true
      );
      expect(found.failures).toEqual([]);
      const bad = found.declarations.find((one) => one.symbol === "Bad/object");
      expect(bad?.builder).toBe(builder);
      expect(bad?.unresolved).toEqual(builder === undefined ? expect.any(String) : undefined);
    });
  }

  test("shares read-only const aliases across builders and shape-return helpers", () => {
    const found = scan(
      {
        "a.ts":
          header +
          lines(
            "type Shape = Record<string, z.ZodType>;",
            "function selected(shape: Shape) { const fields = { ...shape }; const alias = fields; return alias; }",
            "function build(shape: Shape) { const own = { op: z.string(), ...shape }; const alias = own; return z.looseObject(alias); }",
            "export function Derived(shape: Shape) { return z.looseObject(selected(shape)); }",
            "export const First = build({ wa: z.string().optional() });",
            "export const Second = build({ wb: z.string() }).extend({ extra: z.string() });"
          ),
      },
      ANY,
      true
    );
    expect(found.failures).toEqual([]);
    const derived = found.declarations.find((one) => one.symbol === "Derived/object");
    expect(derived).toBeDefined();
    expect(derived?.builder).toEqual(expect.any(String));
    expect(derived?.unresolved).toBeUndefined();
    expect(found.declarations.filter((one) => one.category === "ts-builder-call")).toEqual([
      expect.objectContaining({
        symbol: "First/call",
        members: ["op", "wa"],
        optionalMembers: ["wa"],
        unresolved: undefined,
      }),
      expect.objectContaining({
        symbol: "Second/call",
        members: ["op", "wb"],
        optionalMembers: [],
        unresolved: undefined,
      }),
    ]);
    expect(found.declarations.find((one) => one.symbol === "Second")?.members).toEqual([
      "op",
      "wb",
      "extra",
    ]);
    expect(found.declarations.filter((one) => one.unresolved)).toEqual([]);
  });

  for (const [operand, expression] of [
    ["a conditional's true branch", "ok ? shape : {}"],
    ["a conditional's false branch", "ok ? {} : shape"],
    ["a selected property", "ok ? ({ shape }).shape : {}"],
    ["a proven returned value", "ok ? pass(shape) : {}"],
    ["a nullish value", "shape ?? {}"],
    ["a nullish fallback", "null ?? shape"],
    ["an OR value", "shape || {}"],
    ["an OR fallback", "false || shape"],
    ["an AND value", "ok && shape"],
  ] as const) {
    test(`retains parameter provenance through ${operand}`, () => {
      const found = scan(
        {
          "a.ts":
            header +
            lines(
              "type Shape = Record<string, z.ZodType>;",
              "declare const ok: boolean;",
              "const pass = (value: Shape) => value;",
              `function selected(shape: Shape) { return ${expression}; }`,
              "export function Returned(shape: Shape) { return z.looseObject(selected(shape)); }",
              `export function Direct(shape: Shape) { return z.looseObject(${expression}); }`
            ),
        },
        ANY,
        true
      );
      expect(found.failures).toEqual([]);
      for (const symbol of ["Returned/object", "Direct/object"]) {
        const declaration = found.declarations.find((one) => one.symbol === symbol);
        expect(declaration).toBeDefined();
        expect(declaration?.builder).toEqual(expect.any(String));
        expect(declaration?.unresolved).toBeUndefined();
      }
    });
  }

  test("does not borrow a conditional's condition or an opaque call's arguments", () => {
    const found = scan(
      {
        "a.ts":
          header +
          lines(
            "type Shape = Record<string, z.ZodType>;",
            "declare const ok: boolean;",
            "declare const unknownShape: Shape;",
            "declare function opaque(input?: unknown): Shape;",
            "function selected(shape: Shape) { return shape ? unknownShape : {}; }",
            "function ignored(shape: Shape) { return ok ? opaque(shape) : {}; }",
            "export function Returned(shape: Shape) { return z.looseObject(selected(shape)); }",
            "export function Ignored(shape: Shape) { return z.looseObject(ignored(shape)); }",
            "export function Direct(shape: Shape) { return z.looseObject(shape ? unknownShape : {}); }",
            "export function Argument(shape: Shape) { return z.looseObject(ok ? opaque(shape) : {}); }"
          ),
      },
      ANY,
      true
    );
    expect(found.failures).toEqual([]);
    for (const symbol of [
      "Returned/object",
      "Ignored/object",
      "Direct/object",
      "Argument/object",
    ]) {
      const declaration = found.declarations.find((one) => one.symbol === symbol);
      expect(declaration).toBeDefined();
      expect(declaration?.builder).toBeUndefined();
      expect(declaration?.members).toBeUndefined();
      expect(declaration?.unresolved).toEqual(expect.any(String));
    }
  });

  test("refuses effects hidden inside conditional and logical operands", () => {
    const expressions = [
      "(shape = opaque()) || shape",
      "(shape.wc = z.string(), shape) ?? {}",
      "ok ? (() => { shape.wc = z.string(); return shape; })() : shape",
      "(alter(shape), ok) ? shape : {}",
    ];
    const found = scan(
      {
        "a.ts":
          header +
          lines(
            "type Shape = Record<string, z.ZodType>;",
            "declare const ok: boolean;",
            "declare function opaque(): Shape;",
            "declare function alter(shape: Shape): void;",
            ...expressions.map(
              (expression, index) =>
                `export function effect${index}(shape: Shape) { return z.looseObject(${expression}); }`
            )
          ),
      },
      ANY,
      true
    );
    expect(found.failures).toEqual([]);
    for (const [index] of expressions.entries()) {
      const declaration = found.declarations.find((one) => one.symbol === `effect${index}/object`);
      expect(declaration).toBeDefined();
      expect(declaration?.builder).toBeUndefined();
      expect(declaration?.members).toBeUndefined();
      expect(declaration?.unresolved).toEqual(expect.any(String));
    }
  });

  test("keeps conditional and opaque-extra own-member callers unresolved", () => {
    const found = scan(
      {
        "a.ts":
          header +
          lines(
            "type Shape = Record<string, z.ZodType>;",
            "declare const ok: boolean;",
            "declare function opaque(): Shape;",
            "function conditional(shape: Shape) { return z.looseObject({ op: z.string(), ...(ok ? shape : {}) }); }",
            "function extra(shape: Shape) { return z.looseObject({ op: z.string(), ...shape, ...opaque() }); }",
            "export const Conditional = conditional({ wa: z.string() });",
            "export const Extra = extra({ wb: z.string() });"
          ),
      },
      ANY,
      true
    );
    expect(found.failures).toEqual([]);
    const calls = found.declarations.filter((one) => one.category === "ts-builder-call");
    expect(calls.map((one) => one.symbol)).toEqual(["Conditional/call", "Extra/call"]);
    for (const call of calls) {
      expect(call.builder).toBeUndefined();
      expect(call.members).toBeUndefined();
      expect(call.unresolved).toEqual(expect.any(String));
    }
    expect(found.declarations.filter((one) => one.category === "ts-schema-literal")).toEqual(
      expect.arrayContaining([
        expect.objectContaining({ symbol: "Conditional/literal", members: ["wa"] }),
        expect.objectContaining({ symbol: "Extra/literal", members: ["wb"] }),
      ])
    );
  });

  for (const [effect, expression] of [
    [
      "sequence reassignment",
      "(shape = { wa: z.string(), wb: z.string(), wc: z.string() }, shape)",
    ],
    ["Object.assign", "Object.assign(shape, { wc: z.string() })"],
    [
      "captured reassignment",
      "(() => { shape = { wa: z.string(), wb: z.string(), wc: z.string() }; return shape; })()",
    ],
    ["captured mutation", "(() => { shape.wc = z.string(); return shape; })()"],
  ] as const) {
    test(`refuses shape provenance through ${effect} in returned and direct shapes`, () => {
      const found = scan(
        {
          "a.ts":
            header +
            lines(
              "type Shape = Record<string, z.ZodType>;",
              `function selected(shape: Shape) { return ${expression}; }`,
              "export function Bad(shape: Shape) { return z.looseObject(selected(shape)); }",
              `export function inline(shape: Shape) { return z.looseObject(${expression}); }`,
              "export const Changed = inline({ wa: z.string(), wb: z.string() }).extend({ extra: z.string() });"
            ),
        },
        { names: ["Bad", "Changed"], requirements: [["wa", "wb", "wc"]] },
        true
      );
      expect(found.failures).toEqual([]);
      for (const symbol of ["Bad/object", "inline/object", "Changed"]) {
        const declaration = found.declarations.find((one) => one.symbol === symbol);
        expect(declaration).toBeDefined();
        expect(declaration?.builder).toBeUndefined();
        expect(declaration?.members).toBeUndefined();
        expect(declaration?.unresolved).toEqual(expect.any(String));
      }
    });
  }

  test("preserves captured inputs through a sole return without sharing caller members", () => {
    const found = scan(
      {
        "a.ts":
          header +
          lines(
            "type Shape = Record<string, z.ZodType>;",
            "function direct(shape: Shape) { return z.looseObject((() => shape)()); }",
            "export const First = direct({ wa: z.string() }).extend({ extra: z.string() });",
            "export const Second = direct({ wb: z.string() }).extend({ extra: z.string() });"
          ),
      },
      ANY,
      true
    );
    expect(found.failures).toEqual([]);
    expect(found.declarations.filter((one) => one.builder)).toEqual([
      expect.objectContaining({
        symbol: "direct/object",
        builder: "shape returned by called function: shape depends on parameter shape",
        unresolved: undefined,
      }),
    ]);
    for (const [symbol, own] of [
      ["First", "wa"],
      ["Second", "wb"],
    ] as const) {
      const declaration = found.declarations.find((one) => one.symbol === symbol);
      expect(declaration?.members).toEqual([own, "extra"]);
      expect(declaration?.builder).toBeUndefined();
      expect(declaration?.unresolved).toBeUndefined();
    }
  });

  // Each level reads the level below through a binding no parameter reaches, in two calls, so a
  // scan that evaluated that binding again inside every call would make about 2^20 calls.
  test("reuses parameter-independent bindings across a diamond of finite builder calls", () => {
    const levels = Array.from({ length: 20 }, (_, index) => index + 1);
    const found = scan(
      {
        "a.ts":
          header +
          lines(
            "const s0 = { a: z.string() };",
            ...levels.flatMap((level) => [
              `function b${level}<Shape extends Record<string, z.ZodType>>(shape: Shape) { return z.looseObject({ ...s${level - 1}, ...shape }); }`,
              `const s${level} = { ...b${level}({ x${level}: z.string() }).shape, ...b${level}({ y${level}: z.string() }).shape };`,
            ]),
            "export const Top = b20({ top: z.string() }).extend({ extra: z.string() });",
            "export const Other = b20({ other: z.string() }).extend({ extra: z.string() });"
          ),
      },
      { requirements: [["a", "extra"]] },
      true
    );
    expect(found.failures).toEqual([]);
    const below = ["a", ...levels.slice(0, -1).flatMap((level) => [`x${level}`, `y${level}`])];
    for (const [symbol, own] of [
      ["Top", "top"],
      ["Other", "other"],
    ] as const) {
      const declaration = found.declarations.find((one) => one.symbol === symbol);
      expect(declaration?.members).toEqual([...below, own, "extra"]);
    }
  });

  test("reads finite numeric computed keys instead of exempting their object", () => {
    const found = scan(
      {
        "a.ts":
          'import { z } from "zod";\nconst key = 1;\nexport const Finite = z.object({ [key]: z.string(), [2]: z.number(), 3: z.boolean() });',
      },
      { requirements: [["1", "2", "3"]] },
      true
    );
    const finite = found.declarations.find((one) => one.symbol === "Finite");
    expect(finite?.members).toEqual(["1", "2", "3"]);
    expect(finite?.builder).toBeUndefined();
    expect(finite?.unresolved).toBeUndefined();
  });

  test("reports a genuinely computed key as a builder, not a finite explicit-key shape", () => {
    const found = scan(
      {
        "a.ts":
          header +
          "function keyed(key: string) { return z.object({ fixed: z.string(), [key]: z.string() }); }\n",
      },
      ANY,
      true
    );
    expect(found.declarations).toEqual([
      expect.objectContaining({
        builder: expect.stringContaining("computed"),
        members: ["fixed"],
        unresolved: undefined,
      }),
    ]);
  });

  test("resolves finite typed shapes before builder classification and retains non-builder failures", () => {
    const found = scan(
      {
        "a.ts":
          header +
          [
            "declare function finite(): { wa: z.ZodString; wb: z.ZodString };",
            "declare function opaque(): z.ZodRawShape;",
            "export const Finite = z.object(finite());",
            "export const Opaque = z.object(opaque());",
          ].join("\n"),
      },
      { requirements: [["wa", "wb"]] },
      true
    );
    const finite = found.declarations.find((one) => one.symbol === "Finite");
    expect(finite?.members).toEqual(["wa", "wb"]);
    expect(finite?.builder).toBeUndefined();
    expect(finite?.unresolved).toBeUndefined();
    const opaque = found.declarations.find((one) => one.symbol === "Opaque");
    expect(opaque?.builder).toBeUndefined();
    expect(opaque?.unresolved).toEqual(expect.any(String));
  });

  test("proves returned dynamic maps through direct calls, local aliases and returned aliases", () => {
    const found = scan(
      {
        "catalog.ts":
          header +
          lines(
            "export const Answer = z.string();",
            "export const Message = z.number();",
            "export const notSchema = 1;"
          ),
        "a.ts":
          header +
          lines(
            'import * as catalog from "./catalog";',
            "function selectSchemas(side: string): Record<string, z.ZodType> {",
            " const record: Record<string, z.ZodType> = {};",
            " const returned = record;",
            " for (const [key, value] of Object.entries(catalog)) {",
            "  if (value instanceof z.ZodType && key === side) record[key] = value;",
            " }",
            " return returned;",
            "}",
            'const direct = { ...selectSchemas("Answer"), ...selectSchemas("Message") };',
            "const collect = selectSchemas;",
            'const selected = collect("Answer");',
            "const alias = selected;",
            'const aliased = { ...alias, ...selectSchemas("Message") };',
            "function operation(shape: z.ZodRawShape) { return z.strictObject({ op: z.string(), ...shape }); }",
            "const combined = operation({",
            " wa: z.string(), wb: z.number().optional(), wc: z.boolean(),",
            ' ...selectSchemas("Answer")',
            "});"
          ),
      },
      { requirements: [["wa", "wb", "wc"]] },
      true
    );
    expect(found.failures).toEqual([]);
    expect(
      found.declarations
        .filter((one) => one.category === "ts-schema-literal")
        .map((one) => ({
          symbol: one.symbol,
          builder: one.builder !== undefined,
          members: one.members,
          optionalMembers: one.optionalMembers,
          unresolved: one.unresolved,
        }))
    ).toEqual([
      expect.objectContaining({
        symbol: "direct/literal",
        builder: true,
        members: [],
        unresolved: undefined,
      }),
      expect.objectContaining({
        symbol: "aliased/literal",
        builder: true,
        members: [],
        unresolved: undefined,
      }),
      expect.objectContaining({
        symbol: "combined/literal",
        builder: true,
        members: ["wa", "wb", "wc"],
        optionalMembers: ["wb"],
        unresolved: undefined,
      }),
    ]);
    expect(found.declarations.filter((one) => one.category === "ts-builder-call")).toEqual([
      expect.objectContaining({
        symbol: "combined/call",
        members: ["op", "wa", "wb", "wc"],
        optionalMembers: ["wb"],
        unresolved: undefined,
      }),
    ]);
    expect(found.declarations.filter((one) => one.unresolved)).toEqual([]);
  });

  test("requires writes to the returned map and proof for every unresolved spread", () => {
    const found = scan(
      {
        "a.ts":
          header +
          lines(
            "declare const catalog: Record<string, z.ZodType>;",
            "declare function opaque(): Record<string, z.ZodType>;",
            "function populated(): Record<string, z.ZodType> {",
            " const record: Record<string, z.ZodType> = {};",
            " for (const [key, value] of Object.entries(catalog)) record[key] = value;",
            " return record;",
            "}",
            "function elsewhere(): Record<string, z.ZodType> {",
            " const record: Record<string, z.ZodType> = {};",
            " const other: Record<string, z.ZodType> = {};",
            " for (const [key, value] of Object.entries(catalog)) other[key] = value;",
            " return record;",
            "}",
            "function closed(): Record<string, z.ZodType> {",
            " const record: Record<string, z.ZodType> = {};",
            " const fill = () => { for (const [key, value] of Object.entries(catalog)) record[key] = value; };",
            " return record;",
            "}",
            "function late(): Record<string, z.ZodType> {",
            " const record: Record<string, z.ZodType> = {};",
            " return record;",
            " for (const [key, value] of Object.entries(catalog)) record[key] = value;",
            "}",
            "function fixed(): Record<string, z.ZodType> {",
            " const fields = { wa: z.string(), wb: z.number(), wc: z.boolean() };",
            " return fields;",
            "}",
            "const Opaque = { ...opaque() };",
            "const Elsewhere = { ...elsewhere() };",
            "const Closed = { ...closed() };",
            "const Late = { ...late() };",
            "const Fixed = { ...fixed() };",
            "const Mixed = { ...populated(), ...opaque() };",
            "const Reversed = { ...opaque(), ...populated() };"
          ),
      },
      { requirements: [["wa", "wb", "wc"]] },
      true
    );
    expect(found.failures).toEqual([]);
    expect(found.declarations.filter((one) => one.builder)).toEqual([]);
    expect(
      found.declarations.filter((one) => one.unresolved !== undefined).map((one) => one.symbol)
    ).toEqual(
      ["Opaque", "Elsewhere", "Closed", "Late", "Fixed", "Mixed", "Reversed"].map(
        (name) => `${name}/literal`
      )
    );
    expect(found.declarations.filter((one) => one.unresolved === undefined)).toEqual([
      expect.objectContaining({
        symbol: "fields/literal",
        category: "ts-schema-literal",
        members: ["wa", "wb", "wc"],
      }),
    ]);
  });

  test("follows only the selected returned value and binds only parameters that value reads", () => {
    const found = scan(
      {
        "a.ts":
          header +
          lines(
            "declare const catalog: Record<string, z.ZodType>;",
            "declare function opaque(): Record<string, z.ZodType>;",
            "function populated(): Record<string, z.ZodType> {",
            " const record: Record<string, z.ZodType> = {};",
            " for (const [key, value] of Object.entries(catalog)) record[key] = value;",
            " return record;",
            "}",
            "function pair() { return [opaque(), populated()] as const; }",
            "const values = pair();",
            "const Unselected = { ...values[0] };",
            "const Selected = { ...values[1] };",
            "function box() { return { chosen: opaque(), other: populated() }; }",
            "const Member = { ...box().chosen };",
            "function ignored(shape: z.ZodRawShape) { return opaque(); }",
            "const identity = (shape: z.ZodRawShape) => shape;",
            "const destructured = ({ shape }: { shape: z.ZodRawShape }) => shape;",
            "function recurse(): z.ZodRawShape { return recurse(); }",
            "function use(shape: z.ZodRawShape) {",
            " const Ignored = { ...ignored(shape) };",
            " const Passed = { ...identity(opaque()) };",
            " const Destructured = { ...destructured({ shape: opaque() }) };",
            " const Recursive = { ...recurse() };",
            " const Derived = { ...identity(shape) };",
            "}"
          ),
      },
      { requirements: [["wa", "wb", "wc"]] },
      true
    );
    expect(found.failures).toEqual([]);
    expect(
      found.declarations.map((one) => [
        one.symbol,
        { builder: one.builder !== undefined, unresolved: one.unresolved !== undefined },
      ])
    ).toEqual([
      ["Unselected/literal", { builder: false, unresolved: true }],
      ["Selected/literal", { builder: true, unresolved: false }],
      ["Member/literal", { builder: false, unresolved: true }],
      ["Ignored/literal", { builder: false, unresolved: true }],
      ["Passed/literal", { builder: false, unresolved: true }],
      ["Destructured/literal", { builder: false, unresolved: true }],
      ["Recursive/literal", { builder: false, unresolved: true }],
      ["Derived/literal", { builder: true, unresolved: false }],
    ]);
  });

  test("reads both key-preserving tolerant projections as ordinary zod objects", () => {
    const found = scan(
      {
        "a.ts":
          header +
          [
            "type Tolerant<Shape extends z.ZodRawShape> = { [Key in keyof Shape]: z.ZodCatch<z.ZodType<z.output<Shape[Key]> | undefined, z.input<Shape[Key]>>> };",
            "function tolerant<Shape extends z.ZodRawShape>(shape: Shape): Tolerant<Shape> {",
            " return Object.fromEntries(Object.entries(shape).map(([key, schema]) => [key, z.catch(schema, undefined)])) as Tolerant<Shape>;",
            "}",
            "const Sender = z.object({ machine: z.string().optional() });",
            "const Envelope = z.object({ event_id: z.string(), sender: Sender });",
            "const TolerantEnvelope = z.object({ ...tolerant(Envelope.shape), sender: z.object(tolerant(Sender.shape)) });",
          ].join("\n"),
      },
      ANY,
      true
    );
    expect(found.declarations.filter((one) => one.builder)).toHaveLength(0);
    const envelope = found.declarations.find((one) => one.symbol === "TolerantEnvelope");
    const sender = found.declarations.find((one) => one.symbol === "TolerantEnvelope/sender");
    expect(envelope?.members).toEqual(["event_id", "sender"]);
    expect(sender?.members).toEqual(["machine"]);
    expect(envelope?.unresolved).toBeUndefined();
    expect(sender?.unresolved).toBeUndefined();
  });

  test("follows lexical aliases of a builder shape without losing its own members", () => {
    const found = scan(
      {
        "a.ts":
          header +
          [
            "function combine(shape: z.ZodRawShape) {",
            " const own = { event_id: z.string(), ...shape };",
            " const alias = own;",
            " return z.strictObject(alias);",
            "}",
            "combine({ wa: z.string() });",
          ].join("\n"),
      },
      { requirements: [["event_id", "wa"]] },
      true
    );
    expect(found.declarations.filter((one) => one.category === "ts-builder-call")).toEqual([
      expect.objectContaining({ members: ["event_id", "wa"] }),
    ]);
    expect(found.declarations.filter((one) => one.unresolved)).toHaveLength(0);
  });

  test("combines an aliased caller literal with the builder's members", () => {
    const found = scan(
      {
        "a.ts":
          header +
          [
            "function operation(shape: z.ZodRawShape) { return z.strictObject({ op: z.string(), ...shape }); }",
            "const fields = { wa: z.string() };",
            "const alias = fields;",
            "export const result = operation(alias);",
          ].join("\n"),
      },
      { requirements: [["op", "wa"]] },
      true
    );
    expect(found.declarations.filter((one) => one.category === "ts-builder-call")).toEqual([
      expect.objectContaining({ symbol: "result/call", members: ["op", "wa"] }),
    ]);
  });

  test("requires schema values rather than an arbitrary parse method, and accepts concrete SchemaNode classes", () => {
    const found = scan(
      {
        "a.ts":
          header +
          [
            "interface SchemaNode { optional(): SchemaNode; nullable(): SchemaNode; describe(s: string): SchemaNode }",
            "class Element implements SchemaNode { optional() { return this; } nullable() { return this; } describe(text: string) { return this; } }",
            "const parsers = { wa: JSON, wb: JSON };",
            "const fields = { wa: new Element(), wb: new Element().optional() };",
          ].join("\n"),
      },
      { requirements: [["wa", "wb"]] },
      true
    );
    const literals = found.declarations.filter((one) => one.category === "ts-schema-literal");
    expect(literals).toEqual([
      expect.objectContaining({
        symbol: "fields/literal",
        members: ["wa", "wb"],
        optionalMembers: ["wb"],
      }),
    ]);
  });

  test("reads syntax-proven namespace constructors without resolving their types", () => {
    const found = scan(
      {
        "tsconfig.json": JSON.stringify({
          compilerOptions: { noResolve: true, noLib: true, types: [] },
        }),
        "a.ts":
          header +
          [
            "const optional = z.string().optional();",
            "export const fields = { wa: optional, wb: z.number() };",
          ].join("\n"),
      },
      { requirements: [["wa", "wb"]] }
    );
    expect(found.declarations.filter((one) => one.category === "ts-schema-literal")).toEqual([
      expect.objectContaining({
        symbol: "fields/literal",
        members: ["wa", "wb"],
        optionalMembers: ["wa"],
      }),
    ]);
  });

  test("reads imported caller literals even when the caller declares no literal itself", () => {
    const found = scan(
      {
        "builder.ts":
          header +
          "export function build(shape: z.ZodRawShape) { return z.object({ op: z.string(), ...shape }); }",
        "fields.ts": `${header}export const fields = { wa: z.string(), wb: z.number().optional() };`,
        "caller.ts":
          'import { build } from "./builder";\nimport { fields } from "./fields";\nbuild(fields)',
      },
      { requirements: [["op", "wa", "wb"]] },
      true
    );
    expect(found.declarations.filter((one) => one.category === "ts-builder-call")).toEqual([
      expect.objectContaining({
        path: "caller.ts",
        symbol: "/call",
        members: ["op", "wa", "wb"],
        optionalMembers: ["wb"],
      }),
    ]);
  });

  test("reads each file's imports under its own configuration", () => {
    const node =
      "export interface Node { optional(): Node; nullable(): Node; describe(text: string): Node }";
    const options = { noLib: true, types: [] };
    const reference = '/// <reference path="../ambient.ts" />\n';
    const literals = lines(
      'import { schema } from "../shared";',
      "export const mapped = { wa: schema.string(), wb: schema.string() };",
      "export const scripted = { wa: ambient.string(), wb: ambient.string() };"
    );
    const found = scan(
      {
        // A script, so its constant is global, under a's module detection; a module under b's.
        "ambient.ts": lines(
          "interface Ambient { optional(): Ambient; nullable(): Ambient; describe(text: string): Ambient }",
          "declare const ambient: { string(): Ambient };"
        ),
        "a/tsconfig.json": JSON.stringify({
          compilerOptions: { ...options, paths: { "@fixture/api": ["../schema-api"] } },
        }),
        // a/x.ts's program also holds b/y.ts, which b's configuration reads in a program of its own.
        "a/x.ts": `${reference}import "../b/y";\n${literals}`,
        "b/tsconfig.json": JSON.stringify({
          compilerOptions: {
            ...options,
            moduleDetection: "force",
            paths: { "@fixture/api": ["../plain-api"] },
          },
        }),
        "b/y.ts": `${reference}${literals}`,
        "plain-api.ts": lines(node, "export interface SchemaApi { string(): string }"),
        "schema-api.ts": lines(node, "export interface SchemaApi { string(): Node }"),
        "shared.ts": lines(
          'import type { SchemaApi } from "@fixture/api";',
          "export declare const schema: SchemaApi;"
        ),
      },
      { requirements: [["wa", "wb"]] }
    );
    expect(found.failures).toEqual([]);
    expect(
      found.declarations.map(({ path, symbol, members }) => ({ path, symbol, members }))
    ).toEqual([
      { path: "a/x.ts", symbol: "mapped/literal", members: ["wa", "wb"] },
      { path: "a/x.ts", symbol: "scripted/literal", members: ["wa", "wb"] },
    ]);
  });

  test("batches modules under one configuration without sharing a sibling's path mappings", () => {
    const node =
      "export interface Node { optional(): Node; nullable(): Node; describe(text: string): Node }";
    const options = { noLib: true, types: [] };
    const source = lines(
      'import { schema } from "../shared";',
      "export const fields = { wa: schema.string(), wb: schema.string() };"
    );
    const found = scan(
      {
        "a/tsconfig.json": JSON.stringify({
          compilerOptions: { ...options, paths: { "@fixture/api": ["../schema-api"] } },
        }),
        "a/first.ts": source,
        "a/second.ts": source,
        "b/tsconfig.json": JSON.stringify({
          compilerOptions: { ...options, paths: { "@fixture/api": ["../plain-api"] } },
        }),
        "b/first.ts": source,
        "b/second.ts": source,
        "schema-api.ts": lines(node, "export interface SchemaApi { string(): Node }"),
        "plain-api.ts": "export interface SchemaApi { string(): string }",
        "shared.ts": lines(
          'import type { SchemaApi } from "@fixture/api";',
          "export declare const schema: SchemaApi;"
        ),
      },
      { requirements: [["wa", "wb"]] }
    );
    expect(found.failures).toEqual([]);
    expect(
      found.declarations.map(({ path, symbol, members }) => ({ path, symbol, members }))
    ).toEqual([
      { path: "a/first.ts", symbol: "fields/literal", members: ["wa", "wb"] },
      { path: "a/second.ts", symbol: "fields/literal", members: ["wa", "wb"] },
    ]);
  });

  test("does not leak transitive scripts or global and module augmentations between batch roots", () => {
    const found = scan(
      {
        "tsconfig.json": JSON.stringify({ compilerOptions: { noLib: true, types: [] } }),
        "schema.ts": lines(
          "export interface Node { optional(): Node; nullable(): Node; describe(text: string): Node }",
          "export declare const schema: { string(): Node };",
          "export interface Extra { value: string }",
          "export declare const extra: Extra;"
        ),
        "augment.ts": lines(
          'import type { Node } from "./schema";',
          "declare global { const injected: { string(): Node }; }",
          'declare module "./schema" { interface Extra { string(): Node } }'
        ),
        "relay.ts": 'import "./augment";\nexport {};',
        "script.ts": lines(
          "interface ScriptNode { optional(): ScriptNode; nullable(): ScriptNode; describe(text: string): ScriptNode }",
          "declare const scripted: { string(): ScriptNode };",
          "const own = { wa: scripted.string(), wb: scripted.string() };"
        ),
        "a-imports.ts": lines(
          'import "./relay";',
          'import { extra } from "./schema";',
          "export const global = { wa: injected.string(), wb: injected.string() };",
          "export const augmented = { wa: extra.string(), wb: extra.string() };"
        ),
        "b-references.ts": lines(
          '/// <reference path="./script.ts" />',
          "export const referenced = { wa: scripted.string(), wb: scripted.string() };"
        ),
        "c-clean.ts": lines(
          'import { schema, extra } from "./schema";',
          "export const ordinary = { wa: schema.string(), wb: schema.string() };",
          "export const leakedGlobal = { wa: injected.string(), wb: injected.string() };",
          "export const leakedModule = { wa: extra.string(), wb: extra.string() };",
          "export const leakedScript = { wa: scripted.string(), wb: scripted.string() };"
        ),
      },
      { requirements: [["wa", "wb"]] }
    );
    expect(found.failures).toEqual([]);
    expect(found.declarations.map(({ path, symbol }) => [path, symbol])).toEqual([
      ["a-imports.ts", "global/literal"],
      ["a-imports.ts", "augmented/literal"],
      ["b-references.ts", "referenced/literal"],
      ["c-clean.ts", "ordinary/literal"],
      ["script.ts", "own/literal"],
    ]);
  });

  test("combines a pre-filtered imported literal through imports, re-exports and path aliases", () => {
    const caller = (from: string) =>
      lines(
        `import { build } from "${from}";`,
        'import { fields } from "./fields";',
        "export const result = build(fields);"
      );
    const found = scan(
      {
        "tsconfig.json": JSON.stringify({
          compilerOptions: {
            target: "ES2022",
            module: "ESNext",
            moduleResolution: "Bundler",
            types: [],
            paths: { "@fixture/builder": ["./builder.ts"] },
          },
        }),
        "builder.ts":
          header +
          "export function build(shape: z.ZodRawShape) { return z.object({ op: z.string(), ...shape }); }",
        "fields.ts":
          header +
          lines(
            "const text = () => z.string();",
            "export const fields = { wa: text(), wb: text().optional() };"
          ),
        "relay.ts": 'export * from "./builder";',
        "a-direct.ts": caller("./builder"),
        "b-relayed.ts": caller("./relay"),
        "c-mapped.ts": caller("@fixture/builder"),
        "d-unrelated.ts":
          header +
          lines(
            "function build(shape: z.ZodRawShape) { return shape; }",
            "build({ wa: z.string(), wb: z.string() });"
          ),
      },
      { requirements: [["op", "wa", "wb"]] },
      true
    );
    expect(found.failures).toEqual([]);
    expect(
      found.declarations
        .filter((one) => one.category === "ts-builder-call")
        .map(({ path, members, optionalMembers, unresolved }) => ({
          path,
          members,
          optionalMembers,
          unresolved,
        }))
    ).toEqual(
      ["a-direct.ts", "b-relayed.ts", "c-mapped.ts"].map((path) => ({
        path,
        members: ["op", "wa", "wb"],
        optionalMembers: ["wb"],
        unresolved: undefined,
      }))
    );
    expect(found.declarations.filter((one) => one.category === "ts-schema-literal")).toEqual([]);
  });

  test("checks spreads and computed keys even when their ordinary keys fail the requirements", () => {
    const found = scan(
      {
        "a.ts":
          header +
          lines(
            "declare function opaque(): Record<string, z.ZodType>;",
            "const unknown = { own: z.string(), ...opaque() };",
            "function dynamic(shape: z.ZodRawShape, key: string) {",
            " const spread = { own: z.string(), ...shape };",
            " const computed = { own: z.string(), [key]: z.string() };",
            "}"
          ),
      },
      { requirements: [["missing", "members"]] },
      true
    );
    expect(found.failures).toEqual([]);
    expect(
      found.declarations.map(({ symbol, members, builder, unresolved }) => ({
        symbol,
        members,
        builder: builder !== undefined,
        unresolved: unresolved !== undefined,
      }))
    ).toEqual([
      { symbol: "unknown/literal", members: ["own"], builder: false, unresolved: true },
      { symbol: "spread/literal", members: ["own"], builder: true, unresolved: false },
      { symbol: "computed/literal", members: ["own"], builder: true, unresolved: false },
    ]);
  });

  test("keeps silent schema literals in the occurrence numbering of reported siblings", () => {
    const text = "export const fields = [{ wa: text() }, { wa: text(), wb: text().optional() }];";
    const found = scan(
      { "a.ts": header + lines("const text = () => z.string();", text) },
      { requirements: [["wa", "wb"]] },
      true
    );
    expect(found.declarations).toEqual([
      expect.objectContaining({
        symbol: "fields/literal",
        members: ["wa", "wb"],
        optionalMembers: ["wb"],
        occurrence: 2,
        at: `${text}#2`,
      }),
    ]);
  });

  test("keeps callers of a script template reachable through a reference directive", () => {
    const found = scan(
      {
        "builder.ts": lines(
          'declare const z: typeof import("zod");',
          'function build(shape: import("zod").ZodRawShape) {',
          " return z.object({ op: z.string(), ...shape });",
          "}"
        ),
        "caller.ts": lines(
          '/// <reference path="./builder.ts" />',
          header.trim(),
          "build({ wa: z.string() });"
        ),
      },
      { requirements: [["op", "wa"]] },
      true
    );
    expect(found.failures).toEqual([]);
    expect(found.declarations.filter((one) => one.category === "ts-builder-call")).toEqual([
      expect.objectContaining({ path: "caller.ts", members: ["op", "wa"] }),
    ]);
  });

  // A target reads a zod object, a builder and literals from files the scan does not report,
  // and imports one whose own literals and names match the request but are no target's.
  test("reports for its targets what a scan without targets reports for them", () => {
    const files = {
      "tsconfig.json": JSON.stringify({
        compilerOptions: {
          target: "ES2022",
          module: "ESNext",
          moduleResolution: "Bundler",
          types: [],
        },
      }),
      "base.ts":
        header +
        lines(
          "export const Base = z.object({ id: z.string(), name: z.string() });",
          "declare const loose: z.ZodRawShape;",
          "export const Dynamic = z.object(loose);"
        ),
      "builder.ts":
        header +
        "export function build(shape: z.ZodRawShape) { return z.object({ op: z.string(), ...shape }); }",
      "fields.ts":
        header +
        lines(
          "const text = () => z.string();",
          "export const fields = { wa: text(), wb: text().optional() };",
          "export const known = { wc: z.string() };"
        ),
      "unrelated.ts":
        header +
        lines(
          "const text = () => z.string();",
          "export const Alias = { host: text(), port: text() };",
          "export const Extended = z.object({ q: z.string() });",
          "export const config = { host: z.string(), port: z.number() };"
        ),
      "caller.ts":
        header +
        lines(
          'import { Base, Dynamic } from "./base";',
          'import { build } from "./builder";',
          'import { fields, known } from "./fields";',
          'import { config } from "./unrelated";',
          "export const Alias = Base;",
          "export const Extended = Base.extend({ extra: z.string() });",
          "export const Wider = Dynamic.extend({ extra: z.string() });",
          "export const Built = build(fields);",
          "export const Known = build(known);",
          "export const settings = { ...config, extra: z.string() };"
        ),
    };
    const request = { names: ["Alias", "Base", "Built", "Extended"], requirements: [[]] };
    const full = scan(files, request, true);
    expect(full.failures).toEqual([]);
    const caller = full.declarations.filter((one) => one.path === "caller.ts");
    expect(shapes(caller, "caller.ts")).toEqual({
      Alias: [],
      Extended: ["id", "name", "extra"],
      Wider: expect.any(String),
      Built: [],
    });
    expect(
      caller
        .filter((one) => ["ts-schema-literal", "ts-builder-call"].includes(one.category))
        .map(({ symbol, members, optionalMembers }) => ({ symbol, members, optionalMembers }))
    ).toEqual([
      { symbol: "Built/call", members: ["op", "wa", "wb"], optionalMembers: ["wb"] },
      { symbol: "Known/call", members: ["op", "wc"], optionalMembers: [] },
      { symbol: "settings/literal", members: ["host", "port", "extra"], optionalMembers: [] },
    ]);
    expect(
      full.declarations.filter((one) => one.path === "unrelated.ts").map((one) => one.symbol)
    ).toEqual(expect.arrayContaining(["Alias", "Alias/literal", "Extended", "config/literal"]));
    for (const targets of [["caller.ts"], ["fields.ts", "unrelated.ts"]]) {
      expect(scan(files, { ...request, targets }, true)).toEqual({
        files: full.files,
        declarations: full.declarations.filter((one) => targets.includes(one.path)),
        failures: [],
      });
    }
  });

  test("reports for its targets the full-scan literal identity across compiler configurations", () => {
    const options = {
      target: "ES2022",
      module: "ESNext",
      moduleResolution: "Bundler",
      types: [],
    };
    const files = {
      "a/tsconfig.json": JSON.stringify({
        compilerOptions: { ...options, strictNullChecks: true },
      }),
      "b/tsconfig.json": JSON.stringify({
        compilerOptions: { ...options, strictNullChecks: false },
      }),
      "a/shared.ts": lines(
        'import { z } from "zod";',
        "export function build(shape: z.ZodRawShape) { return z.object({ op: z.string(), ...shape }); }",
        'type Key = undefined extends string ? "loose" : "strict";',
        "declare const key: Key;",
        "export const fields = { [key]: z.string() };"
      ),
      "b/caller.ts": lines(
        'import { build, fields } from "../a/shared";',
        "export const result = build(fields);"
      ),
    };
    const request = { names: [], requirements: [[]] };
    const full = scan(files, request, true);
    expect(full.failures).toEqual([]);
    const declarations = full.declarations.filter((one) => one.path === "b/caller.ts");
    const call = declarations.find((one) => one.category === "ts-builder-call");
    expect(call?.members).toEqual(["op", "strict"]);
    expect(JSON.parse(call?.canonical ?? "{}").members).toEqual(["op", "strict"]);
    expect(scan(files, { ...request, targets: ["b/caller.ts"] }, true)).toEqual({
      files: full.files,
      declarations,
      failures: [],
    });
  });

  test("counts a direct z.object shape once and keeps literal locators stable across line moves", () => {
    const source =
      header +
      [
        "export const Direct = z.object({ wa: z.string(), wb: z.string().optional() });",
        "export const fields = { wa: z.string(), wb: z.string().optional() };",
      ].join("\n");
    const first = scan({ "a.ts": source }, { requirements: [["wa", "wb"]] }, true).declarations;
    expect(first).toHaveLength(2);
    expect(first.filter((one) => one.symbol === "Direct")).toHaveLength(1);
    expect(first.filter((one) => one.category === "ts-schema-literal")[0]?.optionalMembers).toEqual(
      ["wb"]
    );
    const moved = scan(
      { "a.ts": `\n\n${source}` },
      { requirements: [["wa", "wb"]] },
      true
    ).declarations;
    expect(
      moved.map(({ symbol, at, occurrence, canonical }) => ({ symbol, at, occurrence, canonical }))
    ).toEqual(
      first.map(({ symbol, at, occurrence, canonical }) => ({ symbol, at, occurrence, canonical }))
    );
  });
});
