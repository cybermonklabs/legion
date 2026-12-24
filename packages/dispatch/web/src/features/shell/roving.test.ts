import { expect, test } from "bun:test";

import { watchFocusLeaving } from "./roving";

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

function send(target: Element, type: "mouseup" | "pointerdown" | "pointerup"): void {
  const init = { bubbles: true, cancelable: true };
  target.dispatchEvent(
    type === "mouseup" ? new MouseEvent(type, init) : new PointerEvent(type, init)
  );
}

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
