import { mkdirSync } from "node:fs";
import { dirname, resolve } from "node:path";

import openapiTS, { astToString } from "openapi-typescript";

// Renders the Dispatch API's TypeScript types from the OpenAPI documents the Go route table emits
// (MODULES: schemas/dispatch-openapi.json for /api/v1 and schemas/dispatch-openapi-v2.json for
// /api/v2, which `go run ./cmd/dispatch openapi --check` holds to the table), one module per
// document. Neither module is committed (.gitignore). The root package.json runs this script as
// its postinstall, so every `bun install` renders both from the documents in the tree, and the
// `typecheck` script of every package whose program compiles one runs this script first, so
// `bun run typecheck` reads the documents the tree holds now. A `tsc` run by other means, or an
// editor, reads the render of the last install or `bun run gen:api` (in packages/contracts), so
// run one of those after a pull or a branch switch that changes a document. So two branches
// that each add a route never edit one generated file.
//
// Only type checks read the modules: dispatch-api.ts and dispatch-api-v2.ts each re-export theirs
// with `export type *` and every other import of one is an `import type`, so Bun erases each of
// them, and no bundle and no `bun` run ever loads one. A type check in a tree that never ran
// `bun install` fails naming the module (TS2307) rather than reading types the tree does not
// hold. When this script fails inside the postinstall, the postinstall removes both modules (and
// fails the install if it cannot) and the install goes on: the jobs that never type-check the
// Dispatch API do not depend on the documents, and every type check that does fails naming the
// module rather than reading the render before.

// A schema name reaches the file as an exported alias, so it has to be spellable as one.
const IDENTIFIER = /^[A-Za-z_$][A-Za-z0-9_$]*$/;

// The shapes whose exported type the hand-written split owns, as `z.output` of the zod schema
// that reads them, because the two spellings are the same type: a `tsc` probe over both
// directions says each of these is mutually assignable with the alias this file would render, so
// taking the type from the schema moves no consumer and no route answer. `dispatch-api.ts`
// re-exports this module and the split together, and one name cannot come from both, so the
// alias is left out here rather than shadowed there.
//
// A name is added here only with that probe run both ways: where the two differ - `Actor`, whose
// schema reads `kind` as a literal union while the document says `string`, and the shapes with a
// field the bus takes as optional - the document's reading is the one the route table answers
// with and the alias stays.
//
// A probe run once says nothing about the next regeneration, which is why this list is rendered
// into the generated module as `SplitOwnedSchemaName` as well: `dispatch-api-owned.ts` answers
// that union with the schema reading each of these names, and asserts the two assignable both
// ways at compile time. So a Go change that moves one of these shapes reds the typecheck by the
// name it moved, instead of leaving the split's reading quietly wrong.
const OWNED_BY_THE_SPLIT: Record<string, true> = {
  ActorOrigin: true,
  AgentInterruptNoAnswerResponse: true,
  Anchor: true,
  AskAnchorArtifact: true,
  AskApprovalDocument: true,
  AskBlockArtifact: true,
  AskOption: true,
  BlockPathEntry: true,
  ExternalLink: true,
  InboxDocument: true,
  IssueRoleHolderRecord: true,
  ReplyBlock: true,
  Suggestion: true,
};

// The two documents `envoy-dispatch openapi` writes, one per version of the API, and the module
// each renders into. Each is a module of its own because the two documents share schema names
// (`Issue`, `Actor`, ...): `/api/v1`'s is re-exported by the `dispatch-api.ts` barrel with the
// hand-written split, and `/api/v2`'s by `dispatch-api-v2.ts`, under the subpath export
// `@legion/contracts/dispatch-api-v2`, so no `export type *` of one name meets another (TS2308).
// Only `/api/v1`'s module has a split beside it, so only it leaves the split's names out and
// renders `SplitOwnedSchemaName`.
const MODULES = [
  {
    document: "schemas/dispatch-openapi.json",
    output: "src/dispatch-api.generated.ts",
    split: true,
  },
  {
    document: "schemas/dispatch-openapi-v2.json",
    output: "src/dispatch-api-v2.generated.ts",
    split: false,
  },
] as const;

type OpenAPIDocument = {
  components?: { schemas?: Record<string, unknown> };
  paths?: Record<string, unknown>;
};

// The keyword the Go emitter marks an answer's arm with when only a query option asks for it
// (`openAPINarrowedKeyword`, packages/envoy/internal/dispatch/api/openapi.go): a first-load option
// of dispatch://INFRA-6679 such as `results=drawn`. The document holds that arm beside the route's
// own answer, as `anyOf`, so every validator admits both; the render leaves the arm out of the
// operation's answer type, so a reader that sends no option (the dashboard's `read`, which takes
// its answer's type from `paths`) reads the type it read before the option existed, and a reader
// of the option names the arm's own exported schema (`NarrowedCheckResults`).
const NARROWED = "x-narrowed";

// The document with each response's marked arms left out: an `anyOf` keeps its other arms, and
// one left with a single arm is that arm. Only the paths change; every schema stays declared under
// `components`, so each narrowed answer keeps its exported alias.
function withoutNarrowedArms(document: OpenAPIDocument): OpenAPIDocument {
  const copy = structuredClone(document);
  for (const item of Object.values(copy.paths ?? {}) as Record<string, unknown>[]) {
    for (const operation of Object.values(item) as { responses?: Record<string, unknown> }[]) {
      for (const response of Object.values(operation?.responses ?? {}) as {
        content?: Record<string, { schema?: { anyOf?: Record<string, unknown>[] } }>;
      }[]) {
        for (const media of Object.values(response?.content ?? {})) {
          const arms = media.schema?.anyOf;
          if (arms === undefined || !arms.some((arm) => arm[NARROWED] === true)) continue;
          const kept = arms.filter((arm) => arm[NARROWED] !== true);
          media.schema = kept.length === 1 ? kept[0] : { anyOf: kept };
        }
      }
    }
  }
  return copy;
}

// One exported alias per schema, sorted by name, so a consumer imports `Issue` rather than
// indexing `components["schemas"]["Issue"]`.
function renderAliases(document: OpenAPIDocument, split: boolean) {
  const names = Object.keys(document.components?.schemas ?? {}).sort();
  const unspellable = names.filter((name) => !IDENTIFIER.test(name));
  if (unspellable.length > 0) {
    throw new Error(
      `schema names that are not TypeScript identifiers cannot be exported as aliases: ${unspellable.join(", ")}`
    );
  }
  return names
    .filter((name) => !split || OWNED_BY_THE_SPLIT[name] !== true)
    .map((name) => `export type ${name} = components["schemas"]["${name}"];`)
    .join("\n");
}

// The split's list as a union, for the assertion in `dispatch-api-owned.ts`. A name of the list
// the document does not declare is left out here as it is left out of the aliases, so the union
// always names shapes this module's `components` holds.
function renderOwnedUnion(document: OpenAPIDocument) {
  const owned = Object.keys(document.components?.schemas ?? {})
    .sort()
    .filter((name) => OWNED_BY_THE_SPLIT[name] === true);
  const union = owned.length === 0 ? "never" : owned.map((name) => `"${name}"`).join(" | ");
  return `/** Every schema name whose exported type the hand-written split owns, which\n * \`dispatch-api-owned.ts\` holds to the shape this module declares for it. */\nexport type SplitOwnedSchemaName = ${union};`;
}

// A module that already holds its render is left alone, so an install that changed nothing
// leaves the file's time where it was and a type checker watching it has nothing to redo.
for (const module of MODULES) {
  const document = (await Bun.file(
    resolve(import.meta.dir, "..", module.document)
  ).json()) as OpenAPIDocument;
  const owned = module.split ? `\n${renderOwnedUnion(document)}\n` : "";
  const source = `// Code generated by scripts/gen-api.ts from ${module.document} on every \`bun install\`. DO NOT EDIT: it is not committed.

${astToString(await openapiTS(withoutNarrowedArms(document) as Parameters<typeof openapiTS>[0]))}
${renderAliases(document, module.split)}
${owned}`;
  const output = resolve(import.meta.dir, "..", module.output);
  const outputFile = Bun.file(output);
  if (!(await outputFile.exists()) || (await outputFile.text()) !== source) {
    mkdirSync(dirname(output), { recursive: true });
    await Bun.write(output, source);
  }
}
