import { Button, PaletteScope } from "@legion/design/ui";
import { type MouseEvent, type ReactNode, useState } from "react";

import { ASK_FORM_WORDS } from "./ask-body-words";
import type { AskPalette, TextMarks } from "./ask-text";

function focusFirstOption(button: HTMLElement): void {
  button
    .closest("fieldset")
    ?.querySelector<HTMLInputElement>("input:not([disabled])")
    ?.focus({ preventScroll: true });
}

export function ClearSelection({
  held,
  marks,
  onClear,
  palette,
  picked,
}: {
  readonly held: boolean;
  readonly marks: TextMarks | undefined;
  readonly onClear: () => void;
  readonly palette: AskPalette;
  readonly picked: boolean;
}): ReactNode {
  const [cleared, setCleared] = useState(false);
  const clear = (event: MouseEvent<HTMLButtonElement>) => {
    if (held) return;
    focusFirstOption(event.currentTarget);
    onClear();
    setCleared(true);
  };
  return (
    <>
      {picked ? (
        <div data-ask-clear-selection="">
          <PaletteScope name={palette === "page" ? "page" : null}>
            <Button
              aria-disabled={held || undefined}
              onClick={clear}
              variant="link"
              {...marks?.pageChrome}
            >
              {ASK_FORM_WORDS.clear_selection}
            </Button>
          </PaletteScope>
        </div>
      ) : null}
      <p aria-live="polite" className="sr-only" {...marks?.pageChrome}>
        {cleared && !picked ? ASK_FORM_WORDS.selection_cleared : ""}
      </p>
    </>
  );
}
