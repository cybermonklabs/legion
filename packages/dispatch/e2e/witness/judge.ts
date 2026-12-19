/** The witness's loss judge: what a concurrent sequence kept of its case's fixture, read from the
 *  trees of every surface a person reads the document through.
 *
 *  A case's fixture names its words, the marks those words carry and the boolean box state of
 *  each of its task items (`FixtureExpectation`); each writer's step names what it deletes on
 *  purpose and the words it adds. A word, a mark or a box state the fixture holds, that no writer
 *  deleted, and that a surface lacks is a loss, named with that surface. Nodes are never counted:
 *  a change of nodes that keeps every word, mark and box state is no loss, and a surface that holds
 *  text twice, a whole word or a fragment of one, records the duplicate and loses nothing.
 *
 *  Words are read as text, not as whole tokens. Two concurrent header deletes left the measured
 *  cell `**A**` + `**A1**`, whose text is `AA1`: `A1` is still there, and the `A` before it is a
 *  duplicated fragment, not a lost `A1` and a new word. So a word is kept where a surface's text
 *  holds it, inside a longer run or not, and whatever is left over once every kept word is taken
 *  out is a whole word again (duplicated), a piece of a fixture word (a duplicated fragment) or
 *  text of no fixture word (extra). Which block a word stands in, and whether `AA1` is the text
 *  that block must read, is the placement's question (`placement.ts`), not the judge's.
 *
 *  Everything here is pure over its arguments, so the unit rows of
 *  `e2e/__tests__/witness-judge.test.ts` read it with no browser. */

import type { DocumentJSON } from "@legion/proof-editor/document-json";

/** A mark a fixture word carries: `strong` over `DELTA`. */
export interface MarkExpectation {
  readonly word: string;
  readonly mark: string;
}

/** A task item's box: the words the item holds, its nested blocks' among them, and whether its
 *  box is checked. A plain item carries no box and has no entry. */
export interface BoxExpectation {
  readonly words: readonly string[];
  readonly checked: boolean;
}

/** What a case's fixture holds, as the judge reads it: every word in document order, each word's
 *  marks, and each task item's box. */
export interface FixtureExpectation {
  readonly words: readonly string[];
  readonly marks: readonly MarkExpectation[];
  readonly boxes: readonly BoxExpectation[];
}

/** What one writer's step deletes on purpose. */
export type Deletion = FixtureExpectation;

/** The deletion of nothing. */
export const NOTHING: Deletion = { words: [], marks: [], boxes: [] };

/** One surface a person reads the document through, read once: its tree, or the refusal it
 *  answered instead. `process` names the process it was read from, where it was one. */
export interface SurfaceRead {
  readonly name: string;
  readonly process?: string;
  readonly tree?: DocumentJSON;
  readonly refused?: string;
}

/** A word, a mark or a box state a surface lost, with the surface and the process it was read
 *  from, where it was one. */
export interface Loss {
  readonly kind: "word" | "mark" | "box";
  readonly what: string;
  readonly surface: string;
  readonly process?: string;
  readonly detail: string;
}

/** Text a surface holds more often than the fixture and the steps give it. */
export interface Duplicate {
  readonly kind: "word" | "fragment";
  readonly text: string;
  readonly of: string;
  readonly surface: string;
  readonly within: string;
}

/** Text a surface holds that is no expected word and no piece of one: a word a writer deleted on
 *  purpose that the merge kept (`deleted word`), or text of no fixture or added word (`other`). */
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

/** What the mounted editor's cell content match admits, read without constructing a cell or
 *  applying a transaction. */
export interface CellContentRule {
  readonly content: string | null;
  readonly oneParagraph: boolean;
  readonly twoParagraphs: boolean;
}

/** A schema result is not a measurement of preserved or lost content. */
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

/** Records the requested cell transaction's impossibility only while every read confirms the
 *  exact one-paragraph rule. A changed schema must be exercised, not labelled impossible. */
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

/** One block of text of a tree: its text, and for each character the marks it carries. */
export interface TextBlock {
  readonly text: string;
  readonly marks: readonly (readonly string[])[];
}

/** One list item of a tree: its box state, `null` for a plain item, and its words. */
interface ItemRead {
  readonly checked: boolean | null;
  readonly words: readonly string[];
}

/** A tree's text blocks and list items, in document order. */
interface TreeRead {
  readonly blocks: readonly TextBlock[];
  readonly items: readonly ItemRead[];
}

const WHITESPACE = /\s+/u;

function tokens(text: string): string[] {
  return text.split(WHITESPACE).filter((token) => token !== "");
}

/** Whether `node` is a text block: a node whose children hold text (a paragraph, a heading, a
 *  code block). */
export function isTextBlock(node: DocumentJSON): boolean {
  return (node.content ?? []).some((child) => child.type === "text");
}

/** The text of the text block `node`, with the marks of each of its characters; a hard break
 *  reads as a space. */
export function textBlockOf(node: DocumentJSON): TextBlock {
  let text = "";
  const marks: string[][] = [];
  for (const child of node.content ?? []) {
    const piece = child.type === "text" ? (child.text ?? "") : " ";
    const names = (child.marks ?? []).map((mark) => mark.type);
    text += piece;
    for (let index = 0; index < piece.length; index += 1) marks.push(names);
  }
  return { marks, text };
}

/** Reads `tree` into its text blocks (`isTextBlock`) and its list items. */
function readTree(tree: DocumentJSON): TreeRead {
  const blocks: TextBlock[] = [];
  const items: ItemRead[] = [];
  const visit = (node: DocumentJSON): TextBlock[] => {
    const children = node.content ?? [];
    if (isTextBlock(node)) {
      const block = textBlockOf(node);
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

/** Whether every character of `text[from, from + length)` of `block` carries `mark`. */
function covered(block: TextBlock, from: number, length: number, mark: string): boolean {
  for (let index = from; index < from + length; index += 1) {
    if (!(block.marks[index] ?? []).includes(mark)) return false;
  }
  return length > 0;
}

/** What `tree` holds as a fixture names it: every word in document order, each mark that covers a
 *  whole word, and each task item's box with the words the item holds. The case table's
 *  expectations are held to this reading of each seed (`e2e/__tests__/witness-cases.test.ts`). */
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

/** `from` with one of each of `taken` removed, where it holds one. */
function without<T>(from: readonly T[], taken: readonly T[], same: (a: T, b: T) => boolean): T[] {
  const left = [...from];
  for (const item of taken) {
    const at = left.findIndex((candidate) => same(candidate, item));
    if (at >= 0) left.splice(at, 1);
  }
  return left;
}

/** Whether two boxes name the same state of the same words. */
function sameBox(a: BoxExpectation, b: BoxExpectation): boolean {
  return a.checked === b.checked && a.words.join(" ") === b.words.join(" ");
}

/** What every surface must still hold: the fixture, less what each writer deleted on purpose, and
 *  with the words each writer added and each box a writer toggled flipped. A mark whose word was
 *  deleted goes with it, and a box keeps the words of its item that no writer deleted. */
export function expected(
  fixture: FixtureExpectation,
  deleted: readonly Deletion[],
  added: readonly string[],
  toggled: readonly BoxExpectation[] = []
): FixtureExpectation {
  const deletedWords = deleted.flatMap((deletion) => deletion.words);
  const words = [...without(fixture.words, deletedWords, (a, b) => a === b), ...added];
  const marks = without(
    fixture.marks,
    deleted.flatMap((deletion) => deletion.marks),
    (a, b) => a.word === b.word && a.mark === b.mark
  ).filter((mark) => words.includes(mark.word));
  const flipped = [...fixture.boxes];
  for (const toggle of toggled) {
    const at = flipped.findIndex((box) => sameBox(box, toggle));
    const box = flipped[at];
    if (box !== undefined) flipped[at] = { ...box, checked: !box.checked };
  }
  const boxes = without(
    flipped,
    deleted.flatMap((deletion) => deletion.boxes),
    sameBox
  ).map((box) => ({
    checked: box.checked,
    words: without(box.words, deletedWords, (a, b) => a === b),
  }));
  return { boxes, marks, words };
}

/** What one step does to the text, as the judge counts it. */
export interface StepChange {
  readonly deletes: Deletion;
  readonly adds: readonly string[];
  readonly toggles?: readonly BoxExpectation[];
}

/** What `steps`, in the order they were made, change in sum: a word one step adds and a later step
 *  deletes is neither added nor deleted, so an Undo of typed text takes that text out of what every
 *  surface must hold, not out of the fixture, and a Redo after it adds it back once. A word a
 *  step deletes that no earlier step added is the fixture's, deleted on purpose. */
export function netChange(steps: readonly StepChange[]): {
  readonly deleted: readonly Deletion[];
  readonly added: readonly string[];
  readonly toggled: readonly BoxExpectation[];
} {
  const added: string[] = [];
  const deleted: Deletion[] = [];
  const toggled: BoxExpectation[] = [];
  for (const step of steps) {
    const fromFixture: string[] = [];
    for (const word of step.deletes.words) {
      const at = added.indexOf(word);
      if (at >= 0) added.splice(at, 1);
      else fromFixture.push(word);
    }
    deleted.push({ ...step.deletes, words: fromFixture });
    added.push(...step.adds);
    toggled.push(...(step.toggles ?? []));
  }
  return { added, deleted, toggled };
}

/** One run of a surface's text the judge takes words out of: the token it came from and what of
 *  that token no expected word has taken yet, as pieces cut where a word was taken. */
interface Run {
  readonly token: string;
  pieces: string[];
}

/** Takes `word` out of the first piece of `runs` that holds it exactly, else the first that holds
 *  it inside a longer piece; answers the run it came from, or undefined where none holds it. */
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

/** Whether `words` holds `word`, inside a longer run of text or not, as a word is read. */
export function holdsWord(words: readonly string[], word: string): boolean {
  return words.some((token) => token.includes(word));
}

/** Whether a list item holds `word`, inside a longer run of text or not, as a word is read. */
function holds(item: ItemRead, word: string): boolean {
  return holdsWord(item.words, word);
}

/** What the items of a surface holding any of `words` read as, for a box loss's sentence. */
function describeItems(items: readonly ItemRead[], words: readonly string[]): string {
  const holding = items.filter((item) => words.some((word) => holds(item, word)));
  if (holding.length === 0) return "no item holds them";
  const state = (item: ItemRead) => (item.checked === null ? "plain" : `checked=${item.checked}`);
  return holding.map((item) => `an item that reads ${state(item)}`).join(", ");
}

/** What a box loss names: the box state and the words of its item left. */
function boxName(box: BoxExpectation): string {
  return `checked=${box.checked} of the item holding ${box.words.join(" ") || "no word left"}`;
}

/** Judges one surface against `want`, adding to the three lists. */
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
  // What no expected word took: an expected word again is a duplicate, a word a writer deleted
  // on purpose is extra text the merge kept, and a piece of any fixture or added word is a
  // duplicated fragment, such as the `A` of the measured `AA1`.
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

/** The judgement of `surfaces` against the fixture, less each writer's deletions, with each
 *  writer's added words and each box a writer toggled flipped (`netChange` gives all three for a
 *  run's steps). A surface that answered no tree loses everything it should hold. */
export function judge(input: {
  readonly fixture: FixtureExpectation;
  readonly deleted: readonly Deletion[];
  readonly added: readonly string[];
  readonly toggled?: readonly BoxExpectation[];
  readonly surfaces: readonly SurfaceRead[];
}): ContentJudgement {
  const want = expected(input.fixture, input.deleted, input.added, input.toggled);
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
