import { afterEach, beforeEach, expect, jest, test } from "bun:test";
import { appKeymap } from "../../hooks/keymap";
import { sendMade } from "../../lib/key-send";
import { beginRead, endRead, FIRST_LOAD_CAP_MS, READS_QUIET_MS } from "../../lib/read-observation";
import {
  DOCUMENT_PLACE,
  HELD_KEYS_LINE,
  heldKeysNow,
  holdKeysOfALostText,
  holdThroughOwnBack,
  keepHoldOverReload,
  type LeftCursor,
  leaveCursor,
  leftCursor,
  onHeldKeys,
  onLeaving,
} from "./typing-hold";

async function settled(): Promise<void> {
  await Promise.resolve();
  jest.runOnlyPendingTimers();
}

const HERE: LeftCursor = {
  at: undefined,
  inView: true,
  place: { ask: "b-1", direction: "none", end: 2, start: 2 },
};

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
  window.sessionStorage.clear();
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

for (const [where, markup, at] of [
  ["a paragraph", "<p>Some text.</p>", "p"],
  ["a list", "<ul><li><p>Item</p></li></ul>", "li p"],
  ["a table", "<table><tbody><tr><td><p>Cell</p></td></tr></tbody></table>", "td p"],
] as const) {
  for (const shiftKey of [false, true]) {
    test(`in ${where} ${shiftKey ? "Shift+Tab" : "Tab"} is held and ends nothing, and after Control+M it ends the hold and goes its way`, () => {
      const root = editor(markup);
      root.focus();
      placeCaret(root.querySelector(at)?.firstChild);
      lose(root);
      expect(press("Tab", { shiftKey })).toEqual(held);
      expect(press("m", { ctrlKey: true })).toEqual(held);
      expect(press("a")).toEqual(held);
      expect(press("Tab", { shiftKey }), "a key after Control+M disarms it").toEqual(held);
      press("m", { ctrlKey: true });
      press("Control", {}, "keyup");
      expect(press("Tab", { shiftKey })).toEqual(free);
      expect(press("a")).toEqual(free);
    });
  }
}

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

test("Control+M ends the hold with the next Tab on a keyboard whose layout has no Latin letters", () => {
  const root = editor();
  root.focus();
  lose(root);
  expect(press("\u044c", { code: "KeyM", ctrlKey: true })).toEqual(held);
  expect(press("Tab")).toEqual(free);
  expect(press("a")).toEqual(free);
});

test("an answer box in the document counts as its text", () => {
  const root = editor();
  turnReadOnly(root);
  const box = field("textarea", root);
  box.focus();
  expect(press("a")).toEqual(free);
  lose(root);
  expect(press("a")).toEqual(held);
  expect(press("Tab")).toEqual(held);
  press("m", { ctrlKey: true });
  expect(press("Tab")).toEqual(free);
  expect(press("a")).toEqual(free);
});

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
    sendMade();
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

test("an Enter with an address that the link box refuses is no send", async () => {
  const root = editor();
  root.focus();
  const { address, box } = linkBox();
  address.focus();
  write(address, "x");
  press("Enter");
  address.setCustomValidity("Enter a valid link address.");
  address.reportValidity();
  await settled();
  box.remove();
  lose(root);
  expect(press("s")).toEqual(held);
});

test("an Enter with an address that the link box takes excuses its loss", async () => {
  const root = editor();
  root.focus();
  const { address, box } = linkBox();
  address.focus();
  write(address, "x");
  press("Enter");
  await settled();
  box.remove();
  lose(root);
  expect(press("s")).toEqual(free);
});

test("an Enter that closes its box at once excuses the loss, and one that makes no write and leaves the box is no send", async () => {
  const root = editor();
  const closes = field("textarea", root);
  closes.focus();
  write(closes, "a");
  press("Enter");
  closes.remove();
  await settled();
  expect(press("s"), "the box that its Enter closed").toEqual(free);

  const stays = field("textarea", root);
  stays.focus();
  write(stays, "a");
  press("Enter", { ctrlKey: true });
  await settled();
  stays.remove();
  expect(press("s"), "the box that sent nothing").toEqual(held);
});

function sendFrom(root: HTMLElement): { box: HTMLElement; refused: () => void } {
  const box = field("textarea", root);
  box.focus();
  write(box, "a");
  press("Enter", { ctrlKey: true });
  return { box, refused: sendMade() };
}

for (const [when, refuse] of [
  [
    "before its box goes",
    ({ box, refused }: ReturnType<typeof sendFrom>) => {
      refused();
      box.remove();
    },
  ],
  [
    "after its box has gone",
    ({ box, refused }: ReturnType<typeof sendFrom>) => {
      box.remove();
      expect(leftCursor(editor()), "the page looks at the hold").toBeUndefined();
      refused();
    },
  ],
] as const) {
  test(`an answer that is refused ${when} is no send`, async () => {
    const sent = sendFrom(editor());
    await settled();
    refuse(sent);
    await settled();
    expect(press("s")).toEqual(held);
  });
}

test("the first key after an answer has gone with its box acts, and a refusal after that key holds nothing", async () => {
  const { box, refused } = sendFrom(editor());
  await settled();
  box.remove();
  leftCursor(editor());
  expect(press("s"), "the first key").toEqual(free);
  refused();
  expect(press("s"), "after the refusal").toEqual(free);
});

for (const [name, goOn] of [
  ["has pressed elsewhere", () => pointAt(field("button"))],
  ["writes in a newer field of a document", () => field("textarea", editor()).focus()],
  ["is on another page", () => openPage("/other")],
  ["has another document before them", (root: HTMLElement) => root.parentElement?.remove()],
] as const) {
  test(`a late refusal holds nothing for a person who ${name}`, async () => {
    const root = editor();
    const { box, refused } = sendFrom(root);
    await settled();
    box.remove();
    leftCursor(root);
    goOn(root);
    refused();
    await settled();
    expect(press("s")).toEqual(free);
  });
}

test("a late refusal takes the hold from no newer field", async () => {
  const root = editor();
  const { box, refused } = sendFrom(root);
  await settled();
  box.remove();
  const newer = field("textarea", root);
  newer.focus();
  write(newer, "b");
  newer.remove();
  expect(press("s")).toEqual(held);
  refused();
  expect(press("s")).toEqual(held);
});

test("a person who scrolls away while an answer is out stays at what they read when it is refused", async () => {
  const root = editor();
  const { box, refused } = sendFrom(root);
  await settled();
  leaveCursor(root, () => HERE);
  box.remove();
  expect(leftCursor(root), "while the answer is out").toBeUndefined();
  window.dispatchEvent(new Event("wheel"));
  refused();
  expect(leftCursor(root)).toEqual({ ...HERE, inView: false });
});

test("an Enter in a box that is only read while its answer is out excuses its loss", async () => {
  const box = field("textarea", editor()) as HTMLTextAreaElement;
  box.readOnly = true;
  box.focus();
  press("Enter", { ctrlKey: true });
  await settled();
  box.remove();
  expect(press("s")).toEqual(free);
});

test("a write that the page makes by itself while an answer is out is none of its key", async () => {
  const { box } = sendFrom(editor());
  await settled();
  sendMade()();
  box.remove();
  expect(press("s")).toEqual(free);
});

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
    sendMade();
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

test("a click that a key makes of a button in a modal layer of the page's own ends no hold, and one of the mouse there does", async () => {
  const root = editor();
  root.focus();
  lose(root);
  const layer = document.body.appendChild(document.createElement("div"));
  layer.setAttribute("aria-modal", "true");
  const button = field("button", layer);
  button.focus();
  const click = () => {
    const made = new MouseEvent("click", { bubbles: true, cancelable: true });
    Object.defineProperty(made, "isTrusted", { value: true });
    button.dispatchEvent(made);
  };
  for (const key of ["Enter", " "]) {
    expect(press(key), key).toEqual(free);
    click();
    await settled();
    button.blur();
    expect(press("2"), `after ${key} on the button`).toEqual(held);
    button.focus();
  }
  pointAt(button);
  click();
  await settled();
  layer.remove();
  expect(press("2"), "after the mouse").toEqual(free);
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

test("a modal layer with nothing in it to press, as a picture at full size over a read-only text, has its keys, and the hold goes on after it", () => {
  for (const close of ["Escape", "a click"]) {
    const root = editor('<p>Some text. <img alt="Plan"></p>');
    root.focus();
    turnReadOnly(root);
    pointAt(root.querySelector("img") ?? root);
    const layer = document.body.appendChild(document.createElement("div"));
    layer.setAttribute("aria-modal", "true");
    layer.tabIndex = -1;
    const picture = layer.appendChild(document.createElement("img"));
    layer.focus();
    for (const key of ["Escape", "Tab", "Enter", "2"]) {
      expect(press(key), key).toEqual(free);
      expect(press(key, {}, "keyup"), key).toEqual(free);
    }
    expect(heldKeysNow(), "a key of the dialog's shows no line").toBeUndefined();
    if (close === "a click") pointAt(picture);
    layer.remove();
    expect(press("2"), `after ${close}`).toEqual(held);
    expect(heldKeysNow()).toBeDefined();
    root.remove();
    press("m", { ctrlKey: true });
    press("Tab");
  }
});

test("a layer of the page's own that is modal has its keys and its text, and the hold goes on after it", () => {
  const root = editor();
  root.focus();
  turnReadOnly(root);
  const layer = document.body.appendChild(document.createElement("aside"));
  layer.setAttribute("aria-modal", "true");
  const box = field("textarea", layer);
  box.focus();
  for (const key of ["Escape", "Tab", "a"]) expect(press(key), key).toEqual(free);
  const input = new InputEvent("beforeinput", { bubbles: true, cancelable: true });
  box.dispatchEvent(input);
  expect(input.defaultPrevented, "text goes into the layer's box").toBe(false);
  expect(document.activeElement).toBe(box);
  expect(heldKeysNow()).toBeUndefined();
  layer.remove();
  expect(press("a")).toEqual(held);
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

test("the first held key shows the line, a shortcut of the browser does not, and the end of the hold takes it away", () => {
  const shown: unknown[] = [];
  const unhear = onHeldKeys(() => shown.push(heldKeysNow()));
  try {
    const root = editor("<ul><li><p>Item</p></li></ul>");
    root.focus();
    placeCaret(root.querySelector("li p")?.firstChild);
    leaveCursor(root, () => ({ ...HERE, at: { left: 3, top: 4 } }));
    lose(root);
    press("r", { ctrlKey: true });
    press("Shift");
    expect(shown).toEqual([]);
    press("a");
    press("b");
    const line = { at: { left: 3, top: 4 }, document: "artifact-1" };
    expect(shown).toEqual([line]);
    pointAt(field("button"));
    expect(shown).toEqual([line, undefined]);
  } finally {
    unhear();
  }
});

test("the end of a hold in which no key was held is told too, and that of typing is not", () => {
  let told = 0;
  const unhear = onHeldKeys(() => {
    told += 1;
  });
  try {
    const root = editor();
    root.focus();
    press("b");
    pointAt(field("button"));
    expect(told, "typing that ends").toBe(0);
    const next = editor();
    next.focus();
    lose(next);
    pointAt(field("button"));
    expect(told).toBe(1);
  } finally {
    unhear();
  }
});

test("an answer box that went before its document did leaves no place for the line", () => {
  const root = editor();
  const box = field("textarea", root);
  box.focus();
  write(box, "a");
  box.remove();
  leaveCursor(root, () => ({ ...HERE, at: { left: 3, top: 4 } }));
  lose(root);
  press("a");
  expect(heldKeysNow()).toEqual({ at: undefined, document: "artifact-1", question: undefined });
});

test("a press on the line's own button ends nothing, so that the line is there when the click comes", () => {
  const place = documentPlace();
  const root = editor("<p>Some text.</p>", place);
  const line = place.appendChild(document.createElement("div"));
  line.setAttribute(HELD_KEYS_LINE, "");
  root.focus();
  turnReadOnly(root);
  press("a");
  pointAt(field("button", line));
  expect(heldKeysNow()).toBeDefined();
  expect(press("a")).toEqual(held);
});

test("the cursor that was left in a document waits while the hold stands, and for the copy of the document that can be seen", () => {
  const read = () => HERE;
  const hidden = editor();
  hidden.closest("section")?.style.setProperty("display", "none");
  const other = editor("<p>Another text.</p>");
  other.closest("section")?.setAttribute(DOCUMENT_PLACE, "artifact-2");
  const place = documentPlace();
  const root = editor("<p>Some text.</p>", place);
  leaveCursor(root, read);
  root.focus();
  for (const text of [hidden, other, root]) leaveCursor(text, read);
  expect(leftCursor(root), "while the cursor stands in the text").toBeUndefined();
  lose(root);
  expect(leftCursor(editor("<p>Some text.</p>", place)), "built again in its place").toEqual(
    read()
  );
  place.remove();
  const next = editor();
  expect(leftCursor(other), "another document").toBeUndefined();
  expect(leftCursor(hidden), "a hidden copy").toBeUndefined();
  expect(leftCursor(next), "a document that stands again").toEqual(read());

  press("m", { ctrlKey: true });
  press("Tab");
  expect(leftCursor(next)).toBeUndefined();
});

function loadAgain(address = "/"): void {
  window.dispatchEvent(new Event("pagehide"));
  stop();
  document.body.replaceChildren();
  window.history.replaceState(null, "", address);
  stop = holdKeysOfALostText();
}

test("a reload of the page's own keeps the hold and the cursor's place, and the load after it does not", () => {
  const root = editor();
  root.focus();
  const unhear = onLeaving(() => leaveCursor(root, () => HERE));
  keepHoldOverReload();
  loadAgain();
  unhear();
  expect(press("a").prevented).toBe(true);
  pointAt(document.body);
  expect(
    press("a").prevented,
    "after a press on the ground of a page that has no document yet"
  ).toBe(true);
  expect(leftCursor(editor())).toEqual(HERE);
  loadAgain();
  expect(press("a")).toEqual(free);
});

test("what a person types until the page goes for its reload keeps the hold, with the cursor's last place", () => {
  const root = editor();
  root.focus();
  let place = HERE.place;
  const unhear = onLeaving(() => leaveCursor(root, () => ({ ...HERE, place })));
  keepHoldOverReload();
  press("a");
  place = { ask: "b-1", direction: "forward", end: 6, start: 3 };
  loadAgain();
  unhear();
  expect(press("a").prevented).toBe(true);
  expect(leftCursor(editor())).toEqual({ ...HERE, place });
});

test("a reload keeps the question whose answer box had the cursor", () => {
  const root = editor('<section data-dispatch-ask-block="b-1"></section>');
  field("textarea", root.querySelector("section") ?? root).focus();
  keepHoldOverReload();
  loadAgain();
  press("a");
  expect(heldKeysNow()?.question).toBe("b-1");
});

test("a reload keeps no hold for a person who had no cursor in a document, went on, or opened another page", () => {
  editor();
  field("input").focus();
  keepHoldOverReload();
  loadAgain();
  expect(press("a"), "no cursor in a document").toEqual(free);

  editor().focus();
  keepHoldOverReload();
  jest.advanceTimersByTime(30_001);
  loadAgain();
  expect(press("a"), "long after a reload that did not come").toEqual(free);

  editor().focus();
  keepHoldOverReload();
  pointAt(field("button"));
  loadAgain();
  expect(press("a"), "a press elsewhere before the page went").toEqual(free);

  linkBox().address.focus();
  keepHoldOverReload();
  loadAgain();
  expect(press("a"), "a field that belongs to no document").toEqual(free);

  editor().focus();
  keepHoldOverReload();
  loadAgain("/other");
  expect(press("a"), "another page").toEqual(free);
});

test("a shortcut of the browser before the page goes for its reload drops no hold", () => {
  editor().focus();
  keepHoldOverReload();
  press("c", { ctrlKey: true });
  loadAgain();
  expect(press("a").prevented).toBe(true);
});

test("a press on the ground of a page that has drawn itself without the document ends the hold after a reload", () => {
  editor().focus();
  keepHoldOverReload();
  loadAgain();
  endRead(beginRead("/api/v1/whoami"), 1);
  jest.advanceTimersByTime(READS_QUIET_MS - 1);
  pointAt(document.body);
  expect(press("a").prevented, "while the page may still draw it").toBe(true);
  const read = beginRead("/api/v1/issues/CORE-1");
  jest.advanceTimersByTime(READS_QUIET_MS);
  pointAt(document.body);
  expect(press("a").prevented, "while a read is out").toBe(true);
  endRead(read, 1);
  jest.advanceTimersByTime(READS_QUIET_MS + 500);
  pointAt(document.body);
  expect(press("a")).toEqual(free);
});

test("a page whose route is still a placeholder may still draw the text after a reload", () => {
  editor().focus();
  keepHoldOverReload();
  loadAgain();
  const placeholder = document.body.appendChild(document.createElement("div"));
  placeholder.setAttribute("aria-busy", "true");
  endRead(beginRead("/api/v1/whoami"), 1);
  jest.advanceTimersByTime(READS_QUIET_MS + 500);
  pointAt(document.body);
  expect(press("a").prevented).toBe(true);
  placeholder.remove();
  jest.advanceTimersByTime(500);
  pointAt(document.body);
  expect(press("a")).toEqual(free);
});

test("a page that reads nothing after a reload, or never stops, counts as drawn in the end", () => {
  for (const reads of [() => {}, () => void beginRead("/api/v1/issues/CORE-1")]) {
    editor().focus();
    keepHoldOverReload();
    loadAgain();
    reads();
    jest.advanceTimersByTime(FIRST_LOAD_CAP_MS - 500);
    pointAt(document.body);
    expect(press("a").prevented, "before the longest time").toBe(true);
    jest.advanceTimersByTime(1_000);
    pointAt(document.body);
    expect(press("a"), "after it").toEqual(free);
  }
});

test("the page goes for its reload in the task in which Escape led out of the text, and keeps nothing", () => {
  const root = editor();
  root.focus();
  press("Escape");
  root.blur();
  keepHoldOverReload();
  window.dispatchEvent(new Event("pagehide"));
  expect(window.sessionStorage.length).toBe(0);
});

for (const [name, kept] of [
  ["no JSON", "{"],
  ["another build's cursor", { address: "/", cursor: { kept: 1 }, document: "artifact-1" }],
  ["no document", { address: "/" }],
] as const) {
  test(`a kept hold that is ${name} counts as none`, () => {
    const value = typeof kept === "string" ? kept : JSON.stringify(kept);
    window.sessionStorage.setItem("dispatch.typing-hold", value);
    loadAgain();
    expect(press("a")).toEqual(free);
    expect(window.sessionStorage.length).toBe(0);
  });
}

test("a person who scrolls away while the text is gone stays at what they read when the cursor comes back", () => {
  const root = editor();
  root.focus();
  leaveCursor(root, () => HERE);
  window.dispatchEvent(new Event("wheel"));
  expect(leftCursor(root), "while the cursor stands in the text").toBeUndefined();
  lose(root);
  window.dispatchEvent(new Event("wheel"));
  expect(
    leftCursor(editor("<p>Some text.</p>", document.querySelector("section") ?? undefined))
  ).toEqual({
    ...HERE,
    inView: false,
  });
});

function boxInTheInboxPane(place?: HTMLElement): HTMLElement {
  const pane = document.createElement("section");
  pane.id = "inbox-pane";
  if (place !== undefined) pane.append(place);
  const foot = pane.appendChild(document.createElement("div"));
  document.body.append(pane);
  return field("textarea", foot);
}

test("a box beside the document that the Inbox's pane draws holds the keys once it goes", async () => {
  const box = boxInTheInboxPane(documentPlace());
  box.focus();
  write(box, "a");
  expect(press("a"), "while the box stands").toEqual(free);
  box.remove();
  await settled();
  expect(press("j")).toEqual(held);
  expect(heldKeysNow()?.document).toBe("artifact-1");
});

test("a box beside the document that a press opened at a new address holds the keys once it goes", async () => {
  const box = boxInTheInboxPane(documentPlace());
  box.focus();
  box.blur();
  window.history.pushState({ idx: 2 }, "", "/?item=2");
  pointAt(box);
  box.focus();
  box.remove();
  await settled();
  expect(press("j")).toEqual(held);
});

test("a box in a pane of the Inbox that draws no document holds nothing", async () => {
  const box = boxInTheInboxPane();
  box.focus();
  write(box, "a");
  box.remove();
  await settled();
  expect(press("j")).toEqual(free);
});

for (const { by, keys } of [
  { by: "the page", keys: held },
  { by: "the person", keys: free },
]) {
  test(`a step back in the history by ${by} ${keys === held ? "keeps the hold" : "excuses the loss"}`, async () => {
    openPage("/?item=1");
    const box = boxInTheInboxPane(documentPlace());
    box.focus();
    if (by === "the page") holdThroughOwnBack();
    window.history.replaceState({ idx: 1 }, "", "/");
    window.dispatchEvent(new PopStateEvent("popstate"));
    box.remove();
    await settled();
    expect(press("j")).toEqual(keys);
  });
}
