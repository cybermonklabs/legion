// Count file `shell` of the census group `lists`: the shell's hand lists of shortcut scopes, of
// the drawers, dialogs and hosts it mounts, and of the features' key bindings. A scope is a
// `*.scope.ts` file of its feature, and `?` draws the index's SCOPES; a mount is a `*.mount.tsx`
// file of its feature, which registers its own bindings, and app.tsx draws the index's MOUNTS
// (web/src/contributions).
import ts from "typescript";
import { trackedFiles } from "../../tree-files";
import type { CensusGroup, CensusHit } from "../census";
import { importedNames, lineOf, readSource } from "../lists-read";

const WEB = "packages/dispatch/web/src";
const SHORTCUT_HELP = `${WEB}/features/shell/ShortcutHelp.tsx`;
const KEYMAP = `${WEB}/features/shell/keymap.ts`;
const APP = `${WEB}/app.tsx`;

// The components that app.tsx mounted by hand: the eight that INFRA-7730's spec names, and the
// hosts and lazy parts it mounted by the time the mounts replaced them.
const MOUNTED = new Set([
  "AgentRegistryPoller",
  "CreateIssueDialog",
  "DraftsNotKept",
  "InboxDrawer",
  "KeptWrites",
  "PendingWritesIndicator",
  "RefPreviewHost",
  "SearchPalette",
  "LazyInboxDrawer",
  "LinkClickHost",
  "PushBrowser",
  "SelectedWordsBar",
  "ShellSearch",
]);

// The frame's own `global` bindings, which app.tsx keeps.
const FRAME_BINDINGS = new Set(["help", "toggle-details", "toggle-margin", "toggle-sidebar"]);

const SCOPE_LISTS = new Set(["SCOPE_LABELS", "SCOPE_ORDER"]);

// The `id` of each object literal in the bindings of a `useKeymap("global", [...])` call,
// conditional branches included; an argument that is not an array written in place is read as
// one id that no one can read, so it counts.
function globalBindingIds(source: ts.SourceFile): { id: string; node: ts.Node }[] {
  const ids: { id: string; node: ts.Node }[] = [];
  const collect = (node: ts.Node): void => {
    if (ts.isObjectLiteralExpression(node)) {
      for (const property of node.properties) {
        if (
          ts.isPropertyAssignment(property) &&
          ts.isIdentifier(property.name) &&
          property.name.text === "id"
        ) {
          const value = property.initializer;
          ids.push({ id: ts.isStringLiteral(value) ? value.text : value.getText(source), node });
        }
      }
      return;
    }
    ts.forEachChild(node, collect);
  };
  const visit = (node: ts.Node): void => {
    if (
      ts.isCallExpression(node) &&
      ts.isIdentifier(node.expression) &&
      node.expression.text === "useKeymap" &&
      node.arguments[0] !== undefined &&
      ts.isStringLiteral(node.arguments[0]) &&
      node.arguments[0].text === "global"
    ) {
      const bindings = node.arguments[1];
      if (bindings !== undefined && ts.isArrayLiteralExpression(bindings)) collect(bindings);
      else ids.push({ id: bindings?.getText(source) ?? "(none)", node });
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return ids;
}

export default {
  name: "shell",
  async run(repoRoot) {
    const tracked = new Set(await trackedFiles(repoRoot, [WEB]));
    const hits: CensusHit[] = [];

    const help = readSource(repoRoot, tracked, SHORTCUT_HELP);
    let scopeLists = 0;
    const visitHelp = (node: ts.Node): void => {
      if (
        ts.isVariableDeclaration(node) &&
        ts.isIdentifier(node.name) &&
        SCOPE_LISTS.has(node.name.text)
      ) {
        scopeLists++;
        hits.push({
          path: SHORTCUT_HELP,
          detail: `line ${lineOf(help, node)} declares ${node.name.text}; ? draws SCOPES of contributions/ids.generated.ts`,
        });
      }
      ts.forEachChild(node, visitHelp);
    };
    visitHelp(help);

    const keymap = readSource(repoRoot, tracked, KEYMAP);
    let unions = 0;
    for (const statement of keymap.statements) {
      if (
        ts.isTypeAliasDeclaration(statement) &&
        statement.name.text === "KeymapScope" &&
        ts.isUnionTypeNode(statement.type) &&
        statement.type.types.every(
          (member) => ts.isLiteralTypeNode(member) && ts.isStringLiteral(member.literal)
        )
      ) {
        unions++;
        hits.push({
          path: KEYMAP,
          detail: `line ${lineOf(keymap, statement)} writes KeymapScope as a union of names; each scope is a *.scope.ts file`,
        });
      }
    }

    const app = readSource(repoRoot, tracked, APP);
    const mounted = importedNames(app).filter(({ name }) => MOUNTED.has(name));
    for (const { module, name, node } of mounted) {
      hits.push({
        path: APP,
        detail: `line ${lineOf(app, node)} imports ${name} from ${module}; its feature's *.mount.tsx mounts it`,
      });
    }
    const bindings = globalBindingIds(app).filter(({ id }) => !FRAME_BINDINGS.has(id));
    for (const { id, node } of bindings) {
      hits.push({
        path: APP,
        detail: `line ${lineOf(app, node)} binds the global key ${id}; a feature's mount registers it`,
      });
    }

    return {
      counts: {
        "SCOPE_LABELS and SCOPE_ORDER in ShortcutHelp.tsx": scopeLists,
        "a union of names named KeymapScope in keymap.ts": unions,
        "imports of mounted components in app.tsx": mounted.length,
        "global bindings of a feature in app.tsx": bindings.length,
      },
      filesRead: 3,
      hits,
    };
  },
} satisfies CensusGroup;
