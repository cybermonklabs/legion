import { Button, GrowingTextarea } from "@legion/design/ui";
// biome-ignore lint/style/noRestrictedImports: an input method's composition and the browser's own edits have no user-event form, so these fixtures dispatch the events the browser sends for them.
import { fireEvent, screen } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import { type ReactNode, type RefObject, useRef, useState } from "react";
import { resetTextareaHistory, useTextareaHistory } from "../../hooks/textarea-history";
import { appendToDraft, appendUploadText, markHostEdit } from "../../lib/textarea-edit";
import { textareaListNewline } from "./textarea-list-keys";
import { textareaListKey } from "./textarea-list-tab";

export const REFERENCE = "[log.txt](dispatch://CORE-1/artifact/log-txt@v1)";

export const SECOND = "[trace.txt](dispatch://CORE-1/artifact/trace-txt@v1)";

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
  const ref = useTextareaHistory({
    draft,
    hostRef: field,
    normalize,
    value: text,
    write: onText,
  });
  return (
    <GrowingTextarea
      label={label}
      onChange={(event) =>
        onText(normalize === undefined ? event.target.value : normalize(event.target.value))
      }
      onKeyDown={
        listKeys
          ? (event) =>
              textareaListKey(event, event.currentTarget) ||
              textareaListNewline(event, event.currentTarget, "Enter")
          : undefined
      }
      ref={ref}
      value={text}
    />
  );
}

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
      <Button onClick={() => attach(REFERENCE)}>Attach</Button>
      <Button
        onClick={() => {
          attach(REFERENCE);
          attach(SECOND);
        }}
      >
        Attach two
      </Button>
      <Button onClick={() => setText("")}>Send</Button>
      <Button>Elsewhere</Button>
    </>
  );
}

export function SharedDraft(): ReactNode {
  const [text, setText] = useState("");
  const card = useRef<HTMLTextAreaElement | null>(null);
  const margin = useRef<HTMLTextAreaElement | null>(null);
  return (
    <>
      <Box draft="answer:ask-1" field={card} label="Card" onText={setText} text={text} />
      <Box draft="answer:ask-1" field={margin} label="Margin" onText={setText} text={text} />
      <Button
        onClick={() => {
          markHostEdit(margin.current, (current) => appendToDraft(current, REFERENCE));
          markHostEdit(card.current, (current) => appendToDraft(current, SECOND));
          setText((current) => appendToDraft(appendToDraft(current, REFERENCE), SECOND));
        }}
      >
        Land
      </Button>
    </>
  );
}

export function SplitDraft(): ReactNode {
  const [card, setCard] = useState("");
  const [margin, setMargin] = useState("");
  const [, setDraws] = useState(0);
  return (
    <>
      <Box draft="answer:ask-1" label="Card" onText={setCard} text={card} />
      <Box draft="answer:ask-1" label="Margin" onText={setMargin} text={margin} />
      <Button onClick={() => setDraws((draws) => draws + 1)}>Draw again</Button>
      <Button onClick={() => setMargin("written")}>Write margin</Button>
    </>
  );
}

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
      <Button onClick={clear}>Clear</Button>
      <Button
        onClick={() => {
          clear();
          setCardShown(false);
        }}
      >
        Clear and close
      </Button>
      <Button
        onClick={() => {
          markHostEdit(margin.current, (current) => appendToDraft(current, REFERENCE));
          setText((current) => appendToDraft(current, REFERENCE));
        }}
      >
        Land
      </Button>
    </>
  );
}

export function OneLine({ normalize }: { normalize: (text: string) => string }): ReactNode {
  const [text, setText] = useState("");
  return <Box label="Title" normalize={normalize} onText={setText} text={text} />;
}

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

export function directedSelection(field: HTMLTextAreaElement): [number, number, string] {
  return [field.selectionStart, field.selectionEnd, field.selectionDirection];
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

function insertText(_command: string, _ui: boolean, text = ""): boolean {
  const field = document.activeElement;
  if (!(field instanceof HTMLTextAreaElement)) return false;
  const { selectionEnd, selectionStart, value } = field;
  const caret = selectionStart + text.length;
  browserWrite(field, value.slice(0, selectionStart) + text + value.slice(selectionEnd), caret);
  report(field, "insertText");
  return true;
}

export async function withInsertText(row: () => Promise<void>): Promise<void> {
  Object.defineProperty(document, "execCommand", { configurable: true, value: insertText });
  try {
    await row();
  } finally {
    Reflect.deleteProperty(document, "execCommand");
  }
}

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
