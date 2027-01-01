// Count file `stores` of the census group `lists`: the hand lists of write kinds, draft stores and
// settings sections. A write kind is an exported `defineWriteKind` call, which writes.generated.ts
// imports; a draft store is an exported `defineDraftStore` call, which drafts.generated.ts lists
// and whose store names ids.generated.ts holds; a settings section is a `*.settings.tsx` file of
// its feature, which features/settings/sections.generated.ts lists (web/src/contributions).
import { readFileSync } from "node:fs";
import { join, posix } from "node:path";
import ts from "typescript";
import { TEST_FILE, trackedFiles } from "../../tree-files";
import type { CensusGroup, CensusHit } from "../census";
import { importedNames, lineOf, moduleNames, readSource } from "../lists-read";

const WEB = "packages/dispatch/web/src";
const KINDS = `${WEB}/features/writes/kinds.ts`;
const DRAFT_STORE = `${WEB}/features/writes/draft-store.ts`;
const SETUP = `${WEB}/__tests__/setup.ts`;
const SETTINGS_PAGE = `${WEB}/features/settings/SettingsPage.tsx`;
const FEATURES = `${WEB}/features/`;

const STORE_FUNCTIONS = ["draftStoresSignedIn", "draftStoresSignedOut", "draftStoresReloaded"];
const RESETS = new Set(["resetAnswerDrafts", "resetReplyDrafts"]);
const STORE_MAKERS = new Set(["createDraftStore", "draftStore"]);
const SCRIPT = /\.(?:ts|tsx)$/;

function unwrapped(expression: ts.Expression): ts.Expression {
  let inner = expression;
  while (
    ts.isAsExpression(inner) ||
    ts.isSatisfiesExpression(inner) ||
    ts.isParenthesizedExpression(inner)
  ) {
    inner = inner.expression;
  }
  return inner;
}

function calls(source: ts.SourceFile, names: ReadonlySet<string>): ts.CallExpression[] {
  const found: ts.CallExpression[] = [];
  const visit = (node: ts.Node): void => {
    if (
      ts.isCallExpression(node) &&
      ts.isIdentifier(node.expression) &&
      names.has(node.expression.text)
    ) {
      found.push(node);
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return found;
}

export default {
  name: "stores",
  async run(repoRoot) {
    const tracked = new Set(await trackedFiles(repoRoot, [WEB]));
    const hits: CensusHit[] = [];
    const counts: Record<string, number> = {};
    let filesRead = 0;

    const kinds = tracked.has(KINDS) ? 1 : 0;
    if (kinds > 0) {
      hits.push({
        path: KINDS,
        detail: "lists the write kinds by hand; app.tsx imports writes.generated.ts",
      });
    }
    counts["features/writes/kinds.ts tracked"] = kinds;

    let storeFunctions = 0;
    let bareStores = 0;
    for (const path of [...tracked].filter((file) => SCRIPT.test(file)).sort()) {
      const text = readFileSync(join(repoRoot, path), "utf8");
      filesRead++;
      for (const name of STORE_FUNCTIONS) {
        const uses = text.match(new RegExp(`\\b${name}\\b`, "g"))?.length ?? 0;
        if (uses === 0) continue;
        storeFunctions += uses;
        hits.push({
          path,
          detail: `names ${name} ${uses} time(s); each store is a defineDraftStore contribution`,
        });
      }
      if (
        path === DRAFT_STORE ||
        TEST_FILE.test(path) ||
        !/\b(?:createDraftStore|draftStore)\(/.test(text)
      )
        continue;
      const source = readSource(repoRoot, tracked, path);
      if (calls(source, new Set(["defineDraftStore"])).length > 0) continue;
      for (const call of calls(source, STORE_MAKERS)) {
        bareStores++;
        hits.push({
          path,
          detail: `line ${lineOf(source, call)} makes a draft store in a module that declares no defineDraftStore, so no reset reaches it`,
        });
      }
    }
    counts[
      "names draftStoresSignedIn, draftStoresSignedOut and draftStoresReloaded under web/src"
    ] = storeFunctions;
    counts["draft stores made outside a module that declares defineDraftStore"] = bareStores;

    const draftStore = readSource(repoRoot, tracked, DRAFT_STORE);
    let storeNames = 0;
    const visitStore = (node: ts.Node): void => {
      if (
        ts.isVariableDeclaration(node) &&
        ts.isIdentifier(node.name) &&
        node.name.text === "STORE_NAMES" &&
        node.initializer !== undefined
      ) {
        const list = unwrapped(node.initializer);
        if (
          ts.isArrayLiteralExpression(list) &&
          list.elements.every((element) => ts.isStringLiteral(element))
        ) {
          storeNames++;
          hits.push({
            path: DRAFT_STORE,
            detail: `line ${lineOf(draftStore, node)} lists the store names; DRAFT_STORE_NAMES of ids.generated.ts holds them`,
          });
        }
      }
      ts.forEachChild(node, visitStore);
    };
    visitStore(draftStore);
    counts["a list of names named STORE_NAMES in draft-store.ts"] = storeNames;

    const setup = readSource(repoRoot, tracked, SETUP);
    const resets = importedNames(setup).filter(({ name }) => RESETS.has(name));
    for (const { name, node } of resets) {
      hits.push({
        path: SETUP,
        detail: `line ${lineOf(setup, node)} imports ${name}; the setup resets DRAFT_STORES`,
      });
    }
    counts["imports of resetAnswerDrafts or resetReplyDrafts in __tests__/setup.ts"] =
      resets.length;

    const page = readSource(repoRoot, tracked, SETTINGS_PAGE);
    const own = `${posix.dirname(SETTINGS_PAGE)}/`;
    const foreign = moduleNames(page).filter(({ module }) => {
      if (!module.startsWith(".")) return false;
      const target = posix.join(posix.dirname(SETTINGS_PAGE), module);
      return target.startsWith(FEATURES) && !`${target}/`.startsWith(own);
    });
    for (const { module, node } of foreign) {
      hits.push({
        path: SETTINGS_PAGE,
        detail: `line ${lineOf(page, node)} imports ${module} of another feature; a section is a *.settings.tsx file of its feature`,
      });
    }
    counts["imports in SettingsPage.tsx from another feature's directory"] = foreign.length;

    return { counts, filesRead, hits };
  },
} satisfies CensusGroup;
