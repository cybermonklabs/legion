import { expect, test } from "bun:test";

import { watchFocusLeaving } from "@legion/design/shell/roving";

/** A page as the app draws one: its main element, which takes a focus (`packages/dispatch/web/src/app.tsx`), holding the
 *  watched place with a button in it, and a button beside the place. */
function page(): {
  readonly beside: HTMLButtonElement;
  readonly button: HTMLButtonElement;
  readonly main: HTMLElement;
  readonly place: HTMLElement;
} {
  const main = document.createElement("main");
  main.tabIndex = -1;
  const place = document.createElement("div");
  const button = document.createElement("button");
  button.textContent = "In the place";
  place.append(button);
  const beside = document.createElement("button");
  beside.textContent = "Beside the place";
  main.append(place, beside);
  document.body.append(main);
  return { beside, button, main, place };
}

/** Watches `place` (`watchFocusLeaving`) and counts the moves the watch sees, until `end`. */
function watch(place: HTMLElement): { readonly end: () => void; readonly moves: () => number } {
  let moves = 0;
  const end = watchFocusLeaving(
    (into) => place.contains(into),
    () => {
      moves += 1;
    }
  );
  return { end, moves: () => moves };
}

/** Sends `type`, a pointer event or a mouse event of a press, to `target`. */
function send(target: Element, type: "mouseup" | "pointerdown" | "pointerup"): void {
  const init = { bubbles: true, cancelable: true };
  target.dispatchEvent(
    type === "mouseup" ? new MouseEvent(type, init) : new PointerEvent(type, init)
  );
}

// Safari focuses no button a pointer press lands on: at the press's `mousedown` it walks up from
// the button to the first element that takes a mouse focus, here the page's main element, and
// focuses that. That focus is the press's own, and the watch goes on; once the press has ended
// at its `mouseup`, a focus that comes to the main element is a move of the reader's again.
test("a press in the place whose focus lands on an element above the node it pressed keeps the watch", () => {
  const { button, main, place } = page();
  const watched = watch(place);
  try {
    send(button, "pointerdown");
    main.focus();
    expect(document.activeElement).toBe(main);
    send(button, "pointerup");
    send(button, "mouseup");
    expect(watched.moves(), "the press's own focus ended the watch").toBe(0);

    main.blur();
    main.focus();
    expect(watched.moves(), "a focus on the main element after the press ended no watch").toBe(1);
  } finally {
    watched.end();
    main.remove();
  }
});

// On iOS a tap sends its mouse events only after its `pointerup`, and runs the walk at its
// `mousedown`, so the walk's focus comes between the press's `pointerup` and its `mouseup`. It
// is the press's own there too.
test("a tap in the place whose focus lands above the node it pressed after its pointerup keeps the watch", () => {
  const { button, main, place } = page();
  const watched = watch(place);
  try {
    send(button, "pointerdown");
    send(button, "pointerup");
    main.focus();
    expect(document.activeElement).toBe(main);
    send(button, "mouseup");
    expect(watched.moves(), "the tap's own focus ended the watch").toBe(0);
  } finally {
    watched.end();
    main.remove();
  }
});

// A focus that comes to an element above the place with no press before it is no press's walk,
// as a skip link moves the focus to the main element, and the reader has moved.
test("a focus on an element above the place with no press ends the watch", () => {
  const { main, place } = page();
  const watched = watch(place);
  try {
    main.focus();
    expect(document.activeElement).toBe(main);
    expect(watched.moves(), "a focus on the main element with no press ended no watch").toBe(1);
  } finally {
    watched.end();
    main.remove();
  }
});

// A press in the place makes only a focus above the node it pressed its own: a focus that comes
// to an element beside the place while the press lasts is the reader moving on.
test("a press in the place followed by a focus beside it ends the watch", () => {
  const { beside, button, main, place } = page();
  const watched = watch(place);
  try {
    send(button, "pointerdown");
    beside.focus();
    expect(document.activeElement).toBe(beside);
    expect(watched.moves(), "a focus beside the place during a press ended no watch").toBe(1);
  } finally {
    watched.end();
    main.remove();
  }
});
