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

function spend(step: string, ms: number): void {
  const spent = (Reflect.get(window, "__kept") ?? []) as [string, number][];
  spent.push([step, ms]);
  Reflect.set(window, "__kept", spent);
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

function comesBack({ active, ends, words }: SelectionBefore): boolean {
  return (
    document.activeElement === active &&
    isDrawn(ends.anchorNode, ends.anchorOffset) &&
    isDrawn(ends.focusNode, ends.focusOffset) &&
    wordsBetween(ends) === words
  );
}

export class KeptSelection extends Component<KeptSelectionProps, object, SelectionBefore | null> {
  getSnapshotBeforeUpdate(props: Readonly<KeptSelectionProps>): SelectionBefore | null {
    const from = performance.now();
    const before = this.note(props);
    spend("before", performance.now() - from);
    return before;
  }

  note({ within }: Readonly<KeptSelectionProps>): SelectionBefore | null {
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
    const from = performance.now();
    this.putBack(before);
    spend("after", performance.now() - from);
  }

  putBack(before: SelectionBefore | null): void {
    const selection = document.getSelection();
    if (before === null || selection === null) return;
    const { anchorNode, anchorOffset, focusNode, focusOffset } = before.ends;
    const kept =
      selection.anchorNode === anchorNode &&
      selection.anchorOffset === anchorOffset &&
      selection.focusNode === focusNode &&
      selection.focusOffset === focusOffset;
    if (kept) return;
    if (comesBack(before)) {
      selection.setBaseAndExtent(anchorNode, anchorOffset, focusNode, focusOffset);
    } else {
      document.dispatchEvent(new Event("selectionchange"));
    }
  }

  render(): ReactNode {
    return this.props.children;
  }
}
