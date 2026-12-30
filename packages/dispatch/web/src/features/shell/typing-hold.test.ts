import { afterEach, beforeEach, expect, jest, test } from "bun:test";

import { appKeymap } from "./keymap";
import { DOCUMENT_PLACE, holdKeysOfALostText } from "./typing-hold";

async function settled(): Promise<void> {
  await Promise.resolve();
  jest.runOnlyPendingTimers();
}

let stop: () => void;
let heard: string[];
let listening: AbortController;

beforeEach(() => {
  jest.useFakeTimers();
  stop = holdKeysOfALostText();
  heard = [];
  listening = new AbortController();
  for (const type of ["keydown", "keyup", "beforeinput", "paste"]) {
    for (const target of [window, document]) {
      target.addEventListener(
        type,
        (event) => heard.push(event instanceof KeyboardEvent ? `${type} ${event.key}` : type),
        { capture: true, signal: listening.signal }
      );
    }
  }
});

afterEach(() => {
  listening.abort();
  stop();
  jest.useRealTimers();
  document.body.replaceChildren();
  window.history.replaceState(null, "", "/");
});

function documentPlace(): HTMLElement {
  const place = document.createElement("section");
  place.setAttribute(DOCUMENT_PLACE, "artifact-1");
  document.body.append(place);
  return place;
}

function editor(markup = "<p>Some text.</p>", place = documentPlace()): HTMLElement {
  const root = document.createElement("div");
  root.className = "ProseMirror";
  root.contentEditable = "true";
  root.tabIndex = 0;
  root.innerHTML = markup;
  place.append(root);
  return root;
}

function field(name: "button" | "input" | "textarea", within: Element = document.body) {
  const element = document.createElement(name);
  within.append(element);
  return element;
}

function placeCaret(node: Node | null | undefined): void {
  if (node == null) throw new Error("no node to place the caret in");
  document.getSelection()?.collapse(node, 0);
  document.dispatchEvent(new Event("selectionchange"));
}

function press(key: string, init: KeyboardEventInit = {}, type: "keydown" | "keyup" = "keydown") {
  const event = new KeyboardEvent(type, { bubbles: true, cancelable: true, key, ...init });
  const before = heard.length;
  (document.activeElement ?? document.body).dispatchEvent(event);
  return { prevented: event.defaultPrevented, reached: heard.length > before };
}

const held = { prevented: true, reached: false };
const free = { prevented: false, reached: true };

function lose(root: HTMLElement): void {
  root.remove();
}

function turnReadOnly(root: HTMLElement): void {
  root.contentEditable = "false";
}

for (const [how, come] of [
  ["is taken away", lose],
  ["turns read-only", turnReadOnly],
] as const) {
  test(`a text that ${how} under the cursor holds each key, going down and coming up`, () => {
    const root = editor();
    root.focus();
    expect(press("a")).toEqual(free);
    come(root);
    for (const key of ["a", "2", " ", "Enter", "Escape", "ArrowDown", "PageDown", "Process"]) {
      expect(press(key), key).toEqual(held);
      expect(press(key, {}, "keyup"), `${key} let go`).toEqual(held);
    }
    expect(press("Shift")).toEqual(free);
    expect(press("Control", { ctrlKey: true }, "keyup")).toEqual(free);
  });
}

test("a text that nobody had the cursor in holds nothing", () => {
  const root = editor();
  field("button").focus();
  lose(root);
  expect(press("a")).toEqual(free);
});

test("a hold outlasts any time and a focus that the page sets, on a control or in a field", async () => {
  const root = editor();
  root.focus();
  lose(root);
  await settled();
  for (const control of [field("button"), field("input"), field("textarea")]) {
    control.focus();
    expect(press("a")).toEqual(held);
    expect(press(" ", {}, "keyup")).toEqual(held);
  }
});

test("a hold stops what a field takes without a key: a paste and an input method's words", () => {
  const root = editor();
  root.focus();
  lose(root);
  const box = field("textarea");
  box.focus();
  for (const type of ["beforeinput", "paste"]) {
    const event = new Event(type, { bubbles: true, cancelable: true });
    box.dispatchEvent(event);
    expect(event.defaultPrevented, type).toBe(true);
  }
  expect(document.activeElement).toBe(box);
  for (const type of ["beforeinput", "compositionstart"]) {
    box.focus();
    box.dispatchEvent(new Event(type, { bubbles: true }));
    expect(document.activeElement, `${type} that cannot be cancelled`).toBe(document.body);
  }
  expect(heard).toEqual([]);
});

function pointAt(target: Element, at: { clientX?: number; clientY?: number } = {}): void {
  target.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, ...at }));
}

test("a press beside the document ends the hold", () => {
  const root = editor();
  root.focus();
  lose(root);
  expect(press("a")).toEqual(held);
  pointAt(field("button"));
  expect(press("a")).toEqual(free);
});

test("a press where the text stands ends the hold once the text takes keys, and not before", () => {
  const place = documentPlace();
  const root = editor("<p>Some text.</p>", place);
  root.focus();
  turnReadOnly(root);
  pointAt(root);
  expect(press("a"), "in a read-only text").toEqual(held);
  lose(root);
  pointAt(place);
  expect(press("a"), "in the place of a text that is gone").toEqual(held);
  const again = editor("<p>Some text.</p>", place);
  pointAt(again);
  expect(press("a")).toEqual(free);
});

test("a press in the column of a text that is gone ends the hold only on a control, and one beside the column does", () => {
  const place = documentPlace();
  const below = document.createElement("p");
  document.body.append(below);
  const root = editor("<p>Some text.</p>", place);
  root.focus();
  lose(root);
  place.getBoundingClientRect = () => new DOMRect(100, 50, 400, 0);
  for (const target of [document.body, below]) {
    pointAt(target, { clientX: 300, clientY: 600 });
    expect(press("a"), `on ${target.tagName} in the column`).toEqual(held);
  }
  const box = field("textarea");
  pointAt(box, { clientX: 300, clientY: 600 });
  box.focus();
  expect(press("a")).toEqual(free);

  const next = editor("<p>Some text.</p>", place);
  next.focus();
  lose(next);
  pointAt(document.body, { clientX: 700, clientY: 600 });
  expect(press("a")).toEqual(free);
});

test("a press where a document that was mounted again stands ends the hold only once its text takes keys", () => {
  const root = editor();
  root.focus();
  document.body.replaceChildren();
  const again = documentPlace();
  pointAt(again);
  expect(press("a")).toEqual(held);
  pointAt(editor("<p>Some text.</p>", again));
  expect(press("a")).toEqual(free);
});

test("an editor outside a document holds nothing", () => {
  const root = editor("<p>Some text.</p>", document.body);
  root.focus();
  lose(root);
  expect(press("a")).toEqual(free);
});

test("Tab ends the hold and goes its way, as Shift+Tab does", () => {
  for (const shiftKey of [false, true]) {
    const root = editor();
    root.focus();
    lose(root);
    expect(press("a")).toEqual(held);
    expect(press("Tab", { shiftKey })).toEqual(free);
    expect(press("a")).toEqual(free);
  }
});

test("the cursor back in a text that takes keys ends the hold, and in one that is read-only does not", () => {
  const root = editor();
  root.focus();
  lose(root);
  const readOnly = editor();
  turnReadOnly(readOnly);
  readOnly.focus();
  expect(press("a")).toEqual(held);
  const again = editor('<div contenteditable="false"></div>');
  field("button", again.children[0]).focus();
  expect(press("a"), "on a control in the text").toEqual(held);
  again.focus();
  expect(press("a")).toEqual(free);
});

test("the browser keeps its shortcuts, and no listener of the page hears them", () => {
  const root = editor();
  root.focus();
  lose(root);
  const browsers = { prevented: false, reached: false };
  for (const [key, init] of [
    ["r", { ctrlKey: true }],
    ["f", { metaKey: true }],
    ["c", { ctrlKey: true }],
    ["T", { ctrlKey: true, shiftKey: true }],
    ["1", { metaKey: true }],
    ["PageDown", { ctrlKey: true }],
    ["F5", {}],
    ["F12", {}],
  ] as const) {
    expect(press(key, init), key).toEqual(browsers);
  }
});

test("a key with a modifier that moves or deletes in a text, or that the page or the editor binds, is held", () => {
  const unbind = appKeymap.register("global", [
    { effect: "moves nothing", id: "bound", keys: "$mod+j", label: "Bound", run: () => {} },
  ]);
  try {
    const root = editor();
    root.focus();
    lose(root);
    for (const modifier of ["ctrlKey", "metaKey", "altKey"] as const) {
      for (const key of ["ArrowLeft", "ArrowRight", "Backspace", "Delete", "Enter", " "]) {
        expect(press(key, { [modifier]: true }), `${modifier} ${key}`).toEqual(held);
      }
    }
    expect(press("ArrowLeft", { ctrlKey: true, shiftKey: true })).toEqual(held);
    expect(press("j", { ctrlKey: true }), "bound by the page").toEqual(held);
    for (const key of ["b", "i", "e", "k", "z", "y", "/", "[", "]"]) {
      expect(press(key, { ctrlKey: true }), `bound by the editor: ${key}`).toEqual(held);
    }
    expect(press("1", { altKey: true, ctrlKey: true })).toEqual(held);
    expect(press("a", { altKey: true })).toEqual(held);
  } finally {
    unbind();
  }
});

test("a chord that was begun before the hold is dropped", () => {
  const ran: string[] = [];
  const unbind = appKeymap.register("global", [
    {
      effect: "moves nothing",
      id: "chord",
      keys: "g i",
      label: "Chord",
      run: () => ran.push("g i"),
    },
  ]);
  const hear = (event: KeyboardEvent) => appKeymap.handleKeyDown(event);
  window.addEventListener("keydown", hear);
  try {
    press("g");
    expect(appKeymap.pending()).toBe("g");
    const root = editor();
    root.focus();
    lose(root);
    press("x");
    expect(appKeymap.pending()).toBe("");
    pointAt(field("button"));
    press("i");
    expect(ran).toEqual([]);
  } finally {
    window.removeEventListener("keydown", hear);
    unbind();
  }
});

test("a chord that was begun before the hold is dropped also where no key is held", () => {
  const unbind = appKeymap.register("global", [
    { effect: "moves nothing", id: "chord", keys: "g i", label: "Chord", run: () => {} },
  ]);
  const hear = (event: KeyboardEvent) => appKeymap.handleKeyDown(event);
  window.addEventListener("keydown", hear);
  try {
    press("g");
    const root = editor();
    root.focus();
    expect(appKeymap.pending()).toBe("");
  } finally {
    window.removeEventListener("keydown", hear);
    unbind();
  }
});

for (const [where, markup, at] of [
  ["a list", "<ul><li><p>Item</p></li></ul>", "li p"],
  ["a table", "<table><tbody><tr><td><p>Cell</p></td></tr></tbody></table>", "td p"],
] as const) {
  test(`in ${where} Tab is held and ends nothing until Control+M`, () => {
    const root = editor(markup);
    root.focus();
    placeCaret(root.querySelector(at)?.firstChild);
    lose(root);
    expect(press("Tab")).toEqual(held);
    expect(press("Tab", { shiftKey: true })).toEqual(held);
    expect(press("m", { ctrlKey: true })).toEqual(held);
    expect(press("a")).toEqual(held);
    expect(press("Tab"), "a key after Control+M disarms it").toEqual(held);
    press("m", { ctrlKey: true });
    press("Control", {}, "keyup");
    expect(press("Tab")).toEqual(free);
    expect(press("a")).toEqual(free);
  });
}

test("an answer box in the document counts as its text", () => {
  const root = editor();
  turnReadOnly(root);
  const box = field("textarea", root) as HTMLTextAreaElement;
  box.focus();
  expect(press("a")).toEqual(free);
  lose(root);
  expect(press("a")).toEqual(held);
  expect(press("Tab")).toEqual(free);

  const listed = editor();
  const answer = field("textarea", listed) as HTMLTextAreaElement;
  answer.value = "Two things:\n- one";
  answer.focus();
  answer.setSelectionRange(answer.value.length, answer.value.length);
  document.dispatchEvent(new Event("selectionchange"));
  lose(listed);
  expect(press("Tab"), "in a list of the box").toEqual(held);
});

test("an answer box that goes while its document stays holds nothing", async () => {
  const root = editor();
  const box = field("textarea", root);
  box.focus();
  press("a");
  box.remove();
  await settled();
  expect(press("a")).toEqual(free);
});

test("the address box of a link counts as the document's text", () => {
  const root = editor();
  root.focus();
  const form = document.createElement("form");
  form.className = "proof-link-box";
  document.body.append(form);
  field("input", form).focus();
  form.remove();
  lose(root);
  expect(press("a")).toEqual(held);
});

test("a script that takes the focus out of a text that stays holds the keys", async () => {
  const root = editor();
  root.focus();
  press("a");
  root.blur();
  await settled();
  expect(press("a")).toEqual(held);
  field("button").focus();
  expect(press("a")).toEqual(held);
});

test("a focus that moves on while the text still takes keys leaves the text", () => {
  const root = editor();
  root.focus();
  field("input").focus();
  lose(root);
  expect(press("a")).toEqual(free);
});

for (const [name, key, init] of [
  ["Escape", "Escape", {}],
  ["a shortcut", "o", { altKey: true }],
] as const) {
  test(`${name} that takes the text away is the person's own act`, async () => {
    const root = editor();
    root.focus();
    root.addEventListener("keydown", () => lose(root), { once: true });
    press(key, init);
    await settled();
    expect(press("a")).toEqual(free);
  });

  test(`${name} that leaves the cursor in the text does not excuse a later loss`, async () => {
    const root = editor();
    root.focus();
    press(key, init);
    await settled();
    lose(root);
    expect(press("a")).toEqual(held);
  });

  test(`${name} that leads to another page is the person's own act, though the text goes later`, async () => {
    const root = editor();
    root.focus();
    root.addEventListener("keydown", () => window.history.pushState(null, "", "/other"), {
      once: true,
    });
    press(key, init);
    await settled();
    lose(root);
    expect(press("a")).toEqual(free);
  });
}

test("a press on a control outside the text that leaves the cursor in it does not excuse a later loss", async () => {
  const root = editor();
  root.focus();
  const button = field("button");
  for (const type of ["pointerdown", "pointerup"]) {
    button.dispatchEvent(new PointerEvent(type, { bubbles: true }));
  }
  await settled();
  lose(root);
  expect(press("a")).toEqual(held);
});

test("a link in the text that leads to another page is the person's own act", async () => {
  const root = editor('<p><a href="/other">Other</a></p>');
  root.focus();
  const link = root.querySelector("a");
  link?.addEventListener("click", (event) => {
    event.preventDefault();
    window.history.pushState(null, "", "/other");
  });
  link?.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
  link?.dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
  link?.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
  await settled();
  lose(root);
  expect(press("a")).toEqual(free);
});

test("Back out of the page is the person's own act, and a step between two places of it is not", () => {
  const root = editor();
  root.focus();
  press("a");
  window.history.replaceState(null, "", "/#place");
  window.dispatchEvent(new PopStateEvent("popstate"));
  lose(root);
  expect(press("a")).toEqual(held);

  const next = editor();
  next.focus();
  press("a");
  window.history.replaceState(null, "", "/before");
  window.dispatchEvent(new PopStateEvent("popstate"));
  lose(next);
  expect(press("a")).toEqual(free);
});
