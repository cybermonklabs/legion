import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";

import { armHeldClick, pressState } from "../../components/held-press";
import { PagePalette } from "../../components/tooltips";

export function SendButton({
  busy,
  children,
  held,
  onRefusedPress,
  refusal,
  refusalShownBy,
  wordsMark,
}: {
  readonly busy: string | undefined;
  readonly children: string;
  readonly held?: boolean;
  readonly onRefusedPress?: (() => void) | undefined;
  readonly refusal: string | null;
  readonly refusalShownBy: string | undefined;
  readonly wordsMark?: Readonly<Record<string, string>> | undefined;
}): ReactNode {
  return (
    <PagePalette>
      <Button
        {...wordsMark}
        onClick={armHeldClick}
        onRefusedPress={onRefusedPress}
        type="submit"
        variant="primary"
        {...pressState({ busy: busy !== undefined, held, refusal, shownBy: refusalShownBy })}
      >
        {busy ?? children}
      </Button>
    </PagePalette>
  );
}
