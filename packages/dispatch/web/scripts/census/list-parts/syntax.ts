/** The syntax and traversal helpers shared by list-parts analysis and rule families. */
import ts from "typescript";

export {
  attribute,
  declared,
  expressionOf,
  fieldOf,
  functionOf,
  intrinsic,
  literal,
  literalPieces,
  normal,
  opening,
  primitive,
  reference,
  returned,
  unwrapped,
  walk,
  within,
};

function walk(node: ts.Node, visit: (node: ts.Node) => void): void {
  visit(node);
  ts.forEachChild(node, (child) => walk(child, visit));
}
function declared(node: ts.Node): string | undefined {
  if (
    (ts.isFunctionDeclaration(node) ||
      ts.isClassDeclaration(node) ||
      ts.isInterfaceDeclaration(node) ||
      ts.isTypeAliasDeclaration(node) ||
      ts.isEnumDeclaration(node)) &&
    node.name
  )
    return node.name.text;
  if (ts.isVariableDeclaration(node) && ts.isIdentifier(node.name)) return node.name.text;
  if (ts.isBindingElement(node) && ts.isIdentifier(node.name)) {
    let parent: ts.Node = node.parent;
    while (
      ts.isObjectBindingPattern(parent) ||
      ts.isArrayBindingPattern(parent) ||
      ts.isBindingElement(parent)
    )
      parent = parent.parent;
    if (ts.isVariableDeclaration(parent)) return node.name.text;
  }
  return undefined;
}
function opening(node: ts.Node): node is ts.JsxOpeningLikeElement {
  return ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node);
}
/** Whether a JSX tag names an HTML element: lowercase, with no member access. */
function intrinsic(tag: string): boolean {
  return /^[a-z][^.]*$/.test(tag);
}
function attribute(node: ts.JsxOpeningLikeElement, name: string): ts.JsxAttribute | undefined {
  return node.attributes.properties.find(
    (prop): prop is ts.JsxAttribute => ts.isJsxAttribute(prop) && prop.name.getText() === name
  );
}
function expressionOf(attribute: ts.JsxAttribute | undefined): ts.Expression | undefined {
  const init = attribute?.initializer;
  return init && ts.isJsxExpression(init) ? init.expression : init;
}
function unwrapped(node: ts.Node): ts.Node {
  while (
    ts.isParenthesizedExpression(node) ||
    ts.isAsExpression(node) ||
    ts.isNonNullExpression(node) ||
    ts.isSatisfiesExpression(node) ||
    ts.isAwaitExpression(node)
  )
    node = node.expression;
  return node;
}
function literal(node: ts.Node | undefined): string {
  return node && ts.isStringLiteralLike(node) ? node.text : "";
}
/** The field a property access, or an element access with a literal key, reads, or that a
 *  property name (`text` in `{text: …}` or `{text}`) names; undefined where the source computes
 *  it. */
function fieldOf(node: ts.Node): string | undefined {
  if (ts.isIdentifier(node)) return node.text;
  if (ts.isPropertyAccessExpression(node)) return node.name.text;
  const key = ts.isElementAccessExpression(node)
    ? unwrapped(node.argumentExpression)
    : ts.isComputedPropertyName(node)
      ? unwrapped(node.expression)
      : node;
  return ts.isStringLiteralLike(key) || ts.isNumericLiteral(key) ? key.text : undefined;
}
/** The function a value is written as: an arrow or a function expression. */
function functionOf(
  node: ts.Node | undefined
): ts.ArrowFunction | ts.FunctionExpression | undefined {
  const inner = node && unwrapped(node);
  return inner && (ts.isArrowFunction(inner) || ts.isFunctionExpression(inner)) ? inner : undefined;
}
/** What a function returns: its expression body, or the expression of each `return` of its block
 *  body outside the functions nested there. */
function returned(fn: ts.FunctionLikeDeclaration): ts.Expression[] {
  if (!fn.body) return [];
  if (!ts.isBlock(fn.body)) return [fn.body];
  const found: ts.Expression[] = [];
  const returns = (child: ts.Node): void => {
    if (ts.isFunctionLike(child)) return;
    if (ts.isReturnStatement(child) && child.expression) found.push(child.expression);
    ts.forEachChild(child, returns);
  };
  ts.forEachChild(fn.body, returns);
  return found;
}
/** Whether a value is a primitive literal: a string, a template with no substitution, a number, a
 *  boolean, null or undefined. */
function primitive(node: ts.Node): boolean {
  const inner = unwrapped(node);
  return (
    ts.isStringLiteralLike(inner) ||
    ts.isNumericLiteral(inner) ||
    inner.kind === ts.SyntaxKind.TrueKeyword ||
    inner.kind === ts.SyntaxKind.FalseKeyword ||
    inner.kind === ts.SyntaxKind.NullKeyword ||
    (ts.isIdentifier(inner) && inner.text === "undefined")
  );
}
function literalPieces(node: ts.Node | undefined): string {
  const pieces: string[] = [];
  if (node)
    walk(node, (child) => {
      if (
        ts.isStringLiteralLike(child) ||
        ts.isTemplateHead(child) ||
        ts.isTemplateMiddle(child) ||
        ts.isTemplateTail(child)
      )
        pieces.push(child.text);
    });
  return pieces.join(" ");
}
function reference(node: ts.Identifier): boolean {
  const parent = node.parent;
  if (
    (ts.isPropertyAccessExpression(parent) && parent.name === node) ||
    ((ts.isPropertyAssignment(parent) ||
      ts.isPropertySignature(parent) ||
      ts.isMethodDeclaration(parent)) &&
      parent.name === node) ||
    ts.isJsxAttribute(parent) ||
    ts.isJsxClosingElement(parent)
  )
    return false;
  if (ts.isImportSpecifier(parent)) return parent.name === node;
  return true;
}
function normal(text: string): string {
  return text.replace(/\s+/g, " ").trim();
}
function within(node: ts.Node, name: string): boolean {
  for (let parent = node.parent; parent; parent = parent.parent)
    if (declared(parent) === name) return true;
  return false;
}
