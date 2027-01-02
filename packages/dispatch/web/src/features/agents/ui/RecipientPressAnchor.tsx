import { Component, type ReactNode } from "react";

import { moveTheBox } from "../../../lib/readers-place";
import { AGENT_ROW_SELECTOR } from "../keyboard";

export class RecipientPressAnchor extends Component<
  { children: ReactNode },
  object,
  number | null
> {
  private press: { checkbox: Element; row: Element; listeners: AbortController } | null = null;

  private readonly clearPress = (): void => {
    this.press?.listeners.abort();
    this.press = null;
  };

  private pointerDown(root: HTMLDivElement, event: PointerEvent): void {
    if (!event.isPrimary || event.button !== 0) return;
    this.clearPress();
    if (!(event.target instanceof Element)) return;
    const checkbox = event.target.closest("[data-agent-select]");
    const row = checkbox?.closest(AGENT_ROW_SELECTOR);
    if (!checkbox || !row || !root.contains(row)) return;

    const listeners = new AbortController();
    this.press = { checkbox, row, listeners };
    const { pointerId } = event;
    const options = { capture: true, signal: listeners.signal };
    const pointerEnded = (release: PointerEvent): void => {
      if (release.pointerId === pointerId) this.clearPress();
    };
    window.addEventListener("pointerup", pointerEnded, options);
    window.addEventListener("pointercancel", pointerEnded, options);
    window.addEventListener("blur", this.clearPress, { signal: listeners.signal });
    if (event.pointerType === "mouse") {
      // Pointerup waits for the last mouse button to lift.
      window.addEventListener(
        "mouseup",
        (release) => {
          if (release.button === 0) this.clearPress();
        },
        options
      );
    }
  }

  private pressedRow(): Element | null {
    if (this.press === null) return null;
    const { checkbox, row } = this.press;
    if (row.contains(checkbox) && checkbox.getClientRects().length > 0) return row;
    this.clearPress();
    return null;
  }

  getSnapshotBeforeUpdate(): number | null {
    return this.pressedRow()?.getBoundingClientRect().top ?? null;
  }

  componentDidUpdate(
    _props: Readonly<{ children: ReactNode }>,
    _state: Readonly<object>,
    top: number | null
  ): void {
    if (top === null) return;
    const row = this.pressedRow();
    if (row !== null) moveTheBox(null, row.getBoundingClientRect().top - top);
  }

  private readonly setRoot = (node: HTMLDivElement | null): (() => void) | undefined => {
    if (node === null) return;
    const pointerDown = (event: PointerEvent): void => this.pointerDown(node, event);
    node.addEventListener("pointerdown", pointerDown, true);
    return () => {
      node.removeEventListener("pointerdown", pointerDown, true);
      this.clearPress();
    };
  };

  render(): ReactNode {
    return <div ref={this.setRoot}>{this.props.children}</div>;
  }
}
