/** Job: bun test cannot say which files of packages/dispatch read a junit report and take values
 *  out of its text, so this rule names each such file, since a second junit reader drifts from
 *  the first.
 *
 *  An item is a code file of `packages/dispatch` that reads junit XML in any of three ways:
 *
 *  - it compares a value with the tag name `testcase`, `testsuite` or `testsuites` (with `===`,
 *    `==`, `!==` or `!=`, or as a `case`), or applies a regular-expression literal that holds
 *    `<testcase` or `<testsuite` to text, directly or through a `const`;
 *  - it calls an XML parser (`parseFromString` with an XML type, `XMLParser`, or a function of
 *    `xml2js`, `sax` or `fast-xml-parser`) and its code names one of those tags, in a literal or
 *    as a name;
 *  - it names a junit report in a string or template literal, Bun's `--reporter=junit` or a path
 *    ending `.xml` (an import's or an export's module specifier names none), and takes values out
 *    of text: it calls an XML parser, applies a regular expression (a literal or a `RegExp`,
 *    directly or through a `const`) to text, or searches text for a tag or an attribute (a
 *    string's `includes`, `indexOf`, `lastIndexOf`, `startsWith`, `endsWith` or one of the
 *    pattern methods below, of a literal that holds `<name`, `name="` or one of those tag names).
 *    The text is not traced to the report: in a file that names the report, a regular expression
 *    applied to any text is enough.
 *
 *  A pattern is applied to text by its own `exec` or `test`, or by a string's `match`, `matchAll`,
 *  `replace`, `replaceAll`, `search` or `split` of it. Its content is the file's path, once
 *  whatever the file holds. Reading a file's text, naming the report with nothing taken out of
 *  text, and building fixture XML read nothing, and neither does a name that only differs in case
 *  (Playwright's `TestCase`). The rule skips this module alone, by its exact path, since its own
 *  code names the tags it looks for; `e2e/__recordings__` and the census's other modules are read
 *  like any file.
 */

import * as ts from "typescript";

import {
  calleeName,
  equalities,
  isCodeFile,
  literalText,
  parseCode,
  perFile,
  type Rule,
  resolveConst,
  someNode,
  withoutWrappers,
} from "../rule";

const ownModule = "packages/dispatch/e2e/tools/census/rules/junit-reader.ts";
const tagNames = new Set(["testcase", "testsuite", "testsuites"]);
const tagWord = /\btest(?:case|suites?)\b/;
const tagPattern = /<test(?:case|suite)/;
/** A literal's text that names a junit report: Bun's flag for it, or an `.xml` file's path. */
const reportName = /--reporter=junit\b|\.xml$/i;
/** A literal's text that names a tag (`<name`, `</name`) or an attribute (`name="`, `name='`). */
const markup = /<\/?[A-Za-z][\w:.-]*|[A-Za-z][\w:.-]*=["']/;
/** The methods a regular expression is applied to text by: its own, and a string's. */
const patternMethods = new Set(["exec", "test"]);
const stringMethods = new Set(["match", "matchAll", "replace", "replaceAll", "search", "split"]);
/** A string's methods that search it for a literal, beside `stringMethods`. */
const searchMethods = new Set(["includes", "indexOf", "lastIndexOf", "startsWith", "endsWith"]);
const xmlModules = new Set(["xml2js", "sax", "fast-xml-parser"]);
/** How many `const` names deep a regular expression or a searched literal is followed. */
const constSteps = 3;

function isTagName(expression: ts.Expression): boolean {
  const text = literalText(withoutWrappers(expression));
  return text !== undefined && tagNames.has(text);
}

function isTagPattern(expression: ts.Expression): boolean {
  const at = resolveConst(expression, constSteps);
  return ts.isRegularExpressionLiteral(at) && tagPattern.test(at.text);
}

/** Whether an expression is a regular expression: a literal, or `RegExp` called or constructed. */
function isPattern(expression: ts.Expression): boolean {
  const at = resolveConst(expression, constSteps);
  if (ts.isRegularExpressionLiteral(at)) return true;
  return (
    (ts.isNewExpression(at) || ts.isCallExpression(at)) &&
    ts.isIdentifier(at.expression) &&
    at.expression.text === "RegExp"
  );
}

/** Whether an expression is a literal that names a tag or an attribute of XML, or a junit tag. */
function namesMarkup(expression: ts.Expression): boolean {
  const text = literalText(resolveConst(expression, constSteps));
  return text !== undefined && (markup.test(text) || tagWord.test(text));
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

/** Whether a node takes values out of text: a regular expression applied to it, or a search of it
 *  for a tag or an attribute. */
function takesValuesOut(node: ts.Node): boolean {
  if (!ts.isCallExpression(node) || !ts.isPropertyAccessExpression(node.expression)) return false;
  const method = node.expression.name.text;
  if (patternMethods.has(method)) return isPattern(node.expression.expression);
  const [argument] = node.arguments;
  if (argument === undefined) return false;
  if (stringMethods.has(method) && isPattern(argument)) return true;
  return (stringMethods.has(method) || searchMethods.has(method)) && namesMarkup(argument);
}

function isLiteralText(
  node: ts.Node
): node is
  | ts.StringLiteral
  | ts.NoSubstitutionTemplateLiteral
  | ts.TemplateHead
  | ts.TemplateMiddle
  | ts.TemplateTail {
  return (
    ts.isStringLiteral(node) ||
    ts.isNoSubstitutionTemplateLiteral(node) ||
    ts.isTemplateHead(node) ||
    ts.isTemplateMiddle(node) ||
    ts.isTemplateTail(node)
  );
}

/** Whether a node is a literal (or a part of a template) that names a junit report, other than a
 *  module specifier. */
function namesReport(node: ts.Node): boolean {
  if (!isLiteralText(node)) return false;
  const { parent } = node;
  const specifies =
    (ts.isImportDeclaration(parent) || ts.isExportDeclaration(parent)) &&
    parent.moduleSpecifier === node;
  return !specifies && reportName.test(node.text);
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
  return isLiteralText(node) && tagWord.test(node.text);
}

export const rule: Rule = {
  id: "junit-reader",
  summary:
    "a file of packages/dispatch that reads junit XML and takes values out of it, by its path",
  reads: ["dispatch-code"],
  counts: false,
  find: perFile((file) => {
    if (file.path === ownModule || !isCodeFile(file.path)) return [];
    const source = parseCode(file);
    if (someNode(source, readsTags)) return [file.path];
    const parsers = xmlParserNames(source);
    const parses = (node: ts.Node): boolean => parsesXml(node, parsers);
    if (someNode(source, parses) && someNode(source, namesTag)) return [file.path];
    const readsReport =
      someNode(source, namesReport) &&
      someNode(source, (node) => parses(node) || takesValuesOut(node));
    return readsReport ? [file.path] : [];
  }),
};
