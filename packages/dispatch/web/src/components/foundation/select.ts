import type { ReactNode } from "react";

import { SelectBaseUi } from "./base-ui/select";
import { SelectMantine } from "./mantine/select";
import { SelectRadix } from "./radix/select";
import { SelectReactAria } from "./react-aria/select";
import { SelectToday } from "./today/select";

/** A single pick of a few values under a trigger that draws the value: the priority picker. */
export interface SelectProps {
  /** Held: the trigger keeps its focus and says it cannot be pressed (`aria-disabled`). */
  readonly ariaDisabled?: boolean;
  /** What the trigger draws: the priority's badge. */
  readonly children: ReactNode;
  /** Today's list only: what it says when its search matches nothing. */
  readonly emptyMessage: string;
  /** The trigger's accessible name: `Priority of <KEY>`. */
  readonly label: string;
  readonly onOpenChange: (open: boolean) => void;
  readonly onPick: (value: string) => void;
  readonly open: boolean;
  readonly optionLabel: (value: string) => string;
  readonly options: readonly string[];
  /** Today's list only: its search box's name. */
  readonly searchLabel: string;
  readonly triggerClassName: string;
  /** The id of the words that describe the trigger, as an inherited priority's source. */
  readonly triggerDescribedBy?: string;
  /** Marks the host finds the trigger by (`data-issue-priority`). */
  readonly triggerMarks?: Readonly<Record<`data-${string}`, string>>;
  /** The value picked now, "" for none. */
  readonly value: string;
}

/** The single pick on the build's foundation (`foundation.ts`): today's `MultiSelect` in its
 *  single mode, or a library's select. */
export const FoundationSelect: (props: SelectProps) => ReactNode =
  import.meta.env.VITE_FOUNDATION === "radix"
    ? SelectRadix
    : import.meta.env.VITE_FOUNDATION === "base-ui"
      ? SelectBaseUi
      : import.meta.env.VITE_FOUNDATION === "react-aria"
        ? SelectReactAria
        : import.meta.env.VITE_FOUNDATION === "mantine"
          ? SelectMantine
          : SelectToday;
