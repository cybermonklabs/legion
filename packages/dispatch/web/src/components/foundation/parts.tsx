/**
 * What the four library variants of the foundation measurement share (`foundation.ts`):
 * the layer their popups stand on, the minimal looks drawn from today's
 * classes, the trigger of a display menu, the hold a filter panel keeps on a list opened from
 * it, the card menu's keys, and the key a single pick gives its empty value. Only the variant
 * modules import it, so a build of today's components holds none of it.
 */
import { type KeyboardEvent, type ReactNode, useContext, useLayoutEffect, useState } from "react";

import { selectedCardBg, textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  card,
  focusVisibleRing,
  surfaceMutedBg,
  textMutedOnSurface,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { barButton } from "../bar-look";
import { controlPadding } from "../control-names";
import type { DisplayMenuProps } from "../DisplayMenu";
import { EnclosingPanel } from "../panel-nesting";
import type { SplitButtonItem } from "../SplitButton";

/** Above the shared panel's layer (`AnchoredPanel`, 300), as a list opened from the Inbox's
 *  Filter panel stands over that panel. */
export const POPUP_LAYER = "z-[310]";

/** A popup's frame: today's card, its border and shadow, without a layer of its own. */
export const POPUP_BOX = `rounded-lg border p-1 text-sm shadow-lg outline-none ${card} ${borderDefault}`;

/** A popup's frame on the variants' layer. */
export const POPUP_FRAME = `${POPUP_LAYER} ${POPUP_BOX}`;

/** A section's heading in a display menu, as `DisplayMenu` draws its `legend`. */
export const GROUP_LABEL = `px-2 pb-1 text-xs font-semibold tracking-wide uppercase ${textMutedOnCanvas}`;

/** A row of a menu or a list: 36 px, today's words, no outline of its own. */
export const ROW = `flex min-h-9 w-full cursor-default items-center gap-2 rounded px-2 text-left text-sm outline-none select-none ${textSecondaryOnCanvas}`;

/** A choice that is taken, as `DisplayMenu` draws it. */
export const CHOSEN = `font-semibold ${selectedCardBg} ${textSecondaryOnSurface}`;

/** The row each library marks as the one the keys are on: Radix's and Base UI's
 *  `data-highlighted`, React Aria's `data-focused`, cmdk's `data-selected`, Mantine's
 *  `data-hovered` and `data-combobox-selected`. */
export const ACTIVE = {
  baseUi: "data-[highlighted]:bg-surface-muted",
  cmdk: "data-[selected=true]:bg-surface-muted",
  mantine: "data-[hovered]:bg-surface-muted data-[combobox-selected]:bg-surface-muted",
  radix: "data-[highlighted]:bg-surface-muted",
  reactAria: "data-[focused]:bg-surface-muted",
} as const;

/** A list's search box. */
export const SEARCH = `mb-1 h-9 w-full rounded border px-2 text-sm outline-none focus-visible:ring-2 ${focusVisibleRing} ${borderDefault}`;

/** What a list says when nothing is left to show. */
export const EMPTY = `px-2 py-2 text-sm ${textMutedOnSurface}`;

/** A row's muted detail, such as a count. */
export const DETAIL = `ml-auto text-xs ${textMutedOnSurface}`;

/** A tooltip's box. */
export const TIP = `${POPUP_LAYER} max-w-xs rounded border px-2 py-1 text-xs shadow ${card} ${borderDefault}`;

/** A filter picker's trigger, as `MultiSelect` draws its own: a bordered button on the muted
 *  surface. */
export const PICKER_TRIGGER = `rounded-lg border text-sm font-semibold whitespace-nowrap outline-none focus-visible:ring-2 ${focusVisibleRing} ${controlPadding.comfortable} ${borderDefault} ${surfaceMutedBg} ${textSecondaryOnCanvas}`;

/** The frame a modal dialog stands in, as today's dialogs place theirs: near the top, centred. */
export const DIALOG_FRAME =
  "pointer-events-none fixed inset-0 z-40 flex items-start justify-center p-4 pt-20";

/** A box that is ticked while its row's value is picked: the multi-select's mark. */
export function Tick({ ticked }: { ticked: boolean }): ReactNode {
  return (
    <span
      aria-hidden="true"
      className={`inline-flex size-4 shrink-0 items-center justify-center rounded border text-xs ${borderDefault}`}
    >
      {ticked ? "✓" : null}
    </span>
  );
}

/** A display menu's trigger as `DisplayMenu` draws it through `PanelTrigger`: in the control
 *  bar's look, its glyph alone where the bar gives one (its label then its name), in the host's
 *  class, or in the trigger's own bordered look. */
export function displayTrigger({
  appearance,
  label,
  size = "comfortable",
  trigger,
  triggerClassName,
}: DisplayMenuProps): { className: string; face: ReactNode; name: string | undefined } {
  const look = appearance?.kind === "bar" ? appearance.look : undefined;
  const icon = look?.icon;
  const className =
    look !== undefined
      ? barButton(size, "quiet", icon !== undefined)
      : appearance?.kind === "class"
        ? appearance.className
        : (triggerClassName ??
          `rounded-lg border text-sm font-semibold whitespace-nowrap ${controlPadding[size]} ${borderDefault} ${surfaceMutedBg} ${textSecondaryOnCanvas}`);
  return { className, face: icon ?? trigger ?? label, name: icon === undefined ? undefined : label };
}

/**
 * The ref of a variant's popup that the shared panel it was opened from holds as part of itself
 * while the popup stands (`EnclosingPanel`), as that panel holds today's `MultiSelect` list: a
 * press in a list a filter panel's picker opened is then no press outside that panel, which
 * would close it. The ref takes the element, and a layout effect hands it to the hold.
 */
export function useHeldInPanel(): (node: HTMLElement | null) => void {
  const hold = useContext(EnclosingPanel);
  const [node, setNode] = useState<HTMLElement | null>(null);
  useLayoutEffect(() => {
    if (node === null || hold === null) return;
    return hold(node);
  }, [hold, node]);
  return setNode;
}

/** The card menu's own keys in its open menu, as `SplitButton` runs them: each item's key runs
 *  it, before the library's typeahead hears the letter. Read in the capture phase. */
export function itemKeys(
  groups: readonly (readonly SplitButtonItem[])[],
  run: (item: SplitButtonItem) => void
): (event: KeyboardEvent<HTMLElement>) => void {
  return (event) => {
    if (event.metaKey || event.ctrlKey || event.altKey) return;
    const item = groups.flat().find((one) => one.hotkey === event.key);
    if (item === undefined) return;
    event.preventDefault();
    event.stopPropagation();
    run(item);
  };
}

/** The key a single pick gives the value "" (the priority's Unset), which Radix's select and
 *  React Aria's keys do not take. */
const EMPTY_VALUE_KEY = "__unset__";

export function valueKey(value: string): string {
  return value === "" ? EMPTY_VALUE_KEY : value;
}

export function keyValue(key: string): string {
  return key === EMPTY_VALUE_KEY ? "" : key;
}
