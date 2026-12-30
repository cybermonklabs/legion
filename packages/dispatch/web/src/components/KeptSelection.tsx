import { Component, type ReactNode } from "react";

interface SelectionEnds {
  readonly anchorNode: Node;
  readonly anchorOffset: number;
  readonly focusNode: Node;
  readonly focusOffset: number;
}

interface SelectionBefore {
  readonly active: Element | null;
  readonly ends: SelectionEnds;
  readonly words: string;
}

interface KeptSelectionProps {
  readonly children: ReactNode;
  readonly within: string;
}

function elementOf(node: Node): Element | null {
  return node instanceof Element ? node : node.parentElement;
}

function isDrawn(node: Node, offset: number): boolean {
  const length = node instanceof CharacterData ? node.length : node.childNodes.length;
  return node.isConnected && offset <= length && elementOf(node)?.checkVisibility?.() !== false;
}

function wordsBetween({ anchorNode, anchorOffset, focusNode, focusOffset }: SelectionEnds): string {
  const range = document.createRange();
  range.setStart(anchorNode, anchorOffset);
  range.setEnd(focusNode, focusOffset);
  if (range.collapsed) range.setEnd(anchorNode, anchorOffset);
  return range.toString();
}

export class KeptSelection extends Component<KeptSelectionProps, object, SelectionBefore | null> {
  getSnapshotBeforeUpdate({ within }: Readonly<KeptSelectionProps>): SelectionBefore | null {
    const selection = document.getSelection();
    if (selection === null || selection.rangeCount !== 1 || selection.isCollapsed) return null;
    const { anchorNode, anchorOffset, focusNode, focusOffset } = selection;
    if (anchorNode === null || focusNode === null) return null;
    if (!elementOf(anchorNode)?.closest(within) || !elementOf(focusNode)?.closest(within)) {
      return null;
    }
    const ends = { anchorNode, anchorOffset, focusNode, focusOffset };
    return { active: document.activeElement, ends, words: wordsBetween(ends) };
  }

  componentDidUpdate(
    _props: Readonly<KeptSelectionProps>,
    _state: Readonly<object>,
    before: SelectionBefore | null
  ): void {
    const selection = document.getSelection();
    if (before === null || selection === null) return;
    if (document.activeElement !== before.active) return;
    const { anchorNode, anchorOffset, focusNode, focusOffset } = before.ends;
    const kept =
      selection.anchorNode === anchorNode &&
      selection.anchorOffset === anchorOffset &&
      selection.focusNode === focusNode &&
      selection.focusOffset === focusOffset;
    if (kept || !isDrawn(anchorNode, anchorOffset) || !isDrawn(focusNode, focusOffset)) return;
    if (wordsBetween(before.ends) !== before.words) return;
    selection.setBaseAndExtent(anchorNode, anchorOffset, focusNode, focusOffset);
  }

  render(): ReactNode {
    return this.props.children;
  }
}
