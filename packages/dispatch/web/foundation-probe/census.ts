/** Static call-site census at the baseline. A site is a JSX opening/self-closing element or a
 * dialog/panel hook call, not a rendered row count. Loops count once. This deliberately reports
 * the detection rule and source line for every match, rather than claiming import reachability
 * proves that every site executes on every route. */
import { execFileSync } from "node:child_process";
import { writeFileSync } from "node:fs";
import { dirname, posix, resolve } from "node:path";
import ts from "typescript";
import { ROUTES } from "../src/route-data";

const baseline = "f6e969538d9747d457ad3cf40e39593b7e7e07c6";
const prefix = "packages/dispatch/web/src/";
const repo = resolve(import.meta.dir, "../../../..");
const files = execFileSync("git", ["ls-tree", "-r", "--name-only", baseline, prefix], { cwd: repo, encoding: "utf8" }).trim().split("\n").filter((file) => /\.[jt]sx?$/.test(file) && !/(?:\.test\.|\.coverage\.|fixture|\/__tests__\/)/.test(file));
if (files.length === 0) throw new Error("Baseline census found no production source files");
const known = new Set(files);
const imports = new Map<string, string[]>();
type Site = { file: string; line: number; column: number; kind: string; component: string; rule: string; mode?: string; snippet: string };
const sites: Site[] = [];
const kinds: Record<string, string> = {
  DisplayMenu: "Menu", MoreMenu: "Menu", SplitButton: "Menu", ColumnsMenu: "Menu", IssueActionsMenu: "Menu", IssueAddMenu: "Menu", IssuePresets: "Menu",
  PanelTrigger: "Popover", AnchoredPanel: "Popover", ViewPanel: "Popover", DefinePopover: "Popover", ContextRing: "Popover",
  PeoplePicker: "Combobox/multi-select", ComponentPicker: "Combobox/multi-select", RefPickerList: "Combobox/multi-select",
  RefPreviewHost: "Tooltip/preview",
};
for (const file of files) {
  const text = execFileSync("git", ["show", `${baseline}:${file}`], { cwd: repo, encoding: "utf8", maxBuffer: 8 * 1024 * 1024 });
  const source = ts.createSourceFile(file, text, ts.ScriptTarget.Latest, true, file.endsWith("x") ? ts.ScriptKind.TSX : ts.ScriptKind.TS);
  const dependencies: string[] = [];
  function record(node: ts.Node, kind: string, component: string, rule: string, mode?: string) {
    const start = node.getStart(source);
    const at = source.getLineAndCharacterOfPosition(start);
    sites.push({ file, line: at.line + 1, column: at.character + 1, kind, component, rule, ...(mode ? { mode } : {}), snippet: text.slice(start, Math.min(start + 180, node.getEnd())).replace(/\s+/g, " ") });
  }
  function visit(node: ts.Node): void {
    let specifier: string | undefined;
    if ((ts.isImportDeclaration(node) || ts.isExportDeclaration(node)) && node.moduleSpecifier && ts.isStringLiteral(node.moduleSpecifier)) {
      const typeOnly = ts.isImportDeclaration(node) ? node.importClause?.isTypeOnly : node.isTypeOnly;
      if (!typeOnly) specifier = node.moduleSpecifier.text;
    } else if (ts.isCallExpression(node) && node.expression.kind === ts.SyntaxKind.ImportKeyword && node.arguments[0] && ts.isStringLiteral(node.arguments[0])) {
      specifier = node.arguments[0].text;
    }
    if (specifier?.startsWith(".")) {
      const stem = posix.normalize(`${dirname(file)}/${specifier}`);
      const target = [stem, `${stem}.tsx`, `${stem}.ts`, `${stem}/index.tsx`, `${stem}/index.ts`].find((candidate) => known.has(candidate));
      if (target) dependencies.push(target);
    }
    if (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) {
      const tag = node.tagName.getText(source);
      const attrs = new Map<string, string>();
      for (const prop of node.attributes.properties) {
        if (ts.isJsxAttribute(prop)) attrs.set(prop.name.getText(source), prop.initializer && ts.isStringLiteral(prop.initializer) ? prop.initializer.text : prop.initializer?.getText(source) ?? "true");
      }
      if (tag === "MultiSelect" || tag === "ColumnFilter") record(node, attrs.get("mode") === "single" ? "Select" : "Combobox/multi-select", tag, "shared picker", attrs.get("mode") ?? "multiple");
      else if (kinds[tag]) record(node, kinds[tag], tag, "shared control");
      if (tag === "select") record(node, "Select", tag, "native select");
      const role = attrs.get("role");
      if (role && ["dialog", "alertdialog", "menu", "menubar", "combobox", "listbox", "tooltip"].includes(role)) record(node, role === "dialog" || role === "alertdialog" ? "Dialog" : role === "tooltip" ? "Tooltip/preview" : role === "combobox" || role === "listbox" ? "Combobox/multi-select" : "Menu", tag, `explicit role=${role}`);
      if (attrs.has("title")) record(node, "Tooltip/preview", tag, "title prop/attribute");
    }
    if (ts.isCallExpression(node)) {
      const name = node.expression.getText(source);
      if (name === "useDialog") record(node, "Dialog", name, "dialog focus/escape hook");
      if (name === "usePanelDismiss") record(node, "Popover", name, "popover dismissal hook");
    }
    ts.forEachChild(node, visit);
  }
  visit(source);
  imports.set(file, [...new Set(dependencies)]);
}
// Include only modules reachable from the route's own source. The shell is listed separately;
// this avoids treating every lazy page as part of every route through route-table.tsx.
function reach(roots: string[]) {
  const reached = new Set<string>();
  const todo = [...roots];
  while (todo.length) {
    const file = todo.pop()!;
    if (reached.has(file)) continue;
    reached.add(file);
    todo.push(...(imports.get(file) ?? []).filter((path) => !path.endsWith("/route-table.tsx")));
  }
  return reached;
}
const routeRows = ROUTES.map((route) => {
  const reached = reach([`${prefix}${route.module}`]);
  const matches = sites.filter((site) => reached.has(site.file));
  return { id: route.id, paths: route.paths, attribution: "static import reachability, including dynamic imports; not executed/rendered instance counts", counts: Object.fromEntries([...new Set(matches.map((site) => site.kind))].sort().map((kind) => [kind, matches.filter((site) => site.kind === kind).length])), sites: matches };
});
const output = { baseline, unit: "static source site; shared wrappers and their internals are separately listed; do not sum them as independent rendered controls", rules: "shared control JSX; native select; explicit dialog/menu/combobox/listbox/tooltip roles; title prop/attribute; useDialog/usePanelDismiss calls", caveats: ["title on a custom component is a candidate tooltip prop, not proof it renders a browser title", "a matching hook and its dialog element are two source sites, not two dialogs", "a loop creates one source site but may render many controls", "route attribution is conservative import reachability, not a runtime trace", "the delegated RefPreviewHost covers links marked data-dispatch-ref/data-dispatch-href; those are inventoried separately by the refs subsystem"], sites, routes: routeRows };
writeFileSync(process.argv[2], `${JSON.stringify(output, null, 2)}\n`);
console.log(`FOUNDATION_CENSUS sites=${sites.length} routes=${routeRows.length}`);
