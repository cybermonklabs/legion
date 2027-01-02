import type { CardHeaderNote } from "@legion/design/compositions";

import { heldPress, useReadPress } from "../../components/held-press";
import { DISCARD_LABEL } from "../writes/write-words";

export function useRefusalNote(
  id: string,
  {
    alert = true,
    discard,
    failed,
    pending,
    retry,
    words,
  }: {
    readonly alert?: boolean;
    readonly discard: (() => void) | undefined;
    readonly failed: boolean;
    readonly pending: boolean;
    readonly retry: (() => void) | undefined;
    readonly words: string;
  }
): CardHeaderNote | undefined {
  const { onClick: readAgain } = useReadPress(pending, () => retry?.());
  if (!failed) return undefined;
  return {
    alert,
    discard:
      discard === undefined
        ? undefined
        : { label: DISCARD_LABEL, onPress: heldPress(false, () => discard()).onClick },
    id,
    kind: "refused",
    retry: retry === undefined ? undefined : { held: pending, label: "Retry", onPress: readAgain },
    words,
  };
}
