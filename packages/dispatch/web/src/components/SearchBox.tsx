import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import { SearchField } from "@legion/design/ui";
import type { KeyboardEvent, ReactNode, Ref } from "react";

import { bgTransparent, focusWithinBorder, hasFocusVisibleRing, pageField } from "../theme/classes";
import { borderTransparent, focusVisibleRing, inputClasses, kbdHint } from "../theme/shell-classes";
import { CONTROL, type ControlSize, controlPadding, controlSidePadding } from "./control-names";
import { useTooltips } from "./tooltips";

export interface SearchBoxProps {
  readonly beside?: boolean;
  readonly className?: string;
  readonly combobox?: {
    readonly activeId?: string;
    readonly controls: string;
    readonly expanded: boolean;
  };
  readonly "data-testid"?: string;
  readonly hidden?: boolean;
  readonly hint?: string;
  readonly inBar?: boolean;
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
}: SearchBoxProps): ReactNode {
  const tooltips = useTooltips();
  const colours = tooltips ? `${inputClasses(true)} ${focusVisibleRing}` : pageField;
  const own = `block min-w-0 rounded-lg border text-sm text-ellipsis outline-none focus-visible:ring-2 ${controlPadding[size]} ${colours}`;
  const drives =
    combobox === undefined
      ? {}
      : {
          "aria-activedescendant": combobox.activeId,
          "aria-controls": combobox.controls,
          "aria-expanded": combobox.expanded,
          role: "combobox" as const,
        };
  const wrapped = inBar || hint !== undefined;
  const hintRoom = hint === undefined ? "" : ` ${SEARCH_HINT_ROOM}`;
  const boxClass = inBar
    ? `bar-search-input block border ${borderTransparent} ${bgTransparent} text-sm text-ellipsis outline-none ${controlSidePadding[size]}${hintRoom}`
    : wrapped
      ? `${own} w-full${hintRoom}`
      : `${own} ${className ?? (beside ? "flex-1" : "w-full")}`;
  const cap = !tooltips || maxLength === null ? undefined : `At most ${maxLength} characters`;
  const title = !tooltips || value === "" ? cap : cap === undefined ? value : `${value}\n${cap}`;
  if (tooltips && !wrapped && className === undefined && size === "comfortable") {
    return (
      <SearchField
        beside={beside}
        data-control={CONTROL.searchBox}
        data-testid={testId}
        hidden={hidden}
        label={label}
        maxLength={maxLength === null ? undefined : maxLength}
        onBlur={onBlur}
        onChange={(event) => onChange(event.target.value)}
        onKeyDown={onKeyDown}
        placeholder={placeholder}
        ref={ref}
        title={title}
        value={value}
        {...drives}
      />
    );
  }
  const box = (
    <input
      aria-keyshortcuts={hint}
      aria-label={label}
      className={boxClass}
      data-control={CONTROL.searchBox}
      data-testid={testId}
      hidden={wrapped ? undefined : hidden}
      maxLength={maxLength === null ? undefined : maxLength}
      onBlur={onBlur}
      onChange={(event) => onChange(event.target.value)}
      onKeyDown={onKeyDown}
      placeholder={placeholder}
      ref={ref}
      title={title}
      type="search"
      value={value}
      {...drives}
    />
  );
  if (!wrapped) return box;
  const frame = inBar
    ? `bar-control block self-center rounded-lg border has-focus-visible:ring-2 ${focusWithinBorder} ${inputClasses(true)} ${hasFocusVisibleRing}`
    : "relative block min-w-0";
  return (
    <span className={`${frame}${className === undefined ? "" : ` ${className}`}`} hidden={hidden}>
      {box}
      {}
      {hint === undefined ? null : (
        <span
          aria-hidden="true"
          className={`pointer-events-none absolute top-1/2 right-2 -translate-y-1/2 rounded-md px-1 text-xs font-medium ${kbdHint}`}
        >
          <kbd className="font-sans">{hint}</kbd>
        </span>
      )}
    </span>
  );
}
