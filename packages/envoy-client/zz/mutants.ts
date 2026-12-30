import { readFileSync } from "node:fs";
import ts from "typescript";

export interface Mutant {
  readonly n: number;
  readonly file: string;
  readonly line: number;
  readonly was: number;
  readonly what: string;
  readonly at: number;
  readonly end: number;
  readonly to: string;
}
type Edit = Omit<Mutant, "n" | "was">;

export function editsOf(dir: string, file: string): Edit[] {
  const text = readFileSync(`${dir}/${file}`, "utf8");
  const source = ts.createSourceFile(file, text, ts.ScriptTarget.Latest, true);
  const edits: Edit[] = [];
  const add = (node: ts.Node, to: string, what: string) => {
    const at = node.getStart(source);
    edits.push({
      file,
      at,
      end: node.getEnd(),
      to,
      line: source.getLineAndCharacterOfPosition(at).line + 1,
      what: `${what}: ${text.slice(at, node.getEnd()).replace(/\s+/g, " ").slice(0, 150)}`,
    });
  };
  const visit = (node: ts.Node): void => {
    if (ts.isTypeNode(node) || ts.isImportDeclaration(node)) return;
    if (ts.isBinaryExpression(node)) {
      const op = node.operatorToken.kind;
      const K = ts.SyntaxKind;
      if ([K.AmpersandAmpersandToken, K.BarBarToken, K.QuestionQuestionToken].includes(op)) {
        const l = node.left.getText(source);
        const r = node.right.getText(source);
        add(node, `(${l})`, `without right <${r.replace(/\s+/g, " ").slice(0, 80)}>`);
        if (op !== K.QuestionQuestionToken)
          add(node, `(${r})`, `without left <${l.replace(/\s+/g, " ").slice(0, 80)}>`);
      }
      const swap: Record<number, string> = {
        [K.LessThanToken]: "<=",
        [K.LessThanEqualsToken]: "<",
        [K.GreaterThanToken]: ">=",
        [K.GreaterThanEqualsToken]: ">",
      };
      if (swap[op] !== undefined)
        add(
          node.operatorToken,
          swap[op],
          `at the bound of <${node.getText(source).replace(/\s+/g, " ").slice(0, 80)}>`
        );
    } else if (ts.isConditionalExpression(node)) {
      add(node, `(${node.whenTrue.getText(source)})`, "always true");
      add(node, `(${node.whenFalse.getText(source)})`, "always false");
    } else if (ts.isIfStatement(node)) add(node, node.elseStatement?.getText(source) ?? "", "no if");
    else if (
      ts.isPropertyAssignment(node) &&
      ts.isObjectLiteralExpression(node.parent) &&
      node.parent.properties.some(ts.isSpreadAssignment)
    )
      add(node, "", "no property");
    else if (ts.isSpreadAssignment(node)) add(node, "", "no spread");
    ts.forEachChild(node, visit);
  };
  visit(source);
  return edits;
}

const LIST = new URL("./list.txt", import.meta.url).pathname;

export function listed(): { n: number; file: string; line: number; what: string }[] {
  return readFileSync(LIST, "utf8")
    .split("\n")
    .filter((line) => line.startsWith("NO TEST"))
    .map((line, i) => {
      const [, place = "", ...what] = line.split(" | ");
      const [file = "", at] = place.split(":");
      return { n: i + 1, file, line: Number(at), what: what.join(" | ") };
    });
}

/** The edit of each listed line in the tree at `dir`, by its text and the nearest line. */
export function mutants(dir: string): { found: Mutant[]; missing: ReturnType<typeof listed> } {
  const edits = new Map<string, Edit[]>();
  const found: Mutant[] = [];
  const missing: ReturnType<typeof listed> = [];
  const taken = new Set<Edit>();
  for (const one of listed()) {
    if (!edits.has(one.file)) edits.set(one.file, editsOf(dir, one.file));
    const same = (edits.get(one.file) ?? []).filter(
      (e) => e.what.trimEnd() === one.what.trimEnd() && !taken.has(e)
    );
    same.sort((a, b) => Math.abs(a.line - one.line) - Math.abs(b.line - one.line));
    const best = same[0];
    if (best === undefined) missing.push(one);
    else {
      taken.add(best);
      found.push({ ...best, n: one.n, was: one.line });
    }
  }
  return { found, missing };
}

export function mutated(text: string, m: Pick<Mutant, "at" | "end" | "to" | "what">): string {
  if (m.to === "" && !m.what.startsWith("no if"))
    return text.slice(0, m.at) + text.slice(m.end).replace(/^\s*,/, "");
  return text.slice(0, m.at) + m.to + text.slice(m.end);
}

if (import.meta.main) {
  const { found, missing } = mutants(process.argv[2] ?? "");
  console.log(`found ${found.length}, missing ${missing.length}`);
  for (const m of missing) console.log("MISSING", m.n, m.file, m.line, m.what);
}
