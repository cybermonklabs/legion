import { boxBlocks, micromarkBlocks } from "./textarea-list-box-reading";
import {
  editedText,
  joinEdits,
  type NewlineEdit,
  placeAfter,
  putAt,
  type SourceEdit,
} from "./textarea-list-edits";
import { taskBoxAt } from "./textarea-list-marker";
import { boxReadsIntent, keepsOtherLines } from "./textarea-list-newline-box-check";
import { blankForms, type Form } from "./textarea-list-newline-forms";
import {
  agreedBefore,
  boxAlone,
  changesLaterBlocks,
  holdsCodeOpen,
  rawKeepsAgreed,
  rawReadsNamed,
  typedWord,
} from "./textarea-list-newline-reader-check";
import {
  type Destination,
  destinationsOf,
  type MovedBlock,
  outline,
  type ReadBlock,
} from "./textarea-list-readback";
import { lineStart } from "./textarea-list-reading";

/**
 * The newline key's one edit contract: what the key means to do (`NewlineIntent`), named from the
 * box's reading of the text before the key, and the one check that each result of the key passes
 * before the key writes it (`checkedNewline`). Check 1 is `textarea-list-newline-box-check.ts`'s,
 * checks 2 to 4 are `textarea-list-newline-reader-check.ts`'s, and the forms with blank lines it
 * tries are `textarea-list-newline-forms.ts`'s.
 *
 * Words used in these modules: the box's reading is `boxBlocks`; micromark's reading is
 * `micromarkBlocks`, micromark with the box's extensions and none of the box's own empty items,
 * as a reader of the stored text reads it. A chain line is a line of list markers alone that the
 * box reads as a chain of empty items right under an item's words, where micromark reads the
 * markers as words or as a heading's underline (`isEmptyItemChain`). A chain run is such a line
 * and the empty items the box reads under it on lines of their own, down to the first item with
 * words.
 */

/** What the newline key means to do. Offsets are those of the text before the key.
 *
 *  - `split`: a split of the item whose marker starts at `item`. At the end of one of its own
 *    paragraphs or inside one (`start` false), the new item goes right after it, in the same
 *    list, and takes what follows the caret in that paragraph, `words` being where the paragraph
 *    starts, and every block the item holds after it. At the start of its first paragraph, or on
 *    an empty item that holds blocks (`start` true), a new empty item goes right before it, and
 *    the split item keeps its words, its task state and everything it holds; there the old marker
 *    becomes the new empty item and the marker the key writes leads the split item. `words` is
 *    undefined where the item opens with no paragraph. `box` is whether the item the key adds takes
 *    an unchecked box, and `bare` whether the new item's marker line holds no words of its own, at
 *    the end of the words or of a line inside them. The marker the key writes stands `lead`
 *    characters past the start of the line of the caret the plain form leaves, or before that
 *    start where `lead` is negative: at the start of a task's words that open on the line after
 *    its kept box, the caret ends on that line, under the marker (`keptBox` in
 *    `textarea-list-newline-split.ts`). Where the marker line a split at the start empties would
 *    read as a thematic break, `bullet` is the bullet the item's list takes in place of its own
 *    on that line, on the new marker and on each later item of the list (`emptiedLine`).
 *  - `lift`: the item whose marker starts at `item` moves out one level, as Shift+Tab moves it,
 *    with the blocks `moved` names and the marker it writes for the item, that of the list the
 *    item joins (`itemLiftPlan` in `textarea-list-move.ts`).
 *  - `remove`: the marker of the empty item whose marker starts at `item` goes, and its line is
 *    left a paragraph line of its parent or the end of the list, with a blank line put in at the
 *    start of each line that starts at an offset of `blankLines`.
 *  - `box`: the item whose first paragraph starts at `words` with a task's box and words right
 *    after it becomes the task the box asks for, with a space after the box. */
export type NewlineIntent =
  | SplitIntent
  | { readonly kind: "lift"; readonly item: number; readonly moved: readonly MovedBlock[] }
  | { readonly kind: "remove"; readonly item: number; readonly blankLines: readonly number[] }
  | { readonly kind: "box"; readonly words: number };

/** A split of an item (`NewlineIntent`). */
export interface SplitIntent {
  readonly kind: "split";
  readonly start: boolean;
  readonly item: number;
  readonly words: number | undefined;
  readonly box: boolean;
  readonly bare: boolean;
  readonly lead: number;
  readonly bullet?: string;
}

/** The plain form of a result of the newline key: what it means to do (`intent`), its edits of the
 *  text before the key, in order of `start` and apart, and the caret it leaves. Where it joins a
 *  sublist's first marker onto its new marker line, `ownLine` holds the edits and caret of the
 *  form that puts the new marker on a line of its own above that sublist instead. */
export interface NewlinePlan {
  readonly intent: NewlineIntent;
  readonly edits: readonly SourceEdit[];
  readonly caret: number;
  readonly ownLine?: { readonly edits: readonly SourceEdit[]; readonly caret: number };
}

/** The blocks of a text as the box (`box`) and as micromark (`raw`) read it. */
export interface Readings {
  readonly box: readonly ReadBlock[];
  readonly raw: readonly ReadBlock[];
}

/** Both readings of `text`, from the one reading of the text the source keeps for both. */
function readings(text: string): Readings | undefined {
  const box = outline(text, boxBlocks(text));
  const raw = outline(text, micromarkBlocks(text));
  return box === undefined || raw === undefined ? undefined : { box, raw };
}

/** The blocks of the box's reading of the text before the key that the intent names: the item it
 *  splits, lifts or removes the marker of, or whose box it spaces (`item`); the paragraph the
 *  caret stands in (`paragraph`); the blocks a split moves into the new item (`into`); where a
 *  lift or a removal puts blocks (`moved`); and the box of a lifted empty task, which the lift
 *  writes unchecked (`respelled`). */
export interface Named {
  readonly intent: NewlineIntent;
  readonly item: ReadBlock;
  readonly paragraph: ReadBlock | undefined;
  readonly into: ReadonlySet<ReadBlock>;
  readonly moved: ReadonlyMap<ReadBlock, Destination>;
  readonly respelled: ReadBlock | undefined;
}

/** The blocks of `before`, the box's reading of `text`, the text before the key, that `intent`
 *  names; undefined where `before` holds none of them. */
function named(
  text: string,
  before: readonly ReadBlock[],
  intent: NewlineIntent
): Named | undefined {
  const itemAt = intent.kind === "box" ? undefined : intent.item;
  const wordsAt = intent.kind === "split" || intent.kind === "box" ? intent.words : undefined;
  const paragraph =
    wordsAt === undefined
      ? undefined
      : before.find((block) => !block.holds && block.at === wordsAt);
  const item =
    itemAt === undefined
      ? paragraph?.holder
      : before.find((block) => block.holds && block.at === itemAt);
  if (item === undefined || (wordsAt !== undefined && paragraph === undefined)) return undefined;
  let moved = new Map<ReadBlock, Destination>();
  let into: readonly ReadBlock[] = [];
  let respelled: ReadBlock | undefined;
  if (intent.kind === "split" && !intent.start) {
    if (paragraph === undefined) return undefined;
    into = before.filter((block) => block.holder === item && block.at > paragraph.at);
  } else if (intent.kind === "lift") {
    const destinations = destinationsOf(before, intent.moved);
    if (destinations === undefined) return undefined;
    moved = destinations;
    respelled = before.find(
      (block) =>
        block.holder === item && boxAlone(text, block) && taskBoxAt(text, block.at, "editor")
    );
  } else if (intent.kind === "remove") {
    moved.set(item, { kind: "gone" });
  }
  return { intent, into: new Set(into), item, moved, paragraph, respelled };
}

/** Why a form fails the contract: the check it fails, 1 to 4, what failed there, and whether it
 *  changes a block that stood after the named item, outside it (`later`). A preceding failure can
 *  be reported while the later-block comparison still finds such a change. */
export interface Failure {
  readonly check: number;
  readonly reason: string;
  readonly later: boolean;
}

/** The first of checks 1 to 4, past check 1's bytes, that `written`, a form of the result that
 *  `edits` make of `text`, fails, for the intent `names` holds and `before`, the readings of `text`,
 *  where `after` reads `written` and the caret stands at `caret`; undefined where it passes them
 *  all. */
function formFailure(
  text: string,
  written: string,
  edits: readonly SourceEdit[],
  before: Readings,
  after: Readings,
  names: Named,
  agreed: ReadonlyMap<ReadBlock, ReadBlock>,
  caret: number
): Failure | undefined {
  const place = placeAfter(edits);
  const read = boxReadsIntent(text, written, before.box, after.box, place, names, caret);
  const failure =
    "check" in read
      ? read
      : (rawReadsNamed(text, written, edits, before, after, read.compared, read.priors) ??
        rawKeepsAgreed(written, before, after, place, names, read.gone, agreed));
  if (failure !== undefined) {
    return failure.later || !changesLaterBlocks(written, before, after, place, names, agreed)
      ? failure
      : { ...failure, later: true };
  }
  return typedWord(written, caret);
}

/** Why the key changes nothing where no form passes, from `failed`, the check each form failed:
 *  `typedWord` where a form that passed the first three checks failed the typed word; `heldCode`
 *  where micromark's reading of `plain`, the plain form (`raw`), still holds indented code open at
 *  one of `empties`, the places of the empty items the plain form writes or leaves, where no blank
 *  line or other form can end it; `laterBlock`
 *  where `intent` changes an empty item or adds an item whose marker line holds no words, and
 *  every form changes a block that stood after the item it names, even where an earlier block
 *  supplied its first failure. For the split of an empty item that holds a sublist
 *  (`sublistSplit`), `laterBlock` also takes a form that fails check 1 or 2, the readings of the
 *  items the intent names, where some form changes such a later block: the new empty item right
 *  before the split item can take in its holder's next block. Undefined for any other case, which
 *  is no reason to change nothing. */
function refusal(
  intent: NewlineIntent,
  sublistSplit: boolean,
  failed: readonly { readonly failure: Failure }[],
  plain: string,
  raw: readonly ReadBlock[],
  empties: readonly (number | undefined)[]
): "laterBlock" | "typedWord" | "heldCode" | undefined {
  if (failed.some(({ failure }) => failure.check === 4)) return "typedWord";
  if (empties.some((at) => at !== undefined && holdsCodeOpen(plain, raw, at))) return "heldCode";
  const emptyOrBare =
    intent.kind === "lift" || intent.kind === "remove" || (intent.kind === "split" && intent.bare);
  if (emptyOrBare && failed.every(({ failure }) => failure.later)) return "laterBlock";
  if (
    sublistSplit &&
    failed.every(({ failure }) => failure.later || failure.check <= 2) &&
    failed.some(({ failure }) => failure.later)
  ) {
    return "laterBlock";
  }
  return undefined;
}

/** The error for a case where no form passes and no reason to change nothing holds (`refusal`): the
 *  text, the caret, the intent and each form's failed check. No result goes unchecked, and the key
 *  makes up no refusal of its own, so it reports such a case rather than change nothing. */
function unlisted(
  text: string,
  caret: number,
  intent: NewlineIntent,
  failures: readonly string[]
): Error {
  const report = JSON.stringify({ caret, failures, intent, text });
  return new Error(`The newline key has no passing form and no named refusal: ${report}`);
}

/** The empty marker's place in `written`, the text that `edits` write for `intent`, with the
 *  caret they leave at `at`, where `item` names the intent's item before the key: the item for a
 *  lift and for a split at the start of the words, and the new marker for any other split. */
function emptyMarkerAt(
  intent: NewlineIntent,
  item: ReadBlock,
  edits: readonly SourceEdit[],
  written: string,
  at: number
): number | undefined {
  if (intent.kind === "lift" || (intent.kind === "split" && intent.start)) {
    return placeAfter(edits)(item.at);
  }
  return intent.kind === "split" ? lineStart(written, at) + intent.lead : undefined;
}

/** The place in the plain form, which `edits` write, of the item that a lift leaves empty: the
 *  lifted item's holder where, in `before`, the box's reading of the text before the key, it holds
 *  the lifted item alone, as the outer item of `- * [ ]` does. */
function leftEmptyAt(
  names: Named,
  before: readonly ReadBlock[],
  edits: readonly SourceEdit[]
): number | undefined {
  const holder = names.item.holder;
  if (names.intent.kind !== "lift" || holder?.kind !== "listItem") return undefined;
  const held = before.filter((block) => block.holder === holder);
  return held.length === 1 ? placeAfter(edits)(holder.at) : undefined;
}

/** The newline key's result for `plan` on `text` with the caret at `caret`, or a result that
 *  changes nothing. Its forms are tried in order: the plain form, and for a split or a lift a blank
 *  line before the empty marker's line, before the topmost line of each relevant chain run, and at
 *  both places (`blankForms`). A plain form that joins a sublist's first marker onto
 *  the new marker line is followed by the form with that marker line on a line of its own and
 *  then by that form's blank lines instead (`ownLine`), four forms in all at most. A removal
 *  already writes its blank lines (`blankLines`), and tries only the blank lines before chain runs
 *  next. Inside a quote each blank carries the quote's markers.
 *  The first form that passes all four checks is written: the
 *  box reads the intent and no line outside the affected items changes but by a blank line
 *  (`keepsOtherLines`, `boxReadsIntent`), micromark reads the items the intent names and the block
 *  right before each as the box does (`rawReadsNamed`), micromark keeps each block it read as the
 *  box did (`rawKeepsAgreed`), and a word typed at the caret the form leaves keeps every later
 *  block (`typedWord`). Where no form passes, the key changes nothing for one of three reasons
 *  (`refusal`): every form that passed the first three checks failed the typed word; micromark
 *  still holds indented code open at the empty marker's place, or at the item a lift leaves empty
 *  (`leftEmptyAt`); or a change on an empty item, or a
 *  new item whose marker line holds no words, would change a later block that no form keeps. The
 *  plan changes nothing on its own where Shift+Tab would (`emptyItemPlan`). Any other case throws
 *  `unlisted`'s error. Each text is read once, both views together: the text
 *  before the key, each form and each typed word, nine readings at most. */
export function checkedNewline(text: string, plan: NewlinePlan, caret: number): NewlineEdit {
  const { intent } = plan;
  const before = readings(text);
  const names = before === undefined ? undefined : named(text, before.box, intent);
  const plain = editedText(text, plan.edits);
  const first = readings(plain);
  const unplaced: Failure = {
    check: 1,
    later: false,
    reason: "a block of the form has no place in it",
  };
  if (before === undefined || names === undefined) {
    throw unlisted(text, caret, intent, ["the box reads no block the intent names"]);
  }
  if (first === undefined || plan.edits.length === 0) {
    const reason = first === undefined ? unplaced.reason : "the form writes no edit";
    throw unlisted(text, caret, intent, [`the plain form: check 1, ${reason}`]);
  }
  const agreed = agreedBefore(text, before, names);
  const failed: { readonly form: string; readonly failure: Failure }[] = [];
  let tried = 0;
  // Tries the forms of one way to write the result, `edits` with the caret at `at`, whose plain
  // form `written` reads as `read`: that plain form and, where `blanks`, its forms with blank
  // lines, while fewer than four forms were tried; for the own-line form (`own`) under its name.
  // Every form writes the plain form's edits and blank lines alone, so check 1's bytes judge
  // those edits once for them all, and no form is tried where they fail. Returns the key's edit
  // where a form passes.
  const tryForms = (
    edits: readonly SourceEdit[],
    at: number,
    written: string,
    read: Readings,
    blanks: boolean,
    own: boolean
  ): NewlineEdit | undefined => {
    const placed = placeAfter(edits);
    const empty = emptyMarkerAt(intent, names.item, edits, written, at);
    const bytes = keepsOtherLines(text, edits, names, before.box);
    if (bytes !== undefined) {
      failed.push({ failure: bytes, form: own ? "every own-line form" : "every form" });
      return undefined;
    }
    const forms: readonly Form[] = [
      { blanks: [], name: own ? "the own-line form" : "the plain form" },
      ...(blanks
        ? blankForms(
            text,
            written,
            edits,
            before,
            read.box,
            names,
            placed,
            empty,
            intent.kind === "split" ? caret : names.item.at
          ).map((form) => (own ? { ...form, name: `the own-line form with ${form.name}` } : form))
        : []),
    ];
    for (const { blanks: lines, name } of forms) {
      if (tried === 4) return undefined;
      tried++;
      const shift = (offset: number) =>
        lines.reduce((to, blank) => (offset >= blank.at ? to + blank.text.length : to), offset);
      const made = [...lines]
        .sort((a, b) => b.at - a.at)
        .reduce<readonly SourceEdit[]>((all, blank) => putAt(all, blank.at, blank.text), edits);
      const result = lines.length === 0 ? written : editedText(text, made);
      const after = lines.length === 0 ? read : readings(result);
      const left = shift(at);
      const failure =
        after === undefined
          ? unplaced
          : formFailure(text, result, made, before, after, names, agreed, left);
      if (failure === undefined) {
        const joined = joinEdits(text, made[0].start, made[made.length - 1].end, made);
        return { caret: left, end: joined.end, start: joined.start, text: joined.replacement };
      }
      failed.push({ failure, form: name });
    }
    return undefined;
  };
  const ownLine = plan.ownLine;
  const edit = tryForms(plan.edits, plan.caret, plain, first, ownLine === undefined, false);
  if (edit !== undefined) return edit;
  if (ownLine !== undefined) {
    const ownPlain = editedText(text, ownLine.edits);
    const ownRead = readings(ownPlain);
    const ownEdit =
      ownRead === undefined
        ? undefined
        : tryForms(ownLine.edits, ownLine.caret, ownPlain, ownRead, true, true);
    if (ownEdit !== undefined) return ownEdit;
    if (ownRead === undefined) failed.push({ failure: unplaced, form: "the own-line form" });
  }
  const empty = emptyMarkerAt(intent, names.item, plan.edits, plain, plan.caret);
  const left = leftEmptyAt(names, before.box, plan.edits);
  const sublistSplit =
    intent.kind === "split" &&
    intent.start &&
    intent.words === undefined &&
    before.box.find((block) => block.holder === names.item)?.kind === "listItem";
  if (refusal(intent, sublistSplit, failed, plain, first.raw, [empty, left]) !== undefined) {
    return { caret, end: caret, start: caret, text: "" };
  }
  throw unlisted(
    text,
    caret,
    intent,
    failed.map(({ failure, form }) => `${form}: check ${failure.check}, ${failure.reason}`)
  );
}
