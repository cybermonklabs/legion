import type { ReactNode } from "react";

import { MultiSelect } from "../MultiSelect";
import { MultiSelectBaseUi } from "./base-ui/multi-select";
import { MultiSelectMantine } from "./mantine/multi-select";
import { MultiSelectRadix } from "./radix/multi-select";
import { MultiSelectReactAria } from "./react-aria/multi-select";

/** A searchable pick of any number of values, as the Inbox's Filter panel draws each field:
 *  the props of `MultiSelect`'s multiple mode that those pickers pass. */
export interface FilterPickerProps {
  /** Trigger content; `<label> · <count>` where none is given. */
  readonly children?: ReactNode;
  readonly emptyMessage: string;
  readonly label: string;
  readonly onChange: (selected: string[]) => void;
  readonly onOpenChange: (open: boolean) => void;
  readonly open: boolean;
  /** Muted text at the end of a value's row, such as its count. */
  readonly optionDetail?: (value: string) => string | undefined;
  /** What the row's name says in place of the detail. */
  readonly optionDetailLabel?: (value: string) => string | undefined;
  readonly optionLabel?: (value: string) => string | undefined;
  readonly options: readonly string[];
  readonly searchLabel: string;
  readonly selected: readonly string[];
  readonly triggerAriaLabel?: string;
}

/** The filter picker on the build's foundation (`foundation.ts`): today's `MultiSelect`, or a
 *  library's searchable list (shadcn/ui's Combobox of Radix's Popover and cmdk for `radix`). */
export const FoundationMultiSelect: (props: FilterPickerProps) => ReactNode =
  import.meta.env.VITE_FOUNDATION === "radix"
    ? MultiSelectRadix
    : import.meta.env.VITE_FOUNDATION === "base-ui"
      ? MultiSelectBaseUi
      : import.meta.env.VITE_FOUNDATION === "react-aria"
        ? MultiSelectReactAria
        : import.meta.env.VITE_FOUNDATION === "mantine"
          ? MultiSelectMantine
          : MultiSelect;
