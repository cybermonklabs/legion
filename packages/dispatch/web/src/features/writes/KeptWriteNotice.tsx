import { RefusalNote } from "@legion/design/ui";
import type { ComponentProps, ComponentPropsWithoutRef, ReactNode } from "react";

import { heldPress, useReadPress } from "../../components/held-press";
import { usePageWords } from "../../components/tooltips";
import { DISCARD_LABEL } from "./write-words";

export function KeptWriteNotice({
  alert = false,
  message,
  onDiscard,
  onRetry,
  retrying = false,
  ...line
}: Omit<ComponentProps<"div">, "children" | "role"> & {
  readonly alert?: boolean;
  readonly message: string;
  readonly onDiscard: () => void;
  readonly onRetry?: () => void;
  readonly retrying?: boolean;
}): ReactNode {
  const words = usePageWords();
  const { onClick: readAgain } = useReadPress(retrying, () => onRetry?.());
  return (
    <RefusalNote
      {...line}
      alert={alert}
      discard={{
        label: DISCARD_LABEL,
        look: "button",
        onPress: heldPress(false, () => onDiscard()).onClick,
      }}
      palette={words === null ? undefined : "page"}
      retry={
        onRetry === undefined
          ? undefined
          : { held: retrying, label: "Retry", marks: words?.pageChrome, onPress: readAgain }
      }
      words={message}
    />
  );
}

export interface KeptNote {
  readonly alert: boolean;
  readonly discard: () => void;
  readonly note: string;
  readonly retry: (() => void) | undefined;
}

export function KeptNoteNotice({
  kept,
  ...line
}: Omit<ComponentPropsWithoutRef<"div">, "children"> & {
  readonly kept: KeptNote;
}): ReactNode {
  return (
    <KeptWriteNotice
      alert={kept.alert}
      message={kept.note}
      onDiscard={kept.discard}
      onRetry={kept.retry}
      {...line}
    />
  );
}
