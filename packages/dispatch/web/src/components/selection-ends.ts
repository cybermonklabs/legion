export type SelectionEnds = Pick<
  Selection,
  "anchorNode" | "anchorOffset" | "focusNode" | "focusOffset"
>;

export function selectionEnds(): SelectionEnds | null {
  const selection = document.getSelection();
  if (selection === null) return null;
  const { anchorNode, anchorOffset, focusNode, focusOffset } = selection;
  return { anchorNode, anchorOffset, focusNode, focusOffset };
}

export function sameEnds(a: SelectionEnds | null, b: SelectionEnds | null): boolean {
  return (
    a?.anchorNode === b?.anchorNode &&
    a?.anchorOffset === b?.anchorOffset &&
    a?.focusNode === b?.focusNode &&
    a?.focusOffset === b?.focusOffset
  );
}

export function sameWords(a: SelectionEnds | null, b: SelectionEnds | null): boolean {
  return (
    sameEnds(a, b) ||
    sameEnds(
      a,
      b && {
        anchorNode: b.focusNode,
        anchorOffset: b.focusOffset,
        focusNode: b.anchorNode,
        focusOffset: b.anchorOffset,
      }
    )
  );
}
