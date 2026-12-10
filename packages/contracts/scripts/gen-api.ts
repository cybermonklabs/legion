import { mkdirSync } from "node:fs";
import { dirname, resolve } from "node:path";

import openapiTS, { astToString, type OpenAPI3 } from "openapi-typescript";
import { assembleOpenAPI } from "./openapi-files";

// The Go route table emits one committed file per path and component under
// schemas/dispatch-openapi/ and dispatch-openapi-v2/. This script assembles both
// uncommitted JSON documents before rendering their uncommitted TypeScript modules.
// A default developer root install runs this script as its postinstall; CI installs
// pass --ignore-scripts and run explicit producers before readers. Every consuming
// package's typecheck runs it too. No Go toolchain is needed: the Go drift check holds
// the entries to the route table. Direct tsc/editor runs read the last render, so run
// bun run gen:api here after a pull or branch switch. On a failed developer postinstall
// the root recipe removes both TypeScript modules; a failed explicit producer stops
// its reader rather than letting it consume types from an earlier successful render.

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

// The keyword the Go emitter marks an answer's arm with when only a query option asks for it
// (`openAPINarrowedKeyword`, packages/envoy/internal/dispatch/api/openapi.go): a first-load option
// such as `results=drawn`. The document holds that arm beside the route's
// own answer, as `anyOf`, so every validator admits both; the render leaves the arm out of the
// operation's answer type, so a reader that sends no option (the dashboard's `read`, which takes
// its answer's type from `paths`) reads the type it read before the option existed, and a reader
// of the option names the arm's own exported schema (`NarrowedCheckResults`).
const NARROWED = "x-narrowed";

// The document with each response's marked arms left out: an `anyOf` keeps its other arms, and
// one left with a single arm is that arm. Only the paths change; every schema stays declared under
// `components`, so each narrowed answer keeps its exported alias.
function withoutNarrowedArms(document: OpenAPI3): OpenAPI3 {
  const copy = structuredClone(document);
  const paths: Record<string, unknown> = copy.paths ?? {};
  for (const item of Object.values(paths) as Record<string, unknown>[]) {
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
function renderAliases(document: OpenAPI3, split: boolean) {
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
function renderOwnedUnion(document: OpenAPI3) {
  const owned = Object.keys(document.components?.schemas ?? {})
    .sort()
    .filter((name) => OWNED_BY_THE_SPLIT[name] === true);
  const union = owned.length === 0 ? "never" : owned.map((name) => `"${name}"`).join(" | ");
  return `/** Every schema name whose exported type the hand-written split owns, which\n * \`dispatch-api-owned.ts\` holds to the shape this module declares for it. */\nexport type SplitOwnedSchemaName = ${union};`;
}

/** Renders one document into TypeScript without writing a file, so tests can pass a document of their own. */
export async function renderModuleSource(
  document: OpenAPI3,
  module: {
    /** The document's path, written in the generated header so readers know its source. */
    document: string;
    /** Whether the handwritten split owns some aliases instead of the generated module. */
    split: boolean;
  }
) {
  const owned = module.split ? `\n${renderOwnedUnion(document)}\n` : "";
  return `// Code generated by scripts/gen-api.ts from ${module.document}. DO NOT EDIT: it is not committed.

${astToString(await openapiTS(withoutNarrowedArms(document)))}
${renderAliases(document, module.split)}
${owned}`;
}

// A module that already holds its render is left alone, so an install that changed nothing
// leaves the file's time where it was and a type checker watching it has nothing to redo.
if (import.meta.main) {
  for (const module of MODULES) {
    const document = (await assembleOpenAPI(
      resolve(import.meta.dir, "..", module.document)
    )) as OpenAPI3;
    const source = await renderModuleSource(document, module);
    const output = resolve(import.meta.dir, "..", module.output);
    const outputFile = Bun.file(output);
    if (!(await outputFile.exists()) || (await outputFile.text()) !== source) {
      mkdirSync(dirname(output), { recursive: true });
      await Bun.write(output, source);
    }
  }
}
