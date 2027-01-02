import { expect, test } from "bun:test";
import { focusPageMain, readPageFrom, readsThePage } from "../../lib/page-main";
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

test("the page's keys act from the body, and from the main part only while it holds the focus that a hand-on gave it", () => {
  const { button, main, place } = page();
  main.id = "main-content";
  const skip = document.createElement("a");
  skip.href = "#main-content";
  document.body.prepend(skip);
  const press = (at: Element, options?: { readonly handled: boolean }) => {
    const event = new MouseEvent("mousedown", { bubbles: true, cancelable: true });
    if (options?.handled === true) event.preventDefault();
    at.dispatchEvent(event);
  };
  try {
    expect(readsThePage(), "the body").toBe(true);
    main.focus();
    expect(readsThePage(), "a focus that no hand-on gave").toBe(false);

    readPageFrom(main);
    expect(readsThePage(), "a hand-on").toBe(true);
    window.dispatchEvent(new FocusEvent("blur"));
    main.dispatchEvent(new FocusEvent("focusin", { bubbles: true }));
    expect(readsThePage(), "another browser tab and back").toBe(true);

    press(button);
    button.focus();
    expect(readsThePage(), "a control of the page").toBe(false);
    main.focus();
    expect(readsThePage(), "the control gave the focus back").toBe(true);
    press(place, { handled: true });
    expect(readsThePage(), "a click that the page keeps the focus from").toBe(true);

    press(place);
    expect(readsThePage(), "a click beside the controls").toBe(false);

    readPageFrom(main);
    skip.click();
    main.focus();
    expect(readsThePage(), "the skip link").toBe(false);

    readPageFrom(main);
    focusPageMain(main);
    expect(readsThePage(), "a move to another page").toBe(false);
  } finally {
    skip.remove();
    main.remove();
  }
});
