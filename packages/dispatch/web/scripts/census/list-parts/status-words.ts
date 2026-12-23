/** Status-word positions: each source of a part's words must stand where the rules accept it,
 *  and a hit names where a source stands otherwise. */
import ts from "typescript";
import { unwrapped } from "../syntax";
import { type ModuleIdentity, moduleKey, named, type Origin, symbolAt } from "./module-identity";
import type { FaultSink } from "./reporting";
import { fieldOf, intrinsic, normal, primitive, reference, walk } from "./syntax";
import type { Part, Signal } from "./table";

export interface StatusWordContext {
  parts: Part[];
  memberParts: Map<string, string[]>;
  allViewFiles: Set<string>;
  owner: Map<string, string>;
  origin: ModuleIdentity["origin"];
  reaches: ModuleIdentity["reaches"];
  functionOf: ModuleIdentity["functionOf"];
  checker: ts.TypeChecker;
  add: FaultSink;
}
export interface StatusWordRules {
  forFile(file: string): (node: ts.Node) => void;
}

/** The operators whose operands a local position accepts: a comparison, `in` and `instanceof`
 *  return a boolean, never the words they read. */
const comparisonOperators = new Set([
  ts.SyntaxKind.EqualsEqualsToken,
  ts.SyntaxKind.EqualsEqualsEqualsToken,
  ts.SyntaxKind.ExclamationEqualsToken,
  ts.SyntaxKind.ExclamationEqualsEqualsToken,
  ts.SyntaxKind.LessThanToken,
  ts.SyntaxKind.LessThanEqualsToken,
  ts.SyntaxKind.GreaterThanToken,
  ts.SyntaxKind.GreaterThanEqualsToken,
  ts.SyntaxKind.InKeyword,
  ts.SyntaxKind.InstanceOfKeyword,
]);
/** Whether an expression cannot return the words it evaluates: a comparison, `in`, `instanceof`,
 *  `!`, `typeof`, `void` or `delete`. */
function verdict(node: ts.Node): boolean {
  return (
    (ts.isBinaryExpression(node) && comparisonOperators.has(node.operatorToken.kind)) ||
    (ts.isPrefixUnaryExpression(node) && node.operator === ts.SyntaxKind.ExclamationToken) ||
    ts.isTypeOfExpression(node) ||
    ts.isVoidExpression(node) ||
    ts.isDeleteExpression(node)
  );
}
/** The operators whose result is one of their operands: `??`, `||` and `&&`. */
const choiceOperators = new Set([
  ts.SyntaxKind.QuestionQuestionToken,
  ts.SyntaxKind.BarBarToken,
  ts.SyntaxKind.AmpersandAmpersandToken,
]);
/** The operators whose result is a number or a string, never a function: `+ - * / %`. */
const arithmeticOperators = new Set([
  ts.SyntaxKind.PlusToken,
  ts.SyntaxKind.MinusToken,
  ts.SyntaxKind.AsteriskToken,
  ts.SyntaxKind.SlashToken,
  ts.SyntaxKind.PercentToken,
]);
/** Whether a binary expression is an assignment: `=` or a compound assignment. A plain boolean,
 *  not a type guard, so a binary expression it rejects keeps its type. */
function assignment(node: ts.BinaryExpression): boolean {
  return (
    node.operatorToken.kind >= ts.SyntaxKind.FirstAssignment &&
    node.operatorToken.kind <= ts.SyntaxKind.LastAssignment
  );
}
/** The topmost node `node` stands for through parentheses around it. */
function whole(node: ts.Node): ts.Node {
  let top = node;
  while (ts.isParenthesizedExpression(top.parent)) top = top.parent;
  return top;
}
/** The JSX attribute whose whole value `node` is, if it is one. */
function attributeOf(node: ts.Node): ts.JsxAttribute | undefined {
  return ts.isJsxExpression(node.parent) &&
    node.parent.expression === node &&
    ts.isJsxAttribute(node.parent.parent)
    ? node.parent.parent
    : undefined;
}
/** The JSX element whose whole child `node` is, if it is one. */
function childOf(node: ts.Node): ts.JsxElement | undefined {
  return ts.isJsxExpression(node.parent) &&
    node.parent.expression === node &&
    ts.isJsxElement(node.parent.parent)
    ? node.parent.parent
    : undefined;
}
/** Whether `node` is the whole value of an attribute of an intrinsic element other than the two
 *  it draws, `children` and `dangerouslySetInnerHTML`: no code of the file reads it. */
function intrinsicAttribute(node: ts.Node): boolean {
  const attribute = attributeOf(node);
  if (!attribute) return false;
  const name = attribute.name.getText();
  return (
    name !== "children" &&
    name !== "dangerouslySetInnerHTML" &&
    intrinsic(attribute.parent.parent.tagName.getText())
  );
}
/** Whether a value, up to parentheses, stands where its result is discarded or read only as a
 *  boolean: a direct operand of a comparison, `in` or `instanceof`, the operand of `!`, `typeof`
 *  or `void`, or a whole expression statement. */
function discarded(value: ts.Node): boolean {
  const parent = value.parent;
  return (
    (ts.isBinaryExpression(parent) && comparisonOperators.has(parent.operatorToken.kind)) ||
    (ts.isPrefixUnaryExpression(parent) && parent.operator === ts.SyntaxKind.ExclamationToken) ||
    ts.isTypeOfExpression(parent) ||
    ts.isVoidExpression(parent) ||
    ts.isExpressionStatement(parent)
  );
}
/** Whether a name a variable statement declares is exported by that statement
 *  (`export const name = …`). */
function exportedByStatement(name: ts.Identifier): boolean {
  return (
    ts.isVariableDeclaration(name.parent) &&
    (ts.getCombinedModifierFlags(name.parent) & ts.ModifierFlags.Export) !== 0
  );
}
/** Whether a name stands inside a type query (`typeof name`, `typeof name.field`, or within one's
 *  type arguments): a type position, which consumes no runtime value. */
function inTypeQuery(name: ts.Identifier): boolean {
  return ts.findAncestor(name, ts.isTypeQueryNode) !== undefined;
}
/** A short name for the place a value stands when `parent` holds it as `child`, where no other
 *  wording names it. */
function placeName(parent: ts.Node, child: ts.Node): string {
  if (ts.isVariableDeclaration(parent))
    return `the initializer of ${normal(parent.name.getText())}`;
  if (ts.isBinaryExpression(parent)) {
    if (assignment(parent))
      return parent.right === child
        ? `an assignment to ${normal(parent.left.getText())}`
        : "an assigned target";
    if (parent.operatorToken.kind === ts.SyntaxKind.CommaToken) return "a comma expression";
    return `an operand of ${parent.operatorToken.getText()}`;
  }
  if (ts.isPrefixUnaryExpression(parent) || ts.isPostfixUnaryExpression(parent))
    return `an operand of ${ts.tokenToString(parent.operator)}`;
  if (ts.isTypeOfExpression(parent)) return "an operand of typeof";
  if (ts.isVoidExpression(parent)) return "an operand of void";
  if (ts.isDeleteExpression(parent)) return "an operand of delete";
  if (ts.isAwaitExpression(parent)) return "an await";
  if (ts.isYieldExpression(parent)) return "a yield";
  if (ts.isReturnStatement(parent)) return "a return";
  if (ts.isArrowFunction(parent)) return "the return of an arrow function";
  if (ts.isThrowStatement(parent)) return "a throw";
  if (ts.isExpressionStatement(parent)) return "a statement";
  if (
    ts.isIfStatement(parent) ||
    ts.isWhileStatement(parent) ||
    ts.isDoStatement(parent) ||
    ts.isForStatement(parent) ||
    ts.isConditionalExpression(parent)
  )
    return "a condition";
  if (ts.isSwitchStatement(parent)) return "a switch";
  if (ts.isCaseClause(parent)) return "a case";
  if (ts.isForOfStatement(parent) || ts.isForInStatement(parent)) return "a loop";
  if (ts.isPropertyDeclaration(parent)) return `the class field ${normal(parent.name.getText())}`;
  if (ts.isParameter(parent) || ts.isBindingElement(parent))
    return `the default of ${normal(parent.name.getText())}`;
  if (ts.isShorthandPropertyAssignment(parent)) return `the default of ${parent.name.text}`;
  if (ts.isComputedPropertyName(parent)) return "a computed key";
  if (ts.isElementAccessExpression(parent)) return "an index";
  if (ts.isExportAssignment(parent) || ts.isExportSpecifier(parent)) return "an export";
  return "an expression";
}

export function statusWordRules({
  parts,
  memberParts,
  allViewFiles,
  owner,
  origin,
  reaches,
  functionOf,
  checker,
  add,
}: StatusWordContext): StatusWordRules {
  const symbols = new Map<ts.Identifier, ts.Symbol | undefined>();
  /** The symbol a name stands for (`symbolAt`), looked up once per identifier. */
  const symbolOf = (name: ts.Identifier): ts.Symbol | undefined => {
    if (symbols.has(name)) return symbols.get(name);
    const found = symbolAt(checker, name);
    symbols.set(name, found);
    return found;
  };
  const identifiersByText = new Map<ts.SourceFile, Map<string, ts.Identifier[]>>();
  /** The identifiers of `source` spelled `text`, indexed once per file. */
  const spelled = (source: ts.SourceFile, text: string): ts.Identifier[] => {
    let index = identifiersByText.get(source);
    if (!index) {
      const built = new Map<string, ts.Identifier[]>();
      walk(source, (node) => {
        if (!ts.isIdentifier(node)) return;
        const bucket = built.get(node.text);
        if (bucket) bucket.push(node);
        else built.set(node.text, [node]);
      });
      identifiersByText.set(source, built);
      index = built;
    }
    return index.get(text) ?? [];
  };
  const usesMemo = new Map<ts.Symbol, ts.Identifier[]>();
  /** The places of its file that stand for the local `symbol`, read once per symbol. */
  const uses = (symbol: ts.Symbol): ts.Identifier[] => {
    const saved = usesMemo.get(symbol);
    if (saved !== undefined) return saved;
    const declaration = symbol.declarations?.[0];
    const found = declaration
      ? spelled(declaration.getSourceFile(), symbol.name).filter(
          (node) => symbolOf(node) === symbol
        )
      : [];
    usesMemo.set(symbol, found);
    return found;
  };
  /** The other places of its file that stand for the local name `name` declares, excluding
   *  references inside type queries (`inTypeQuery`): they consume no runtime value. */
  const references = (name: ts.Identifier): ts.Identifier[] => {
    const symbol = symbolOf(name);
    return symbol ? uses(symbol).filter((use) => use !== name && !inTypeQuery(use)) : [];
  };
  /** The first declaration of the symbol a name stands for. */
  const declarationOf = (name: ts.Identifier): ts.Declaration | undefined =>
    symbolOf(name)?.declarations?.[0];
  /** The `const` declaration of a simple name a name stands for, if there is one. */
  const constOf = (name: ts.Identifier): ts.VariableDeclaration | undefined => {
    const declaration = declarationOf(name);
    return declaration &&
      ts.isVariableDeclaration(declaration) &&
      ts.isIdentifier(declaration.name) &&
      ts.isVariableDeclarationList(declaration.parent) &&
      (declaration.parent.flags & ts.NodeFlags.Const) !== 0
      ? declaration
      : undefined;
  };
  /** Whether a value is the global `undefined`: the name where it resolves to no declaration, so
   *  that no binding of the file shadows it. A primitive value, as a literal is (`primitive`). */
  const globalUndefined = (value: ts.Node): boolean =>
    ts.isIdentifier(value) && value.text === "undefined" && declarationOf(value) === undefined;
  /** The `const` simple name whose whole initializer `value` is, if it is one. */
  const constHolding = (value: ts.Node): ts.Identifier | undefined => {
    const declaration = value.parent;
    return ts.isVariableDeclaration(declaration) &&
      declaration.initializer === value &&
      ts.isIdentifier(declaration.name) &&
      ts.isVariableDeclarationList(declaration.parent) &&
      (declaration.parent.flags & ts.NodeFlags.Const) !== 0
      ? declaration.name
      : undefined;
  };
  /** The origin of a JSX tag, for the positions that accept a value by the element the tag
   *  names: none where the tag's binding passes a `let` or `var`, which the file can write
   *  again, so that its element may draw something other than what the binding first held. */
  const fixedOrigin = (tag: ts.JsxTagNameExpression): Origin | undefined => {
    const binding = origin(tag);
    return binding?.mutable ? undefined : binding;
  };
  const tagParts = new Map<ts.JsxTagNameExpression, string | undefined>();
  /** Whether a JSX tag is a component that resolves to one of `part`'s files through no `let`
   *  or `var` (`fixedOrigin`): a canonical mark of the part. */
  const canonical = (tag: ts.JsxTagNameExpression, part: string): boolean => {
    if (!tagParts.has(tag)) {
      const binding = fixedOrigin(tag);
      tagParts.set(tag, binding && owner.get(binding.module));
    }
    return tagParts.get(tag) === part;
  };
  /** Whether an element is inside `part`'s own subtree: it, or an element around it whose
   *  children hold it (through functions and statements, so a render callback of a mark is the
   *  mark's), is a canonical mark of the part. */
  const owned = (element: ts.JsxElement | ts.JsxOpeningLikeElement, part: string): boolean => {
    if (
      canonical(ts.isJsxElement(element) ? element.openingElement.tagName : element.tagName, part)
    )
      return true;
    for (
      let child: ts.Node = element, parent: ts.Node | undefined = element.parent;
      parent;
      child = parent, parent = parent.parent
    )
      if (
        ts.isJsxElement(parent) &&
        child !== parent.openingElement &&
        canonical(parent.openingElement.tagName, part)
      )
        return true;
    return false;
  };
  /** The positions of one part's words (`positions`), and the words of a hit. */
  const positions = (words: Signal[], part: string) => {
    /** Whether this is a runtime reference, outside imports and declaration names. A field read
     *  is the reference, not its name. Lexical locals need no module origin to select a fixed
     *  value. The local name of an `export {name}` stands for its local binding (`symbolAt`). */
    const sourceReference = (node: ts.Node): boolean => {
      if (ts.isIdentifier(node)) {
        const parent = node.parent;
        if (
          !reference(node) ||
          ts.isImportSpecifier(parent) ||
          ts.isImportClause(parent) ||
          ts.isNamespaceImport(parent) ||
          ((ts.isVariableDeclaration(parent) ||
            ts.isBindingElement(parent) ||
            ts.isParameter(parent) ||
            ts.isFunctionDeclaration(parent) ||
            ts.isClassDeclaration(parent)) &&
            parent.name === node) ||
          (ts.isBindingElement(parent) && parent.propertyName === node) ||
          inTypeQuery(node)
        )
          return false;
      } else if (!ts.isPropertyAccessExpression(node) && !ts.isElementAccessExpression(node))
        return false;
      return true;
    };
    /** Whether a binding is one of the words' functions: the `reaches` test, made once. */
    const isWords = (binding: Origin): boolean => named(words, binding);
    /** A reference whose own binding (`origin`) is one of the words' functions: a call of it is
     *  a string, as `plain` and `resolved` read it. */
    const wordsBinding = (node: ts.Node): boolean => {
      if (!sourceReference(node)) return false;
      const binding = origin(node);
      return binding !== undefined && isWords(binding);
    };
    /** A source of the words in a status member: a reference that holds one of the words'
     *  functions through fixed names (`reaches`, which tests the reference's own binding first),
     *  such as the function's own name, a `const` alias, or an object or class field that names
     *  it. When the view rule asks (`followHelpers`), also a helper with an unaccepted body
     *  source. A call is not thereby `plain` or `resolved` unless its callee is a `wordsBinding`:
     *  a helper's body may return a function or object, including one handed beside a
     *  choice-label callback. */
    const wordSource = (node: ts.Node, followHelpers: boolean): boolean =>
      sourceReference(node) && (reaches(node, isWords) || (followHelpers && helperWords(node)));
    const helpersWithWords = new Set<ts.FunctionLikeDeclaration>();
    /** Whether a written helper's body, async and generator bodies included, has a words source
     *  outside the accepted positions. Read the selected body, every nested written body except
     *  classes, and further lexical helper calls, without interpreting parameters, writes or
     *  state. Only positive answers are cached: a cycle can hide a source on the current route. */
    const helperWords = (node: ts.Node, seen = new Set<ts.Node>()): boolean => {
      const fn = functionOf(node);
      if (!fn?.body || seen.has(fn)) return false;
      const file = fn.getSourceFile().fileName;
      // Canonical definitions own their words; view members are judged at their own sources.
      if (
        owner.get(moduleKey(file)) === part ||
        (allViewFiles.has(file) && memberParts.get(file)?.includes(part))
      )
        return false;
      if (helpersWithWords.has(fn)) return true;
      seen.add(fn);
      const readsWords = (child: ts.Node): boolean | undefined => {
        if (ts.isClassDeclaration(child) || ts.isClassExpression(child)) return undefined;
        // A body's references hold the words through fixed names, as the view's own do.
        if (
          sourceReference(child) &&
          reaches(child, isWords) &&
          !functionAccepted(child, new Set())
        )
          return true;
        if (
          ts.isCallExpression(child) &&
          helperWords(child.expression, seen) &&
          !valueAccepted(child, new Set())
        )
          return true;
        return ts.forEachChild(child, readsWords);
      };
      const answer = readsWords(fn.body) === true;
      seen.delete(fn);
      if (answer) helpersWithWords.add(fn);
      return answer;
    };
    /** Whether `node` is the whole value of an attribute or spread attribute, or a whole child,
     *  of an element of the part's mark: the mark draws it. */
    const markSink = (node: ts.Node): boolean => {
      const attribute = attributeOf(node);
      if (attribute) return canonical(attribute.parent.parent.tagName, part);
      if (ts.isJsxSpreadAttribute(node.parent) && node.parent.expression === node)
        return canonical(node.parent.parent.parent.tagName, part);
      const child = childOf(node);
      return child !== undefined && canonical(child.openingElement.tagName, part);
    };
    /** Whether a value handed at an element cannot be a function of the file: a primitive
     *  literal or the global `undefined`, a template, the result of an arithmetic or `+`
     *  operator or a verdict, a JSX value, a call of one of the words' functions (a string), or
     *  a `const` name whose value is such. */
    const plain = (node: ts.Expression, seen = new Set<ts.Node>()): boolean => {
      const inner = unwrapped(node);
      if (
        primitive(inner) ||
        globalUndefined(inner) ||
        ts.isTemplateExpression(inner) ||
        verdict(inner) ||
        ts.isJsxElement(inner) ||
        ts.isJsxSelfClosingElement(inner) ||
        ts.isJsxFragment(inner)
      )
        return true;
      if (ts.isBinaryExpression(inner)) return arithmeticOperators.has(inner.operatorToken.kind);
      if (ts.isCallExpression(inner)) return wordsBinding(unwrapped(inner.expression));
      const declaration = ts.isIdentifier(inner) ? constOf(inner) : undefined;
      if (!declaration?.initializer || seen.has(declaration)) return false;
      seen.add(declaration);
      return plain(declaration.initializer, seen);
    };
    /** Whether an element hands nothing that could be a function of the file: no spread, and
     *  every attribute but `key` and every expression child is `plain`. */
    const plainElement = (element: ts.JsxOpeningLikeElement): boolean => {
      for (const property of element.attributes.properties) {
        if (ts.isJsxSpreadAttribute(property)) return false;
        if (property.name.getText() === "key") continue;
        const value = property.initializer;
        if (value === undefined || ts.isStringLiteral(value)) continue;
        if (!ts.isJsxExpression(value) || (value.expression && !plain(value.expression)))
          return false;
      }
      return (
        !ts.isJsxOpeningElement(element) ||
        element.parent.children.every(
          (child) =>
            !ts.isJsxExpression(child) || child.expression === undefined || plain(child.expression)
        )
      );
    };
    const resolvedConsts = new Map<ts.VariableDeclaration, boolean>();
    /** Whether a value handed at an element is one this rule resolves locally, which holds no
     *  function and no object: a primitive literal or the global `undefined`, a template whose
     *  parts are such values, the result of an arithmetic operator, a comparison, `in` or
     *  `instanceof`, a call of one of the words' functions (a string), or a `const` name whose
     *  value is such. Each `const` is read once and its answer kept (`resolvedConsts`), so a name
     *  read twice resolves both times; a name met again while its own initializer is read is a
     *  cycle, which resolves nothing. Every answer is the conjunction of its parts, so one that
     *  met a cycle is false wherever it is asked. */
    const resolved = (node: ts.Expression): boolean => {
      const inner = unwrapped(node);
      if (primitive(inner) || globalUndefined(inner)) return true;
      if (ts.isTemplateExpression(inner))
        return inner.templateSpans.every((span) => resolved(span.expression));
      if (ts.isBinaryExpression(inner))
        return (
          arithmeticOperators.has(inner.operatorToken.kind) ||
          comparisonOperators.has(inner.operatorToken.kind)
        );
      if (ts.isCallExpression(inner)) return wordsBinding(unwrapped(inner.expression));
      const declaration = ts.isIdentifier(inner) ? constOf(inner) : undefined;
      if (!declaration?.initializer) return false;
      const known = resolvedConsts.get(declaration);
      if (known !== undefined) return known;
      // False while its initializer is read: a name met again on that path is a cycle.
      resolvedConsts.set(declaration, false);
      const answer = resolved(declaration.initializer);
      resolvedConsts.set(declaration, answer);
      return answer;
    };
    /** Whether `node` is the whole value of a prop of an element of an imported component
     *  (`fixedOrigin`) at which every other prop and every child is `resolved`: a words function
     *  there is the component's choice-label callback. A spread, a function, JSX, a call result,
     *  a field read or any other value there could carry a function or an object of the file,
     *  through which the component could hand the callback, or a label it makes with it, back to
     *  the file's code. */
    const choiceLabel = (node: ts.Node): boolean => {
      const attribute = attributeOf(node);
      if (!attribute) return false;
      const element = attribute.parent.parent;
      if (intrinsic(element.tagName.getText()) || fixedOrigin(element.tagName) === undefined)
        return false;
      for (const property of element.attributes.properties) {
        if (property === attribute) continue;
        if (ts.isJsxSpreadAttribute(property)) return false;
        const value = property.initializer;
        if (value === undefined || ts.isStringLiteral(value)) continue;
        if (!ts.isJsxExpression(value) || (value.expression && !resolved(value.expression)))
          return false;
      }
      return (
        !ts.isJsxOpeningElement(element) ||
        element.parent.children.every(
          (child) =>
            ts.isJsxText(child) ||
            (ts.isJsxExpression(child) &&
              (child.expression === undefined || resolved(child.expression)))
        )
      );
    };
    /** Whether `node` is the whole child or the whole value of a prop of an element inside the
     *  subtree of an element of the part's mark (`owned`), intrinsic or of an imported component
     *  (`fixedOrigin`), that is handed no function of the file (`plainElement`): the drawing is
     *  the mark's, and across the module boundary the component can hand the value back only to
     *  a function handed at that element, of which there is none. */
    const subtreeSink = (node: ts.Node): boolean => {
      const element = childOf(node)?.openingElement ?? attributeOf(node)?.parent.parent;
      if (!element || !owned(element, part)) return false;
      if (intrinsic(element.tagName.getText())) return true;
      return fixedOrigin(element.tagName) !== undefined && plainElement(element);
    };
    /** Whether `value` is the whole initializer of a `const` simple name the file does not
     *  export whose every reference stands where `acceptedAt` accepts it; a name met again while
     *  its references are read adds no consumer. Modules this rule does not read take an exported
     *  name: an `export` on its statement refuses it here, and its `export {name}` or `export
     *  default name` is a reference that no position accepts. */
    const constAccepted = (
      value: ts.Node,
      seen: Set<ts.Node>,
      acceptedAt: (node: ts.Node, seen: Set<ts.Node>) => boolean
    ): boolean => {
      const name = constHolding(value);
      if (!name || exportedByStatement(name)) return false;
      if (seen.has(name)) return true;
      seen.add(name);
      return references(name).every((use) => acceptedAt(use, seen));
    };
    /** Whether a value that carries the words (a call of one of the words' functions, or a name
     *  holding one) stands where it is accepted, up to parentheses: positions 1-4 and 6-14 of
     *  the header. */
    const valueAccepted = (node: ts.Node, seen: Set<ts.Node>): boolean => {
      const value = whole(node);
      if (markSink(value) || subtreeSink(value) || discarded(value)) return true;
      const child = childOf(value);
      if (child && child.openingElement.tagName.getText() === "option") return true;
      let piece = value;
      while (
        ts.isTemplateSpan(piece.parent) ||
        ts.isTemplateExpression(piece.parent) ||
        ts.isParenthesizedExpression(piece.parent) ||
        (ts.isBinaryExpression(piece.parent) &&
          piece.parent.operatorToken.kind === ts.SyntaxKind.PlusToken)
      )
        piece = piece.parent;
      return intrinsicAttribute(piece) || constAccepted(value, seen, valueAccepted);
    };
    /** Whether a words function (a reference to one, or a name holding one) stands where it is
     *  accepted: a call of it is a value that carries the words (`valueAccepted`); not called,
     *  positions 3-14 of the header. */
    const functionAccepted = (node: ts.Node, seen: Set<ts.Node>): boolean => {
      const used = whole(node);
      const host = used.parent;
      if (
        (ts.isCallExpression(host) && host.expression === used) ||
        (ts.isTaggedTemplateExpression(host) && host.tag === used)
      )
        return valueAccepted(host, seen);
      if (intrinsicAttribute(used) || choiceLabel(used) || subtreeSink(used) || discarded(used))
        return true;
      return constAccepted(used, seen, functionAccepted);
    };
    /** Where a source stands, as a hit's words: the climb from the source through parentheses,
     *  `as`, `satisfies` and non-null, template and concatenation pieces, conditional and logical
     *  branches, transparent fragments, and the elements, spreads and property values of object
     *  and array literals, to the first other parent; from a callee on to its call's value; and
     *  through a `const` whose whole initializer it is, to the first reference that is not
     *  accepted, or, where its statement exports it and every reference is accepted, to that
     *  export. */
    const where = (file: string, source: ts.Node): string => {
      const seen = new Set<ts.Node>();
      const at = (node: ts.Node): string =>
        `${file}:${node.getSourceFile().getLineAndCharacterOfPosition(node.getStart()).line + 1}`;
      /** How a prop or spread of an element names a value it is handed: an intrinsic element
       *  draws it (its `dangerouslySetInnerHTML` as that); a component renders it where this rule
       *  does not read. */
      const handedAt = (element: ts.JsxOpeningLikeElement, prop?: string): string => {
        const tag = element.tagName.getText();
        if (!intrinsic(tag)) return `through an unread render of <${normal(tag)}>`;
        return prop === "dangerouslySetInnerHTML"
          ? `drawn in <${tag} dangerouslySetInnerHTML>`
          : `drawn in <${tag}>`;
      };
      const placed = (start: ts.Node, called: boolean): string => {
        let node = start;
        // Whether only parentheses and type wrappers lie between the value and `node`.
        let wholeValue = true;
        let literal = false;
        // The property of the outermost literal the climb passed, for a spread written in place
        // that sets the prop it names.
        let field: string | undefined;
        for (;;) {
          const parent = node.parent;
          if (
            ts.isParenthesizedExpression(parent) ||
            ts.isAsExpression(parent) ||
            ts.isSatisfiesExpression(parent) ||
            ts.isNonNullExpression(parent) ||
            ts.isTypeAssertionExpression(parent)
          )
            node = parent;
          else if (
            (ts.isBinaryExpression(parent) &&
              (parent.operatorToken.kind === ts.SyntaxKind.PlusToken ||
                choiceOperators.has(parent.operatorToken.kind))) ||
            (ts.isConditionalExpression(parent) && parent.condition !== node) ||
            ts.isJsxFragment(parent)
          ) {
            node = parent;
            wholeValue = false;
          } else if (
            ts.isTemplateSpan(parent) ||
            (ts.isJsxExpression(parent) && ts.isJsxFragment(parent.parent))
          ) {
            node = parent.parent;
            wholeValue = false;
          } else if (
            ts.isArrayLiteralExpression(parent) ||
            ((ts.isSpreadElement(parent) || ts.isSpreadAssignment(parent)) &&
              (ts.isArrayLiteralExpression(parent.parent) ||
                ts.isObjectLiteralExpression(parent.parent))) ||
            (ts.isPropertyAssignment(parent) && parent.initializer === node) ||
            (ts.isShorthandPropertyAssignment(parent) && parent.name === node)
          ) {
            field =
              ts.isPropertyAssignment(parent) || ts.isShorthandPropertyAssignment(parent)
                ? fieldOf(parent.name)
                : undefined;
            node = ts.isArrayLiteralExpression(parent) ? parent : parent.parent;
            wholeValue = false;
            literal = true;
          } else break;
        }
        const parent = node.parent;
        const name = wholeValue ? constHolding(node) : undefined;
        if (name && !seen.has(name)) {
          seen.add(name);
          const accepted = called ? valueAccepted : functionAccepted;
          const use = references(name).find((reference) => !accepted(reference, new Set()));
          if (use) return placed(use, called);
          if (exportedByStatement(name))
            return `in the exported const ${name.text} at ${at(parent)}`;
        }
        if (ts.isJsxElement(parent)) return `drawn in <${parent.openingElement.tagName.getText()}>`;
        if (ts.isJsxExpression(parent)) {
          const holder = parent.parent;
          if (ts.isJsxElement(holder))
            return `drawn in <${holder.openingElement.tagName.getText()}>`;
          if (ts.isJsxAttribute(holder))
            return handedAt(holder.parent.parent, holder.name.getText());
          return `in ${placeName(parent, node)} at ${at(parent)}`;
        }
        if (ts.isJsxSpreadAttribute(parent)) return handedAt(parent.parent.parent, field);
        // A choice of functions that is called is placed as the value of its call.
        if (
          (ts.isCallExpression(parent) && parent.expression === node) ||
          (ts.isTaggedTemplateExpression(parent) && parent.tag === node)
        )
          return placed(parent, true);
        const site =
          ts.isSpreadElement(parent) &&
          (ts.isCallExpression(parent.parent) || ts.isNewExpression(parent.parent))
            ? parent.parent
            : parent;
        if ((ts.isCallExpression(site) || ts.isNewExpression(site)) && site.expression !== node)
          return `through an unread call of ${normal(site.expression.getText())}`;
        if (ts.isTaggedTemplateExpression(parent) && parent.template === node)
          return `through an unread call of ${normal(parent.tag.getText())}`;
        if (
          (ts.isPropertyAccessExpression(parent) || ts.isElementAccessExpression(parent)) &&
          parent.expression === node
        ) {
          let access: ts.Node = parent;
          while (
            ts.isParenthesizedExpression(access.parent) ||
            ts.isNonNullExpression(access.parent)
          )
            access = access.parent;
          const call = access.parent;
          if (ts.isCallExpression(call) && call.expression === access)
            return `through an unread call of ${normal(call.expression.getText())}`;
          return `in a member read at ${at(parent)}`;
        }
        if (ts.isNewExpression(parent)) return `in a class constructed at ${at(parent)}`;
        return `in ${literal ? "a literal in " : ""}${placeName(parent, node)} at ${at(parent)}`;
      };
      return placed(source, false);
    };
    return { wordSource, functionAccepted, where };
  };
  const wordPositions = parts
    .filter((part) => part.drawing?.includes("words"))
    .map((part) => ({ part, ...positions(part.words ?? [], part.part) }));
  return {
    forFile(file) {
      // The parts whose words this member may draw only through their marks, however it takes them.
      const wordParts = wordPositions.filter(
        ({ part }) => !part.files.includes(file) && memberParts.get(file)?.includes(part.part)
      );
      // Helper bodies are read only in a declared view's members; the fixed-name chain to a words
      // function is followed in every member (`wordSource`).
      const followHelpers = allViewFiles.has(file);
      return (node) => {
        if (wordParts.length === 0) return;
        for (const { part, wordSource, functionAccepted, where } of wordParts) {
          if (!wordSource(node, followHelpers)) continue;
          // A field read off a source is that source's own place, not a second source.
          if (
            (ts.isPropertyAccessExpression(node) || ts.isElementAccessExpression(node)) &&
            wordSource(unwrapped(node.expression), followHelpers)
          )
            continue;
          if (functionAccepted(node, new Set())) continue;
          add({
            file,
            node,
            rule: "outside-the-set",
            part: part.part,
            detail: `${part.part} words ${where(file, node)}`,
          });
        }
      };
    },
  };
}
