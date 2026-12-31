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
  window.history.replaceState({ idx: 1 }, "", "/");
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

function write(into: Element, key: string, init: KeyboardEventInit = {}) {
  const pressed = press(key, init);
  into.dispatchEvent(new Event("input", { bubbles: true }));
  return pressed;
}

function openPage(path: string): void {
  const { idx } = window.history.state as { idx: number };
  window.history.pushState({ idx: idx + 1 }, "", path);
}

function click(target: Element, act: () => void = () => {}): void {
  for (const type of ["pointerdown", "pointerup"]) {
    target.dispatchEvent(new PointerEvent(type, { bubbles: true }));
  }
  act();
  target.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
}

function linkBox(): { box: HTMLFormElement; address: HTMLInputElement } {
  const box = document.createElement("form");
  box.className = "proof-link-box";
  document.body.append(box);
  return { address: field("input", box) as HTMLInputElement, box };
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

test("a hold outlasts any time and a focus set by script, on a control or in a field", async () => {
  const root = editor();
  root.focus();
  lose(root);
  await settled();
  jest.advanceTimersByTime(60 * 60 * 1000);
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
    ["I", { ctrlKey: true, shiftKey: true }],
    ["Tab", { ctrlKey: true }],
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
    for (const key of ["a", "b", "i", "e", "k", "x", "z", "y", "/", "[", "]"]) {
      expect(press(key, { ctrlKey: true }), `bound by the editor: ${key}`).toEqual(held);
    }
    for (const key of ["B", "Z"]) {
      expect(press(key, { ctrlKey: true, shiftKey: true }), `with Shift: ${key}`).toEqual(held);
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

test("a list around the document does not make Tab typing in it", () => {
  const item = document.body
    .appendChild(document.createElement("ul"))
    .appendChild(document.createElement("li"));
  const place = documentPlace();
  item.append(place);
  const root = editor("<p>Some text.</p>", place);
  root.focus();
  placeCaret(root.querySelector("p")?.firstChild);
  lose(root);
  expect(press("Tab")).toEqual(free);
  expect(press("s")).toEqual(free);
});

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

for (const [name, value, at, typing] of [
  ["before the marker of its line", "- first\n- second", 8, true],
  ["on a line with a marker alone", "- first\n-", 9, true],
  ["in a numbered line of a quote", "> 1. first", 4, true],
  ["on a line of prose under a list", "- first\n\nthen", 11, false],
  ["behind a dash in prose", "one - two", 6, false],
] as const) {
  test(`in an answer box Tab is ${typing ? "typing" : "the way out"} with the caret ${name}`, () => {
    const root = editor();
    const box = field("textarea", root) as HTMLTextAreaElement;
    box.value = value;
    box.focus();
    box.setSelectionRange(at, at);
    document.dispatchEvent(new Event("selectionchange"));
    lose(root);
    expect(press("Tab")).toEqual(typing ? held : free);
    expect(press("s")).toEqual(typing ? held : free);
  });
}

for (const [name, from, to, typing] of [
  ["from a paragraph into a list", "p", "li p", true],
  ["over a list between two paragraphs", "p", "p:last-child", true],
  ["in a paragraph beside a list", "p", "p", false],
] as const) {
  test(`with a selection ${name} Tab is ${typing ? "typing" : "the way out"}`, () => {
    const root = editor("<p>Before</p><ul><li><p>Item</p></li></ul><p>After</p>");
    root.focus();
    const [start, end] = [from, to].map((selector) => root.querySelector(selector)?.firstChild);
    if (start == null || end == null) throw new Error("the text has no such place");
    document.getSelection()?.setBaseAndExtent(start, 1, end, 2);
    document.dispatchEvent(new Event("selectionchange"));
    lose(root);
    expect(press("Tab")).toEqual(typing ? held : free);
  });
}

for (const [where, readOnly] of [
  ["a document that takes text", false],
  ["a read-only document", true],
] as const) {
  test(`an answer box that goes while the person writes in it holds the keys, though ${where} stays`, async () => {
    const root = editor();
    if (readOnly) turnReadOnly(root);
    const box = field("textarea", root);
    box.focus();
    write(box, "a");
    await settled();
    box.remove();
    await settled();
    expect(press("s")).toEqual(held);
  });
}

for (const [name, init] of [
  ["Ctrl+Enter", { ctrlKey: true }],
  ["Enter", {}],
] as const) {
  test(`an answer box that goes after the person sent it with ${name} holds nothing`, async () => {
    const root = editor();
    const box = field("textarea", root);
    box.focus();
    write(box, "a");
    press("Enter", init);
    await settled();
    press("j");
    box.remove();
    await settled();
    expect(press("s")).toEqual(free);
  });

  test(`what the person writes after ${name} in an answer box is no send`, async () => {
    const root = editor();
    const box = field("textarea", root);
    box.focus();
    press("Enter", init);
    write(box, "a");
    await settled();
    box.remove();
    expect(press("s")).toEqual(held);
  });
}

test("an Enter that breaks the line in an answer box is no send", async () => {
  const root = editor();
  const box = field("textarea", root);
  box.focus();
  write(box, "Enter");
  await settled();
  box.remove();
  expect(press("s")).toEqual(held);
});

for (const [how, focus] of [
  ["", () => {}],
  [" and focuses its row", (row: HTMLElement) => row.focus()],
] as const) {
  test(`a page that goes on to the next item${how} after the person sent an answer in its document hears the keys`, async () => {
    const root = editor();
    turnReadOnly(root);
    const box = field("textarea", root);
    box.focus();
    write(box, "a");
    press("Enter", { ctrlKey: true });
    await settled();
    const row = field("button");
    root.parentElement?.remove();
    focus(row);
    await settled();
    expect(press("j")).toEqual(free);
  });
}

test("an answer box that goes after a click on its own button holds nothing", async () => {
  const root = editor();
  const card = root.appendChild(document.createElement("div"));
  card.contentEditable = "false";
  const box = field("textarea", card);
  const send = field("button", card);
  box.focus();
  write(box, "a");
  click(send, () => box.blur());
  await settled();
  card.remove();
  await settled();
  expect(press("s")).toEqual(free);
});

for (const [how, open] of [
  [
    "with the mouse",
    () => {
      const item = field("button");
      click(item, () => {
        item.remove();
        linkBox().address.focus();
      });
    },
  ],
  [
    "with a key",
    () => {
      press("k", { ctrlKey: true });
      linkBox().address.focus();
    },
  ],
] as const) {
  test(`the address box of a link, opened ${how}, counts as the document's text`, async () => {
    const root = editor();
    root.focus();
    press("/");
    await settled();
    open();
    await settled();
    expect(press("h")).toEqual(free);
    document.querySelector(".proof-link-box")?.remove();
    lose(root);
    await settled();
    expect(press("s")).toEqual(held);
    pointAt(field("button"));
    expect(press("s")).toEqual(free);
  });
}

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

test("Escape that takes the text away, or the cursor out of it, is the person's own act", async () => {
  for (const come of [lose, (root: HTMLElement) => root.blur()]) {
    const root = editor();
    root.focus();
    root.addEventListener("keydown", () => come(root), { once: true });
    press("Escape");
    await settled();
    expect(press("a")).toEqual(free);
  }
});

test("Tab that leaves the page's last field is the person's own act", async () => {
  const root = editor();
  root.focus();
  press("Tab");
  root.blur();
  await settled();
  expect(press("a")).toEqual(free);
});

for (const [name, key, init] of [
  ["Escape", "Escape", {}],
  ["Tab", "Tab", {}],
  ["a shortcut", "o", { altKey: true }],
] as const) {
  test(`${name} that leaves the cursor in the text does not excuse a later loss`, async () => {
    const root = editor();
    root.focus();
    press(key, init);
    await settled();
    lose(root);
    expect(press("a")).toEqual(held);
  });
}

for (const [name, key, init] of [
  ["Tab", "Tab", {}],
  ["a shortcut", "b", { ctrlKey: true }],
] as const) {
  test(`a text that goes right after ${name} holds the keys, since that leads nowhere else`, async () => {
    const root = editor();
    root.focus();
    press(key, init);
    lose(root);
    await settled();
    expect(press("s")).toEqual(held);
  });
}

for (const [how, act] of [
  ["Alt+Enter", () => press("Enter", { altKey: true })],
  ["a click", (root: HTMLElement) => click(root.querySelector("a") ?? root)],
] as const) {
  test(`a link that ${how} opens after a read leaves the next page's keys free at once`, async () => {
    const root = editor('<p><a href="/other">Other</a></p>');
    root.addEventListener("click", (event) => event.preventDefault());
    root.focus();
    press("a");
    act(root);
    await settled();
    openPage("/issues/OTHER-1/spec");
    lose(root);
    await settled();
    expect(press("s")).toEqual(free);
    expect(press("j")).toEqual(free);
  });
}

test("a page picked in a dialog leaves its keys free, though the dialog gave the focus back to the text", async () => {
  const root = editor();
  root.focus();
  press("a");
  press("k", { ctrlKey: true });
  const search = field("input");
  search.focus();
  await settled();
  press("Enter");
  openPage("/issues/OTHER-1");
  search.remove();
  root.focus();
  await settled();
  lose(root);
  expect(press("c")).toEqual(free);
});

test("a new address that the page gives itself excuses no loss", async () => {
  const root = editor();
  root.focus();
  press("a");
  window.history.replaceState({ idx: 1 }, "", "/renamed");
  lose(root);
  await settled();
  expect(press("s")).toEqual(held);
});

test("a person who writes on after the address changed under the text is on that page", () => {
  const root = editor();
  root.focus();
  openPage("/?panel=open");
  press("a");
  lose(root);
  expect(press("s")).toEqual(held);
});

test("a person who clicks into the text after the address changed under it is on that page", () => {
  const root = editor();
  root.focus();
  openPage("/?panel=open");
  field("button").focus();
  pointAt(root);
  root.focus();
  lose(root);
  expect(press("s")).toEqual(held);
});

test("a text that goes while the pointer is down in it holds the keys", async () => {
  for (const up of [document.body, field("button")]) {
    const place = documentPlace();
    const root = editor("<p>Some text.</p>", place);
    place.getBoundingClientRect = () => new DOMRect(100, 50, 400, 0);
    root.focus();
    root.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
    lose(root);
    await settled();
    up.dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
    const release = new MouseEvent("click", { bubbles: true, cancelable: true });
    Object.defineProperty(release, "isTrusted", { value: true });
    up.dispatchEvent(release);
    await settled();
    expect(press("s"), `let go over ${up.tagName}`).toEqual(held);
    pointAt(field("button"));
  }
});

test("a click that came with no pointer, as a screen reader's does, ends the hold", () => {
  const root = editor();
  root.focus();
  lose(root);
  const spoken = new MouseEvent("click", { bubbles: true, cancelable: true });
  Object.defineProperty(spoken, "isTrusted", { value: true });
  field("button").dispatchEvent(spoken);
  expect(press("a")).toEqual(free);
});

test("a press on a button or a link in a read-only text ends the hold, and one on its words does not", () => {
  for (const name of ["button", "a"]) {
    const root = editor(`<p>Some text.</p><p><${name}>Act</${name}></p>`);
    root.focus();
    turnReadOnly(root);
    pointAt(root.querySelector("p") ?? root);
    expect(press("a")).toEqual(held);
    pointAt(root.querySelector(name) ?? root);
    expect(press("a"), name).toEqual(free);
  }
});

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

test("Back out of the page is the person's own act, before the loss and after it, and a step between two places of it is not", () => {
  const root = editor();
  root.focus();
  press("a");
  window.history.replaceState({ idx: 0 }, "", "/#place");
  window.dispatchEvent(new PopStateEvent("popstate"));
  lose(root);
  expect(press("a")).toEqual(held);
  window.history.replaceState({ idx: 0 }, "", "/before");
  expect(press("a"), "after the loss").toEqual(free);

  const next = editor();
  next.focus();
  press("a");
  window.history.replaceState({ idx: -1 }, "", "/first");
  lose(next);
  expect(press("a"), "before the loss").toEqual(free);
});
