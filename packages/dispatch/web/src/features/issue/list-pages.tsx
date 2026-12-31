import { type ReactNode, type RefObject, useCallback, useRef, useState } from "react";

import { type ListMoreValue, ShowMoreLabel } from "../../components/ShowMore";
import { usePressAndFocus } from "../../hooks/usePressAndFocus";
import { pageMutedText } from "../../theme/shell-classes";
import { authorText, pageChrome } from "./page-text-marks";
import { SHARED_CONTROL_LABELS } from "./shared-page-words";

const LIST_PAGE = 20;

export const ENTRY_CONTROLS = "a[href], button:not(:disabled)";
export const SHOW_MORE_CONTROL = `dispatch-inline-link text-xs font-medium underline ${pageMutedText}`;

export const LIST_MORE_WORDS = {
  authorText,
  pageChrome,
  show_more: SHARED_CONTROL_LABELS.show_more,
  show_more_left: SHARED_CONTROL_LABELS.show_more_left,
};

export interface ListPages<E extends Element> {
  readonly drawn: number;
  readonly list: RefObject<E | null>;
  readonly more: (count: number, options?: ListMore) => ListMoreValue | null;
  readonly reveal: (count: number) => void;
  readonly words: ListMoreValue["words"];
}

export interface ListMore {
  readonly entry?: (index: number) => Element | null | undefined;
}

export function useListPages<E extends Element = HTMLElement>(): ListPages<E> {
  const [drawn, setDrawn] = useState(LIST_PAGE);
  const { busy, press } = usePressAndFocus();
  const list = useRef<E>(null);
  const reveal = useCallback((count: number) => setDrawn(Math.max(LIST_PAGE, count)), []);
  return {
    drawn,
    list,
    reveal,
    words: LIST_MORE_WORDS,
    more: (count, { entry = (index: number) => list.current?.children[index] } = {}) => {
      if (count <= drawn) return null;
      return {
        held: busy,
        left: count - drawn,
        onMore: () =>
          void press({
            draw: () => reveal(drawn + LIST_PAGE),
            focusTarget: () => entry(drawn),
          }),
        words: LIST_MORE_WORDS,
      };
    },
  };
}

export function groupsDrawn<G, T>(
  groups: readonly G[],
  entriesOf: (group: G) => readonly T[],
  drawn: number
): readonly { readonly entries: readonly T[]; readonly group: G }[] {
  let left = drawn;
  return groups.flatMap((group) => {
    const entries = entriesOf(group).slice(0, left);
    left -= entries.length;
    return entries.length === 0 ? [] : [{ entries, group }];
  });
}

export function ShowMoreWords({ children }: { children: ReactNode }): ReactNode {
  return <ShowMoreLabel words={LIST_MORE_WORDS}>{children}</ShowMoreLabel>;
}
