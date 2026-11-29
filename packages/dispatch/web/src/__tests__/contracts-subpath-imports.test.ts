import { expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import * as ts from "typescript";

/** The repository's root, from this file's place in `packages/dispatch/web/src/__tests__`. */
const ROOT = join(import.meta.dir, "..", "..", "..", "..", "..");

const CONTRACTS_SRC = join(ROOT, "packages", "contracts", "src");

/** The nine schema-free contracts modules that `packages/contracts/package.json` exports by their
 *  own subpath so a dashboard file can read their names without loading the package index's
 *  schemas. These are the subpaths this test holds the listed files to, not every subpath. */
const SUBPATH_MODULES = [
  "actor-label",
  "agent-stream",
  "claim-holds",
  "dispatch-block-ref",
  "dispatch-constants",
  "dispatch-href",
  "dispatch-text-references",
  "dispatch-text-rules",
  "related-forms",
] as const;

/** The dashboard and proof-editor files that read those modules' names by subpath, never from
 *  the package index (dispatch://INFRA-6247/spec, R3). Paths are from the repository's root. */
const LISTED_FILES = [
  "packages/dispatch/web/src/__tests__/settings.test.tsx",
  "packages/dispatch/web/src/api/client.ts",
  "packages/dispatch/web/src/api/live-socket.ts",
  "packages/dispatch/web/src/api/live-socket.test.ts",
  "packages/dispatch/web/src/api/query-client.ts",
  "packages/dispatch/web/src/features/activity/EventBody.tsx",
  "packages/dispatch/web/src/features/agent-view/AgentConversationPage.tsx",
  "packages/dispatch/web/src/features/agent-view/AgentConversationPage.test.tsx",
  "packages/dispatch/web/src/features/agent-view/AgentRuntimeThread.tsx",
  "packages/dispatch/web/src/features/agent-view/AgentThread.tsx",
  "packages/dispatch/web/src/features/agent-view/AgentThread.boundary.test.tsx",
  "packages/dispatch/web/src/features/agent-view/SessionSettings.tsx",
  "packages/dispatch/web/src/features/agent-view/SessionSettings.test.tsx",
  "packages/dispatch/web/src/features/agent-view/conversation.ts",
  "packages/dispatch/web/src/features/agent-view/conversation.test.ts",
  "packages/dispatch/web/src/features/agent-view/conversation.regression.test.ts",
  "packages/dispatch/web/src/features/agent-view/useAgentStream.test.tsx",
  "packages/dispatch/web/src/features/agents/AgentsPage.tsx",
  "packages/dispatch/web/src/features/agents/AgentsPage.test.tsx",
  "packages/dispatch/web/src/features/agents/BroadcastPage.test.tsx",
  "packages/dispatch/web/src/features/agents/broadcast-plan.ts",
  "packages/dispatch/web/src/features/agents/broadcast-queue.ts",
  "packages/dispatch/web/src/features/artifacts/ArtifactUpload.tsx",
  "packages/dispatch/web/src/features/ask-body/AskCompletionCard.tsx",
  "packages/dispatch/web/src/features/conversation/ReplyTurn.tsx",
  "packages/dispatch/web/src/features/conversation/TargetedMessageCard.test.tsx",
  "packages/dispatch/web/src/features/conversation/delivery.ts",
  "packages/dispatch/web/src/features/conversation/delivery.test.ts",
  "packages/dispatch/web/src/features/conversation/held-sends.ts",
  "packages/dispatch/web/src/features/conversation/useSessionSends.ts",
  "packages/dispatch/web/src/features/doc/connection.ts",
  "packages/dispatch/web/src/features/doc/typed-block-drawing.ts",
  "packages/dispatch/web/src/features/issue/ClaimChip.tsx",
  "packages/dispatch/web/src/features/issue/CreateIssueDialog.tsx",
  "packages/dispatch/web/src/features/issue/IssueHeader.tsx",
  "packages/dispatch/web/src/features/issue/RelatedItems.tsx",
  "packages/dispatch/web/src/features/issue/useIssueDetail.ts",
  "packages/dispatch/web/src/features/margin/useMarginSheet.ts",
  "packages/dispatch/web/src/features/priorities/IssuePriorityLine.tsx",
  "packages/dispatch/web/src/features/refs/AgentName.tsx",
  "packages/dispatch/web/src/features/refs/block-reference.ts",
  "packages/dispatch/web/src/features/refs/dispatch-href.test.ts",
  "packages/dispatch/web/src/features/refs/routes.ts",
  "packages/dispatch/web/src/features/refs/target-id.ts",
  "packages/dispatch/web/src/features/search/AskHitStatus.tsx",
  "packages/dispatch/web/src/features/settings/ProjectsSection.tsx",
  "packages/dispatch/web/src/features/writes/kept-files.ts",
  "packages/dispatch/web/src/features/writes/keyed-write.ts",
  "packages/dispatch/web/src/features/writes/write-store.ts",
  "packages/proof-editor/src/block-pointers.ts",
  "packages/proof-editor/src/typed-block-commands.ts",
  "packages/proof-editor/src/tests/block-schema.test.ts",
] as const;

function bindingNames(name: ts.BindingName): string[] {
  if (ts.isIdentifier(name)) return [name.text];
  return name.elements.flatMap((element) =>
    ts.isOmittedExpression(element) ? [] : bindingNames(element.name)
  );
}

/** The names, values and types alike, that the module at `path` exports, following its re-exports. */
function exportedNames(path: string, seen: Set<string> = new Set()): Set<string> {
  const names = new Set<string>();
  if (seen.has(path)) return names;
  seen.add(path);
  const source = ts.createSourceFile(path, readFileSync(path, "utf8"), ts.ScriptTarget.Latest);
  for (const statement of source.statements) {
    if (ts.isExportDeclaration(statement)) {
      const specifier = statement.moduleSpecifier;
      if (statement.exportClause === undefined) {
        if (
          specifier !== undefined &&
          ts.isStringLiteral(specifier) &&
          specifier.text.startsWith(".")
        ) {
          for (const name of exportedNames(resolveModule(path, specifier.text), seen))
            names.add(name);
        }
      } else if (ts.isNamespaceExport(statement.exportClause)) {
        names.add(statement.exportClause.name.text);
      } else {
        for (const element of statement.exportClause.elements) names.add(element.name.text);
      }
      continue;
    }
    const exported =
      ts.canHaveModifiers(statement) &&
      (ts.getModifiers(statement) ?? []).some(
        (modifier) => modifier.kind === ts.SyntaxKind.ExportKeyword
      );
    if (!exported) continue;
    if (ts.isVariableStatement(statement)) {
      for (const declaration of statement.declarationList.declarations) {
        for (const name of bindingNames(declaration.name)) names.add(name);
      }
    } else if (
      (ts.isFunctionDeclaration(statement) ||
        ts.isClassDeclaration(statement) ||
        ts.isInterfaceDeclaration(statement) ||
        ts.isTypeAliasDeclaration(statement) ||
        ts.isEnumDeclaration(statement)) &&
      statement.name !== undefined
    ) {
      names.add(statement.name.text);
    }
  }
  return names;
}

function resolveModule(from: string, specifier: string): string {
  const path = resolve(dirname(from), specifier);
  const candidates = /\.tsx?$/u.test(path)
    ? [path]
    : [`${path}.ts`, `${path}.tsx`, join(path, "index.ts")];
  const found = candidates.find((candidate) => existsSync(candidate));
  if (found === undefined)
    throw new Error(`${from} re-exports ${specifier}, which resolves to no file`);
  return found;
}

/** Each subpath module's exported names, by module. */
const NAMES_BY_MODULE = new Map(
  SUBPATH_MODULES.map(
    (module) => [module, exportedNames(join(CONTRACTS_SRC, `${module}.ts`))] as const
  )
);

/** The names `source` imports or re-exports from the bare `@legion/contracts`, with `*` for a
 *  namespace import or an `export *`, either of which reaches every name of the package. */
function namesFromPackageIndex(source: ts.SourceFile): string[] {
  const names: string[] = [];
  for (const statement of source.statements) {
    if (!ts.isImportDeclaration(statement) && !ts.isExportDeclaration(statement)) continue;
    const specifier = statement.moduleSpecifier;
    if (
      specifier === undefined ||
      !ts.isStringLiteral(specifier) ||
      specifier.text !== "@legion/contracts"
    )
      continue;
    const bindings = ts.isImportDeclaration(statement)
      ? statement.importClause?.namedBindings
      : statement.exportClause;
    // A side-effect or default-only import names nothing of the package.
    if (bindings === undefined && ts.isImportDeclaration(statement)) continue;
    if (
      bindings === undefined ||
      ts.isNamespaceImport(bindings) ||
      ts.isNamespaceExport(bindings)
    ) {
      names.push("*");
      continue;
    }
    for (const element of bindings.elements)
      names.push((element.propertyName ?? element.name).text);
  }
  return names;
}

test("each of the nine subpath modules exports names this test reads", () => {
  const empty = SUBPATH_MODULES.filter((module) => NAMES_BY_MODULE.get(module)?.size === 0);
  expect(empty).toEqual([]);
});

test("no listed file imports from the package index a name that a subpath module exports", () => {
  const findings = LISTED_FILES.flatMap((file) => {
    const path = join(ROOT, file);
    if (!existsSync(path)) return [`${file}: no such file`];
    const source = ts.createSourceFile(path, readFileSync(path, "utf8"), ts.ScriptTarget.Latest);
    return namesFromPackageIndex(source).flatMap((name) => {
      if (name === "*") return [`${file}: imports all of @legion/contracts at once`];
      const subpaths = SUBPATH_MODULES.filter((module) =>
        NAMES_BY_MODULE.get(module)?.has(name)
      ).map((module) => `@legion/contracts/${module}`);
      return subpaths.length === 0
        ? []
        : [`${file}: imports ${name} from @legion/contracts, not from ${subpaths.join(" or ")}`];
    });
  });
  expect(findings).toEqual([]);
});
