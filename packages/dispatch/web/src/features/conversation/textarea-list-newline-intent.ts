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
import { intentFault } from "./textarea-list-newline-caret-check";
import type {
  Failure,
  Named,
  NewlineIntent,
  NewlinePlan,
  Readings,
} from "./textarea-list-newline-contract";
import { blankForms, type Form } from "./textarea-list-newline-forms";
import {
  agreedBefore,
  changesLaterBlocks,
  holdsCodeOpen,
  openHtmlBefore,
  rawKeepsAgreed,
  rawReadsNamed,
  typedWord,
} from "./textarea-list-newline-reader-check";
import {
  boxAlone,
  type Destination,
  destinationsOf,
  firstIn,
  outline,
  type ReadBlock,
} from "./textarea-list-readback";
import { type Block, lineEndAt, lineStart } from "./textarea-list-reading";
import { holdsBlocks } from "./textarea-list-tree";

/**
 * The newline key's one edit contract: what the key means to do (`NewlineIntent`), named from the
 * box's reading of the text before the key, and the one check that each result of the key passes
 * before the key writes it (`checkedNewline`).
 *
 * Words used in the contract: the box's reading is `boxBlocks`; micromark's reading is
 * `micromarkBlocks`, micromark with the box's extensions and none of the box's own empty items,
 * as a reader of the stored text reads it. A chain line is a line of list markers alone that the
 * box reads as a chain of empty items right under an item's words, where micromark reads the
 * markers as words or as a heading's underline (`isEmptyItemChain`). A chain run is such a line
 * and the empty items the box reads under it on lines of their own, down to the first item with
 * words.
 */

/** Both readings of `text`, from the one reading of the text the source keeps for both, the node
 *  of the box's reading each block of it that holds no other stands for, and that reading. */
function readings(text: string): Readings | undefined {
  const blocks = boxBlocks(text);
  const box = outline(text, blocks);
  const raw = outline(text, micromarkBlocks(text));
  if (box === undefined || raw === undefined) return undefined;
  const nodes = new Map<number, Block>();
  const visit = (each: readonly Block[]) => {
    for (const node of each) {
      const at = node.position?.start.offset;
      if (holdsBlocks(node)) visit(node.children);
      else if (at !== undefined) nodes.set(at, node);
    }
  };
  visit(blocks);
  const leaves = new Map<ReadBlock, Block>();
  for (const block of box) {
    const node = block.holds ? undefined : nodes.get(block.at);
    if (node !== undefined) leaves.set(block, node);
  }
  return { box, leaves, raw, tree: blocks };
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
  const read = boxReadsIntent(text, written, before, after, place, names, caret);
  const failure =
    read.kind === "failed"
      ? read.failure
      : (rawReadsNamed(text, written, edits, before, after, read.compared, read.priors) ??
        rawKeepsAgreed(written, before, after, place, names, read.gone, agreed));
  if (failure !== undefined) {
    return failure.later || !changesLaterBlocks(written, before, after, place, names, agreed)
      ? failure
      : { ...failure, later: true };
  }
  return typedWord(
    written,
    caret,
    names.intent.kind === "remove" && read.kind === "read" ? read : undefined
  );
}

/** Why the key changes nothing where no form passes, from `failed`, the check each form failed:
 *  none where a form errs in its caret, the marker the key writes or the line a removal leaves
 *  (`misplaced`), the plan's own error, but for a removal whose empty holder micromark reads as
 *  words under indented code it still holds open, whatever line the removal writes (`heldCode`);
 *  `typedWord` where a form that passed the first three checks failed the typed word, a later
 *  block it changes; `heldCode`
 *  where micromark's reading of `plain`, the plain form (`raw`), still holds indented code open at
 *  one of `empties`, the places of the empty items the plain form writes or leaves, where no blank
 *  line or other form can end it; `keptTabBox` where every form fails only by a task whose `[\t]`
 *  box keeps its bytes on a line the form moves to a column where GFM reads it as words, as the
 *  key keeps a moved box's bytes, so no form keeps that task; `laterBlock`
 *  where `intent` changes an empty item or adds an item whose marker line holds no words, and
 *  every form changes a block that stood after the item it names, even where an earlier block
 *  supplied its first failure. For the split of an empty item that
 *  holds a sublist (`sublistSplit`), `laterBlock` also takes a form that fails check 1 or 2, the
 *  readings of the items the intent names, where some form changes such a later block: the new
 *  empty item right before the split item can take in its holder's next block. Undefined for any
 *  other case, which is no reason to change nothing. */
function refusal(
  intent: NewlineIntent,
  sublistSplit: boolean,
  failed: readonly { readonly failure: Failure }[],
  plain: string,
  raw: readonly ReadBlock[],
  empties: readonly (number | undefined)[]
): "laterBlock" | "typedWord" | "heldCode" | "keptTabBox" | undefined {
  const heldCode = empties.some((at) => at !== undefined && holdsCodeOpen(plain, raw, at));
  if (failed.some(({ failure }) => failure.misplaced) && !(intent.kind === "remove" && heldCode)) {
    return undefined;
  }
  if (failed.some(({ failure }) => failure.check === 4)) return "typedWord";
  if (heldCode) return "heldCode";
  if (failed.every(({ failure }) => failure.keptTabBox)) return "keptTabBox";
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

/** `text` with the HTML block of kinds 1 to 5 that opens at `opening`, which only the empty item's
 *  marker after it ends (`openHtmlBefore`), closed: its first line from its `<` on takes a `p`
 *  tag's opening and blanks, as many bytes as it held, so every offset of `text` stands where it
 *  stood and the block still holds its later lines, but a blank line ends it. `<p` opens a block
 *  of kind 6, which `openHtmlBefore` does not read, so the check of the copy closes no block again
 *  and calls itself no further. */
function closedHtml(text: string, opening: number): string {
  const end = lineEndAt(text, opening);
  return `${text.slice(0, opening)}<p${" ".repeat(end - opening - 2)}${text.slice(end)}`;
}

/** Throws `unlisted`'s error for `text` where `plan` errs as a plan for `text` with its open HTML
 *  block, which opens at `opening`, closed (`closedHtml`): there no form fails on that block, so
 *  the checks judge the plan as they judge it after any closed block, its kind, its edits, the
 *  line it empties and its caret, and they throw where it errs. The error of that check is the
 *  thrown error's cause. */
function judgedAsClosed(text: string, plan: NewlinePlan, caret: number, opening: number): void {
  try {
    checkedNewline(closedHtml(text, opening), plan, caret);
  } catch (error) {
    const reason = error instanceof Error ? error.message : String(error);
    throw unlisted(text, caret, plan.intent, [`with the HTML block closed: ${reason}`], error);
  }
}

/** The error for a case where no form passes and no reason to change nothing holds (`refusal`): the
 *  text, the caret, the intent and each form's failed check. No result goes unchecked, and the key
 *  makes up no refusal of its own, so it reports such a case rather than change nothing. */
function unlisted(
  text: string,
  caret: number,
  intent: NewlineIntent,
  failures: readonly string[],
  cause?: unknown
): Error {
  const report = JSON.stringify({ caret, failures, intent, text });
  const message = `The newline key has no passing form and no named refusal: ${report}`;
  return cause === undefined ? new Error(message) : new Error(message, { cause });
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

/** The place in the plain form, which `edits` write, of the item that a lift or a removal leaves
 *  empty: the lifted item's holder where, in `before`, the box's reading of the text before the
 *  key, it holds the lifted item alone, as the outer item of `- * [ ]` does; the removed item's
 *  holder where its marker stands on the removed item's line of `text`, which the removal leaves
 *  with that marker alone. */
function leftEmptyAt(
  text: string,
  names: Named,
  before: readonly ReadBlock[],
  edits: readonly SourceEdit[]
): number | undefined {
  const { intent, item } = names;
  const holder = item.holder;
  if (holder?.kind !== "listItem") return undefined;
  if (intent.kind === "remove") {
    return lineStart(text, holder.at) === lineStart(text, item.at)
      ? placeAfter(edits)(holder.at)
      : undefined;
  }
  if (intent.kind !== "lift") return undefined;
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
 *  block (`typedWord`). On an empty item right after an HTML block of kinds 1 to 5 that stays open
 *  there (`openHtmlBefore`), only the item's marker ends that block, and the blank lines or the
 *  line a form leaves would join it, so the key changes nothing, even where a form would pass: the
 *  plan is judged as for the text with that block closed (`judgedAsClosed`), and throws there where
 *  it errs. Where no form passes, the key changes nothing for one of four reasons (`refusal`):
 *  every form that passed the first three checks failed the typed word; micromark still holds
 *  indented code open at the empty marker's place, or at the item a lift or a removal leaves
 *  empty (`leftEmptyAt`); every form moves a task's `[\t]` box to a column where GFM reads it as
 *  words; or a change on an empty item, or a new item whose marker line holds no words, would
 *  change a later block that no form keeps. The
 *  plan changes nothing on its own where Shift+Tab would (`emptyItemPlan`). An intent whose item is
 *  not the one the caret before the key stands in, or a split whose new marker's lead or cut stands
 *  elsewhere than that caret puts them (`intentFault`), and any other case where no form passes,
 *  throws `unlisted`'s error. Each text is read once, both views together: the text before the
 *  key, each form and each typed word, nine readings at most, and after an open HTML block the
 *  text before the key and the closed control's. */
export function checkedNewline(text: string, plan: NewlinePlan, caret: number): NewlineEdit {
  const { intent } = plan;
  const before = readings(text);
  const names = before === undefined ? undefined : named(text, before.box, intent);
  if (before === undefined || names === undefined) {
    throw unlisted(text, caret, intent, ["the box reads no block the intent names"]);
  }
  const fault = intentFault(text, names, caret);
  if (fault !== undefined) throw unlisted(text, caret, intent, [`the intent: check 1, ${fault}`]);
  const opening =
    intent.kind === "lift" || intent.kind === "remove"
      ? openHtmlBefore(text, before.raw, intent.item)
      : undefined;
  if (opening !== undefined) {
    judgedAsClosed(text, plan, caret, opening);
    return { caret, end: caret, start: caret, text: "" };
  }
  const plain = editedText(text, plan.edits);
  const first = readings(plain);
  const unplaced: Failure = {
    check: 1,
    later: false,
    reason: "a block of the form has no place in it",
  };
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
      const blankEdits = [...lines]
        .sort((a, b) => a.at - b.at)
        .map((blank) => ({ end: blank.at, start: blank.at, text: blank.text }));
      const made = blankEdits.reduceRight<readonly SourceEdit[]>(
        (all, blank) => putAt(all, blank.start, blank.text),
        edits
      );
      const result = lines.length === 0 ? written : editedText(text, made);
      const after = lines.length === 0 ? read : readings(result);
      const left = placeAfter(blankEdits)(at);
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
  const left = leftEmptyAt(text, names, before.box, plan.edits);
  const sublistSplit =
    intent.kind === "split" &&
    intent.start &&
    intent.words === undefined &&
    firstIn(before.box, names.item)?.kind === "listItem";
  const empties = [empty, left];
  if (refusal(intent, sublistSplit, failed, plain, first.raw, empties) !== undefined) {
    return { caret, end: caret, start: caret, text: "" };
  }
  throw unlisted(
    text,
    caret,
    intent,
    failed.map(({ failure, form }) => `${form}: check ${failure.check}, ${failure.reason}`)
  );
}
