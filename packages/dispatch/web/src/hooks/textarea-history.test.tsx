import { afterEach, beforeEach, expect, setSystemTime, test } from "bun:test";
// biome-ignore lint/style/noRestrictedImports: an input method's composition, a drag and drop, a focus with no blur before it, a page reinsert's blur and refocus, and the browser's own Undo, Redo and edits have no user-event form, so those rows dispatch the events the browser sends for them.
import { act, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { writeTriggerPick } from "../features/agent-view/ReferenceTriggers";
import {
  announce,
  box,
  browserWrite,
  ClearedDraft,
  compose,
  directedSelection,
  ListDraft,
  MOVES,
  OneLine,
  Page,
  REFERENCE,
  report,
  SECOND,
  SharedDraft,
  SplitDraft,
  selection,
  typeLate,
  withInsertText,
} from "../features/conversation/textarea-history-fixture";
import {
  appendToDraft,
  HOST_WRITES_ATTRIBUTE,
  replaceInTextarea,
  takeNormalized,
} from "../lib/textarea-edit";

const START = Math.ceil(performance.timeOrigin) + 1000;

function stampOnClock(event: Event): void {
  Object.defineProperty(event, "timeStamp", {
    configurable: true,
    value: Date.now() - performance.timeOrigin,
  });
}

beforeEach(() => {
  setSystemTime(START);
  document.addEventListener("keydown", stampOnClock, true);
  document.addEventListener("input", stampOnClock, true);
});

afterEach(() => {
  document.removeEventListener("keydown", stampOnClock, true);
  document.removeEventListener("input", stampOnClock, true);
  setSystemTime();
});

const UNDO = "{Control>}z{/Control}";
const REDO = "{Control>}{Shift>}z{/Shift}{/Control}";
const REDO_BY_Y = "{Control>}y{/Control}";

async function undoWordOfNoKey(key: string): Promise<string> {
  const user = userEvent.setup();
  render(<Page />);
  const field = box();
  await user.click(field);
  await user.keyboard("ab");
  setSystemTime(START + 600);
  await typeLate(user, `{${key}>}`, { [key]: 600 });
  // An input method's composition starts, which user-event has no form for.
  fireEvent.compositionStart(field);
  compose(field, 2, "か");
  // An input method's composition ends, which user-event has no form for.
  fireEvent.compositionEnd(field);
  expect(field.value).toBe("abか");
  await user.keyboard(`{/${key}}${UNDO}`);
  return field.value;
}

test("one Ctrl+Z takes back a typed run and puts the caret back where the run began", async () => {
  const user = userEvent.setup();
  render(<Page initial="Hi " />);
  await user.click(box());
  await user.keyboard("there");
  expect(box().value).toBe("Hi there");

  await user.keyboard(UNDO);

  expect(box().value).toBe("Hi ");
  expect(selection(box())).toEqual([3, 3]);
});

test("a pause of more than 500 ms between two keys ends the typed run", async () => {
  const user = userEvent.setup();
  render(<Page />);
  await user.click(box());
  await user.keyboard("one");
  setSystemTime(START + 600);
  await user.keyboard(" two");

  await user.keyboard(UNDO);
  expect(box().value).toBe("one");
  await user.keyboard(UNDO);
  expect(box().value).toBe("");
});

test("keys typed close together are one typed run, though a busy page handles them late", async () => {
  const user = userEvent.setup();
  render(<Page />);
  await user.click(box());
  await user.keyboard("abc");
  setSystemTime(START + 800);
  await typeLate(user, "de", { d: 700, e: 580 });
  expect(box().value).toBe("abcde");

  await user.keyboard(UNDO);
  expect(box().value).toBe("");
});

test("keys typed more than 500 ms apart are two typed runs, though a busy page handles them together", async () => {
  const user = userEvent.setup();
  render(<Page />);
  await user.click(box());
  await user.keyboard("ab");
  setSystemTime(START + 800);
  await typeLate(user, "cd", { c: 700, d: 100 });
  expect(box().value).toBe("abcd");

  await user.keyboard(UNDO);
  expect(box().value).toBe("abc");
  await user.keyboard(UNDO);
  expect(box().value).toBe("");
});

for (const [pause, left] of [
  [500, ""],
  [500.4, "a"],
] as const) {
  test(`a queued key typed ${pause} ms after its predecessor leaves ${JSON.stringify(left)} after undo`, async () => {
    const user = userEvent.setup();
    render(<Page />);
    await user.click(box());
    await user.keyboard("a");
    setSystemTime(START + 800);
    await typeLate(user, "b", { b: 800 - pause });
    expect(box().value).toBe("ab");
    await user.keyboard(UNDO);
    expect(box().value).toBe(left);
  });
}

for (const [key, inputType, initial, edited, caret] of [
  ["h", "deleteContentBackward", "", "ab", 2],
  ["d", "deleteContentForward", "X", "abc", 3],
  ["o", "insertLineBreak", "", "abc\n", 4],
  ["t", "insertTranspose", "", "acb", 3],
] as const) {
  test(`a delayed native Control+${key.toUpperCase()} edit uses the key's typed time`, async () => {
    const user = userEvent.setup();
    render(<Page initial={initial} />);
    const field = box();
    await user.click(field);
    await user.keyboard("{Home}abc");
    const nativeEdit = (event: KeyboardEvent) => {
      if (!event.ctrlKey || event.key !== key) return;
      announce(field, inputType);
      browserWrite(field, edited, caret);
      report(field, inputType);
    };
    document.addEventListener("keydown", nativeEdit);
    try {
      setSystemTime(START + 800);
      await typeLate(user, `{Control>}${key}{/Control}`, { [key]: 700 });
    } finally {
      document.removeEventListener("keydown", nativeEdit);
    }
    expect(field.value).toBe(edited);
    await user.keyboard(UNDO);
    expect(field.value).toBe(initial);
  });
}

test("a same-task page refocus before an input keeps the delayed key's typed time", async () => {
  const user = userEvent.setup();
  render(<Page />);
  const field = box();
  await user.click(field);
  await user.keyboard("abc");
  const refocus = (event: KeyboardEvent) => {
    if (event.key !== "d") return;
    // A page reinsert's null-target blur, which user-event has no form for.
    fireEvent.blur(field);
    // The page restores the same box's focus without another element taking it.
    fireEvent.focus(field);
  };
  document.addEventListener("keydown", refocus);
  try {
    setSystemTime(START + 800);
    await typeLate(user, "de", { d: 700, e: 580 });
  } finally {
    document.removeEventListener("keydown", refocus);
  }
  await user.keyboard(UNDO);
  expect(field.value).toBe("");
});

test("a held non-editing key does not time an input of no key", async () => {
  expect(await undoWordOfNoKey("F6")).toBe("ab");
});

test("a lone modifier held down does not time an input of no key", async () => {
  expect(await undoWordOfNoKey("Shift")).toBe("ab");
});

test("a key the host cancels does not time an input of no key", async () => {
  const cancel = (event: KeyboardEvent) => {
    if (event.key === "Enter") event.preventDefault();
  };
  document.addEventListener("keydown", cancel);
  try {
    expect(await undoWordOfNoKey("Enter")).toBe("ab");
  } finally {
    document.removeEventListener("keydown", cancel);
  }
});

test("an arrow key ends the typed run, though the caret comes back where it was", async () => {
  const user = userEvent.setup();
  render(<Page />);
  await user.click(box());
  await user.keyboard("ab{ArrowLeft}{ArrowRight}cd");
  expect(box().value).toBe("abcd");

  await user.keyboard(UNDO);
  expect(box().value).toBe("ab");
  expect(selection(box())).toEqual([2, 2]);
  await user.keyboard(UNDO);
  expect(box().value).toBe("");
});

test("an arrow key a listener takes, as an open picker does, does not end the typed run", async () => {
  const user = userEvent.setup();
  render(<Page />);
  box().addEventListener("keydown", (event) => {
    if (event.key === "ArrowDown") event.preventDefault();
  });
  await user.click(box());
  await user.keyboard("ab{ArrowDown}cd");
  expect(box().value).toBe("abcd");

  await user.keyboard(UNDO);
  expect(box().value).toBe("");
});

test("a pointer press in the box ends the typed run", async () => {
  const user = userEvent.setup();
  render(<Page />);
  await user.click(box());
  await user.keyboard("ab");
  await user.pointer({ keys: "[MouseLeft]", offset: 2, target: box() });
  await user.keyboard("cd");

  await user.keyboard(UNDO);
  expect(box().value).toBe("ab");
  await user.keyboard(UNDO);
  expect(box().value).toBe("");
});

test("a change of focus ends the typed run", async () => {
  const user = userEvent.setup();
  render(<Page />);
  await user.click(box());
  await user.keyboard("ab");
  act(() => screen.getByRole("button", { name: "Elsewhere" }).focus());
  act(() => box().focus());
  await user.keyboard("cd");
  expect(box().value).toBe("abcd");

  await user.keyboard(UNDO);
  expect(box().value).toBe("ab");
  await user.keyboard(UNDO);
  expect(box().value).toBe("");
});

test("a blur whose focus comes back to the box in the same task does not end the typed run", async () => {
  const user = userEvent.setup();
  render(<Page />);
  const field = box();
  await user.click(field);
  await user.keyboard("ab");
  act(() => {
    field.blur();
    field.focus();
  });
  await user.keyboard("cd");
  expect(field.value).toBe("abcd");

  await user.keyboard(UNDO);
  expect(field.value).toBe("");
});

test("a focus of the box while it holds the focus does not end the typed run", async () => {
  const user = userEvent.setup();
  render(<Page />);
  const field = box();
  await user.click(field);
  await user.keyboard("ab");
  expect(field).toHaveFocus();
  // A focus with no blur before it, which user-event has no form for: it blurs before it focuses.
  fireEvent.focus(field);
  await user.keyboard("cd");
  expect(field.value).toBe("abcd");

  await user.keyboard(UNDO);
  expect(field.value).toBe("");
});

test("a focus that comes back to the box from another control in the task of its blur ends the typed run", async () => {
  const user = userEvent.setup();
  render(<Page />);
  const field = box();
  await user.click(field);
  await user.keyboard("ab");
  act(() => {
    field.blur();
    screen.getByRole("button", { name: "Elsewhere" }).focus();
    field.focus();
  });
  await user.keyboard("cd");
  expect(field.value).toBe("abcd");

  await user.keyboard(UNDO);
  expect(field.value).toBe("ab");
  await user.keyboard(UNDO);
  expect(field.value).toBe("");
});

test("a focus that passes through another control and back to the box in one task ends the typed run", async () => {
  const user = userEvent.setup();
  render(<Page />);
  const field = box();
  const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
  await user.click(field);
  await user.keyboard("ab");
  act(() => {
    field.blur();
    elsewhere.focus();
    elsewhere.blur();
    field.focus();
  });
  await user.keyboard("cd");
  expect(field.value).toBe("abcd");

  await user.keyboard(UNDO);
  expect(field.value).toBe("ab");
  await user.keyboard(UNDO);
  expect(field.value).toBe("");
});

test("a paste is one undo step of its own between two typed runs", async () => {
  const user = userEvent.setup();
  render(<Page />);
  await user.click(box());
  await user.keyboard("ab");
  await user.paste(" pasted ");
  await user.keyboard("cd");
  expect(box().value).toBe("ab pasted cd");

  await user.keyboard(UNDO);
  expect(box().value).toBe("ab pasted ");
  await user.keyboard(UNDO);
  expect(box().value).toBe("ab");
  expect(selection(box())).toEqual([2, 2]);
  await user.keyboard(UNDO);
  expect(box().value).toBe("");
});

test.each(["forward", "backward"] as const)(
  "a text the host rewrites keeps its %s selection around the same words",
  (direction) => {
    const field = document.createElement("textarea");
    field.value = "one\n  two\nthree";
    field.setSelectionRange(6, 9, direction);
    expect(takeNormalized(field, (text) => text.replace(/\s*\n\s*/gu, " "))).toBe("one two three");
    expect(field.value).toBe("one two three");
    expect(field.value.slice(field.selectionStart, field.selectionEnd)).toBe("two");
    expect(field.selectionDirection).toBe(direction);
  }
);

test("a paste whose line break the host reads as a space is one undo step, which the host's write keeps", async () => {
  const user = userEvent.setup();
  render(<OneLine normalize={(text) => text.replace(/\s*\n\s*/gu, " ")} />);
  const title = box("Title");
  await user.click(title);
  await user.keyboard("Title");
  await user.paste(" first\nsecond");
  await user.keyboard("!");
  expect(title.value).toBe("Title first second!");

  await user.keyboard(UNDO);
  expect(title.value).toBe("Title first second");
  await user.keyboard(UNDO);
  expect(title.value).toBe("Title");
  await user.keyboard(UNDO);
  expect(title.value).toBe("");
});

test("a paste whose line breaks the host drops is one undo step, which the host's write keeps", async () => {
  const user = userEvent.setup();
  render(<OneLine normalize={(text) => text.replace(/[\r\n]/g, "")} />);
  const title = box("Title");
  await user.click(title);
  await user.keyboard("ab");
  await user.paste("c\r\nd");
  expect(title.value).toBe("abcd");

  await user.keyboard(UNDO);
  expect(title.value).toBe("ab");
  await user.keyboard(UNDO);
  expect(title.value).toBe("");
});

test("a file's reference that lands while the box is left moves no focus and is one undo step", async () => {
  const user = userEvent.setup();
  render(<Page />);
  await user.click(box());
  await user.keyboard("Notes");
  const attach = screen.getByRole("button", { name: "Attach" });
  await user.click(attach);
  expect(box().value).toBe(`Notes ${REFERENCE}`);
  expect(attach).toHaveFocus();

  await user.click(box());
  await user.keyboard(UNDO);
  expect(box().value).toBe("Notes");
  await user.keyboard(UNDO);
  expect(box().value).toBe("");
  await user.keyboard(REDO);
  await user.keyboard(REDO);
  expect(box().value).toBe(`Notes ${REFERENCE}`);
});

test("two files' references that land while the box is left, before one draw, are two undo steps", async () => {
  const user = userEvent.setup();
  render(<Page />);
  await user.click(box());
  await user.keyboard("Notes");
  await user.click(screen.getByRole("button", { name: "Attach two" }));
  const first = appendToDraft("Notes", REFERENCE);
  const both = appendToDraft(first, SECOND);
  expect(box().value).toBe(both);

  await user.click(box());
  await user.keyboard(UNDO);
  expect(box().value).toBe(first);
  await user.keyboard(UNDO);
  expect(box().value).toBe("Notes");
  await user.keyboard(REDO);
  expect(box().value).toBe(first);
  await user.keyboard(REDO);
  expect(box().value).toBe(both);
});

test("a file's reference the host writes undoes to the selection a script set before it", async () => {
  const user = userEvent.setup();
  render(<Page />);
  await user.click(box());
  await user.keyboard("Notes");
  const field = box();
  act(() => field.setSelectionRange(1, 3, "backward"));
  act(() => screen.getByRole("button", { name: "Attach" }).click());
  expect(field.value).toBe(`Notes ${REFERENCE}`);
  expect(field).toHaveFocus();

  await user.keyboard(UNDO);
  expect([field.value, ...directedSelection(field)]).toEqual(["Notes", 1, 3, "backward"]);
});

test("a file put into a text stored with Windows line ends, before anything is typed, is taken out by one Ctrl+Z", async () => {
  const stored = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value");
  if (stored?.get === undefined) throw new Error("a text box has no value to read");
  const { get } = stored;
  Object.defineProperty(HTMLTextAreaElement.prototype, "value", {
    ...stored,
    get(this: HTMLTextAreaElement) {
      return String(get.call(this)).replace(/\r\n?/g, "\n");
    },
  });
  try {
    const user = userEvent.setup();
    const { unmount } = render(<Page initial={"First line\r\nsecond line"} />);
    await user.click(screen.getByRole("button", { name: "Attach" }));
    expect(box().value).toBe(`First line\nsecond line ${REFERENCE}`);
    await user.click(box());
    await user.keyboard(UNDO);
    expect(box().value).toBe("First line\nsecond line");
    unmount();
  } finally {
    Object.defineProperty(HTMLTextAreaElement.prototype, "value", stored);
  }
});

test("text typed over Select All comes back selected on Ctrl+Z", async () => {
  const user = userEvent.setup();
  render(<Page />);
  await user.click(box());
  await user.keyboard("old words{Control>}a{/Control}new");
  expect(box().value).toBe("new");

  await user.keyboard(UNDO);
  expect(box().value).toBe("old words");
  expect(selection(box())).toEqual([0, 9]);
  await user.keyboard(UNDO);
  expect(box().value).toBe("");
});

test("a deletion of a selection is a step of its own, apart from the text typed after it", async () => {
  const user = userEvent.setup();
  render(<Page />);
  await user.click(box());
  await user.keyboard("old words{Control>}a{/Control}{Delete}new");
  expect(box().value).toBe("new");

  await user.keyboard(UNDO);
  expect(box().value).toBe("");
  expect(selection(box())).toEqual([0, 0]);
  await user.keyboard(UNDO);
  expect(box().value).toBe("old words");
  expect(selection(box())).toEqual([0, 9]);
});

test("a backward selection deleted comes back backward on Ctrl+Z, also where only its direction changed", async () => {
  const user = userEvent.setup();
  render(<Page />);
  const field = box();
  await user.click(field);
  await user.keyboard("abc XYZ");
  field.setSelectionRange(4, 7, "backward");
  await user.keyboard("{Backspace}");
  expect(field.value).toBe("abc ");

  await user.keyboard(UNDO);
  expect(field.value).toBe("abc XYZ");
  expect(directedSelection(field)).toEqual([4, 7, "backward"]);
  await user.keyboard(REDO);
  expect([field.value, ...selection(field)]).toEqual(["abc ", 4, 4]);
  await user.keyboard(UNDO);
  expect(directedSelection(field)).toEqual([4, 7, "backward"]);

  field.setSelectionRange(4, 7, "forward");
  await user.keyboard(`{Backspace}${UNDO}`);
  expect(field.value).toBe("abc XYZ");
  expect(field.selectionDirection).not.toBe("backward");
  field.setSelectionRange(4, 7, "backward");
  await user.keyboard(`{Backspace}${UNDO}`);
  expect(field.value).toBe("abc XYZ");
  expect(directedSelection(field)).toEqual([4, 7, "backward"]);
});

test("the browser's own Undo and Redo are cancelled and answered from the box's history", async () => {
  const user = userEvent.setup();
  render(<Page />);
  await user.click(box());
  await user.keyboard("hello");

  const undo = new InputEvent("beforeinput", {
    bubbles: true,
    cancelable: true,
    inputType: "historyUndo",
  });
  // The browser's own Undo, whose beforeinput user-event has no form for.
  expect(fireEvent(box(), undo)).toBe(false);
  expect(box().value).toBe("");

  const redo = new InputEvent("beforeinput", {
    bubbles: true,
    cancelable: true,
    inputType: "historyRedo",
  });
  // The browser's own Redo, whose beforeinput user-event has no form for.
  expect(fireEvent(box(), redo)).toBe(false);
  expect(box().value).toBe("hello");
});

test("Ctrl+Shift+Z and Ctrl+Y redo what Ctrl+Z took back", async () => {
  const user = userEvent.setup();
  render(<Page />);
  await user.click(box());
  await user.keyboard("hello");

  await user.keyboard(UNDO);
  expect(box().value).toBe("");
  await user.keyboard(REDO);
  expect(box().value).toBe("hello");
  expect(selection(box())).toEqual([5, 5]);
  await user.keyboard(UNDO);
  expect(box().value).toBe("");
  await user.keyboard(REDO_BY_Y);
  expect(box().value).toBe("hello");
});

test("Ctrl+Shift+Z puts the caret back after the text it redoes, though the caret moved before Ctrl+Z", async () => {
  const user = userEvent.setup();
  render(<Page />);
  await user.click(box());
  await user.keyboard(`abcde${"{ArrowLeft}".repeat(5)}`);
  expect(selection(box())).toEqual([0, 0]);

  await user.keyboard(UNDO);
  expect(box().value).toBe("");
  expect(selection(box())).toEqual([0, 0]);
  await user.keyboard(REDO);
  expect(box().value).toBe("abcde");
  expect(selection(box())).toEqual([5, 5]);
});

test("an input method's composition is one undo step however long it pauses", async () => {
  const user = userEvent.setup();
  render(<Page />);
  const field = box();
  await user.click(field);
  await user.keyboard("a ");
  setSystemTime(START + 600);
  // An input method's composition starts, which user-event has no form for.
  fireEvent.compositionStart(field);
  compose(field, 2, "k");
  setSystemTime(START + 1200);
  compose(field, 2, "か");
  setSystemTime(START + 1800);
  compose(field, 2, "かな");
  // An input method's composition ends, which user-event has no form for.
  fireEvent.compositionEnd(field);
  expect(field.value).toBe("a かな");

  await user.keyboard(UNDO);
  expect(field.value).toBe("a ");
  await user.keyboard(UNDO);
  expect(field.value).toBe("");
});

test("deleting a selected provisional word stays inside the input method's composition", async () => {
  const user = userEvent.setup();
  render(<Page />);
  const field = box();
  await user.click(field);
  await user.keyboard("abc");
  setSystemTime(START + 600);
  // An input method's composition starts, which user-event has no form for.
  fireEvent.compositionStart(field);
  compose(field, 3, "に");
  setSystemTime(START + 1200);
  field.setSelectionRange(3, 4);
  const deletion = { inputType: "deleteCompositionText", isComposing: true };
  // The input method deletes its composition, which user-event has no form for.
  fireEvent(field, new InputEvent("beforeinput", { bubbles: true, cancelable: true, ...deletion }));
  fireEvent.input(field, { target: { value: "abc" }, ...deletion });
  setSystemTime(START + 1800);
  compose(field, 3, "日本");
  // An input method's composition ends, which user-event has no form for.
  fireEvent.compositionEnd(field);
  expect(field.value).toBe("abc日本");

  await user.keyboard(UNDO);
  expect(field.value).toBe("abc");
  await user.keyboard(UNDO);
  expect(field.value).toBe("");
});

test("a write of the whole draft with no input starts the history afresh", async () => {
  const user = userEvent.setup();
  render(<Page />);
  await user.click(box());
  await user.keyboard("sent words");
  await user.click(screen.getByRole("button", { name: "Send" }));
  expect(box().value).toBe("");

  await user.click(box());
  await user.keyboard(UNDO);
  expect(box().value).toBe("");
  await user.keyboard("next");
  await user.keyboard(UNDO);
  expect(box().value).toBe("");
});

test("two boxes of one draft keep one history, whose newest step either box takes back", async () => {
  const user = userEvent.setup();
  render(<SharedDraft />);
  const card = box("Card");
  const margin = box("Margin");
  await user.click(card);
  await user.keyboard("ab");
  await user.click(margin);
  await user.keyboard("cd");
  expect(card.value).toBe("abcd");

  await user.click(card);
  await user.keyboard(UNDO);
  expect([card.value, margin.value]).toEqual(["ab", "ab"]);
  expect(card).toHaveFocus();
  expect(selection(card)).toEqual([2, 2]);
  await user.keyboard(UNDO);
  expect([card.value, margin.value]).toEqual(["", ""]);
});

test("a draw of the other box of a shared draft with the text it already showed leaves the typed run to undo", async () => {
  const user = userEvent.setup();
  render(<SplitDraft />);
  const card = box("Card");
  await user.click(card);
  await user.keyboard("ab");
  await user.click(screen.getByRole("button", { name: "Draw again" }));

  await user.click(card);
  await user.keyboard(UNDO);
  expect(card.value, "the card after Ctrl+Z").toBe("");
});

test("a draw of another text in the other box of a shared draft starts the shared history afresh", async () => {
  const user = userEvent.setup();
  render(<SplitDraft />);
  const card = box("Card");
  await user.click(card);
  await user.keyboard("ab");
  await user.click(screen.getByRole("button", { name: "Write margin" }));
  expect(box("Margin").value).toBe("written");

  await user.click(card);
  await user.keyboard(UNDO);
  expect(card.value, "the card after Ctrl+Z, with no typed run left to take back").toBe("ab");
});

test("notes of two boxes of one draft drawn in one commit are undo steps in the order they were noted", async () => {
  const user = userEvent.setup();
  render(<SharedDraft />);
  const card = box("Card");
  const margin = box("Margin");
  await user.click(card);
  await user.keyboard("Hi");
  await user.click(screen.getByRole("button", { name: "Land" }));
  const first = appendToDraft("Hi", REFERENCE);
  const both = appendToDraft(first, SECOND);
  expect([card.value, margin.value]).toEqual([both, both]);

  await user.click(card);
  await user.keyboard(UNDO);
  expect([card.value, margin.value]).toEqual([first, first]);
  await user.keyboard(UNDO);
  expect([card.value, margin.value]).toEqual(["Hi", "Hi"]);
});

for (const shared of [false, true]) {
  test(`a whole-draft write of the text the box already holds leaves nothing to redo or undo${shared ? ", in either box of a shared draft" : ""}`, async () => {
    const user = userEvent.setup();
    render(<ClearedDraft shared={shared} />);
    const card = box("Card");
    await user.click(card);
    await user.keyboard("abc");
    await user.keyboard(UNDO);
    expect(card.value).toBe("");

    await user.click(screen.getByRole("button", { name: "Clear" }));
    for (const name of shared ? ["Card", "Margin"] : ["Card"]) {
      await user.click(box(name));
      await user.keyboard(REDO);
      expect(box(name).value).toBe("");
      await user.keyboard(UNDO);
      expect(box(name).value).toBe("");
    }
  });
}

test("a whole-draft write from a box that leaves with it keeps no redo in the box that stays, and a host edit after it is one undo step", async () => {
  const user = userEvent.setup();
  render(<ClearedDraft shared />);
  await user.click(box("Card"));
  await user.keyboard("abc");
  await user.keyboard(UNDO);
  await user.click(screen.getByRole("button", { name: "Clear and close" }));
  expect(screen.queryByRole("textbox", { name: "Card" })).toBeNull();

  const margin = box("Margin");
  await user.click(margin);
  await user.keyboard(REDO);
  expect(margin.value).toBe("");

  await user.click(screen.getByRole("button", { name: "Land" }));
  expect(margin.value).toBe(REFERENCE);
  await user.click(margin);
  await user.keyboard(UNDO);
  expect(margin.value).toBe("");
  await user.keyboard(REDO);
  expect(margin.value).toBe(REFERENCE);
});

test("the browser's Undo sent to the other box of a shared draft writes into the box the reader is in", async () => {
  await withInsertText(async () => {
    const user = userEvent.setup();
    render(<SharedDraft />);
    const card = box("Card");
    const margin = box("Margin");
    await user.click(card);
    await user.keyboard("abc");
    await user.click(margin);

    const undo = new InputEvent("beforeinput", {
      bubbles: true,
      cancelable: true,
      inputType: "historyUndo",
    });
    // The browser's own Undo, whose beforeinput user-event has no form for.
    expect(fireEvent(card, undo)).toBe(false);
    expect([card.value, margin.value]).toEqual(["", ""]);
    expect(margin).toHaveFocus();
    expect(selection(margin)).toEqual([0, 0]);
  });
});

test("a programmatic edit after a script moved the selection takes back to the selection it found", async () => {
  await withInsertText(async () => {
    const user = userEvent.setup();
    render(<Page />);
    const field = box();
    await user.click(field);
    await user.keyboard("hello world");
    field.setSelectionRange(6, 11, "backward");
    expect(replaceInTextarea(field, 0, 0, "> ")).toBe("made");
    expect(field.value).toBe("> hello world");

    await user.keyboard(UNDO);
    expect(field.value).toBe("hello world");
    expect(directedSelection(field)).toEqual([6, 11, "backward"]);
  });
});

for (const direction of ["forward", "none", "backward"] as const) {
  test(`a list Tab over a ${direction} selection undoes to that selection and redoes to the one it carried, ${direction}`, async () => {
    await withInsertText(async () => {
      const user = userEvent.setup();
      render(<ListDraft initial={"- one\n- two"} />);
      const field = box();
      await user.click(field);
      field.setSelectionRange(8, 11, direction);
      expect(directedSelection(field)).toEqual([8, 11, direction]);
      await user.keyboard("{Tab}");
      expect(field.value).toBe("- one\n  - two");
      expect(directedSelection(field)).toEqual([10, 13, direction]);

      await user.keyboard(UNDO);
      expect(field.value).toBe("- one\n- two");
      expect(directedSelection(field)).toEqual([8, 11, direction]);
      await user.keyboard(REDO);
      expect(field.value).toBe("- one\n  - two");
      expect(directedSelection(field)).toEqual([10, 13, direction]);
    });
  });
}

test("a list Tab in a box whose page takes the host's write is still the browser's own edit and one undo step that redo gives back", async () => {
  await withInsertText(async () => {
    const user = userEvent.setup();
    render(
      <div {...{ [HOST_WRITES_ATTRIBUTE]: "" }}>
        <ListDraft initial={"- one\n- two"} />
      </div>
    );
    const field = box();
    await user.click(field);
    field.setSelectionRange(11, 11);
    await user.keyboard("{Tab}");
    expect([field.value, ...selection(field)]).toEqual(["- one\n  - two", 13, 13]);
    expect(field).toHaveFocus();

    await user.keyboard(UNDO);
    expect([field.value, ...selection(field)]).toEqual(["- one\n- two", 11, 11]);
    await user.keyboard(REDO);
    expect([field.value, ...selection(field)]).toEqual(["- one\n  - two", 13, 13]);
  });
});

test("a live composer's pick before a space leaves the caret at the end of the box, where its redo puts it back", async () => {
  await withInsertText(async () => {
    const user = userEvent.setup();
    render(<Page initial=" tail" />);
    const field = box();
    await user.click(field);
    await user.keyboard("{Home}@bob");
    expect([field.value, ...selection(field)]).toEqual(["@bob tail", 4, 4]);
    const picked = "[@bob](dispatch://person/bob) tail";

    expect(
      writeTriggerPick(field, 0, 4, "[@bob](dispatch://person/bob)", true, replaceInTextarea)
    ).toBe(true);
    expect([field.value, ...selection(field)]).toEqual([picked, picked.length, picked.length]);

    await user.keyboard(UNDO);
    expect([field.value, ...selection(field)]).toEqual(["@bob tail", 4, 4]);
    await user.keyboard(REDO);
    expect([field.value, ...selection(field)]).toEqual([picked, picked.length, picked.length]);
  });
});

test("text dropped into the box is one undo step, back to the selection the box held before the drop", async () => {
  const user = userEvent.setup();
  render(<Page />);
  const field = box();
  await user.click(field);
  await user.keyboard("abcd");
  // browser moves the selection to the drop point after the `drop`, before it inserts the text.
  field.setSelectionRange(0, 0);
  fireEvent.drop(field);
  field.setSelectionRange(4, 4);
  announce(field, "insertFromDrop");
  browserWrite(field, "abcd XY", 5, 7);
  report(field, "insertFromDrop");
  field.setSelectionRange(7, 7);
  expect(field.value).toBe("abcd XY");

  await user.keyboard(UNDO);
  expect(field.value).toBe("abcd");
  expect(selection(field)).toEqual([0, 0]);
  await user.keyboard(REDO);
  expect(field.value).toBe("abcd XY");
  expect(selection(field)).toEqual([7, 7]);
  await user.keyboard(UNDO);
  expect(selection(field)).toEqual([0, 0]);
  await user.keyboard(UNDO);
  expect(field.value).toBe("");
});

test("a drop into a box that gains the focus after the text changes, before its input, is one undo step", async () => {
  const user = userEvent.setup();
  render(<Page />);
  const field = box();
  await user.click(field);
  await user.keyboard("abcd");
  act(() => screen.getByRole("button", { name: "Elsewhere" }).focus());
  // drop gives it only once the browser has written the text, before the text's `input`.
  field.setSelectionRange(0, 0);
  fireEvent.drop(field);
  field.setSelectionRange(4, 4);
  announce(field, "insertFromDrop");
  browserWrite(field, "abcd XY", 7);
  act(() => field.focus());
  report(field, "insertFromDrop");
  expect(field.value).toBe("abcd XY");

  await user.keyboard(UNDO);
  expect(field.value).toBe("abcd");
  expect(selection(field)).toEqual([0, 0]);
  await user.keyboard(UNDO);
  expect(field.value).toBe("");
});

for (const [order, move] of MOVES) {
  test(`text moved inside the box, ${order}, is one undo step and one redo step`, async () => {
    const user = userEvent.setup();
    render(<Page />);
    const field = box();
    await user.click(field);
    await user.keyboard("abc XYZ");
    field.setSelectionRange(4, 7);
    // A drag and drop of the selection, which user-event has no form for.
    fireEvent.drop(field);
    move(field);
    expect(field.value).toBe("XYZabc ");

    await user.keyboard(UNDO);
    expect(field.value).toBe("abc XYZ");
    expect(selection(field)).toEqual([4, 7]);
    await user.keyboard(REDO);
    expect(field.value).toBe("XYZabc ");
    await user.keyboard("{End}!");
    expect(field.value).toBe("XYZabc !");
    await user.keyboard(UNDO);
    expect(field.value).toBe("XYZabc ");
    await user.keyboard(UNDO);
    expect(field.value).toBe("abc XYZ");
    await user.keyboard(UNDO);
    expect(field.value).toBe("");
  });
}

test("a drop that changes nothing, as a file's the page takes, makes no undo step", async () => {
  const user = userEvent.setup();
  render(<Page />);
  const field = box();
  await user.click(field);
  await user.keyboard("ab");
  const cancel = (event: Event) => event.preventDefault();
  field.addEventListener("drop", cancel);
  try {
    // A drag and drop of the selection, which user-event has no form for.
    fireEvent.drop(field);
  } finally {
    field.removeEventListener("drop", cancel);
  }
  act(() => screen.getByRole("button", { name: "Elsewhere" }).focus());
  act(() => field.focus());
  await user.keyboard("cd");
  expect(field.value).toBe("abcd");

  await user.keyboard(UNDO);
  expect(field.value).toBe("ab");
  await user.keyboard(UNDO);
  expect(field.value).toBe("");
});
