import ts from "typescript";
import type { ScriptIndex } from "./script-index";
import { bare } from "./typescript";

/** The `const` bindings of a file whose initializer the rules may read, by name. A name bound
 *  twice, in two scopes, is read as neither. */
function constants(source: ts.SourceFile): Map<string, ts.Expression | undefined> {
  const found = new Map<string, ts.Expression | undefined>();
  const visit = (node: ts.Node) => {
    if (
      ts.isVariableDeclaration(node) &&
      ts.isIdentifier(node.name) &&
      ts.isVariableDeclarationList(node.parent) &&
      (node.parent.flags & ts.NodeFlags.Const) !== 0
    ) {
      found.set(node.name.text, found.has(node.name.text) ? undefined : node.initializer);
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return found;
}

const bindings = new WeakMap<ts.SourceFile, Map<string, ts.Expression | undefined>>();

/** The initializer of the `const` that `name` names in `source`. */
function constantOf(source: ts.SourceFile, name: string): ts.Expression | undefined {
  let byName = bindings.get(source);
  if (byName === undefined) {
    byName = constants(source);
    bindings.set(source, byName);
  }
  return byName.get(name);
}

/** The initializer of the `const` that a name imported into `source` is in the module it comes
 *  from, through a named import and any `export { … } from` that re-exports it. */
function importedConstant(
  source: ts.SourceFile,
  name: string,
  scripts: ScriptIndex,
  seen: Set<string>
): ts.Expression | undefined {
  for (const statement of source.statements) {
    if (!ts.isImportDeclaration(statement) && !ts.isExportDeclaration(statement)) continue;
    const from = ts.isImportDeclaration(statement)
      ? statement.importClause?.namedBindings
      : statement.exportClause;
    const specifier = statement.moduleSpecifier;
    if (
      from === undefined ||
      !(ts.isNamedImports(from) || ts.isNamedExports(from)) ||
      specifier === undefined ||
      !ts.isStringLiteral(specifier)
    ) {
      continue;
    }
    const element = from.elements.find((each) => each.name.text === name);
    if (element === undefined) continue;
    const target = scripts.imported(source.fileName, specifier.text);
    const original = (element.propertyName ?? element.name).text;
    const key = `${target?.fileName}\0${original}`;
    if (target === undefined || seen.has(key)) return undefined;
    seen.add(key);
    return constantOf(target, original) ?? importedConstant(target, original, scripts, seen);
  }
  return undefined;
}

/** The expression a name, or a member of a `const` object or array, stands for: followed through
 *  the `const` bindings of its file and, with `scripts`, the named imports among the run's
 *  scripts. Undefined where it stands for anything the source does not write down. */
function resolved(
  value: ts.Expression,
  scripts: ScriptIndex | undefined,
  seen: Set<string>
): ts.Expression | undefined {
  const node = bare(value);
  if (ts.isIdentifier(node)) {
    const source = node.getSourceFile();
    const key = `${source.fileName}\0${node.text}`;
    if (seen.has(key)) return undefined;
    seen.add(key);
    const local = constantOf(source, node.text);
    if (local !== undefined) return local;
    return scripts === undefined ? undefined : importedConstant(source, node.text, scripts, seen);
  }
  if (ts.isPropertyAccessExpression(node) || ts.isElementAccessExpression(node)) {
    const holder = resolved(node.expression, scripts, seen);
    const container = holder === undefined ? undefined : bare(holder);
    if (container === undefined) return undefined;
    const key = ts.isPropertyAccessExpression(node)
      ? node.name.text
      : ts.isStringLiteralLike(bare(node.argumentExpression)) ||
          ts.isNumericLiteral(bare(node.argumentExpression))
        ? (bare(node.argumentExpression) as ts.StringLiteralLike | ts.NumericLiteral).text
        : undefined;
    if (key === undefined) return undefined;
    if (ts.isArrayLiteralExpression(container)) return container.elements[Number(key)];
    if (!ts.isObjectLiteralExpression(container)) return undefined;
    for (const property of container.properties) {
      const name = property.name;
      const named =
        name !== undefined &&
        (ts.isIdentifier(name) || ts.isStringLiteral(name) || ts.isNumericLiteral(name)) &&
        name.text === key;
      if (named && ts.isPropertyAssignment(property)) return property.initializer;
      if (named && ts.isShorthandPropertyAssignment(property)) return property.name;
    }
  }
  return undefined;
}

/** The values of a `const` object or array, where each entry is written down: a table a keyed read
 *  (`PADS[k]`) chooses from at runtime. */
function tableValues(container: ts.Expression): ts.Expression[] | undefined {
  if (ts.isArrayLiteralExpression(container)) {
    return container.elements.every((element) => !ts.isSpreadElement(element))
      ? [...container.elements]
      : undefined;
  }
  if (!ts.isObjectLiteralExpression(container)) return undefined;
  const values: ts.Expression[] = [];
  for (const property of container.properties) {
    if (ts.isPropertyAssignment(property)) values.push(property.initializer);
    else if (ts.isShorthandPropertyAssignment(property)) values.push(property.name);
    else return undefined;
  }
  return values;
}

const CHOICE = [
  ts.SyntaxKind.BarBarToken,
  ts.SyntaxKind.QuestionQuestionToken,
  ts.SyntaxKind.AmpersandAmpersandToken,
];
const ARITHMETIC = [
  ts.SyntaxKind.PlusToken,
  ts.SyntaxKind.MinusToken,
  ts.SyntaxKind.AsteriskToken,
  ts.SyntaxKind.SlashToken,
  ts.SyntaxKind.PercentToken,
];

/** Whether `value` clears a style rather than setting one: an empty string, `null` or
 *  `undefined`, which leave the property to the stylesheet. */
function clears(value: ts.Expression): boolean {
  const node = bare(value);
  return (
    (ts.isStringLiteralLike(node) && node.text.trim() === "") ||
    node.kind === ts.SyntaxKind.NullKeyword ||
    (ts.isIdentifier(node) && node.text === "undefined")
  );
}

/** Whether the branches of a choice set a design value: each one does or clears the style, and
 *  one sets it. */
const choosesDesign = (
  branches: readonly ts.Expression[],
  scripts: ScriptIndex | undefined,
  seen: Set<string>
) =>
  branches.some((branch) => !clears(branch)) &&
  branches.every((branch) => clears(branch) || isDesignValue(branch, scripts, seen));

/**
 * Whether a style write's value is a design value, which the rules count, rather than a reading of
 * the page (a measured height, a position, a depth from data), which they do not, told apart by
 * where the value comes from: a literal; a template whose substitutions are design values; a
 * choice (`?:`, `||`, `??`) whose branches are, or clear the style; arithmetic, a sign or a
 * parenthesis on design values; a name a `const` binds to one, in the same file or, with
 * `scripts`, in a module among the run's scripts that the file imports it from; or a member of a
 * `const` object or array, by its name, or by a key chosen at runtime where every entry is one.
 * A value that clears the style (`""`, `null`, `undefined`) is none, and any other expression
 * computes its value from what the page holds.
 */
export function isDesignValue(
  value: ts.Expression,
  scripts?: ScriptIndex,
  seen = new Set<string>()
): boolean {
  const node = bare(value);
  if (clears(node)) return false;
  if (ts.isStringLiteralLike(node) || ts.isNumericLiteral(node)) return true;
  if (ts.isPrefixUnaryExpression(node)) return isDesignValue(node.operand, scripts, seen);
  if (ts.isTemplateExpression(node)) {
    return node.templateSpans.every((span) => isDesignValue(span.expression, scripts, seen));
  }
  if (ts.isConditionalExpression(node)) {
    return choosesDesign([node.whenTrue, node.whenFalse], scripts, seen);
  }
  if (ts.isBinaryExpression(node) && CHOICE.includes(node.operatorToken.kind)) {
    return choosesDesign([node.left, node.right], scripts, seen);
  }
  if (ts.isBinaryExpression(node) && ARITHMETIC.includes(node.operatorToken.kind)) {
    return isDesignValue(node.left, scripts, seen) && isDesignValue(node.right, scripts, seen);
  }
  if (
    ts.isIdentifier(node) ||
    ts.isPropertyAccessExpression(node) ||
    ts.isElementAccessExpression(node)
  ) {
    // Each path through the bindings keeps its own record of the names it followed, so a name
    // read twice side by side (`GAP + GAP`) is read twice, and a cycle ends.
    const path = new Set(seen);
    const target = resolved(node, scripts, path);
    if (target !== undefined) return isDesignValue(target, scripts, path);
    if (ts.isElementAccessExpression(node)) {
      const tablePath = new Set(seen);
      const holder = resolved(node.expression, scripts, tablePath);
      const values = holder === undefined ? undefined : tableValues(bare(holder));
      return (
        values !== undefined &&
        values.length > 0 &&
        values.every((entry) => isDesignValue(entry, scripts, tablePath))
      );
    }
  }
  return false;
}
