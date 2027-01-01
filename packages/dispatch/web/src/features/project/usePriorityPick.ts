import { useRef } from "react";

import {
  causedByReader,
  pressLive,
  pressOfWrite,
  type WritePress,
} from "../../components/focus-place";

interface LostTrigger {
  readonly element: Element;
  readonly key: string;
}

export function usePriorityPick(): (lost: LostTrigger) => boolean {
  const followed = useRef<{ key: string; press: WritePress } | null>(null);
  return (lost) => {
    const pick = followed.current;
    const samePick = pick?.key === lost.key && pressLive(pick.press);
    if (!causedByReader(lost.element) && !samePick) return false;
    if (!samePick) followed.current = { key: lost.key, press: pressOfWrite() };
    return true;
  };
}
