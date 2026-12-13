import { afterEach, beforeEach, expect, setSystemTime, test } from "bun:test";
// biome-ignore lint/style/noRestrictedImports: an input method's composition, a drag and drop, a focus with no blur before it, a page reinsert's blur and refocus, and the browser's own Undo, Redo and edits have no user-event form, so those rows dispatch the events the browser sends for them.
import { act, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { writeTriggerPick } from "../agent-view/ReferenceTriggers";
import { appendToDraft, HOST_WRITES_ATTRIBUTE, replaceInTextarea } from "./textarea-edit";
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
  selection,
  typeLate,
  withInsertText,
} from "./textarea-history-fixture";

// happy-dom has no `execCommand`, so every undo here is written back through the host's own write,
// as in a browser that makes no native edit.

const START = Math.ceil(performance.timeOrigin) + 1000;

/** user-event and the browser events made by these rows share the pinned clock. A delayed-key
 *  row can then set its key's earlier stamp without changing when its input is handled. */
function stampOnClock(event: Event): void {
  Object.defineProperty(event, "timeStamp", {
    configurable: true,
    value: Date.now() - performance.timeOrigin,
  });
}

// Pin both the epoch clock and event timestamps: a row's move of the clock is a typed pause,
// not a difference in how long the test runner took to process two events.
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

/** Types `ab`, then presses `key` and holds it down, as pressed right after `b`, while 600 ms
 *  after `b` an input method writes `か`, as a word the reader picks with the pointer: an input
 *  of no key. The key goes up once the word is in.
 *  Answers what one Ctrl+Z then leaves. */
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

// A page busy after a key handles the keys typed meanwhile late: each input is timed when its key
// went down, by its `keydown`'s `timeStamp`, not when the page handled it.
test("keys typed close together are one typed run, though a busy page handles them late", async () => {
  const user = userEvent.setup();
  render(<Page />);
  await user.click(box());
  await user.keyboard("abc");
  // The page is busy for 800 ms after `c` and handles `d` and `e` then, though they went down
  // 100 and 220 ms after `c`.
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
  // The page is busy before `c` until 800 ms after `b` and handles `c` and `d` then, together,
  // though `c` went down 100 ms after `b` and `d` 600 ms after `c`.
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
    // user-event sends shortcut keys but has no macOS native editing commands.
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

// A key that makes no input times no input that comes after it: the word is a step of its own,
// 600 ms after `b`, though the key went down right after `b`.
test("a lone modifier held down does not time an input of no key", async () => {
  expect(await undoWordOfNoKey("Shift")).toBe("ab");
});

test("a key the host cancels does not time an input of no key", async () => {
  const cancel = (event: KeyboardEvent) => {
    if (event.key === "Enter") event.preventDefault();
  };
  // The host's own key handler, as a picker's that takes Enter.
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

// An open picker takes its arrow keys and prevents their default, so the caret stays where it was.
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

// A commit that moves the box's node blurs it in Chromium, and React focuses it again before the
// commit ends: the reader's focus never left the box.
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

// A commit that re-inserts the box can focus it again with no blur before it: the reader's focus
// never left the box.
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

// The box's blur and its focus back name no other element, and the box holds the focus again
// before its task ends: only the other control's own focus shows that the focus left the box.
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

// The host writes the reference, as a box in a row's document editor takes it, so the step's undo
// puts back the selection the box held at that write: here one a script set, with no key or press
// the box hears, as the page's own code sets a caret.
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
  // Selected from its end back to its start, as Shift+Home or a leftward drag selects it.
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

  // The word selected forward, deleted and given back, then selected again from its end.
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

  // The typed run is one step: the arrow keys end it and make none.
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

// A write of the whole draft that leaves its text as it was is still a write of the whole draft:
// unchecking Other on an answer the reader emptied with Ctrl+Z leaves nothing to redo.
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

// WebKit sends its own Undo to the box of its last native edit, which can be the other box of a
// shared draft than the one the reader is in. The write-back is a native edit, which edits the
// box that holds the focus and moves the focus to the box it is given, so this row gives the page
// the browser's `insertText` command, which happy-dom lacks.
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

// A script's selection fires no event the box hears, so only the edit's own helper can read the
// selection the edit finds. The row gives the page the browser's `insertText` command.
test("a programmatic edit after a script moved the selection takes back to the selection it found", async () => {
  await withInsertText(async () => {
    const user = userEvent.setup();
    render(<Page />);
    const field = box();
    await user.click(field);
    await user.keyboard("hello world");
    // A script selects "world" from its end; then the app writes at the start of the box.
    field.setSelectionRange(6, 11, "backward");
    expect(replaceInTextarea(field, 0, 0, "> ")).toBe("made");
    expect(field.value).toBe("> hello world");

    await user.keyboard(UNDO);
    expect(field.value).toBe("hello world");
    expect(directedSelection(field)).toEqual([6, 11, "backward"]);
  });
});

// The list key carries the reader's selection through its edit, where the browser leaves the
// caret after the text the edit wrote, at the end of the box: the carried selection keeps the
// direction the key found, and the step ends at it. Its undo gives back the selection the key
// found and its redo the carried one, each in that direction. The row gives the page the browser's
// `insertText` command.
for (const direction of ["forward", "none", "backward"] as const) {
  test(`a list Tab over a ${direction} selection undoes to that selection and redoes to the one it carried, ${direction}`, async () => {
    await withInsertText(async () => {
      const user = userEvent.setup();
      render(<ListDraft initial={"- one\n- two"} />);
      const field = box();
      await user.click(field);
      // "two" selected, in the reader's direction.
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

// A box inside a row's document editor takes its host's write for the edits it makes itself, but
// a list key's edit stays the browser's own there: without it the key goes on to the browser's
// Tab and the focus leaves the box. The row gives the page the browser's `insertText` command.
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

// assistant-ui writes a live composer's pick by its own write of the composer's text, which
// leaves the caret at the end of the box; the pick's native edit leaves it there too, though text
// follows the pick, and the step's redo puts it back there. The row gives the page the browser's
// `insertText` command.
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
  // The caret stands at the start, and text from elsewhere on the page is dropped at the end: the
  // browser moves the selection to the drop point after the `drop`, before it inserts the text.
  field.setSelectionRange(0, 0);
  fireEvent.drop(field);
  field.setSelectionRange(4, 4);
  announce(field, "insertFromDrop");
  browserWrite(field, "abcd XY", 5, 7);
  report(field, "insertFromDrop");
  // The selection settles after the input, with no event the box hears.
  field.setSelectionRange(7, 7);
  expect(field.value).toBe("abcd XY");

  await user.keyboard(UNDO);
  expect(field.value).toBe("abcd");
  expect(selection(field)).toEqual([0, 0]);
  // Redo puts back the selection the drop settled at.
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
  // Text from elsewhere on the page is dropped at the end of the box, which takes the focus the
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
    // What is typed next is a step of its own, and no half of the move is a step.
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
  // A change of focus after it still ends the typed run.
  act(() => screen.getByRole("button", { name: "Elsewhere" }).focus());
  act(() => field.focus());
  await user.keyboard("cd");
  expect(field.value).toBe("abcd");

  await user.keyboard(UNDO);
  expect(field.value).toBe("ab");
  await user.keyboard(UNDO);
  expect(field.value).toBe("");
});
