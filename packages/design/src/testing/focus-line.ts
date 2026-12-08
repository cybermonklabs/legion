import { expect } from "bun:test";
// biome-ignore lint/style/noRestrictedImports: an armed press lasts only through a frame and a task, so the click and its commit must share one task; user-event waits a task after each press.
import { fireEvent, render } from "@testing-library/react";
import { createElement, type ReactNode, useRef } from "react";
import { createPortal } from "react-dom";
import { ARM_ON_PRESS, useFocusPlace } from "../components/focus-place";
import { disarm } from "./armed-press";
import { type WatchedScroll, watchScrolls } from "./scroll-box";

/** The page's main content holding one button per label, in the document. */
export function mainOf(...labels: string[]): HTMLElement {
  const main = document.createElement("main");
  main.id = "main-content";
  for (const label of labels) buttonIn(main, label);
  document.body.append(main);
  return main;
}

/** A scroll the page is asked for (`watchScrolls`), with what it scrolls named: the element by
 *  `nameOf`, or "the page" itself. */
export interface Scroll {
  readonly how: WatchedScroll["how"];
  readonly of: string | null;
  readonly with: readonly unknown[];
}

/** `scroll` with what it scrolls named (`Scroll`). */
export function nameScroll({ element, how, with: args }: WatchedScroll): Scroll {
  return { how, of: element === null ? "the page" : nameOf(element), with: args };
}

/** Runs `body` with every scroll watched (`watchScrolls`), and expects none of them to have run. */
export async function scrollingNothing(body: () => Promise<void>): Promise<void> {
  const scrolls: Scroll[] = [];
  const stopWatching = watchScrolls((scroll) => scrolls.push(nameScroll(scroll)));
  try {
    await body();
    expect(scrolls).toEqual([]);
  } finally {
    stopWatching();
  }
}

/** A button labelled `label`, put at the end of `parent`. */
export function buttonIn(parent: Element, label: string): HTMLButtonElement {
  const button = document.createElement("button");
  button.type = "button";
  button.textContent = label;
  parent.append(button);
  return button;
}

/** The name a case reads an element by: its `aria-label`, else its text. */
export function nameOf(element: Element): string | null {
  return element.getAttribute("aria-label") ?? element.textContent;
}
/** What an `ArmedLine` draws: one button per label, `held` ones held while their write is out
 *  (`aria-disabled`, as `heldPress` holds one), `disabled` ones disabled, after a disabled
 *  checkbox where `box` asks for one - the Agents page's select-all while no row matches - and
 *  the line itself only while `shown` (by default). With `list`, a list one of its buttons opened
 *  is drawn as well, outside the line in a portal on the page's body, holding the text box named
 *  Search, as the shared list draws its own (`MultiSelect`). `fallback` names the control the line
 *  falls back to (`useFocusPlace`), else none. */
export interface ArmedLineProps {
  readonly box?: boolean;
  readonly disabled?: readonly string[];
  readonly fallback?: () => HTMLElement | null;
  readonly held?: readonly string[];
  readonly labels: readonly string[];
  readonly list?: boolean;
  readonly shown?: boolean;
}

/** A component that hands its own focus off (`useFocusPlace`) and arms that hand-off at its own
 *  presses (`armOnPress`), as every component with a hand-off does at its root: a line of
 *  buttons, the container they are counted in, inside a root that stays when the line goes. */
export function ArmedLine(props: ArmedLineProps): ReactNode {
  const line = useRef<HTMLDivElement>(null);
  const noteFocus = useFocusPlace(
    (element) => (line.current?.contains(element) ? line.current : null),
    () => props.fallback?.() ?? null
  );
  const { box = false, disabled = [], held = [], labels, list = false, shown = true } = props;
  const buttons = labels.map((label) =>
    createElement(
      "button",
      {
        "aria-disabled": held.includes(label) || undefined,
        disabled: disabled.includes(label),
        key: label,
        type: "button",
      },
      label
    )
  );
  return createElement(
    "div",
    { ...ARM_ON_PRESS, onFocus: noteFocus },
    shown
      ? createElement(
          "div",
          { ref: line },
          box
            ? createElement("input", {
                "aria-label": "Select all",
                disabled: true,
                type: "checkbox",
              })
            : null,
          buttons
        )
      : null,
    list
      ? createPortal(
          createElement("input", { "aria-label": "Search", type: "text" }),
          document.body
        )
      : null
  );
}

/** An `ArmedLine` drawn at the end of `parent`: its button named `label`, a redraw with new
 *  props - the commit a press, a write's answer or an update makes - and its removal. */
export function armedLineIn(
  parent: Element,
  props: ArmedLineProps
): {
  button: (label: string) => HTMLButtonElement;
  redraw: (next: ArmedLineProps) => void;
  remove: () => void;
} {
  const host = document.createElement("div");
  parent.append(host);
  const view = render(createElement(ArmedLine, props), { container: host });
  return {
    button: (label) => {
      const found = [...host.querySelectorAll("button")].find(
        (button) => button.textContent === label
      );
      if (found === undefined) throw new Error(`no button ${label} is drawn`);
      return found;
    },
    redraw: (next) => view.rerender(createElement(ArmedLine, next)),
    remove: () => {
      view.unmount();
      host.remove();
    },
  };
}

/** A synchronous click through the root's armOnPress path. user-event waits a task after a
 *  press, but this press and the commit it arms must occur in the same task.
 *  Focus first, as a pointer's press does in Chromium and Firefox. */
export function clickPress(control: HTMLElement): void {
  control.focus();
  fireEvent.click(control);
}

/** Runs `body` with the page's main content in the document, holding one button per label, and
 *  takes it away after, with any press still armed (`disarm`). */
export async function inMain<T>(
  labels: readonly string[],
  body: (main: HTMLElement) => Promise<T>
): Promise<T> {
  const main = mainOf(...labels);
  try {
    return await body(main);
  } finally {
    disarm();
    main.remove();
  }
}

/** Where the focus is: the page, or the element by its name (`nameOf`). */
export function landing(): string | null {
  const focused = document.activeElement;
  return focused === null || focused === document.body ? "the page" : nameOf(focused);
}
