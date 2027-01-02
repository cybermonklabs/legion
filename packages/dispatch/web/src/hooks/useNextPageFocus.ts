import { type RefCallback, type RefObject, useLayoutEffect, useRef } from "react";

import { armAcceptedPress } from "../lib/arm-hand-off";
import { useFocusLossOwner } from "../lib/focus-loss";
import { focusNoScroll, ownStopOf } from "../lib/focusable";
import { causedByReader, focusedOutOfSight } from "../lib/reader-press";
import { inSightWhole } from "../lib/sight";
import { pressLive, pressOfWrite, type WritePress } from "../lib/write-press";
import { useFocusHandOff } from "./useFocusHandOff";

export function useNextPageFocus({
  hasMore,
  last,
  rowAttribute,
  stopIn,
}: {
  readonly hasMore: boolean;
  readonly last: string | undefined;
  readonly rowAttribute: string;
  readonly stopIn: (row: Element) => HTMLElement | undefined;
}): {
  readonly onPagePress: (control: HTMLButtonElement) => void;
  readonly pageControlRef: RefCallback<HTMLElement>;
  readonly section: RefObject<HTMLElement | null>;
} {
  const section = useRef<HTMLElement>(null);
  const lastRowBeforeRead = useRef<string | undefined>(undefined);
  const pagePress = useRef<WritePress>(null);
  const onPagePress = (control: HTMLButtonElement) => {
    armAcceptedPress(control);
    pagePress.current = pressOfWrite();
  };
  useLayoutEffect(() => {
    if (hasMore) lastRowBeforeRead.current = last;
  }, [hasMore, last]);
  const firstNewStop = () => {
    const rows = [...(section.current?.querySelectorAll(`[${rowAttribute}]`) ?? [])];
    const at = rows.findIndex(
      (row) => row.getAttribute(rowAttribute) === lastRowBeforeRead.current
    );
    if (at < 0) return undefined;
    const clips = new Map<Element, boolean>();
    return rows
      .slice(at, at + 2)
      .reverse()
      .map(stopIn)
      .find((stop) => stop !== undefined && inSightWhole(stop, clips));
  };
  useFocusLossOwner(section, () => {
    if (!pressLive(pagePress.current) || focusedOutOfSight()) return false;
    const stop = firstNewStop();
    return stop !== undefined && focusNoScroll(stop);
  });
  const pageControlRef = useFocusHandOff((control) =>
    section.current === null || causedByReader(control)
      ? undefined
      : (firstNewStop() ?? ownStopOf(section.current))
  );
  return { onPagePress, pageControlRef, section };
}
