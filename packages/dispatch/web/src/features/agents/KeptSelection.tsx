import { Component, type ReactNode } from "react";

interface SelectionBefore {
  readonly active: Element | null;
  readonly anchorNode: Node;
  readonly anchorOffset: number;
  readonly focusNode: Node;
  readonly focusOffset: number;
}

function holds(node: Node, offset: number): boolean {
  const length = node instanceof CharacterData ? node.length : node.childNodes.length;
  return node.isConnected && offset <= length;
}

export class KeptSelection extends Component<{ readonly children: ReactNode }> {
  getSnapshotBeforeUpdate(): SelectionBefore | null {
    const selection = document.getSelection();
    if (selection === null || selection.isCollapsed) return null;
    const { anchorNode, anchorOffset, focusNode, focusOffset } = selection;
    if (anchorNode === null || focusNode === null) return null;
    return {
      active: document.activeElement,
      anchorNode,
      anchorOffset,
      focusNode,
      focusOffset,
    };
  }

  componentDidUpdate(_props: unknown, _state: unknown, before: SelectionBefore | null): void {
    const selection = document.getSelection();
    if (before === null || selection === null) return;
    if (document.activeElement !== before.active) return;
    const { anchorNode, anchorOffset, focusNode, focusOffset } = before;
    const kept =
      selection.anchorNode === anchorNode &&
      selection.anchorOffset === anchorOffset &&
      selection.focusNode === focusNode &&
      selection.focusOffset === focusOffset;
    if (kept || !holds(anchorNode, anchorOffset) || !holds(focusNode, focusOffset)) return;
    selection.setBaseAndExtent(anchorNode, anchorOffset, focusNode, focusOffset);
  }

  render(): ReactNode {
    return this.props.children;
  }
}
