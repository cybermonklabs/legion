import type { SourceEdit } from "./textarea-list-edits";
import type { Destination, MovedBlock, ReadBlock } from "./textarea-list-readback";
import type { Block } from "./textarea-list-reading";

/** The terms of the newline key's contract that its plan, its one check (`checkedNewline`) and the
 *  checks and forms that check runs share: what the key means to do (`NewlineIntent`) and the plan
 *  that names it (`NewlinePlan`), both readings of a text (`Readings`), the blocks the intent names
 *  (`Named`), what check 1 reads of a form (`FormReading`) and why a form fails (`Failure`). */

/** What the newline key means to do. Offsets are those of the text before the key.
 *
 *  - `split`: a split of the item whose marker starts at `item`. At the end of one of its own
 *    paragraphs or inside one (`start` false), the new item goes right after it, in the same
 *    list, and takes what follows `cut` in that paragraph, `words` being where the paragraph
 *    starts, and every block the item holds after it: `cut` is where the new item's words start,
 *    the caret's place once a caret inside a construct the keys keep whole, in a mark's delimiters
 *    or before a hard break stands at its edge, the blanks there aside. At the start of its first
 *    paragraph, or on an empty item that holds blocks (`start` true), a new empty item goes right
 *    before it, and the split item keeps its words, its task state and everything it holds; there
 *    the old marker becomes the new empty item and the marker the key writes leads the split item.
 *    `words` is undefined where the item opens with no paragraph. `box` is whether the item the
 *    key adds takes an unchecked box, and `bare` whether the new item's marker line holds no words
 *    of its own, at the end of the words or of a line inside them. The marker the key writes
 *    stands `lead` characters past the start of the line of the caret the plain form leaves, or
 *    before that start where `lead` is negative: at the start of a task's words that open on the
 *    line after its kept box, the caret ends on that line, under the marker (`keptBox` in
 *    `textarea-list-newline-split-context.ts`). Where the marker line a split at the start
 *    empties would read as a thematic break, `bullet` is the bullet the item's list takes in place
 *    of its own on that line, on the new marker and on each later item of the list
 *    (`emptiedLine`).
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
  readonly cut: number;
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

/** The blocks of a text as the box (`box`) and as micromark (`raw`) read it, the node of the
 *  box's reading that each block of `box` that holds no other stands for (`leaves`), and the box's
 *  reading itself (`tree`). */
export interface Readings {
  readonly box: readonly ReadBlock[];
  readonly raw: readonly ReadBlock[];
  readonly leaves: ReadonlyMap<ReadBlock, Block>;
  readonly tree: readonly Block[];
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

/** What check 1 reads of a form of the result (`boxReadsIntent`): the text before the key and the
 *  form (`written`), the box's reading of each (`before`, `after`), the node of the box's reading
 *  that each block of those that holds no other stands for (`leafOf`), where each offset of `text`
 *  stands in `written` (`place`), the caret the form leaves, and the blocks the intent names
 *  (`names`). */
export interface FormReading {
  readonly text: string;
  readonly written: string;
  readonly before: readonly ReadBlock[];
  readonly after: readonly ReadBlock[];
  readonly leafOf: (block: ReadBlock) => Block | undefined;
  readonly place: (offset: number) => number;
  readonly caret: number;
  readonly names: Named;
}

/** Why a form fails the contract: the check it fails, 1 to 4, what failed there, and whether it
 *  changes a block that stood after the named item, outside it (`later`). A preceding failure can
 *  be reported while the later-block comparison still finds such a change. `misplaced` marks a
 *  check-1 failure that is an error of the plan, which no refusal takes: the caret stands where the
 *  intent puts none, the marker the key writes stands elsewhere than its `lead` or takes other
 *  blanks after it than the key writes there, or a block or words stand on a line a removal
 *  writes, or the line it leaves stands outside the removed item's holder. `keptTabBox` marks a
 *  check-1 failure of a task whose `[\t]` box keeps its bytes on a line the form moves to a column
 *  where GFM reads it as words: the key keeps a moved box's bytes, so no form can keep that task. */
export interface Failure {
  readonly check: number;
  readonly reason: string;
  readonly later: boolean;
  readonly misplaced?: boolean;
  readonly keptTabBox?: boolean;
}
