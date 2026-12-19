import { describe, expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, relative, resolve } from "node:path";
import type { Method, OpenAPI3, PathItemObject } from "openapi-typescript";
import ts from "typescript";
import { buildApi, renderModuleSource } from "./gen-api";

const generator = resolve(import.meta.dir, "gen-api.ts");
const repoRoot = resolve(import.meta.dir, "../../..");

test("the image build report includes both versions' actual schema inputs", async () => {
  const output = mkdtempSync(join(tmpdir(), "gen-api-inputs-"));
  try {
    const reads = await buildApi(output);
    for (const input of [
      "packages/contracts/schemas/dispatch-openapi/metadata.json",
      "packages/contracts/schemas/dispatch-openapi/paths/%2Fapi%2Fv1%2Fwhoami.json",
      "packages/contracts/schemas/dispatch-openapi-v2/metadata.json",
      "packages/contracts/schemas/dispatch-openapi-v2/paths/%2Fapi%2Fv2%2Fissues.json",
    ]) {
      expect(reads).toContain(resolve(repoRoot, input));
    }
    expect(await Bun.file(join(output, "src/dispatch-api.generated.ts")).exists()).toBe(true);
    expect(await Bun.file(join(output, "src/dispatch-api-v2.generated.ts")).exists()).toBe(true);
  } finally {
    rmSync(output, { recursive: true, force: true });
  }
}, 120_000);

// The module each document renders into (scripts/gen-api.ts's MODULES), with the document and
// output paths the cases below read.
const MODULES = [
  {
    document: "schemas/dispatch-openapi.json",
    output: resolve(import.meta.dir, "../src/dispatch-api.generated.ts"),
  },
  {
    document: "schemas/dispatch-openapi-v2.json",
    output: resolve(import.meta.dir, "../src/dispatch-api-v2.generated.ts"),
  },
  {
    document: "schemas/dispatch-openapi-test-hooks.json",
    output: resolve(import.meta.dir, "../src/dispatch-api-test-hooks.generated.ts"),
  },
];

type Module = (typeof MODULES)[number];

type Document = {
  paths: Record<string, unknown>;
  components: { schemas: Record<string, { properties?: Record<string, unknown> }> };
};

/** What one module declares, read from its syntax tree: every path of `paths`, every schema of
 * `components.schemas` with the names of its own fields, every schema exported as an alias, and
 * the schemas `SplitOwnedSchemaName` says the hand-written split exports instead. */
function declaredBy(source: string) {
  const file = ts.createSourceFile("dispatch-api.generated.ts", source, ts.ScriptTarget.Latest);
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

/** Runs the generator, which renders every module of MODULES, and answers `module`'s render. */
async function render(module: Module): Promise<string> {
  const spawned = Bun.spawn(["bun", generator], { cwd: repoRoot, stderr: "pipe", stdout: "pipe" });
  const stderr = await new Response(spawned.stderr).text();
  expect(stderr).toBe("");
  expect(await spawned.exited).toBe(0);
  return Bun.file(module.output).text();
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

  const plainSource = await renderModuleSource(document, module);
  const annotatedSource = await renderModuleSource(annotated, module);
  expect(shortfalls(document, plainSource)).toEqual([]);
  expect(shortfalls(annotated, annotatedSource)).toEqual([]);
  expect(annotatedSource).toBe(plainSource);
}, 120_000);

for (const module of MODULES) {
  const name = relative(repoRoot, module.output);

  describe(`gen-api: ${name}`, () => {
    // The explicit producer renders each module from its document. What it writes must declare
    // every route and every schema of the document, field for field, and export each schema
    // under its own name or leave it to the split by name. The generator renders with
    // openapi-typescript, so a slow first import on a cold runner is why the bound is 120 s.
    test(`the module declares every path and every schema of ${module.document}, field for field`, async () => {
      const source = await render(module);
      const document = await documentOf(module);
      expect(shortfalls(document, source)).toEqual([]);
    }, 120_000);
  });
}
