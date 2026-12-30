import { useRef } from "react";

import { causedByReader, pressOfWrite, type WritePress } from "../../components/focus-place";
import { pressStillReaders } from "../writes/write-store";

interface LostTrigger {
  readonly element: Element;
  readonly key: string;
}

export function usePriorityPick(): (lost: LostTrigger) => boolean {
  const followed = useRef<{ key: string; press: WritePress } | null>(null);
  return (lost) => {
    const pick = followed.current;
    const samePick = pick?.key === lost.key && pressStillReaders(pick.press);
    if (!causedByReader(lost.element) && !samePick) return false;
    if (!samePick) followed.current = { key: lost.key, press: pressOfWrite() };
    return true;
  };
}
