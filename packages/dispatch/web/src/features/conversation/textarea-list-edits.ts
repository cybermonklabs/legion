/**
 * The edits the list keys make of a box's text, and the offset arithmetic every plan of them
 * shares: the text once edits are made, where an offset stands after them or stood before them,
 * and one edit, or one list of edits, made of several.
 */

/** A change of a box's text that a list edit is made of: `text` for `start`..`end`. */
export interface SourceEdit {
  readonly start: number;
  readonly end: number;
  readonly text: string;
}

/** A list edit of a box's text that also puts the caret: `text` for `start`..`end`, and the
 *  caret's offset in the new text. The newline key (`listNewlineEdit`) and list typing
 *  (`listTypingEdit`) plan it, and `textarea-list-keys.ts` makes it. */
export interface NewlineEdit extends SourceEdit {
  readonly caret: number;
}

/** A list key's edit of a box's text: `replacement` for `start`..`end`, and where an offset of the
 *  old text stands in the new one. */
export interface ListTabEdit {
  readonly start: number;
  readonly end: number;
  readonly replacement: string;
  readonly map: (position: number) => number;
}

/** Whether `edit` leaves the text as it was: it puts nothing in place of nothing. */
export function changesNothing(edit: ListTabEdit): boolean {
  return edit.start === edit.end && edit.replacement === "";
}

/** `text` once `edit`, a list key's edit of it, is made: its `replacement` in place of
 *  `start`..`end`. */
export function editMade(text: string, edit: ListTabEdit): string {
  return text.slice(0, edit.start) + edit.replacement + text.slice(edit.end);
}

/** `text` from `start` to `end`, the whole of it where neither is given, once `edits`, in order of
 *  `start`, apart and inside that span, are made to it. */
export function editedText(
  text: string,
  edits: readonly SourceEdit[],
  start = 0,
  end = text.length
): string {
  const pieces: string[] = [];
  let copied = start;
  for (const edit of edits) {
    pieces.push(text.slice(copied, edit.start), edit.text);
    copied = edit.end;
  }
  pieces.push(text.slice(copied, end));
  return pieces.join("");
}

/** Where each offset of a text stands once `edits`, in order of `start` and apart, are made to it:
 *  past each edit that ends at or before it, so an offset where text is put in stands after that
 *  text, as a marker or a line a key puts an indent or a blank line before does; an offset inside
 *  the text an edit replaces stands where the edit's text then starts, as far into it as it stood
 *  in what it replaced. */
export function placeAfter(edits: readonly SourceEdit[]): (offset: number) => number {
  return (offset) => {
    let shift = 0;
    for (const edit of edits) {
      if (edit.start > offset) break;
      if (offset < edit.end) {
        return edit.start + shift + Math.min(offset - edit.start, edit.text.length);
      }
      shift += edit.text.length - (edit.end - edit.start);
    }
    return offset + shift;
  };
}

/** Where `at`, an offset of the text `edits` write, stood in the text before them; undefined
 *  inside the text an edit writes. */
export function placeBefore(edits: readonly SourceEdit[], at: number): number | undefined {
  let shift = 0;
  for (const edit of edits) {
    const from = edit.start + shift;
    if (at < from) break;
    if (at < from + edit.text.length) return undefined;
    shift += edit.text.length - (edit.end - edit.start);
  }
  return at - shift;
}

/** `edits`, in order of `start` and apart, with `put` written where the text they write holds
 *  `at`: as an edit of its own where that text keeps the text before them, also right before an
 *  edit that starts there, and anywhere else inside the text of the edit that writes `at`. */
export function putAt(edits: readonly SourceEdit[], at: number, put: string): SourceEdit[] {
  let shift = 0;
  for (const [index, edit] of edits.entries()) {
    const from = edit.start + shift;
    if (at <= from) {
      const own = { end: at - shift, start: at - shift, text: put };
      return [...edits.slice(0, index), own, ...edits.slice(index)];
    }
    if (at < from + edit.text.length) {
      const text = `${edit.text.slice(0, at - from)}${put}${edit.text.slice(at - from)}`;
      return [...edits.slice(0, index), { ...edit, text }, ...edits.slice(index + 1)];
    }
    shift += edit.text.length - (edit.end - edit.start);
  }
  return [...edits, { end: at - shift, start: at - shift, text: put }];
}

/** The edit that makes `edits`, in order of `start` and apart, to `text` from `start` to `end`.
 *  `map` takes an offset where an edit puts text in past that text, also where another edit ends
 *  there, so a caret after a respelled bare marker goes past the space written after it
 *  (`placeAfter`). */
export function joinEdits(
  text: string,
  start: number,
  end: number,
  edits: readonly SourceEdit[]
): ListTabEdit {
  return { end, map: placeAfter(edits), replacement: editedText(text, edits, start, end), start };
}

/** `first`, an edit of `text`, and then `then`, edits of the text `first` writes, in order of
 *  `start` and apart, as edits of `text` in order of `start` and apart. The edits of `then` that
 *  overlap the text `first` writes join it in one edit; each other one stays an edit of its own at
 *  its place in `text`, before `first` where it ends at the start of that text. Keeping those
 *  apart keeps the source spans of later blocks, whose marker columns `then` can change on their
 *  own. */
export function composeEdits(
  text: string,
  first: SourceEdit,
  then: readonly SourceEdit[]
): SourceEdit[] {
  const written = first.start + first.text.length;
  const back = first.end - written;
  const overlapping = then.filter((edit) => edit.start < written && edit.end > first.start);
  const start = Math.min(first.start, ...overlapping.map((edit) => edit.start));
  const end = Math.max(written, ...overlapping.map((edit) => edit.end));
  const span = text.slice(start, first.start) + first.text + text.slice(first.end, end + back);
  const joined = editedText(
    span,
    overlapping.map((edit) => ({
      end: edit.end - start,
      start: edit.start - start,
      text: edit.text,
    }))
  );
  return [
    ...then.filter((edit) => edit.end <= first.start),
    { end: end + back, start, text: joined },
    ...then
      .filter((edit) => edit.start >= written && edit.end > first.start)
      .map((edit) => ({ end: edit.end + back, start: edit.start + back, text: edit.text })),
  ];
}
