import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import { PaletteScope, SearchField } from "@legion/design/ui";
import type { ChangeEvent, KeyboardEvent, ReactNode, Ref } from "react";

import { CONTROL, type ControlSize } from "./control-names";
import { useTooltips } from "./tooltips";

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

type SearchBoxPlace = { readonly inBar: true } | { readonly hint?: never; readonly inBar?: false };

export function SearchBox({
  beside = false,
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
  return (
    <PaletteScope name={tooltips ? null : "page"}>
      <SearchField
        {...field}
        {...(inBar ? { hint, inRow: true as const } : { inRow: false as const })}
        beside={beside}
        hidden={hidden}
        label={label}
        size={size}
      />
    </PaletteScope>
  );
}
