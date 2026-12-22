import ts from "typescript";
import type { DesignRule } from "../rule";
import { bare } from "../typescript";

const DESIGN_SOURCE = /(?:^|\/)packages\/design\/src\//;
const REACT_PACKAGE = /(?:^|\/)node_modules\/(?:@types\/)?react\//;
const COMPONENT_NAME = /^[A-Z]/;

const fromReact = (node: ts.Node) => REACT_PACKAGE.test(node.getSourceFile().fileName);

function isReactNodeSymbol(symbol: ts.Symbol | undefined): boolean {
  const name = symbol?.getName();
  if (name === "ReactNode" || name === "ReactElement" || name === "ReactPortal") {
    return symbol?.declarations?.some(fromReact) === true;
  }
  return (
    name === "Element" &&
    symbol?.declarations?.some(
      (at) =>
        fromReact(at) &&
        ts.isModuleBlock(at.parent) &&
        ts.isModuleDeclaration(at.parent.parent) &&
        at.parent.parent.name.text === "JSX"
    ) === true
  );
}

/** Require React's type, not assignability to ReactNode: a plain string or number is valid data. */
function isNode(type: ts.Type, checker: ts.TypeChecker, seen: Set<ts.Type>): boolean {
  if (seen.has(type)) return false;
  seen.add(type);
  if (isReactNodeSymbol(type.aliasSymbol) || isReactNodeSymbol(type.getSymbol())) return true;
  if (type.isUnionOrIntersection()) {
    return type.types.some((part) => isNode(part, checker, seen));
  }
  // TypeParameter has the same structure as Type, so the negative branch must not narrow it.
  const isParameter: boolean = type.isTypeParameter();
  if (isParameter) {
    const constraint = checker.getBaseConstraintOfType(type);
    return constraint !== undefined && isNode(constraint, checker, seen);
  }
  if (checker.isArrayType(type) || checker.isTupleType(type)) {
    const item = type.getNumberIndexType();
    return item !== undefined && isNode(item, checker, seen);
  }
  return (
    type.isClassOrInterface() &&
    checker.getBaseTypes(type).some((base) => isNode(base, checker, seen))
  );
}

function isFree(type: ts.Type, checker: ts.TypeChecker): boolean {
  const seen = new Set<ts.Type>();
  if (isNode(type, checker, seen)) return true;
  // A union's callable signatures omit callbacks when another arm is not callable.
  const arms = type.isUnion() ? type.types : [type];
  return arms.some((arm) =>
    arm.getCallSignatures().some((signature) => isNode(signature.getReturnType(), checker, seen))
  );
}

function isReactWrapper(expression: ts.Expression, checker: ts.TypeChecker): boolean {
  if (!ts.isCallExpression(expression)) return false;
  const at = checker.getResolvedSignature(expression)?.getDeclaration();
  return (
    at !== undefined &&
    ts.isFunctionDeclaration(at) &&
    (at.name?.text === "memo" || at.name?.text === "forwardRef") &&
    fromReact(at)
  );
}

function isReactComponentSignature(signature: ts.Signature): boolean {
  const at = signature.getDeclaration();
  const parent = at?.parent;
  return (
    parent !== undefined &&
    ts.isInterfaceDeclaration(parent) &&
    (parent.name.text === "FunctionComponent" || parent.name.text === "ExoticComponent") &&
    fromReact(parent)
  );
}

function isReactClass(type: ts.Type): boolean {
  const symbol = type.getSymbol();
  const name = symbol?.getName();
  return (
    ((name === "Component" || name === "PureComponent") &&
      symbol?.declarations?.some(fromReact) === true) ||
    (type.getBaseTypes()?.some(isReactClass) ?? false)
  );
}

const rule: DesignRule = {
  says: "use a typed value or children instead of a free element",
  typedScript(source, checker) {
    if (DESIGN_SOURCE.test(source.fileName)) return [];
    const found: { at: ts.Node; text: string }[] = [];
    const checkProps = (type: ts.Type, component: ts.Node, seenProps = new Set<ts.Type>()) => {
      if (seenProps.has(type)) return;
      seenProps.add(type);
      if (type.isUnion()) {
        for (const arm of type.types) checkProps(arm, component, seenProps);
        return;
      }
      for (const prop of type.getProperties()) {
        const name = prop.getName();
        const declarations = prop.declarations;
        if (name === "children" || declarations === undefined) continue;
        if (!isFree(checker.getTypeOfSymbol(prop), checker)) continue;
        for (const at of declarations) {
          // An intersection may merge a node declaration with an unrelated declaration of the
          // same name. Report the declaration whose type supplies the node.
          if (declarations.length === 1 || isFree(checker.getTypeAtLocation(at), checker)) {
            // Keep the property line when it is local; otherwise the component's path decides
            // whether the census holds the finding.
            found.push({ at: at.getSourceFile() === source ? at : component, text: name });
          }
        }
      }
    };

    const checkSignature = (
      signature: ts.Signature,
      component: ts.Node,
      named: boolean,
      wrapped: boolean
    ) => {
      const [props] = signature.parameters;
      if (props === undefined) return;
      if (
        wrapped ||
        isReactComponentSignature(signature) ||
        (named &&
          signature.parameters.length === 1 &&
          isNode(signature.getReturnType(), checker, new Set()))
      ) {
        checkProps(checker.getTypeOfSymbol(props), component);
      }
    };

    const checkExpression = (
      value: ts.Expression,
      binding: ts.Node,
      named: boolean,
      annotated: boolean
    ) => {
      const expression = bare(value);
      const wrapped = isReactWrapper(expression, checker);
      const direct = ts.isArrowFunction(expression) || ts.isFunctionExpression(expression);
      if (!direct && !wrapped && !annotated) return;
      for (const signature of checker.getTypeAtLocation(binding).getCallSignatures()) {
        checkSignature(signature, binding, named && direct, wrapped);
      }
    };

    const visit = (node: ts.Node) => {
      if (
        ts.isFunctionDeclaration(node) &&
        node.body !== undefined &&
        node.parameters.length === 1 &&
        (node.name === undefined || COMPONENT_NAME.test(node.name.text))
      ) {
        const signature = checker.getSignatureFromDeclaration(node);
        if (signature !== undefined) checkSignature(signature, node.name ?? node, true, false);
      } else if (ts.isVariableDeclaration(node) && ts.isIdentifier(node.name)) {
        const named = COMPONENT_NAME.test(node.name.text);
        if (node.initializer !== undefined && (named || node.type !== undefined)) {
          checkExpression(node.initializer, node.name, named, node.type !== undefined);
        }
      } else if (ts.isExportAssignment(node) && !node.isExportEquals) {
        checkExpression(node.expression, node.expression, true, false);
      } else if (ts.isClassLike(node) && node.heritageClauses !== undefined) {
        const type = checker.getTypeAtLocation(node);
        if (isReactClass(type)) {
          const props = type.getProperty("props");
          if (props !== undefined) checkProps(checker.getTypeOfSymbol(props), node.name ?? node);
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(source);
    return found;
  },
};

export default rule;
