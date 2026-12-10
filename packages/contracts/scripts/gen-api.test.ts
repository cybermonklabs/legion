import { describe, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, relative, resolve } from "node:path";
import type { Method, OpenAPI3, PathItemObject } from "openapi-typescript";
import ts from "typescript";
import { renderOpenAPITypes } from "./gen-api";

const generator = resolve(import.meta.dir, "gen-api.ts");
const repoRoot = resolve(import.meta.dir, "../../..");

// The OpenAPI modules gen-api renders (scripts/gen-api.ts's MODULES), with what the cases below
// read of each: the version its paths are mounted under, and one alias of a schema that document
// declares, which the module must export.
const MODULES = [
  {
    id: "dispatch-api-v1",
    document: "generated/dispatch-api-v1/openapi.json",
    version: "v1",
    alias: 'export type Issue = components["schemas"]["Issue"];',
  },
  {
    id: "dispatch-api-v2",
    document: "generated/dispatch-api-v2/openapi.json",
    version: "v2",
    alias: 'export type AskV2 = components["schemas"]["AskV2"];',
  },
];

/** Where gen-api writes a module's types under an output root. */
const typesOf = (id: string) => `packages/contracts/generated/${id}/types.ts`;

type Module = (typeof MODULES)[number];

type Document = {
  paths: Record<string, unknown>;
  components: { schemas: Record<string, { properties?: Record<string, unknown> }> };
};

/** What one module declares, read from its syntax tree: every path of `paths`, every schema of
 * `components.schemas` with the names of its own fields, every schema exported as an alias, and
 * the schemas `SplitOwnedSchemaName` says the hand-written split exports instead. */
function declaredBy(source: string) {
  const file = ts.createSourceFile("types.ts", source, ts.ScriptTarget.Latest);
  const paths = new Set<string>();
  const schemas = new Map<string, string[]>();
  const aliases = new Set<string>();
  const owned = new Set<string>();
  const nameOf = (name: ts.PropertyName) =>
    ts.isIdentifier(name) || ts.isStringLiteral(name) ? name.text : name.getText(file);
  // A schema's own fields are the property members of its object type, or of each object type
  // an intersection joins, which is how an object with a union beside it is rendered.
  const fieldsOf = (type: ts.TypeNode | undefined): string[] => {
    if (type === undefined) return [];
    if (ts.isTypeLiteralNode(type)) {
      return type.members
        .filter(ts.isPropertySignature)
        .map((member) => nameOf(member.name))
        .sort();
    }
    if (ts.isIntersectionTypeNode(type)) return type.types.flatMap(fieldsOf).sort();
    if (ts.isParenthesizedTypeNode(type)) return fieldsOf(type.type);
    return [];
  };
  for (const statement of file.statements) {
    // What a consumer can import is what the module exports, so a declaration without `export`
    // declares nothing here.
    const exported =
      ts.canHaveModifiers(statement) &&
      (ts.getModifiers(statement) ?? []).some(
        (modifier) => modifier.kind === ts.SyntaxKind.ExportKeyword
      );
    if (!exported) continue;
    if (ts.isInterfaceDeclaration(statement) && statement.name.text === "paths") {
      for (const member of statement.members) {
        if (member.name !== undefined) paths.add(nameOf(member.name));
      }
    }
    if (ts.isInterfaceDeclaration(statement) && statement.name.text === "components") {
      const block = statement.members.find(
        (member) => member.name !== undefined && nameOf(member.name) === "schemas"
      );
      if (
        block !== undefined &&
        ts.isPropertySignature(block) &&
        block.type !== undefined &&
        ts.isTypeLiteralNode(block.type)
      ) {
        for (const schema of block.type.members.filter(ts.isPropertySignature)) {
          schemas.set(nameOf(schema.name), fieldsOf(schema.type));
        }
      }
    }
    if (ts.isTypeAliasDeclaration(statement)) {
      const name = statement.name.text;
      if (name === "SplitOwnedSchemaName") {
        const members = ts.isUnionTypeNode(statement.type)
          ? statement.type.types
          : [statement.type];
        for (const member of members) {
          if (ts.isLiteralTypeNode(member) && ts.isStringLiteral(member.literal))
            owned.add(member.literal.text);
        }
      } else if (statement.type.getText(file) === `components["schemas"]["${name}"]`) {
        aliases.add(name);
      }
    }
  }
  return { paths, schemas, aliases, owned };
}

function shortfalls(document: Document, source: string): string[] {
  const module = declaredBy(source);
  const problems: string[] = [];
  for (const path of Object.keys(document.paths)) {
    if (!module.paths.has(path)) problems.push(`the module declares no path ${path}`);
  }
  for (const [name, schema] of Object.entries(document.components.schemas)) {
    const fields = module.schemas.get(name);
    if (fields === undefined) {
      problems.push(`the module declares no schema ${name}`);
      continue;
    }
    const want = Object.keys(schema.properties ?? {}).sort();
    if (fields.join(",") !== want.join(",")) {
      problems.push(
        `the module declares ${name} as [${fields.join(", ")}], and the document as [${want.join(", ")}]`
      );
    }
    if (!module.aliases.has(name) && !module.owned.has(name)) {
      problems.push(`the module exports no alias for ${name} and does not name it as the split's`);
    }
  }
  return problems;
}

const renders = new Map<string, Promise<string>>();

/** Runs gen-api for `id` from `document` into a scratch root, once per module, and answers the
 * types it wrote; its index must re-export them. */
function renderModule(id: string, document: string): Promise<string> {
  const cached = renders.get(id);
  if (cached !== undefined) return cached;
  const rendered = (async () => {
    const out = mkdtempSync(join(tmpdir(), "gen-api-out-"));
    try {
      const spawned = Bun.spawn(
        ["bun", generator, "--module", id, "--document", document, "--out-root", out],
        { cwd: repoRoot, stderr: "pipe", stdout: "pipe" }
      );
      const stderr = await new Response(spawned.stderr).text();
      expect(stderr).toBe("");
      expect(await spawned.exited).toBe(0);
      expect(await Bun.file(join(out, `packages/contracts/generated/${id}/index.ts`)).text()).toBe(
        '// Code generated by scripts/gen-api.ts. DO NOT EDIT.\n\nexport type * from "./types";\n'
      );
      return await Bun.file(join(out, typesOf(id))).text();
    } finally {
      rmSync(out, { force: true, recursive: true });
    }
  })();
  renders.set(id, rendered);
  return rendered;
}

function render(module: Module): Promise<string> {
  return renderModule(module.id, resolve(import.meta.dir, "..", module.document));
}

async function documentOf(module: Module): Promise<Document> {
  return (await Bun.file(resolve(import.meta.dir, "..", module.document)).json()) as Document;
}

// The Go emitter writes this fixture. Plant its exact extensions on the corresponding
// operations to check that the generator can still render every path and type unchanged.
test("a document whose operations carry x-cli and x-data-checks renders the module of the same document without them", async () => {
  const module = { ...MODULES[1], split: false };
  const document = (await documentOf(module)) as Document & OpenAPI3;
  const annotated = structuredClone(document);
  const fixture = (await Bun.file(
    resolve(import.meta.dir, "../fixtures/dispatch-openapi-v2-cli-members.json")
  ).json()) as Record<string, Record<string, unknown>>;

  for (const [operation, extensions] of Object.entries(fixture)) {
    const [method, path] = operation.split(" ");
    const pathItem = annotated.paths[path] as PathItemObject | undefined;
    const target = pathItem?.[method.toLowerCase() as Method];
    if (!target) {
      throw new Error(`The fixture names an operation the document does not hold: ${operation}`);
    }
    Object.assign(target, extensions);
  }
  expect(Object.values(fixture).some((extensions) => "x-cli" in extensions)).toBe(true);
  expect(Object.values(fixture).some((extensions) => "x-data-checks" in extensions)).toBe(true);

  const header = `// Code generated by scripts/gen-api.ts from ${module.document} by \`bun run contracts\`. DO NOT EDIT: it is not committed.`;
  const plainSource = await renderOpenAPITypes(document, header, module.split);
  const annotatedSource = await renderOpenAPITypes(annotated, header, module.split);
  expect(shortfalls(document, plainSource)).toEqual([]);
  expect(shortfalls(annotated, annotatedSource)).toEqual([]);
  expect(annotatedSource).toBe(plainSource);
}, 120_000);

/** `output`'s path if the commit checked out at `root` holds it, and empty when none does. */
function committedModule(root: string, output: string): string {
  const path = relative(repoRoot, output);
  const cmd = ["git", "ls-files", "--", path];
  const done = Bun.spawnSync({ cmd, cwd: root, stdout: "pipe", stderr: "pipe" });
  if (done.exitCode !== 0) {
    throw new Error(
      `${cmd.join(" ")} exited ${done.exitCode} in ${root}, so whether it holds ${path} is unknown: ${done.stderr.toString()}`
    );
  }
  return done.stdout.toString();
}

for (const module of MODULES) {
  const name = typesOf(module.id);

  describe(`gen-api: ${name}`, () => {
    // The module is rendered from its document by `bun run contracts` and committed nowhere, so the
    // link this holds is the generator's own: what it writes declares every route and every
    // schema of the document, field for field, and exports each schema under its own name or
    // leaves it to the split by name. The generator renders with openapi-typescript, so a slow
    // first import on a cold runner is why the bound is 120 s.
    test(`the module declares every path and every schema of ${module.document}, field for field`, async () => {
      const source = await render(module);
      const document = await documentOf(module);
      expect(source).toStartWith(`// Code generated by scripts/gen-api.ts from ${module.document}`);
      expect(source).toContain(module.alias);
      expect(Object.keys(document.paths).length).toBeGreaterThan(100);
      expect(Object.keys(document.components.schemas).length).toBeGreaterThan(100);
      expect(shortfalls(document, source)).toEqual([]);
    }, 120_000);

    // The control: a document holding a path, a schema and a field the module does not declare
    // is three shortfalls, so the check above can see each kind it passes.
    test("a path, a schema and a field the module leaves out are each a shortfall", async () => {
      const source = await render(module);
      const document = await documentOf(module);
      document.paths[`/api/${module.version}/_planted`] = {};
      document.components.schemas.PlantedSchema = { properties: { a: {} } };
      const issue = document.components.schemas.Issue;
      if (issue === undefined)
        throw new Error(`${module.document} declares no Issue schema to plant a field on`);
      issue.properties = { ...issue.properties, planted_field: {} };
      expect(shortfalls(document, source)).toEqual([
        `the module declares no path /api/${module.version}/_planted`,
        expect.stringContaining("the module declares Issue as ["),
        "the module declares no schema PlantedSchema",
      ]);
    }, 120_000);

    // The control for exports: an alias written without `export` is one no consumer imports, so
    // it is a shortfall by its name.
    test("an alias the module declares without exporting it is a shortfall", async () => {
      const source = (await render(module)).replace(
        'export type Issue = components["schemas"]["Issue"];',
        'type Issue = components["schemas"]["Issue"];'
      );
      const document = await documentOf(module);
      expect(source).toContain('\ntype Issue = components["schemas"]["Issue"];');
      expect(shortfalls(document, source)).toEqual([
        "the module exports no alias for Issue and does not name it as the split's",
      ]);
    }, 120_000);
  });

  describe(`the generated module ${name}`, () => {
    // It is in no commit: it is rendered from its document, and git ignores it.
    test("is in no commit of this checkout", () => {
      expect(committedModule(repoRoot, join(repoRoot, name))).toBe("");
    });

    test("the assembled OpenAPI document is not tracked", () => {
      expect(committedModule(repoRoot, resolve(import.meta.dir, "..", module.document))).toBe("");
    });

    // The control: a scratch repository whose commit holds the module is read as holding it.
    test("a commit that holds it is read as holding it", () => {
      const root = mkdtempSync(join(tmpdir(), "gen-api-committed-"));
      try {
        mkdirSync(dirname(join(root, name)), { recursive: true });
        writeFileSync(join(root, name), "// committed\n");
        for (const cmd of [
          ["git", "init", "-q", "."],
          ["git", "add", "-A"],
        ]) {
          expect(Bun.spawnSync({ cmd, cwd: root }).exitCode).toBe(0);
        }
        expect(committedModule(root, join(repoRoot, name))).toBe(`${name}\n`);
      } finally {
        rmSync(root, { force: true, recursive: true });
      }
    });
  });
}

// The JSON Schema modules: json-schema-to-typescript names the root type after the module where
// the document gives it no title, rather than after the document's `$id` URL.
describe("gen-api: the JSON Schema modules", () => {
  test("the envelope schema renders its root as Envelope, with every member it declares", async () => {
    const path = resolve(import.meta.dir, "../schemas/envelope.schema.json");
    const schema = (await Bun.file(path).json()) as { properties: Record<string, unknown> };
    const source = await renderModule("envelope", path);
    expect(source).toStartWith(
      "// Code generated by scripts/gen-api.ts from schemas/envelope.schema.json"
    );
    expect(source).toContain("export interface Envelope {");
    for (const member of Object.keys(schema.properties)) expect(source).toContain(`  ${member}`);
  }, 120_000);

  test("the frame schema `bun run contracts` wrote renders its root as DispatchFrame", async () => {
    const path = resolve(import.meta.dir, "../generated/dispatch-frame/schema.json");
    const source = await renderModule("dispatch-frame", path);
    expect(source).toMatch(/export (type|interface) DispatchFrame\b/);
  }, 120_000);
});

test("gen-api: a module it does not render is refused, naming the modules it does", () => {
  const done = Bun.spawnSync({
    cmd: ["bun", generator, "--module", "nope", "--document", "x.json", "--out-root", tmpdir()],
    cwd: repoRoot,
    stdout: "pipe",
    stderr: "pipe",
  });
  expect(done.exitCode).not.toBe(0);
  expect(done.stderr.toString()).toContain(
    "dispatch-api-v1, dispatch-api-v2, envelope, dispatch-frame"
  );
});

// Run from a scratch directory, so a flag read as another flag's value (`--out-root --module`)
// could write nowhere but there.
test("gen-api: a flag without its value, or an unknown flag, fails before writing anything", () => {
  const cwd = mkdtempSync(join(tmpdir(), "gen-api-flags-"));
  try {
    for (const [args, named] of [
      [["--out-root", "--module", "dispatch-api-v1"], "--out-root"],
      [["--module", "dispatch-api-v1", "--out-root", cwd, "--bogus"], "--bogus"],
    ] as const) {
      const done = Bun.spawnSync({
        cmd: ["bun", generator, ...args],
        cwd,
        stdout: "pipe",
        stderr: "pipe",
      });
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr.toString()).toContain(named);
    }
    expect(readdirSync(cwd)).toEqual([]);
  } finally {
    rmSync(cwd, { force: true, recursive: true });
  }
});
