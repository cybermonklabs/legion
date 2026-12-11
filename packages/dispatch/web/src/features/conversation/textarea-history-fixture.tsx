// biome-ignore lint/style/noRestrictedImports: an input method's composition and the browser's own edits have no user-event form, so these fixtures dispatch the events the browser sends for them.
import { fireEvent, screen } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import { type ReactNode, type RefObject, useCallback, useRef, useState } from "react";

import { appendToDraft } from "../artifacts/ArtifactUpload";
import { appendUploadText, markHostEdit } from "./textarea-edit";
import { resetTextareaHistory, useTextareaHistory } from "./textarea-history";
import { textareaListKey } from "./textarea-list-tab";

// The boxes `textarea-history.test.tsx` draws a box's undo history in, and the browser's own
// events its rows send where user-event has no form for them.

/** A file's reference, as an upload adds it to a draft. */
export const REFERENCE = "[log.txt](dispatch://CORE-1/artifact/log-txt@v1)";

/** Another file's reference. */
export const SECOND = "[trace.txt](dispatch://CORE-1/artifact/trace-txt@v1)";

/** A box as a host draws one: its text is the host's, which the box's change writes, rewritten
 *  as the host takes it (`normalize`) where the host rewrites it, and the list keys' edits
 *  (`textareaListKey`) where the host makes them (`listKeys`), as `MentionField` does. */
function Box({
  draft,
  field,
  label,
  listKeys = false,
  normalize,
  onText,
  text,
}: {
  draft?: string;
  field?: RefObject<HTMLTextAreaElement | null>;
  label: string;
  listKeys?: boolean;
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
      onKeyDown={listKeys ? (event) => textareaListKey(event, event.currentTarget) : undefined}
      ref={ref}
      value={text}
    />
  );
}

/** One box, with what its page does around it: a file's reference that lands (`Attach`, as an
 *  upload's settle adds it), two that land before the page draws either (`Attach two`), a send
 *  that empties the draft, and a control elsewhere. */
export function Page({ initial = "" }: { initial?: string }): ReactNode {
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
export function SharedDraft(): ReactNode {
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

/** One box, or two boxes of one shared draft, whose host replaces the whole draft with an empty
 *  one (`Clear`), as unchecking Other empties an ask's answer: the host says so to the box's
 *  history (`resetTextareaHistory`). `Clear and close` also takes the card's box away with the
 *  write, and `Land` adds a file's reference noted as an edit of the margin's own. */
export function ClearedDraft({ shared }: { shared: boolean }): ReactNode {
  const [text, setText] = useState("");
  const [cardShown, setCardShown] = useState(true);
  const card = useRef<HTMLTextAreaElement | null>(null);
  const margin = useRef<HTMLTextAreaElement | null>(null);
  const draft = shared ? "answer:ask-1" : undefined;
  const clear = () => {
    resetTextareaHistory(card.current, "");
    setText("");
  };
  return (
    <>
      {cardShown ? (
        <Box draft={draft} field={card} label="Card" onText={setText} text={text} />
      ) : null}
      {shared ? (
        <Box draft={draft} field={margin} label="Margin" onText={setText} text={text} />
      ) : null}
      <button onClick={clear} type="button">
        Clear
      </button>
      <button
        onClick={() => {
          clear();
          setCardShown(false);
        }}
        type="button"
      >
        Clear and close
      </button>
      <button
        onClick={() => {
          markHostEdit(margin.current, (current) => appendToDraft(current, REFERENCE));
          setText((current) => appendToDraft(current, REFERENCE));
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
export function OneLine({ normalize }: { normalize: (text: string) => string }): ReactNode {
  const [text, setText] = useState("");
  return <Box label="Title" normalize={normalize} onText={setText} text={text} />;
}

/** A comment's box, whose host makes the list keys' edits (`textareaListKey`). */
export function ListDraft({ initial }: { initial: string }): ReactNode {
  const [text, setText] = useState(initial);
  return <Box label="Draft" listKeys onText={setText} text={text} />;
}

export function box(name = "Draft"): HTMLTextAreaElement {
  return screen.getByRole<HTMLTextAreaElement>("textbox", { name });
}

export function selection(field: HTMLTextAreaElement): [number, number] {
  return [field.selectionStart, field.selectionEnd];
}

/** `field`'s selection and the end it moves from. */
export function directedSelection(field: HTMLTextAreaElement): [number, number, string] {
  return [field.selectionStart, field.selectionEnd, field.selectionDirection];
}

/** `field`'s selection, and whether it moves from its start, as a backward selection does. */
export function selectionBackward(field: HTMLTextAreaElement): [number, number, boolean] {
  return [field.selectionStart, field.selectionEnd, field.selectionDirection === "backward"];
}

/** One input of an input method's composition: it writes `text` over its word, which starts at
 *  `from` and runs to the end of the box. */
export function compose(field: HTMLTextAreaElement, from: number, text: string): void {
  const composing = { data: text, inputType: "insertCompositionText", isComposing: true };
  fireEvent(
    field,
    new InputEvent("beforeinput", { bubbles: true, cancelable: true, ...composing })
  );
  // An input method's composition input, which user-event has no form for.
  fireEvent.input(field, { target: { value: field.value.slice(0, from) + text }, ...composing });
}

/** The `beforeinput` the browser sends before an edit of `inputType` of its own. */
export function announce(field: HTMLTextAreaElement, inputType: string): void {
  fireEvent(field, new InputEvent("beforeinput", { bubbles: true, cancelable: true, inputType }));
}

/** Writes `text` into `field` as an edit of the browser's own writes it, past React's record of
 *  the value, and selects `[start, end)` after it, with no event. */
export function browserWrite(
  field: HTMLTextAreaElement,
  text: string,
  start: number,
  end = start
): void {
  Object.getOwnPropertyDescriptor(Object.getPrototypeOf(field), "value")?.set?.call(field, text);
  field.setSelectionRange(start, end);
}

/** The `input` the browser sends once it has made an edit of `inputType` of its own. */
export function report(field: HTMLTextAreaElement, inputType: string): void {
  fireEvent(field, new InputEvent("input", { bubbles: true, inputType }));
}

/** The browser's `insertText` command, which happy-dom lacks: it edits the box that holds the
 *  focus, writes past React's record of the value so the host hears it, and puts the caret after
 *  the text it wrote before it fires `input`, as the browser does. */
function insertText(_command: string, _ui: boolean, text = ""): boolean {
  const field = document.activeElement;
  if (!(field instanceof HTMLTextAreaElement)) return false;
  const { selectionEnd, selectionStart, value } = field;
  const caret = selectionStart + text.length;
  browserWrite(field, value.slice(0, selectionStart) + text + value.slice(selectionEnd), caret);
  report(field, "insertText");
  return true;
}

/** Runs `row` with the page given the browser's `insertText` command (`insertText`), so that an
 *  edit of the app's own is a native edit, as in a browser. */
export async function withInsertText(row: () => Promise<void>): Promise<void> {
  Object.defineProperty(document, "execCommand", { configurable: true, value: insertText });
  try {
    await row();
  } finally {
    Reflect.deleteProperty(document, "execCommand");
  }
}

/** Types `keys` with the given queueing delay: each key `pressedAgo` names was pressed that many
 *  milliseconds before the pinned clock's handling time. Its keydown stamp is set on the
 *  document before the box's own listeners hear it. */
export async function typeLate(
  user: UserEvent,
  keys: string,
  pressedAgo: Readonly<Record<string, number>>
): Promise<void> {
  const stamp = (event: KeyboardEvent) => {
    const ago = pressedAgo[event.key];
    if (ago !== undefined) {
      Object.defineProperty(event, "timeStamp", {
        value: Date.now() - performance.timeOrigin - ago,
      });
    }
  };
  document.addEventListener("keydown", stamp, true);
  try {
    await user.keyboard(keys);
  } finally {
    document.removeEventListener("keydown", stamp, true);
  }
}

/** Text moved inside a box from the end of `abc XYZ` to its start, in each order of events an
 *  engine can make it in: the deletion first, the insertion first, or both changes before either
 *  `input`. */
export const MOVES: [string, (field: HTMLTextAreaElement) => void][] = [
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
