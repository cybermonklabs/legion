import type { ReactNode, RefObject } from "react";

import { DialogBaseUi } from "./base-ui/dialog";
import { DialogMantine } from "./mantine/dialog";
import { DialogRadix } from "./radix/dialog";
import { DialogReactAria } from "./react-aria/dialog";
import { DialogToday } from "./today/dialog";

/** A modal dialog that stands open while it is drawn: **Decline to answer**. */
export interface DialogProps {
  /** The backdrop's colour. */
  readonly backdropClassName: string;
  readonly children: ReactNode;
  /** What takes the focus as the dialog opens. */
  readonly initialFocusRef: RefObject<HTMLElement | null>;
  /** The dialog's accessible name. */
  readonly label: string;
  /** Every way out: Escape, the backdrop and the host's own Cancel. */
  readonly onClose: () => void;
  /** The dialog's box. */
  readonly panelClassName: string;
  /** Attributes the dialog's box carries (the ask body's marks). */
  readonly panelMarks?: Readonly<Record<string, string>>;
}

/** The dialog on the build's foundation (`foundation.ts`): today's `useDialog` box, or a
 *  library's dialog. */
export const FoundationDialog: (props: DialogProps) => ReactNode =
  import.meta.env.VITE_FOUNDATION === "radix"
    ? DialogRadix
    : import.meta.env.VITE_FOUNDATION === "base-ui"
      ? DialogBaseUi
      : import.meta.env.VITE_FOUNDATION === "react-aria"
        ? DialogReactAria
        : import.meta.env.VITE_FOUNDATION === "mantine"
          ? DialogMantine
          : DialogToday;
