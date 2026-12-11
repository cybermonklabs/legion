import { afterEach, beforeEach, expect, setSystemTime, test } from "bun:test";
// biome-ignore lint/style/noRestrictedImports: an input method's composition, a drag and drop, a focus with no blur before it, and the browser's own Undo, Redo and edits have no user-event form, so those rows dispatch the events the browser sends for them.
import { act, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, type RefObject, useCallback, useRef, useState } from "react";

import { appendToDraft } from "../artifacts/ArtifactUpload";
import { appendUploadText, markHostEdit, replaceInTextarea } from "./textarea-edit";
import { useTextareaHistory } from "./textarea-history";

// happy-dom has no `execCommand`, so every undo here is written back through the host's own write,
// as in a browser that makes no native edit.

const START = Date.parse("2026-12-10T12:00:00Z");

// Each row pins the clock, so the keys of a typed run come inside the history's 500 ms however
// loaded the run is, and a pause is the row's own move of the clock.
beforeEach(() => {
  setSystemTime(START);
});

afterEach(() => {
  setSystemTime();
});

const UNDO = "{Control>}z{/Control}";
const REDO = "{Control>}{Shift>}z{/Shift}{/Control}";
const REDO_BY_Y = "{Control>}y{/Control}";

/** A file's reference, as an upload adds it to a draft. */
const REFERENCE = "[log.txt](dispatch://CORE-1/artifact/log-txt@v1)";

/** Another file's reference. */
const SECOND = "[trace.txt](dispatch://CORE-1/artifact/trace-txt@v1)";

/** A box as a host draws one: its text is the host's, which the box's change writes, rewritten
 *  as the host takes it (`normalize`) where the host rewrites it. */
function Box({
  draft,
  field,
  label,
  normalize,
  onText,
  text,
}: {
  draft?: string;
  field?: RefObject<HTMLTextAreaElement | null>;
  label: string;
  normalize?: (text: string) => string;
  onText: (text: string) => void;
  text: string;
}): ReactNode {
  const attachHistory = useTextareaHistory({ draft, normalize, value: text, write: onText });
  const ref = useCallback(
    (node: HTMLTextAreaElement | null) => {
      if (field !== undefined) field.current = node;
      attachHistory(node);
    },
    [attachHistory, field]
  );
  return (
    <textarea
      aria-label={label}
      onChange={(event) =>
        onText(normalize === undefined ? event.target.value : normalize(event.target.value))
      }
      ref={ref}
      value={text}
    />
  );
}

/** One box, with what its page does around it: a file's reference that lands (`Attach`, as an
 *  upload's settle adds it), two that land before the page draws either (`Attach two`), a send
 *  that empties the draft, and a control elsewhere. */
function Page({ initial = "" }: { initial?: string }): ReactNode {
  const [text, setText] = useState(initial);
  const field = useRef<HTMLTextAreaElement | null>(null);
  const attach = (reference: string) =>
    appendUploadText(field.current, text, reference, () =>
      setText((current) => appendToDraft(current, reference))
    );
  return (
    <>
      <Box field={field} label="Draft" onText={setText} text={text} />
      <button onClick={() => attach(REFERENCE)} type="button">
        Attach
      </button>
      <button
        onClick={() => {
          attach(REFERENCE);
          attach(SECOND);
        }}
        type="button"
      >
        Attach two
      </button>
      <button onClick={() => setText("")} type="button">
        Send
      </button>
      <button type="button">Elsewhere</button>
    </>
  );
}

/** Two boxes of one shared draft, as an ask's answer stands in its card and in the margin, and a
 *  file's reference that each box's host adds while the reader is elsewhere, the margin's noted
 *  first, which the page draws in one commit (`Land`). */
function SharedDraft(): ReactNode {
  const [text, setText] = useState("");
  const card = useRef<HTMLTextAreaElement | null>(null);
  const margin = useRef<HTMLTextAreaElement | null>(null);
  return (
    <>
      <Box draft="answer:ask-1" field={card} label="Card" onText={setText} text={text} />
      <Box draft="answer:ask-1" field={margin} label="Margin" onText={setText} text={text} />
      <button
        onClick={() => {
          markHostEdit(margin.current, (current) => appendToDraft(current, REFERENCE));
          markHostEdit(card.current, (current) => appendToDraft(current, SECOND));
          setText((current) => appendToDraft(appendToDraft(current, REFERENCE), SECOND));
        }}
        type="button"
      >
        Land
      </button>
    </>
  );
}

/** A title's box, whose host takes what it holds as one line by `normalize`, as the issue's title
 *  (`IssueTitleRow`) and a priority's (`InPlaceField`) take theirs. */
function OneLine({ normalize }: { normalize: (text: string) => string }): ReactNode {
  const [text, setText] = useState("");
  return <Box label="Title" normalize={normalize} onText={setText} text={text} />;
}

function box(name = "Draft"): HTMLTextAreaElement {
  return screen.getByRole<HTMLTextAreaElement>("textbox", { name });
}

function selection(field: HTMLTextAreaElement): [number, number] {
  return [field.selectionStart, field.selectionEnd];
}

/** `field`'s selection and the end it moves from. */
function directedSelection(field: HTMLTextAreaElement): [number, number, string] {
  return [field.selectionStart, field.selectionEnd, field.selectionDirection];
}

/** One input of an input method's composition: it writes `text` over its word, which starts at
 *  `from` and runs to the end of the box. */
function compose(field: HTMLTextAreaElement, from: number, text: string): void {
  const composing = { data: text, inputType: "insertCompositionText", isComposing: true };
  fireEvent(
    field,
    new InputEvent("beforeinput", { bubbles: true, cancelable: true, ...composing })
  );
  // An input method's composition input, which user-event has no form for.
  fireEvent.input(field, { target: { value: field.value.slice(0, from) + text }, ...composing });
}

/** The `beforeinput` the browser sends before an edit of `inputType` of its own. */
function announce(field: HTMLTextAreaElement, inputType: string): void {
  fireEvent(field, new InputEvent("beforeinput", { bubbles: true, cancelable: true, inputType }));
}

/** Writes `text` into `field` as an edit of the browser's own writes it, past React's record of
 *  the value, and selects `[start, end)` after it, with no event. */
function browserWrite(field: HTMLTextAreaElement, text: string, start: number, end = start): void {
  Object.getOwnPropertyDescriptor(Object.getPrototypeOf(field), "value")?.set?.call(field, text);
  field.setSelectionRange(start, end);
}

/** The `input` the browser sends once it has made an edit of `inputType` of its own. */
function report(field: HTMLTextAreaElement, inputType: string): void {
  fireEvent(field, new InputEvent("input", { bubbles: true, inputType }));
}

/** The browser's `insertText` command, which happy-dom lacks: it edits the box that holds the
 *  focus, writes past React's record of the value so the host hears it, fires `input` and puts
 *  the caret after the text it wrote. */
function insertText(_command: string, _ui: boolean, text?: string): boolean {
  const field = document.activeElement;
  if (!(field instanceof HTMLTextAreaElement)) return false;
  const { selectionEnd, selectionStart, value } = field;
  const next = value.slice(0, selectionStart) + (text ?? "") + value.slice(selectionEnd);
  // The browser's insertText command, which happy-dom lacks and user-event has no form for.
  fireEvent.input(field, { inputType: "insertText", target: { value: next } });
  const caret = selectionStart + (text ?? "").length;
  field.setSelectionRange(caret, caret);
  return true;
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

// WebKit sends its own Undo to the box of its last native edit, which can be the other box of a
// shared draft than the one the reader is in. The write-back is a native edit, which edits the
// box that holds the focus and moves the focus to the box it is given, so this row gives the page
// the browser's `insertText` command, which happy-dom lacks.
test("the browser's Undo sent to the other box of a shared draft writes into the box the reader is in", async () => {
  Object.defineProperty(document, "execCommand", { configurable: true, value: insertText });
  try {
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
  } finally {
    Reflect.deleteProperty(document, "execCommand");
  }
});

// A script's selection fires no event the box hears, so only the edit's own helper can read the
// selection the edit finds. The row gives the page the browser's `insertText` command.
test("a programmatic edit after a script moved the selection takes back to the selection it found", async () => {
  Object.defineProperty(document, "execCommand", { configurable: true, value: insertText });
  try {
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
  } finally {
    Reflect.deleteProperty(document, "execCommand");
  }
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

/** Text moved inside a box from the end of `abc XYZ` to its start, in each order of events an
 *  engine can make it in: the deletion first, the insertion first, or both changes before either
 *  `input`. */
const MOVES: [string, (field: HTMLTextAreaElement) => void][] = [
  [
    "its deletion first",
    (field) => {
      announce(field, "deleteByDrag");
      browserWrite(field, "abc ", 4);
      report(field, "deleteByDrag");
      field.setSelectionRange(0, 0);
      announce(field, "insertFromDrop");
      browserWrite(field, "XYZabc ", 0, 3);
      report(field, "insertFromDrop");
    },
  ],
  [
    "its insertion first",
    (field) => {
      field.setSelectionRange(0, 0);
      announce(field, "insertFromDrop");
      browserWrite(field, "XYZabc XYZ", 0, 3);
      report(field, "insertFromDrop");
      field.setSelectionRange(7, 10);
      announce(field, "deleteByDrag");
      browserWrite(field, "XYZabc ", 0, 3);
      report(field, "deleteByDrag");
    },
  ],
  [
    "both its changes before either input",
    (field) => {
      announce(field, "deleteByDrag");
      browserWrite(field, "abc ", 4);
      field.setSelectionRange(0, 0);
      announce(field, "insertFromDrop");
      browserWrite(field, "XYZabc ", 0, 3);
      report(field, "deleteByDrag");
      report(field, "insertFromDrop");
    },
  ],
];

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
