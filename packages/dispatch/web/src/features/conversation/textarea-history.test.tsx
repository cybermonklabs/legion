import { afterEach, beforeEach, expect, setSystemTime, test } from "bun:test";
// biome-ignore lint/style/noRestrictedImports: an input method's composition and the browser's own Undo and Redo commands have no user-event form, so those rows dispatch the events the browser sends for them.
import { act, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, type RefObject, useCallback, useRef, useState } from "react";

import { appendToDraft } from "../artifacts/ArtifactUpload";
import { appendUploadText } from "./textarea-edit";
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
 *  upload's settle adds it), a send that empties the draft, and a control elsewhere. */
function Page({ initial = "" }: { initial?: string }): ReactNode {
  const [text, setText] = useState(initial);
  const field = useRef<HTMLTextAreaElement | null>(null);
  return (
    <>
      <Box field={field} label="Draft" onText={setText} text={text} />
      <button
        onClick={() =>
          appendUploadText(field.current, text, REFERENCE, () =>
            setText((current) => appendToDraft(current, REFERENCE))
          )
        }
        type="button"
      >
        Attach
      </button>
      <button onClick={() => setText("")} type="button">
        Send
      </button>
      <button type="button">Elsewhere</button>
    </>
  );
}

/** Two boxes of one shared draft, as an ask's answer stands in its card and in the margin. */
function SharedDraft(): ReactNode {
  const [text, setText] = useState("");
  return (
    <>
      <Box draft="answer:ask-1" label="Card" onText={setText} text={text} />
      <Box draft="answer:ask-1" label="Margin" onText={setText} text={text} />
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

/** One input of an input method's composition: it writes `text` over its word, which starts at
 *  `from` and runs to the end of the box. */
function compose(field: HTMLTextAreaElement, from: number, text: string): void {
  const composing = { data: text, inputType: "insertCompositionText", isComposing: true };
  fireEvent(
    field,
    new InputEvent("beforeinput", { bubbles: true, cancelable: true, ...composing })
  );
  fireEvent.input(field, { target: { value: field.value.slice(0, from) + text }, ...composing });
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
  expect(fireEvent(box(), undo)).toBe(false);
  expect(box().value).toBe("");

  const redo = new InputEvent("beforeinput", {
    bubbles: true,
    cancelable: true,
    inputType: "historyRedo",
  });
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

test("an input method's composition is one undo step however long it pauses", async () => {
  const user = userEvent.setup();
  render(<Page />);
  const field = box();
  await user.click(field);
  await user.keyboard("a ");
  setSystemTime(START + 600);
  fireEvent.compositionStart(field);
  compose(field, 2, "k");
  setSystemTime(START + 1200);
  compose(field, 2, "か");
  setSystemTime(START + 1800);
  compose(field, 2, "かな");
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
  fireEvent.compositionStart(field);
  compose(field, 3, "に");
  setSystemTime(START + 1200);
  field.setSelectionRange(3, 4);
  const deletion = { inputType: "deleteCompositionText", isComposing: true };
  fireEvent(field, new InputEvent("beforeinput", { bubbles: true, cancelable: true, ...deletion }));
  fireEvent.input(field, { target: { value: "abc" }, ...deletion });
  setSystemTime(START + 1800);
  compose(field, 3, "日本");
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

// WebKit sends its own Undo to the box of its last native edit, which can be the other box of a
// shared draft than the one the reader is in. The write-back is a native edit, which edits the
// box that holds the focus and moves the focus to the box it is given, so this row gives the page
// the browser's `insertText` command, which happy-dom lacks.
test("the browser's Undo sent to the other box of a shared draft writes into the box the reader is in", async () => {
  const insertText = (_command: string, _ui: boolean, text?: string): boolean => {
    const field = document.activeElement;
    if (!(field instanceof HTMLTextAreaElement)) return false;
    const { selectionEnd, selectionStart, value } = field;
    const next = value.slice(0, selectionStart) + (text ?? "") + value.slice(selectionEnd);
    // Written as the browser writes it, past React's record of the value, so the host hears it.
    fireEvent.input(field, { inputType: "insertText", target: { value: next } });
    const caret = selectionStart + (text ?? "").length;
    field.setSelectionRange(caret, caret);
    return true;
  };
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
    expect(fireEvent(card, undo)).toBe(false);
    expect([card.value, margin.value]).toEqual(["", ""]);
    expect(margin).toHaveFocus();
    expect(selection(margin)).toEqual([0, 0]);
  } finally {
    Reflect.deleteProperty(document, "execCommand");
  }
});
