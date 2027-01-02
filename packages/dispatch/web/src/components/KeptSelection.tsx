import { Component, type ReactNode } from "react";

import { type SelectionEnds, sameEnds } from "./selection-ends";

interface WordsEnds extends SelectionEnds {
  readonly anchorNode: Node;
  readonly focusNode: Node;
}

interface SelectionBefore {
  readonly active: Element | null;
  readonly ends: WordsEnds;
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
  if (!node.isConnected || offset > length) return false;
  const element = elementOf(node);
  return element?.closest("[hidden]") === null && element.checkVisibility?.() !== false;
}

function wordsBetween({ anchorNode, anchorOffset, focusNode, focusOffset }: WordsEnds): string {
  const range = document.createRange();
  range.setStart(anchorNode, anchorOffset);
  range.setEnd(focusNode, focusOffset);
  if (range.collapsed) range.setEnd(anchorNode, anchorOffset);
  return range.toString();
}

function comesBack({ active, ends, words }: SelectionBefore): boolean {
  return (
    document.activeElement === active &&
    isDrawn(ends.anchorNode, ends.anchorOffset) &&
    isDrawn(ends.focusNode, ends.focusOffset) &&
    wordsBetween(ends) === words
  );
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
    if (before === null || selection === null || sameEnds(selection, before.ends)) return;
    if (comesBack(before)) {
      const { anchorNode, anchorOffset, focusNode, focusOffset } = before.ends;
      selection.setBaseAndExtent(anchorNode, anchorOffset, focusNode, focusOffset);
    } else {
      document.dispatchEvent(new Event("selectionchange"));
    }
  }

  render(): ReactNode {
    return this.props.children;
  }
}
