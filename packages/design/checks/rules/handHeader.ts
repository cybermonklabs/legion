import ts from "typescript";
import type { DesignRule } from "../rule";
import { attributeOf, bare, literal, literalText } from "../typescript";

const FORMS = {
  IssueLink: true,
  IssueUnit: true,
  Priority: true,
  PriorityControl: true,
  IssuePriorityLine: true,
  Urgency: true,
  UrgencyWord: true,
  UrgencyHeadWord: true,
  Kind: true,
  KindLabel: true,
  KindMark: true,
  Status: true,
  StatusGlyph: true,
  Person: true,
  AgentName: true,
  AskAgent: true,
  SessionName: true,
  AskAsker: true,
  Time: true,
  Timestamp: true,
  time: true,
};
const PEOPLE = { Person: true, AgentName: true, AskAgent: true, AskAsker: true, SessionName: true };
const TIMES = { Time: true, Timestamp: true, time: true };
const PERSON = 1;
const TIME = 2;
const PAIR = PERSON | TIME;
const REPORTED = 4;
const ACTIONS = {
  button: true,
  Button: true,
  IconButton: true,
  CopyButton: true,
  CopyWordsButton: true,
  CopyRefButton: true,
  PinButton: true,
  MenuTrigger: true,
  RefusableButton: true,
  SplitButton: true,
  AskMoreMenu: true,
};
const COMPOSITIONS = { CardHeader: true, Row: true };
const LEVEL_HEADING = /^h[1-6]$/;
const TITLE_VALUE = /(?:^|\.)(?:title|issueTitle|heading)$/;

function roleOf(opening: ts.JsxOpeningElement | ts.JsxSelfClosingElement): string | undefined {
  const value = attributeOf(opening, "role")?.initializer;
  return value && ts.isJsxExpression(value) ? literalText(value.expression) : literal(value);
}

function renderFunction(node: ts.Node): ts.Node | undefined {
  for (let parent = node.parent; parent !== undefined; parent = parent.parent) {
    if (!ts.isFunctionLike(parent)) continue;
    let expression: ts.Node = parent;
    while (ts.isParenthesizedExpression(expression.parent)) expression = expression.parent;
    if (ts.isCallExpression(expression.parent) && expression.parent.expression !== expression)
      continue;
    return parent;
  }
  return undefined;
}

const rule: DesignRule = {
  says: "draw the header with CardHeader or Row from @legion/design/compositions",
  typedScript(source, checker) {
    if (/(?:^|\/)packages\/design\/src\//.test(source.fileName)) return [];

    function binding(name: ts.Identifier) {
      return checker.getSymbolAtLocation(name)?.declarations?.[0];
    }

    function tagName(tag: ts.JsxTagNameExpression) {
      if (ts.isIdentifier(tag)) {
        const declaration = binding(tag);
        if (declaration !== undefined && ts.isImportSpecifier(declaration)) {
          const clause = declaration.parent.parent;
          if (declaration.isTypeOnly || clause.isTypeOnly) return { name: "", composition: false };
          const name = (declaration.propertyName ?? declaration.name).text;
          const module = literal(clause.parent.moduleSpecifier) ?? "";
          return {
            name,
            composition:
              Object.hasOwn(COMPOSITIONS, name) && /^@legion\/design(?:\/|$)/.test(module),
          };
        }
        const shadowed =
          declaration !== undefined &&
          (ts.isParameter(declaration) || ts.isBindingElement(declaration));
        return { name: shadowed ? "" : tag.text, composition: false };
      }
      if (ts.isPropertyAccessExpression(tag) && ts.isIdentifier(tag.expression)) {
        const declaration = binding(tag.expression);
        if (
          declaration !== undefined &&
          ts.isNamespaceImport(declaration) &&
          !declaration.parent.isTypeOnly &&
          /^@legion\/design(?:\/|$)/.test(literal(declaration.parent.parent.moduleSpecifier) ?? "")
        ) {
          const name = tag.name.text;
          return { name, composition: Object.hasOwn(COMPOSITIONS, name) };
        }
      }
      return { name: "", composition: false };
    }

    const findings = new Map<ts.Node, { at: ts.Node; text: string }>();
    const report = (at: ts.JsxOpeningElement) => {
      findings.set(at, { at, text: "card header drawn by hand" });
    };
    const resolving = new Set<ts.VariableDeclaration>();

    function attribution(node: ts.Node): number {
      if (ts.isJsxElement(node) || ts.isJsxSelfClosingElement(node)) {
        const opening = ts.isJsxElement(node) ? node.openingElement : node;
        const { name, composition } = tagName(opening.tagName);
        if (composition) return 0;
        let forms = Object.hasOwn(PEOPLE, name) ? PERSON : Object.hasOwn(TIMES, name) ? TIME : 0;
        if (ts.isJsxElement(node)) {
          for (const child of node.children) forms |= attribution(child);
          if ((forms & (PAIR | REPORTED)) === PAIR) {
            report(node.openingElement);
            forms |= REPORTED;
          }
        }
        return forms;
      }
      if (ts.isJsxExpression(node))
        return node.expression === undefined ? 0 : attribution(node.expression);
      if (ts.isIdentifier(node)) {
        if (ts.isPropertyAccessExpression(node.parent) && node.parent.name === node) return 0;
        const declaration = binding(node);
        const scope = renderFunction(node);
        if (
          declaration === undefined ||
          !ts.isVariableDeclaration(declaration) ||
          declaration.initializer === undefined ||
          (declaration.parent.flags & ts.NodeFlags.Const) === 0 ||
          scope === undefined ||
          renderFunction(declaration) !== scope ||
          resolving.has(declaration)
        ) {
          return 0;
        }
        resolving.add(declaration);
        const forms = attribution(declaration.initializer);
        resolving.delete(declaration);
        return forms;
      }
      if (ts.isConditionalExpression(node))
        return attribution(node.whenTrue) | attribution(node.whenFalse);
      if (ts.isBinaryExpression(node)) {
        switch (node.operatorToken.kind) {
          case ts.SyntaxKind.AmpersandAmpersandToken:
            return attribution(node.right);
          case ts.SyntaxKind.BarBarToken:
          case ts.SyntaxKind.QuestionQuestionToken:
            return attribution(node.left) | attribution(node.right);
          default:
            return 0;
        }
      }
      if (ts.isCallExpression(node)) {
        let forms = 0;
        for (const arg of node.arguments) {
          const value = bare(arg);
          if (ts.isArrowFunction(value) || ts.isFunctionExpression(value)) {
            const body = value.body;
            if (ts.isBlock(body)) {
              const returns = (child: ts.Node): void => {
                if (ts.isReturnStatement(child) && child.expression !== undefined)
                  forms |= attribution(child.expression);
                else if (!ts.isFunctionLike(child)) ts.forEachChild(child, returns);
              };
              returns(body);
            } else forms |= attribution(body);
          } else forms |= attribution(value);
        }
        return forms;
      }
      let forms = 0;
      if (!ts.isFunctionLike(node))
        ts.forEachChild(node, (child) => {
          forms |= attribution(child);
        });
      return forms;
    }

    function isHandHeader(element: ts.JsxElement): boolean {
      let title = false;
      let heading =
        roleOf(element.openingElement) === "heading" ||
        LEVEL_HEADING.test(tagName(element.openingElement.tagName).name);
      let form = false;
      let action = false;
      const collect = (node: ts.Node) => {
        if ((title && form) || (heading && action)) return;
        if (ts.isJsxElement(node) || ts.isJsxSelfClosingElement(node)) {
          const opening = ts.isJsxElement(node) ? node.openingElement : node;
          const { name, composition } = tagName(opening.tagName);
          const role = roleOf(opening);
          if (name === "header" || composition || name === "nav" || role === "navigation") return;
          if (Object.hasOwn(FORMS, name)) {
            form = true;
            if (attributeOf(opening, "title") !== undefined) title = true;
            return;
          }
          if (Object.hasOwn(ACTIONS, name) || role === "button") {
            action = true;
            return;
          }
          if (LEVEL_HEADING.test(name) || role === "heading") {
            title = true;
            heading = true;
          }
          if (ts.isJsxElement(node)) node.children.forEach(collect);
          return;
        }
        if (ts.isJsxText(node)) {
          if (node.text.trim() !== "") title = true;
          return;
        }
        if (ts.isJsxExpression(node) && node.expression !== undefined) {
          const expression = node.expression;
          if (literalText(expression)?.trim() || TITLE_VALUE.test(expression.getText()))
            title = true;
        }
        if (ts.isCallExpression(node)) {
          for (const argument of node.arguments) {
            const value = bare(argument);
            if (ts.isArrowFunction(value) || ts.isFunctionExpression(value)) collect(value.body);
            else collect(value);
          }
          return;
        }
        if (!ts.isFunctionLike(node)) ts.forEachChild(node, collect);
      };
      element.children.forEach(collect);
      return (title && form) || (heading && action);
    }

    const visit = (node: ts.Node, nestedInJsx = false, nestedInHeader = false): void => {
      if (ts.isJsxElement(node)) {
        const opening = node.openingElement;
        const { name, composition } = tagName(opening.tagName);
        if (composition) return;
        if (!nestedInJsx) attribution(node);
        const semantic =
          !nestedInHeader &&
          (name === "header" || roleOf(opening) === "heading" || LEVEL_HEADING.test(name)) &&
          isHandHeader(node);
        if (semantic) report(opening);
        for (const child of node.children) visit(child, true, nestedInHeader || semantic);
        for (const prop of opening.attributes.properties)
          visit(prop, false, nestedInHeader || semantic);
        return;
      }
      ts.forEachChild(node, (child) => visit(child, nestedInJsx, nestedInHeader));
    };
    visit(source);
    return findings.values();
  },
};

export default rule;
