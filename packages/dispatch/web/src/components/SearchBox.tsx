import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import type { CSSProperties, KeyboardEvent, ReactNode, Ref } from "react";

import { pageField } from "../theme/classes";
import { focusVisibleRing, inputClasses } from "../theme/shell-classes";
import { CONTROL, type ControlSize, controlPadding } from "./control-names";
import { useTooltips } from "./tooltips";

export interface SearchBoxProps {
  /** For the one box whose host draws the fill, the border and the padding around it: the
   *  command bar, whose box stands between its chip and its Filter trigger in one frame. The box
   *  then wears `className` alone, and no title, since the frame cuts no query short. */
  readonly bare?: boolean;
  /** The caller's layout alone — a width, or how it shares its row. The fill, the border and the
   *  radius belong to the box, so one page's search never looks like another's. */
  readonly className?: string;
  /** The list this box drives. In the command bar, focus stays in the box while the arrows
   *  move the highlight named by `aria-activedescendant`. New thread's agent filter narrows
   *  an open list and highlights no row. A box without `combobox` claims no list. */
  readonly combobox?: {
    /** The highlighted row's id, or undefined while no row is highlighted. */
    readonly activeId?: string;
    /** The id of the listbox the box drives. */
    readonly controls: string;
    /** Whether that list is showing. */
    readonly expanded: boolean;
  };
  /** For a caller keeping a test id that a browser row already names. */
  readonly "data-testid"?: string;
  /** The box's accessible name: it carries no visible label of its own. */
  readonly label: string;
  /** Defaults to what the server accepts, so no reader types a query it would refuse. Pass `null`
   *  to leave the field uncapped, as the command bar does so it can report an overlong query. */
  readonly maxLength?: number | null;
  /** For a host that takes what was typed once the reader leaves the box, such as the command
   *  bar's author filter, which no half-typed login may search on. */
  readonly onBlur?: () => void;
  readonly onChange: (value: string) => void;
  /** For a host that marks where the focus is, such as the command bar's History, whose first
   *  row is drawn selected while the focus is in its filter box. */
  readonly onFocus?: () => void;
  /** For a host that answers a key in the box, such as the reference picker taking Enter. */
  readonly onKeyDown?: (event: KeyboardEvent<HTMLInputElement>) => void;
  readonly placeholder?: string;
  /** The input itself, for a page whose shortcut puts the reader in it (the Inbox's `f`). */
  readonly ref?: Ref<HTMLInputElement>;
  readonly size?: ControlSize;
  /** For the command bar's box, the least width the words it shows need. */
  readonly style?: CSSProperties;
  /** `"text"` for the command bar's box while it holds a conversation: the same input, then no
   *  search. Every other box is a search box. */
  readonly type?: "search" | "text";
  readonly value: string;
}

/**
 * The one search box: every page that narrows a list by typed words draws this, so the field a
 * reader meets on the Inbox is the field they meet on a project (`MultiSelect`'s own option
 * search is the one other `type="search"`, and it belongs to that panel). It carries the focus
 * ring as well as the border, because a page whose shortcut lands the reader here must show
 * them where they are. Outside `NoTooltips`, the title shows the whole query if present and
 * the limit if capped, on separate lines when both are present. Inside `NoTooltips`, the box
 * uses the issue page's field colours and sets no title, and a bare box sets none anywhere.
 */
export function SearchBox({
  bare = false,
  className,
  combobox,
  "data-testid": testId,
  label,
  maxLength = SEARCH_QUERY_MAX,
  onBlur,
  onChange,
  onFocus,
  onKeyDown,
  placeholder,
  ref,
  size = "comfortable",
  style,
  type = "search",
  value,
}: SearchBoxProps): ReactNode {
  const tooltips = useTooltips();
  // Without an explicit ring colour, the ring takes the field's ink from `pageField`.
  const colours = tooltips ? `${inputClasses(true)} ${focusVisibleRing}` : pageField;
  const own = `block min-w-0 rounded-lg border text-sm text-ellipsis outline-none focus-visible:ring-2 ${controlPadding[size]} ${colours}`;
  // The combobox's own attributes, which only a box driving a list may carry: a plain search
  // box has no rows to claim, and `aria-expanded` on one is an attribute its role refuses.
  const drives =
    combobox === undefined
      ? {}
      : {
          "aria-activedescendant": combobox.activeId,
          "aria-controls": combobox.controls,
          "aria-expanded": combobox.expanded,
          role: "combobox" as const,
        };
  // The title is built only where it is drawn: inside `NoTooltips` no control sets one.
  const cap = !tooltips || maxLength === null ? undefined : `At most ${maxLength} characters`;
  const title = !tooltips || value === "" ? cap : cap === undefined ? value : `${value}\n${cap}`;
  return (
    <input
      aria-label={label}
      className={bare ? className : className === undefined ? own : `${own} ${className}`}
      data-control={CONTROL.searchBox}
      data-testid={testId}
      maxLength={maxLength === null ? undefined : maxLength}
      onBlur={onBlur}
      onChange={(event) => onChange(event.target.value)}
      onFocus={onFocus}
      onKeyDown={onKeyDown}
      placeholder={placeholder}
      ref={ref}
      style={style}
      title={bare ? undefined : title}
      type={type}
      value={value}
      {...drives}
    />
  );
}
