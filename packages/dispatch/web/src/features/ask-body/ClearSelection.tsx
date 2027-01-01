import { Button, PaletteScope } from "@legion/design/ui";
import { type MouseEvent, type ReactNode, useState } from "react";

import { ASK_FORM_WORDS } from "./ask-body-words";
import type { AskPalette, TextMarks } from "./ask-text";

export function focusFirstOption(scope: ParentNode | null): boolean {
  const first = scope?.querySelector<HTMLInputElement>("fieldset input:not([disabled])") ?? null;
  if (first === null) return false;
  first.focus({ preventScroll: true });
  return true;
}

export function ClearSelection({
  beside = false,
  held,
  marks,
  onClear,
  palette,
  picked,
  replied,
}: {
  readonly beside?: boolean;
  readonly held: boolean;
  readonly marks: TextMarks | undefined;
  readonly onClear: () => void;
  readonly palette: AskPalette;
  readonly picked: boolean;
  readonly replied: number;
}): ReactNode {
  const [cleared, setCleared] = useState(false);
  const [repliedSeen, setRepliedSeen] = useState(replied);
  if (replied !== repliedSeen) {
    setRepliedSeen(replied);
    setCleared(false);
  }
  if (picked && cleared) setCleared(false);
  const clear = (event: MouseEvent<HTMLButtonElement>) => {
    focusFirstOption(event.currentTarget.closest("fieldset"));
    onClear();
    setCleared(true);
  };
  return (
    <>
      {picked ? (
        <div
          className={beside ? "absolute right-0 bottom-0" : undefined}
          data-ask-clear-selection=""
        >
          <PaletteScope name={palette === "page" ? "page" : null}>
            <Button onClick={clear} pending={held} variant="link" {...marks?.pageChrome}>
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
