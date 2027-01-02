import { Button, PaletteScope } from "@legion/design/ui";
import type { ReactNode } from "react";

import { armHeldClick } from "../../components/held-press";

export function PageSend({
  busy,
  children,
  held = false,
  onRefusedPress,
  refusal,
  refusalShownBy,
  type,
  wordsMark,
}: {
  readonly busy: string | undefined;
  readonly children: string;
  readonly held?: boolean;
  readonly onRefusedPress?: (() => void) | undefined;
  readonly refusal: string | null;
  readonly refusalShownBy: string | undefined;
  readonly type: "submit";
  readonly wordsMark?: Readonly<Record<string, string>> | undefined;
}): ReactNode {
  const pending = held || busy !== undefined;
  const words = refusal ?? undefined;
  return (
    <PaletteScope name="page">
      <Button
        {...wordsMark}
        onClick={armHeldClick}
        onClickCapture={pending || words === undefined ? undefined : onRefusedPress}
        pending={pending}
        refused={
          words === undefined || refusalShownBy === undefined
            ? words
            : { id: refusalShownBy, words }
        }
        type={type}
        variant="primary"
      >
        {busy ?? children}
      </Button>
    </PaletteScope>
  );
}
