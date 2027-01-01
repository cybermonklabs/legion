import { InlineTextarea } from "@legion/design/ui";
import { type ReactNode, useContext, useLayoutEffect, useRef, useSyncExternalStore } from "react";

import { type OptionEdits, OptionEditsContext } from "./tree-option-context";
import type { OpenOption, OptionsShown } from "./tree-option-drafts";
import { TREE_WORDS } from "./tree-words";

const NOTHING: OptionsShown = { drafts: new Map(), open: null };

const nothing = () => NOTHING;

const heard = () => () => undefined;

export function useOptionsHeld(): {
  readonly edits: OptionEdits | null;
  readonly held: OptionsShown;
} {
  const edits = useContext(OptionEditsContext);
  const held = useSyncExternalStore(
    edits?.store.subscribe ?? heard,
    edits?.store.snapshot ?? nothing,
    edits?.store.snapshot ?? nothing
  );
  return { edits, held };
}

function OptionField({
  edits,
  list,
  open,
  words,
}: {
  readonly edits: OptionEdits;
  readonly list: string;
  readonly open: OpenOption;
  readonly words: string;
}): ReactNode {
  const box = useRef<HTMLTextAreaElement>(null);
  const { at, caret } = open;
  useLayoutEffect(() => {
    const field = box.current;
    if (field === null) return;
    field.focus({ preventScroll: true });
    field.setSelectionRange(caret, caret);
  }, [caret]);
  return (
    <span className="inline-grid min-w-[1ch] align-top" data-tree-option-field={at}>
      <InlineTextarea
        focusShownBy="container"
        label={TREE_WORDS.optionLabel(at + 1)}
        onBlur={() => edits.blur(list)}
        onChange={(event) => edits.type(list, at, event.currentTarget.value)}
        onKeyDown={(event) => edits.keyDown(list, at, event)}
        ref={box}
        rows={1}
        value={words}
      />
    </span>
  );
}

export function OptionLabel({
  children,
  edits,
  list,
  note,
  open,
  words,
  at,
  writes,
}: {
  readonly children: ReactNode;
  readonly edits: OptionEdits;
  readonly list: string;
  readonly note: string | undefined;
  readonly open: OpenOption | null;
  readonly words: string;
  readonly at: number;
  readonly writes: boolean;
}): ReactNode {
  return (
    <>
      {open?.at === at && writes ? (
        <OptionField edits={edits} list={list} open={open} words={words} />
      ) : writes ? (
        // biome-ignore lint/a11y/noStaticElementInteractions: the keyboard reaches the options by Down from the question's open words; a press here is the pointer's way in
        // biome-ignore lint/a11y/useKeyWithClickEvents: as above
        <span data-tree-option={at} onClick={() => edits.press(list, at)}>
          {children}
        </span>
      ) : (
        children
      )}
      {note === undefined ? null : (
        <span
          className="block pt-1 text-xs text-page-failed"
          data-tree-option-note=""
          role="status"
        >
          {note}
        </span>
      )}
    </>
  );
}
