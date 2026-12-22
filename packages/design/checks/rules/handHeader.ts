import ts from "typescript";
import type { DesignRule } from "../rule";
import { attributeOf, literal, literalText } from "../typescript";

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
  SessionName: true,
  AskAsker: true,
  Time: true,
  Timestamp: true,
  time: true,
};
const ACTIONS = {
  button: true,
  Button: true,
  IconButton: true,
  CopyButton: true,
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

const rule: DesignRule = {
  says: "draw the header with CardHeader or Row from @legion/design/compositions",
  script(source) {
    if (!ts.isSourceFile(source) || /(?:^|\/)packages\/design\/src\//.test(source.fileName))
      return [];
    const aliases = new Map<string, string>();
    const namespaces = new Set<string>();
    for (const statement of source.statements) {
      if (!ts.isImportDeclaration(statement) || statement.importClause?.isTypeOnly) continue;
      const bindings = statement.importClause?.namedBindings;
      if (bindings === undefined) continue;
      if (ts.isNamedImports(bindings)) {
        for (const specifier of bindings.elements) {
          if (!specifier.isTypeOnly)
            aliases.set(specifier.name.text, (specifier.propertyName ?? specifier.name).text);
        }
      } else if (literal(statement.moduleSpecifier)?.startsWith("@legion/design/") === true) {
        namespaces.add(bindings.name.text);
      }
    }

    function tagName(tag: ts.JsxTagNameExpression): string {
      if (ts.isIdentifier(tag)) return aliases.get(tag.text) ?? tag.text;
      if (
        ts.isPropertyAccessExpression(tag) &&
        ts.isIdentifier(tag.expression) &&
        namespaces.has(tag.expression.text)
      )
        return tag.name.text;
      return "";
    }

    function isHandHeader(element: ts.JsxElement): boolean {
      let title = false;
      let heading = roleOf(element.openingElement) === "heading";
      let form = false;
      let action = false;
      const collect = (node: ts.Node) => {
        if ((title && form) || (heading && action)) return;
        if (ts.isJsxElement(node) || ts.isJsxSelfClosingElement(node)) {
          const opening = ts.isJsxElement(node) ? node.openingElement : node;
          const name = tagName(opening.tagName);
          const role = roleOf(opening);
          if (
            name === "header" ||
            Object.hasOwn(COMPOSITIONS, name) ||
            name === "nav" ||
            role === "navigation"
          )
            return;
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
        if (!ts.isFunctionLike(node)) ts.forEachChild(node, collect);
      };
      element.children.forEach(collect);
      return (title && form) || (heading && action);
    }

    const findings: { at: ts.Node; text: string }[] = [];
    const visit = (node: ts.Node) => {
      if (ts.isJsxElement(node)) {
        const opening = node.openingElement;
        const name = tagName(opening.tagName);
        if (Object.hasOwn(COMPOSITIONS, name)) return;
        if ((name === "header" || roleOf(opening) === "heading") && isHandHeader(node)) {
          findings.push({ at: opening, text: "card header drawn by hand" });
          return;
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(source);
    return findings;
  },
};

export default rule;
