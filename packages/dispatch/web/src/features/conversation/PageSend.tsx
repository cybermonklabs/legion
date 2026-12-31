import { Button, PaletteScope } from "@legion/design/ui";
import type { ReactNode } from "react";

import { armHeldClick } from "../../components/held-press";

export function PageSend({
  busy,
  children,
  held = false,
  mark,
  onRefusedPress,
  reason,
  reasonShownBy,
  tabIndex,
}: {
  readonly busy: string | undefined;
  readonly children: string;
  readonly held?: boolean;
  readonly mark?: Readonly<Record<string, string>> | undefined;
  readonly onRefusedPress?: (() => void) | undefined;
  readonly reason: string | undefined;
  readonly reasonShownBy?: string | undefined;
  readonly tabIndex?: number | undefined;
}): ReactNode {
  const pending = held || busy !== undefined;
  return (
    <PaletteScope name="page">
      <Button
        {...mark}
        onClick={armHeldClick}
        onClickCapture={pending || reason === undefined ? undefined : onRefusedPress}
        pending={pending}
        refused={
          reason === undefined || reasonShownBy === undefined
            ? reason
            : { id: reasonShownBy, words: reason }
        }
        tabIndex={tabIndex}
        type="submit"
        variant="primary"
      >
        {busy ?? children}
      </Button>
    </PaletteScope>
  );
}
