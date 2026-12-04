/** Job: bun test cannot say which files of packages/dispatch parse a junit XML file of their own,
 *  so this rule names each such file, since a second junit parser drifts from the first.
 *
 *  An item is a code file of `packages/dispatch` whose code parses junit XML: it compares a value
 *  with the tag name `testcase`, `testsuite` or `testsuites` (with `===`, `==`, `!==` or `!=`, or
 *  as a `case`); or it applies a regular-expression literal that holds `<testcase` or `<testsuite`
 *  to text (its `exec` or `test`, or a string's `match`, `matchAll`, `replace`, `replaceAll`,
 *  `search` or `split` of it), directly or through a `const`; or it calls an XML parser
 *  (`parseFromString` with an XML type, `XMLParser`, or a function of `xml2js`, `sax` or
 *  `fast-xml-parser`) and its code names one of those tags, in a literal or as a name. Its content
 *  is the file's path, once whatever the file holds. Reading a file's text, naming the report
 *  (`"junit.xml"`, `--reporter=junit`) and building fixture XML parse nothing, and neither does a
 *  name that only differs in case (Playwright's `TestCase`). The rule skips this module alone, by
 *  its exact path, since its own code names the tags it looks for; `e2e/__recordings__` and the
 *  census's other modules are read like any file.
 */

import * as ts from "typescript";

import {
  calleeName,
  constValue,
  isCodeFile,
  literalText,
  parseCode,
  perFile,
  type Rule,
  someNode,
  withoutWrappers,
} from "../rule";

const ownModule = "packages/dispatch/e2e/tools/census/rules/junit-reader.ts";
const tagNames = new Set(["testcase", "testsuite", "testsuites"]);
const tagWord = /\btest(?:case|suites?)\b/;
const tagPattern = /<test(?:case|suite)/;
const equalities = new Set([
  ts.SyntaxKind.EqualsEqualsEqualsToken,
  ts.SyntaxKind.EqualsEqualsToken,
  ts.SyntaxKind.ExclamationEqualsEqualsToken,
  ts.SyntaxKind.ExclamationEqualsToken,
]);
/** The methods a regular expression is applied to text by: its own, and a string's. */
const patternMethods = new Set(["exec", "test"]);
const stringMethods = new Set(["match", "matchAll", "replace", "replaceAll", "search", "split"]);
const xmlModules = new Set(["xml2js", "sax", "fast-xml-parser"]);
/** How many `const` names deep a regular expression is followed. */
const constSteps = 3;

function isTagName(expression: ts.Expression): boolean {
  const text = literalText(withoutWrappers(expression));
  return text !== undefined && tagNames.has(text);
}

function isTagPattern(expression: ts.Expression, left = constSteps): boolean {
  const at = withoutWrappers(expression);
  if (ts.isRegularExpressionLiteral(at)) return tagPattern.test(at.text);
  if (!ts.isIdentifier(at) || left === 0) return false;
  const value = constValue(at);
  return value !== undefined && isTagPattern(value, left - 1);
}

/** Whether a node compares a value with a tag name, or applies a tag's pattern to text. */
function readsTags(node: ts.Node): boolean {
  if (ts.isBinaryExpression(node) && equalities.has(node.operatorToken.kind)) {
    return isTagName(node.left) || isTagName(node.right);
  }
  if (ts.isCaseClause(node)) return isTagName(node.expression);
  if (!ts.isCallExpression(node) || !ts.isPropertyAccessExpression(node.expression)) return false;
  const method = node.expression.name.text;
  if (patternMethods.has(method)) return isTagPattern(node.expression.expression);
  const [pattern] = node.arguments;
  return stringMethods.has(method) && pattern !== undefined && isTagPattern(pattern);
}

/** The names a file imports from an XML parser's module. */
function xmlParserNames(source: ts.SourceFile): Set<string> {
  const names = new Set<string>();
  for (const statement of source.statements) {
    if (!ts.isImportDeclaration(statement) || !ts.isStringLiteral(statement.moduleSpecifier))
      continue;
    if (!xmlModules.has(statement.moduleSpecifier.text)) continue;
    const clause = statement.importClause;
    if (clause?.name !== undefined) names.add(clause.name.text);
    const bindings = clause?.namedBindings;
    if (bindings !== undefined && ts.isNamespaceImport(bindings)) names.add(bindings.name.text);
    if (bindings !== undefined && ts.isNamedImports(bindings)) {
      for (const element of bindings.elements) names.add(element.name.text);
    }
  }
  return names;
}

/** The name an expression starts from: `xml2js` for `xml2js.parseStringPromise`. */
function rootName(expression: ts.Expression): string | undefined {
  let at = withoutWrappers(expression);
  while (ts.isPropertyAccessExpression(at) || ts.isCallExpression(at)) {
    at = withoutWrappers(at.expression);
  }
  return ts.isIdentifier(at) ? at.text : undefined;
}

/** Whether a node calls an XML parser. */
function parsesXml(node: ts.Node, parsers: ReadonlySet<string>): boolean {
  if (!ts.isCallExpression(node) && !ts.isNewExpression(node)) return false;
  const name = calleeName(node);
  if (name === "parseFromString") {
    const type = node.arguments?.[1];
    const text = type === undefined ? undefined : literalText(withoutWrappers(type));
    return text !== undefined && /xml$/i.test(text);
  }
  if (name === "XMLParser") return true;
  const root = rootName(node.expression);
  return root !== undefined && (parsers.has(root) || xmlModules.has(root));
}

/** Whether a node names a junit tag: a literal (or a part of a template) holding one, or a name
 *  that is one. */
function namesTag(node: ts.Node): boolean {
  if (ts.isIdentifier(node)) return tagNames.has(node.text);
  return (
    (ts.isStringLiteral(node) ||
      ts.isNoSubstitutionTemplateLiteral(node) ||
      ts.isTemplateHead(node) ||
      ts.isTemplateMiddle(node) ||
      ts.isTemplateTail(node)) &&
    tagWord.test(node.text)
  );
}

export const rule: Rule = {
  id: "junit-reader",
  summary: "a file of packages/dispatch whose code parses junit XML, by its path",
  reads: ["dispatch-code"],
  counts: false,
  find: perFile((file) => {
    if (file.path === ownModule || !isCodeFile(file.path)) return [];
    const source = parseCode(file);
    if (someNode(source, readsTags)) return [file.path];
    const parsers = xmlParserNames(source);
    const parses = someNode(source, (node) => parsesXml(node, parsers));
    return parses && someNode(source, namesTag) ? [file.path] : [];
  }),
};
