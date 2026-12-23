import type { DocumentJSON } from "@legion/proof-editor/document-json";

export interface MarkExpectation {
  readonly word: string;
  readonly mark: string;
}

export interface BoxExpectation {
  readonly words: readonly string[];
  readonly checked: boolean;
}

export interface FixtureExpectation {
  readonly words: readonly string[];
  readonly marks: readonly MarkExpectation[];
  readonly boxes: readonly BoxExpectation[];
}

export type Deletion = FixtureExpectation;

export const NOTHING: Deletion = { words: [], marks: [], boxes: [] };

export interface SurfaceRead {
  readonly name: string;
  readonly process?: string;
  readonly tree?: DocumentJSON;
  readonly refused?: string;
}

export interface Loss {
  readonly kind: "word" | "mark" | "box";
  readonly what: string;
  readonly surface: string;
  readonly process?: string;
  readonly detail: string;
}

export interface Duplicate {
  readonly kind: "word" | "fragment";
  readonly text: string;
  readonly of: string;
  readonly surface: string;
  readonly within: string;
}

export interface Extra {
  readonly kind: "deleted word" | "other";
  readonly text: string;
  readonly surface: string;
  readonly within: string;
}

export interface ContentJudgement {
  readonly verdict: "loss" | "no loss";
  readonly lost: readonly Loss[];
  readonly duplicated: readonly Duplicate[];
  readonly extra: readonly Extra[];
  readonly surfaces: readonly string[];
  readonly expected: FixtureExpectation;
}

export interface CellContentRule {
  readonly content: string | null;
  readonly oneParagraph: boolean;
  readonly twoParagraphs: boolean;
}

export interface NotProducibleJudgement {
  readonly verdict: "not producible";
  readonly reason: string;
  readonly source: string;
  readonly rule: "paragraph";
}

export type Judgement = ContentJudgement | NotProducibleJudgement;

export function cellCannotSplit(rule: CellContentRule): boolean {
  return rule.content === "paragraph" && rule.oneParagraph && !rule.twoParagraphs;
}

export function judgeNotProducible(
  source: string,
  rules: readonly CellContentRule[]
): NotProducibleJudgement {
  if (source === "") throw new Error("a not-producible result needs its source commit");
  if (rules.length === 0 || !rules.every(cellCannotSplit)) {
    throw new Error(
      "the cell schema no longer establishes the two-paragraph step as not producible"
    );
  }
  return {
    reason:
      `At source ${source}, table_cell's content rule is exactly one paragraph ("paragraph"). ` +
      "No transaction can make that cell hold two paragraphs under this schema. " +
      "No transaction or raw Yjs frame was attempted, and no content-loss conclusion is drawn. " +
      "Sources: @milkdown/preset-gfm/src/node/table/schema.ts; " +
      "packages/proof-editor/src/table-editing.ts.",
    rule: "paragraph",
    source,
    verdict: "not producible",
  };
}

interface TextBlock {
  readonly text: string;
  readonly marks: readonly (readonly string[])[];
}

interface ItemRead {
  readonly checked: boolean | null;
  readonly words: readonly string[];
}

interface TreeRead {
  readonly blocks: readonly TextBlock[];
  readonly items: readonly ItemRead[];
}

const WHITESPACE = /\s+/u;

function tokens(text: string): string[] {
  return text.split(WHITESPACE).filter((token) => token !== "");
}

function readTree(tree: DocumentJSON): TreeRead {
  const blocks: TextBlock[] = [];
  const items: ItemRead[] = [];
  const visit = (node: DocumentJSON): TextBlock[] => {
    const children = node.content ?? [];
    if (children.some((child) => child.type === "text")) {
      let text = "";
      const marks: string[][] = [];
      for (const child of children) {
        const piece = child.type === "text" ? (child.text ?? "") : " ";
        const names = (child.marks ?? []).map((mark) => mark.type);
        text += piece;
        for (let index = 0; index < piece.length; index += 1) marks.push(names);
      }
      const block = { marks, text };
      blocks.push(block);
      return [block];
    }
    const at = items.length;
    if (node.type === "list_item") items.push({ checked: null, words: [] });
    const inside = children.flatMap(visit);
    if (node.type === "list_item") {
      const checked = node.attrs?.checked;
      items[at] = {
        checked: typeof checked === "boolean" ? checked : null,
        words: inside.flatMap((block) => tokens(block.text)),
      };
    }
    return inside;
  };
  visit(tree);
  return { blocks, items };
}

function covered(block: TextBlock, from: number, length: number, mark: string): boolean {
  for (let index = from; index < from + length; index += 1) {
    if (!(block.marks[index] ?? []).includes(mark)) return false;
  }
  return length > 0;
}

export function expectationOf(tree: DocumentJSON): FixtureExpectation {
  const read = readTree(tree);
  const words: string[] = [];
  const marks: MarkExpectation[] = [];
  for (const block of read.blocks) {
    let from = 0;
    for (const word of tokens(block.text)) {
      const at = block.text.indexOf(word, from);
      from = at + word.length;
      words.push(word);
      const names = new Set(block.marks[at] ?? []);
      for (const mark of names) {
        if (covered(block, at, word.length, mark)) marks.push({ mark, word });
      }
    }
  }
  const boxes = read.items.flatMap((item) =>
    item.checked === null ? [] : [{ checked: item.checked, words: item.words }]
  );
  return { boxes, marks, words };
}

function without<T>(from: readonly T[], taken: readonly T[], same: (a: T, b: T) => boolean): T[] {
  const left = [...from];
  for (const item of taken) {
    const at = left.findIndex((candidate) => same(candidate, item));
    if (at >= 0) left.splice(at, 1);
  }
  return left;
}

export function expected(
  fixture: FixtureExpectation,
  deleted: readonly Deletion[],
  added: readonly string[]
): FixtureExpectation {
  const deletedWords = deleted.flatMap((deletion) => deletion.words);
  const words = [...without(fixture.words, deletedWords, (a, b) => a === b), ...added];
  const marks = without(
    fixture.marks,
    deleted.flatMap((deletion) => deletion.marks),
    (a, b) => a.word === b.word && a.mark === b.mark
  ).filter((mark) => words.includes(mark.word));
  const boxes = without(
    fixture.boxes,
    deleted.flatMap((deletion) => deletion.boxes),
    (a, b) => a.checked === b.checked && a.words.join(" ") === b.words.join(" ")
  ).map((box) => ({
    checked: box.checked,
    words: without(box.words, deletedWords, (a, b) => a === b),
  }));
  return { boxes, marks, words };
}

interface Run {
  readonly token: string;
  pieces: string[];
}

function take(runs: readonly Run[], word: string): Run | undefined {
  for (const exact of [true, false]) {
    for (const run of runs) {
      const at = run.pieces.findIndex((piece) => (exact ? piece === word : piece.includes(word)));
      if (at < 0) continue;
      const piece = run.pieces[at] ?? "";
      const start = piece.indexOf(word);
      const rest = [piece.slice(0, start), piece.slice(start + word.length)].filter(
        (part) => part !== ""
      );
      run.pieces.splice(at, 1, ...rest);
      return run;
    }
  }
  return undefined;
}

export function holdsWord(words: readonly string[], word: string): boolean {
  return words.some((token) => token.includes(word));
}

function holds(item: ItemRead, word: string): boolean {
  return holdsWord(item.words, word);
}

function describeItems(items: readonly ItemRead[], words: readonly string[]): string {
  const holding = items.filter((item) => words.some((word) => holds(item, word)));
  if (holding.length === 0) return "no item holds them";
  const state = (item: ItemRead) => (item.checked === null ? "plain" : `checked=${item.checked}`);
  return holding.map((item) => `an item that reads ${state(item)}`).join(", ");
}

function boxName(box: BoxExpectation): string {
  return `checked=${box.checked} of the item holding ${box.words.join(" ") || "no word left"}`;
}

function judgeSurface(
  surface: SurfaceRead,
  want: FixtureExpectation,
  fixtureWords: readonly string[],
  lost: Loss[],
  duplicated: Duplicate[],
  extra: Extra[]
): void {
  const where = {
    surface: surface.name,
    ...(surface.process === undefined ? {} : { process: surface.process }),
  };
  if (surface.tree === undefined) {
    const detail = `the surface refused: ${surface.refused ?? "it answered no tree"}`;
    for (const word of want.words) lost.push({ ...where, detail, kind: "word", what: word });
    for (const mark of want.marks) {
      lost.push({ ...where, detail, kind: "mark", what: `${mark.mark} of ${mark.word}` });
    }
    for (const box of want.boxes) lost.push({ ...where, detail, kind: "box", what: boxName(box) });
    return;
  }
  const read = readTree(surface.tree);
  const runs: Run[] = read.blocks.flatMap((block) =>
    tokens(block.text).map((token) => ({ pieces: [token], token }))
  );
  for (const word of want.words) {
    if (take(runs, word) === undefined) {
      lost.push({ ...where, detail: "no text of the surface holds it", kind: "word", what: word });
    }
  }
  const wanted = [...new Set(want.words)];
  const deletedWords = fixtureWords.filter((word) => !wanted.includes(word));
  const known = [...wanted, ...deletedWords];
  for (const run of runs) {
    const within = run.token;
    for (let piece of run.pieces) {
      for (const word of known) {
        while (piece.includes(word)) {
          if (wanted.includes(word)) {
            duplicated.push({ kind: "word", of: word, surface: where.surface, text: word, within });
          } else {
            extra.push({ kind: "deleted word", surface: where.surface, text: word, within });
          }
          piece = piece.replace(word, " ");
        }
      }
      for (const left of tokens(piece)) {
        const of = known.filter((word) => word.includes(left));
        if (of.length > 0) {
          duplicated.push({
            kind: "fragment",
            of: of.join(", "),
            surface: where.surface,
            text: left,
            within,
          });
        } else {
          extra.push({ kind: "other", surface: where.surface, text: left, within });
        }
      }
    }
  }
  for (const mark of want.marks) {
    const carried = read.blocks.some((block) => {
      let at = block.text.indexOf(mark.word);
      while (at >= 0) {
        if (covered(block, at, mark.word.length, mark.mark)) return true;
        at = block.text.indexOf(mark.word, at + 1);
      }
      return false;
    });
    if (!carried) {
      const present = read.blocks.some((block) => block.text.includes(mark.word));
      lost.push({
        ...where,
        detail: present
          ? `the surface holds ${mark.word} without ${mark.mark} over all of it`
          : `the surface holds no ${mark.word}`,
        kind: "mark",
        what: `${mark.mark} of ${mark.word}`,
      });
    }
  }
  const claimed = new Set<number>();
  for (const box of want.boxes) {
    const at = read.items.findIndex(
      (item, index) =>
        !claimed.has(index) &&
        item.checked === box.checked &&
        (box.words.length === 0 || box.words.some((word) => holds(item, word)))
    );
    if (at >= 0) {
      claimed.add(at);
      continue;
    }
    const found = describeItems(read.items, box.words);
    lost.push({
      ...where,
      detail:
        box.words.length === 0
          ? `no item of the surface reads checked=${box.checked}`
          : `no item holding ${box.words.join(" ")} reads checked=${box.checked}: ${found}`,
      kind: "box",
      what: boxName(box),
    });
  }
}

export function judge(input: {
  readonly fixture: FixtureExpectation;
  readonly deleted: readonly Deletion[];
  readonly added: readonly string[];
  readonly surfaces: readonly SurfaceRead[];
}): ContentJudgement {
  const want = expected(input.fixture, input.deleted, input.added);
  const lost: Loss[] = [];
  const duplicated: Duplicate[] = [];
  const extra: Extra[] = [];
  for (const surface of input.surfaces) {
    judgeSurface(surface, want, input.fixture.words, lost, duplicated, extra);
  }
  return {
    duplicated,
    expected: want,
    extra,
    lost,
    surfaces: input.surfaces.map((surface) => surface.name),
    verdict: lost.length === 0 ? "no loss" : "loss",
  };
}
