import ts from "typescript";
import { UI_ACTION_CONTROL_MODULES } from "./ui-rules";

export interface ValueOrigin {
  readonly specifier: string;
  readonly name: string;
  readonly registry?: boolean;
}

export type ValueOriginResolver = (
  source: ts.SourceFile,
  parts: readonly string[],
  at: ts.Node
) => ValueOrigin | undefined;

const rootControls = new Map(
  Object.values(UI_ACTION_CONTROL_MODULES).flatMap((module) =>
    module.root ? module.names.map((name) => [name, module] as const) : []
  )
);

function rowFragment(origin: ValueOrigin | undefined): boolean {
  return (
    origin?.name === "RowFragment" &&
    (origin.specifier === "@legion/design" || origin.specifier === "@legion/design/components/Row")
  );
}

function controlModule(origin: ValueOrigin | undefined) {
  if (origin === undefined || origin.registry) return undefined;
  if (origin.specifier === "@legion/design") return rootControls.get(origin.name);
  if (!origin.specifier.startsWith("@legion/design/components/")) return undefined;
  const name = origin.specifier.slice("@legion/design/components/".length);
  const module = UI_ACTION_CONTROL_MODULES[name === "forms" ? "forms/Link" : name];
  return module?.names.includes(origin.name) ? module : undefined;
}

function actionControl(origin: ValueOrigin | undefined): boolean {
  return controlModule(origin) !== undefined;
}

function tooltip(origin: ValueOrigin | undefined): boolean {
  return (
    origin?.registry !== true &&
    origin?.name === "Tooltip" &&
    (origin.specifier === "@legion/design" ||
      origin.specifier === "@legion/design/components/Tooltip")
  );
}

const tooltipProps = new Set([
  "children",
  "content",
  "disabled",
  "delay",
  "open",
  "defaultOpen",
  "onOpenChange",
  "keyboardOwner",
  "keyboardOwnerActive",
  "contributorId",
  "keepTrigger",
  "key",
]);

function parts(node: ts.Node): string[] | undefined {
  if (ts.isIdentifier(node)) return [node.text];
  if (ts.isPropertyAccessExpression(node)) {
    const head = parts(node.expression);
    return head && [...head, node.name.text];
  }
  return undefined;
}

function attribute(opening: ts.JsxOpeningLikeElement, name: string): ts.JsxAttribute | undefined {
  return opening.attributes.properties.find(
    (entry): entry is ts.JsxAttribute => ts.isJsxAttribute(entry) && entry.name.getText() === name
  );
}

/** Binding a single source needs no dependency program, library or type checking. */
function localChecker(source: ts.SourceFile): ts.TypeChecker {
  const options: ts.CompilerOptions = {
    noLib: true,
    noResolve: true,
    types: [],
    jsx: ts.JsxEmit.Preserve,
  };
  const host = ts.createCompilerHost(options, true);
  host.getSourceFile = (file) => (file === source.fileName ? source : undefined);
  host.fileExists = (file) => file === source.fileName;
  host.readFile = (file) => (file === source.fileName ? source.text : undefined);
  return ts.createProgram([source.fileName], options, host).getTypeChecker();
}

export function inspectCompoundActions(
  source: ts.SourceFile,
  resolve: ValueOriginResolver,
  report: (node: ts.Node, what: string) => void
): void {
  let checker: ts.TypeChecker | undefined;
  const bound = () => (checker ??= localChecker(source));
  const refuse = (node: ts.Node, reason: string) => report(node, `compound actions ${reason}`);
  const origin = (
    node: ts.Node,
    members: readonly string[] = [],
    seen = new Set<ts.Node>()
  ): ValueOrigin | undefined => {
    if (seen.has(node)) return undefined;
    seen.add(node);
    if (
      ts.isParenthesizedExpression(node) ||
      ts.isAsExpression(node) ||
      ts.isSatisfiesExpression(node) ||
      ts.isNonNullExpression(node)
    ) {
      return origin(node.expression, members, seen);
    }
    if (ts.isPropertyAccessExpression(node))
      return origin(node.expression, [node.name.text, ...members], seen);
    if (!ts.isIdentifier(node)) return undefined;
    const declaration = bound().getSymbolAtLocation(node)?.declarations?.[0];
    if (declaration === undefined) return undefined;
    if (
      ts.isImportSpecifier(declaration) ||
      ts.isNamespaceImport(declaration) ||
      ts.isImportClause(declaration)
    ) {
      return resolve(source, [node.text, ...members], node);
    }
    if (ts.isVariableDeclaration(declaration) && declaration.initializer) {
      return origin(declaration.initializer, members, seen);
    }
    return undefined;
  };
  const openingOf = (node: ts.Node): ts.JsxOpeningLikeElement | undefined => {
    if (
      ts.isParenthesizedExpression(node) ||
      ts.isAsExpression(node) ||
      ts.isSatisfiesExpression(node) ||
      ts.isNonNullExpression(node)
    ) {
      return openingOf(node.expression);
    }
    return ts.isJsxElement(node)
      ? node.openingElement
      : ts.isJsxSelfClosingElement(node)
        ? node
        : undefined;
  };
  const inspectControl = (opening: ts.JsxOpeningLikeElement): void => {
    const renderer = attribute(opening, "render");
    if (renderer) refuse(renderer, "do not accept application renderers on action controls");
  };
  const tooltipControl = (node: ts.Node, opening: ts.JsxOpeningLikeElement): void => {
    for (const prop of opening.attributes.properties) {
      if (ts.isJsxSpreadAttribute(prop)) refuse(prop, "do not accept opaque Tooltip spread props");
      else if (!tooltipProps.has(prop.name.getText()))
        refuse(prop, "do not accept extra Tooltip element or renderer slots");
    }
    const supplied = attribute(opening, "children")?.initializer;
    const inline = ts.isJsxElement(node)
      ? node.children.filter(
          (child) =>
            !(ts.isJsxText(child) && child.text.trim() === "") &&
            !(ts.isJsxExpression(child) && child.expression === undefined)
        )
      : [];
    if ((supplied ? 1 : 0) + inline.length !== 1) {
      refuse(node, "need exactly one foundation action control beneath Tooltip");
      return;
    }
    const child = supplied ?? inline[0];
    const value =
      child && ts.isJsxExpression(child) && !child.dotDotDotToken ? child.expression : child;
    const control = value && openingOf(value);
    if (!control || controlModule(origin(control.tagName))?.nativeTrigger !== true) {
      refuse(
        child ?? node,
        "need a native-forwarding foundation action control beneath Tooltip, not a composite, wrapper, fact or opaque expression"
      );
    } else {
      inspectControl(control);
    }
  };
  const children = (nodes: readonly ts.JsxChild[]): void => {
    for (const node of nodes) {
      if (ts.isJsxText(node) && node.text.trim() === "") continue;
      if (ts.isJsxExpression(node)) {
        if (node.dotDotDotToken) refuse(node, "do not accept spread children");
        else if (node.expression) expression(node.expression);
      } else expression(node);
    }
  };
  const expression = (node: ts.Node): void => {
    if (
      ts.isParenthesizedExpression(node) ||
      ts.isAsExpression(node) ||
      ts.isSatisfiesExpression(node) ||
      ts.isNonNullExpression(node)
    ) {
      expression(node.expression);
      return;
    }
    if (ts.isJsxFragment(node)) {
      children(node.children);
      return;
    }
    if (ts.isConditionalExpression(node)) {
      expression(node.whenTrue);
      expression(node.whenFalse);
      return;
    }
    if (ts.isBinaryExpression(node)) {
      if (node.operatorToken.kind === ts.SyntaxKind.AmpersandAmpersandToken) {
        const left = bound().getTypeAtLocation(node.left);
        const possible = left.isUnion() ? left.types : [left];
        if (
          possible.some(
            (type) =>
              (type.flags &
                (ts.TypeFlags.NumberLike |
                  ts.TypeFlags.BigIntLike |
                  ts.TypeFlags.Any |
                  ts.TypeFlags.Unknown)) !==
              0
          )
        ) {
          refuse(node.left, "need a condition that cannot draw a non-control value");
        }
        expression(node.right);
        return;
      }
      if (
        node.operatorToken.kind === ts.SyntaxKind.BarBarToken ||
        node.operatorToken.kind === ts.SyntaxKind.QuestionQuestionToken
      ) {
        expression(node.left);
        expression(node.right);
        return;
      }
    }
    if (
      node.kind === ts.SyntaxKind.NullKeyword ||
      node.kind === ts.SyntaxKind.FalseKeyword ||
      node.kind === ts.SyntaxKind.TrueKeyword
    )
      return;
    if (
      ts.isIdentifier(node) &&
      node.text === "undefined" &&
      !bound().getSymbolAtLocation(node)?.declarations?.length
    )
      return;
    if (ts.isStringLiteralLike(node) && node.text.trim() === "") return;
    const opening = openingOf(node);
    if (opening) {
      const resolved = origin(opening.tagName);
      if (actionControl(resolved)) {
        inspectControl(opening);
        return;
      }
      if (tooltip(resolved)) {
        tooltipControl(node, opening);
        return;
      }
    }
    refuse(
      node,
      "accept direct foundation controls, not raw elements, facts, application wrappers or opaque renderers"
    );
  };
  const visit = (node: ts.Node): void => {
    if (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) {
      const path = parts(node.tagName);
      if (path && rowFragment(resolve(source, path, node)) && rowFragment(origin(node.tagName))) {
        const place = attribute(node, "place")?.initializer;
        const value = place && ts.isJsxExpression(place) ? place.expression : place;
        const type = value && bound().getTypeAtLocation(value);
        const possible = type?.isUnion() ? type.types : type ? [type] : [];
        const notActions =
          value && ts.isStringLiteralLike(value)
            ? value.text !== "actions"
            : possible.length > 0 &&
              possible.every(
                (candidate) => candidate.isStringLiteral() && candidate.value !== "actions"
              );
        if (!notActions) {
          for (const prop of node.attributes.properties) {
            if (ts.isJsxSpreadAttribute(prop)) refuse(prop, "do not accept opaque spread props");
            else if (!["id", "place", "children", "key"].includes(prop.name.getText()))
              refuse(prop, "do not accept extra element or renderer slots");
          }
          const supplied = attribute(node, "children")?.initializer;
          if (supplied) {
            if (ts.isJsxExpression(supplied) && supplied.expression)
              expression(supplied.expression);
            else expression(supplied);
          }
          if (ts.isJsxOpeningElement(node)) children(node.parent.children);
        }
      }
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
}
