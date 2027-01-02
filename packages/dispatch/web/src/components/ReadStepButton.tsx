import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";

import { type ButtonRead, useReadButton } from "../hooks/read-button";

export function ReadStepButton({
  busy,
  onPress,
  read,
  refused,
  words,
}: {
  readonly busy: boolean;
  readonly onPress: () => void;
  readonly read: ButtonRead | undefined;
  readonly refused: string | undefined;
  readonly words: { readonly busy: string; readonly idle: string };
}): ReactNode {
  const button = useReadButton({
    held: busy || refused !== undefined,
    reads: read === undefined ? [] : [read],
    start: onPress,
    words,
  });
  return (
    <Button {...button.props} pending={busy || button.out} refused={refused}>
      {button.label}
    </Button>
  );
}
