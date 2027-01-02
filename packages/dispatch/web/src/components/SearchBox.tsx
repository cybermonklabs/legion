import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import { SearchField } from "@legion/design/ui";
import type { ChangeEvent, KeyboardEvent, ReactNode, Ref } from "react";

import { keyText } from "../hooks/key-text";
import { ariaKeyshortcuts } from "../hooks/keymap";
import { bgTransparent, focusWithinBorder, hasFocusVisibleRing } from "../theme/classes";
import { borderTransparent, inputClasses, kbdHint } from "../theme/shell-classes";
import { CONTROL, type ControlSize, controlSidePadding } from "./control-names";
import { PagePalette, useTooltips } from "./tooltips";

export interface SearchBoxProps {
  readonly beside?: boolean;
  readonly combobox?: {
    readonly activeId?: string;
    readonly controls: string;
    readonly expanded: boolean;
  };
  readonly "data-testid"?: string;
  readonly hidden?: boolean;
  readonly hint?: string;
  readonly label: string;
  readonly maxLength?: number | null;
  readonly onBlur?: () => void;
  readonly onChange: (value: string) => void;
  readonly onKeyDown?: (event: KeyboardEvent<HTMLInputElement>) => void;
  readonly placeholder?: string;
  readonly ref?: Ref<HTMLInputElement>;
  readonly size?: ControlSize;
  readonly value: string;
}

type SearchBoxPlace =
  | { readonly className?: string; readonly inBar: true }
  | { readonly className?: never; readonly hint?: never; readonly inBar?: false };

export const SEARCH_HINT_ROOM = "pr-8";

export function SearchBox({
  beside = false,
  className,
  combobox,
  "data-testid": testId,
  hidden,
  hint,
  inBar = false,
  label,
  maxLength = SEARCH_QUERY_MAX,
  onBlur,
  onChange,
  onKeyDown,
  placeholder,
  ref,
  size = "comfortable",
  value,
}: SearchBoxProps & SearchBoxPlace): ReactNode {
  const tooltips = useTooltips();
  const drives =
    combobox === undefined
      ? {}
      : {
          "aria-activedescendant": combobox.activeId,
          "aria-controls": combobox.controls,
          "aria-expanded": combobox.expanded,
          role: "combobox" as const,
        };
  const cap = !tooltips || maxLength === null ? undefined : `At most ${maxLength} characters`;
  const field = {
    "data-control": CONTROL.searchBox,
    "data-testid": testId,
    maxLength: maxLength === null ? undefined : maxLength,
    onBlur,
    onChange: (event: ChangeEvent<HTMLInputElement>) => onChange(event.target.value),
    onKeyDown,
    placeholder,
    ref,
    title: !tooltips || value === "" ? cap : cap === undefined ? value : `${value}\n${cap}`,
    value,
    ...drives,
  };
  if (!inBar) {
    return (
      <PagePalette>
        <SearchField {...field} beside={beside} hidden={hidden} label={label} size={size} />
      </PagePalette>
    );
  }
  return (
    <span
      className={`bar-control block self-center rounded-lg border has-focus-visible:ring-2 ${focusWithinBorder} ${inputClasses(true)} ${hasFocusVisibleRing}${className === undefined ? "" : ` ${className}`}`}
      hidden={hidden}
    >
      {/* biome-ignore lint/plugin/native-control: the field of a control row takes the row's height, as the row's buttons do (.bar-control in styles.css): a frame of 28 px with a mouse and 36 px by touch, with a field of 44 px inside it to press; the shared SearchField draws its own frame */}
      <input
        {...field}
        aria-keyshortcuts={
          hint === undefined || /^[a-z0-9]$/.test(hint) ? hint : ariaKeyshortcuts([hint])
        }
        aria-label={label}
        className={`bar-search-input block border ${borderTransparent} ${bgTransparent} text-sm text-ellipsis outline-none ${controlSidePadding[size]}${hint === undefined ? "" : ` ${SEARCH_HINT_ROOM}`}`}
        type="search"
      />
      {}
      {hint === undefined ? null : (
        <span
          aria-hidden="true"
          className={`pointer-events-none absolute top-1/2 right-2 -translate-y-1/2 rounded-md px-1 text-xs font-medium ${kbdHint}`}
        >
          <kbd className="font-sans">{keyText(hint)}</kbd>
        </span>
      )}
    </span>
  );
}
