import * as ts from "typescript";

export interface Oklch {
  /** Lightness, 0-1. */
  readonly l: number;
  /** Chroma. */
  readonly c: number;
  /** Hue, degrees. */
  readonly h: number;
}

export type Rgb8 = readonly [r: number, g: number, b: number];

/** Converts an OKLCH color to 8-bit sRGB, clamping out-of-gamut components. */
export function oklchToSrgb8({ l, c, h }: Oklch): Rgb8 {
  const hueRadians = (h * Math.PI) / 180;
  const a = c * Math.cos(hueRadians);
  const b = c * Math.sin(hueRadians);

  const lPrime = l + 0.3963377774 * a + 0.2158037573 * b;
  const mPrime = l - 0.1055613458 * a - 0.0638541728 * b;
  const sPrime = l - 0.0894841775 * a - 1.291485548 * b;

  const lCubed = lPrime ** 3;
  const mCubed = mPrime ** 3;
  const sCubed = sPrime ** 3;

  const rLinear = 4.0767416621 * lCubed - 3.3077115913 * mCubed + 0.2309699292 * sCubed;
  const gLinear = -1.2684380046 * lCubed + 2.6097574011 * mCubed - 0.3413193965 * sCubed;
  const bLinear = -0.0041960863 * lCubed - 0.7034186147 * mCubed + 1.707614701 * sCubed;

  return [gammaEncode(rLinear), gammaEncode(gLinear), gammaEncode(bLinear)];
}

function gammaEncode(linear: number): number {
  const clamped = Math.min(1, Math.max(0, linear));
  const encoded = clamped <= 0.0031308 ? 12.92 * clamped : 1.055 * clamped ** (1 / 2.4) - 0.055;
  return Math.round(encoded * 255);
}

/** WCAG relative luminance of an 8-bit sRGB color (https://www.w3.org/TR/WCAG21/#dfn-relative-luminance).
 * The published spec threshold (0.03928) is a known erratum: 0.03928/12.92 = 0.003040, which
 * does not match the encoding side's own breakpoint (0.0031308). The corrected constant,
 * 0.04045, makes the piecewise function continuous (0.04045/12.92 = 0.0031308 exactly) and is
 * what the W3C's own reference implementation and browsers use. */
function relativeLuminance([r, g, b]: Rgb8): number {
  const linearize = (channel8: number) => {
    const channel = channel8 / 255;
    return channel <= 0.04045 ? channel / 12.92 : ((channel + 0.055) / 1.055) ** 2.4;
  };
  return 0.2126 * linearize(r) + 0.7152 * linearize(g) + 0.0722 * linearize(b);
}

/** WCAG contrast ratio between two OKLCH colors, in the range [1, 21]. */
export function contrastRatio(a: Oklch, b: Oklch): number {
  return contrastRatioSrgb(oklchToSrgb8(a), oklchToSrgb8(b));
}

/** WCAG contrast ratio between two 8-bit sRGB colors, in the range [1, 21]. */
export function contrastRatioSrgb(a: Rgb8, b: Rgb8): number {
  const luminanceA = relativeLuminance(a);
  const luminanceB = relativeLuminance(b);
  const lighter = Math.max(luminanceA, luminanceB);
  const darker = Math.min(luminanceA, luminanceB);
  return (lighter + 0.05) / (darker + 0.05);
}

export interface TextOnBackgroundFinding {
  readonly bgIdentifiers: readonly string[];
  readonly line: number;
  readonly textIdentifier: string;
}

/** A matched property access is not descended into: `badge.text` is a different reference
 * than `badge`. */
function findCompositeReferences(node: ts.Node, out: Set<string>): void {
  if (
    ts.isPropertyAccessExpression(node) &&
    ts.isIdentifier(node.expression) &&
    (node.name.text === "bg" || node.name.text === "text")
  ) {
    out.add(`${node.expression.text}.${node.name.text}`);
    return;
  }
  if (ts.isIdentifier(node)) out.add(node.text);
  ts.forEachChild(node, (child) => findCompositeReferences(child, out));
}

/** Resolves an expression into every mutually exclusive set of composite identifiers it could
 * produce at runtime. A `cond ? a : b` ternary contributes two alternative branches rather than
 * one flattened union — only the active branch appears in a rendered component, so treating both
 * as simultaneously present would fabricate a pairing that can never render. A template literal's
 * `${...}` spans, by contrast, are all present together, so their branch sets combine
 * multiplicatively (cross product). Anything else (a function call, a plain string) collapses to
 * a single branch via `findCompositeReferences`, which is the best this static analysis can do.
 */
function resolveBranches(node: ts.Node): Set<string>[] {
  if (ts.isConditionalExpression(node)) {
    return [...resolveBranches(node.whenTrue), ...resolveBranches(node.whenFalse)];
  }
  if (ts.isParenthesizedExpression(node)) {
    return resolveBranches(node.expression);
  }
  if (ts.isTemplateExpression(node)) {
    let branches: Set<string>[] = [new Set<string>()];
    for (const span of node.templateSpans) {
      const spanBranches = resolveBranches(span.expression);
      branches = branches.flatMap((existing) =>
        spanBranches.map((spanBranch) => new Set([...existing, ...spanBranch]))
      );
    }
    return branches;
  }
  const identifiers = new Set<string>();
  findCompositeReferences(node, identifiers);
  return [identifiers];
}

function classNameBranches(openingElement: ts.JsxOpeningLikeElement): Set<string>[] {
  let branches: Set<string>[] = [new Set<string>()];
  for (const attr of openingElement.attributes.properties) {
    if (
      !ts.isJsxAttribute(attr) ||
      attr.name.getText() !== "className" ||
      attr.initializer === undefined
    ) {
      continue;
    }
    const expr = ts.isJsxExpression(attr.initializer)
      ? attr.initializer.expression
      : attr.initializer;
    if (expr === undefined) continue;
    const exprBranches = resolveBranches(expr);
    branches = branches.flatMap((existing) =>
      exprBranches.map((exprBranch) => new Set([...existing, ...exprBranch]))
    );
  }
  return branches;
}

/** Walks one component, tracking the nearest enclosing background for each text composite. */
export function scanTextOnBackground(
  filePath: string,
  source: string,
  bgComposites: ReadonlyMap<string, SwatchPair>,
  textComposites: ReadonlyMap<string, SwatchPair>
): TextOnBackgroundFinding[] {
  const sourceFile = ts.createSourceFile(
    filePath,
    source,
    ts.ScriptTarget.Latest,
    true,
    ts.ScriptKind.TSX
  );
  const findings: TextOnBackgroundFinding[] = [];

  function visit(node: ts.Node, enclosingBg: readonly string[]): void {
    const openingElement = ts.isJsxElement(node)
      ? node.openingElement
      : ts.isJsxSelfClosingElement(node)
        ? node
        : undefined;

    let nextEnclosingBg = enclosingBg;
    if (openingElement !== undefined) {
      const branches = classNameBranches(openingElement);
      const bgAcrossBranches: string[] = [];
      for (const branch of branches) {
        const bgHere = [...branch].filter((name) => bgComposites.has(name));
        const textHere = [...branch].filter((name) => textComposites.has(name));
        const effectiveBg = bgHere.length > 0 ? bgHere : enclosingBg;
        for (const textIdentifier of textHere) {
          const { line } = sourceFile.getLineAndCharacterOfPosition(node.getStart());
          findings.push({ bgIdentifiers: effectiveBg, line: line + 1, textIdentifier });
        }
        bgAcrossBranches.push(...bgHere);
      }
      if (bgAcrossBranches.length > 0) nextEnclosingBg = [...new Set(bgAcrossBranches)];
    }
    ts.forEachChild(node, (child) => visit(child, nextEnclosingBg));
  }
  visit(sourceFile, []);
  return findings;
}

export interface SwatchPair {
  readonly light: string;
  readonly dark: string;
}

export interface TextOnBackgroundPairs {
  readonly bgComposites: ReadonlyMap<string, SwatchPair>;
  readonly textComposites: ReadonlyMap<string, SwatchPair>;
  readonly registeredPairs: ReadonlySet<string>;
  readonly exemptPairs: ReadonlySet<string>;
}

export function contrastPairKey(text: SwatchPair, bg: SwatchPair): string {
  return `${text.light}|${text.dark}|${bg.light}|${bg.dark}`;
}

export interface TextOnBackgroundOffender {
  readonly bgIdentifier: string;
  readonly file: string;
  readonly line: number;
  readonly textIdentifier: string;
}

export function unregisteredTextOnBackground(
  file: string,
  findings: readonly TextOnBackgroundFinding[],
  { textComposites, bgComposites, registeredPairs, exemptPairs }: TextOnBackgroundPairs
): TextOnBackgroundOffender[] {
  const offenders: TextOnBackgroundOffender[] = [];
  for (const finding of findings) {
    const text = textComposites.get(finding.textIdentifier);
    if (text === undefined) continue;
    for (const bgIdentifier of finding.bgIdentifiers) {
      if (exemptPairs.has(`${finding.textIdentifier}|${bgIdentifier}`)) continue;
      const bg = bgComposites.get(bgIdentifier);
      if (bg === undefined) continue;
      if (!registeredPairs.has(contrastPairKey(text, bg))) {
        offenders.push({
          bgIdentifier,
          file,
          line: finding.line,
          textIdentifier: finding.textIdentifier,
        });
      }
    }
  }
  return offenders;
}
