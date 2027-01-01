import type { ReactNode, RefObject } from "react";
import { useRef, useState } from "react";

import { type ListMoreValue, ShowMoreLabel } from "../../components/ShowMore";
import { SHOW_MORE_WORDS } from "../../components/show-more-words";
import { usePressAndFocus } from "../../hooks/usePressAndFocus";
import { pageQuietText } from "../../theme/shell-classes";
import { authorText, pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";

const LIST_PAGE = 20;

export const LIST_MORE_WORDS = { authorText, pageChrome, ...SHOW_MORE_WORDS };

export interface ListPages<E extends Element> {
  readonly drawn: number;
  readonly list: RefObject<E | null>;
  readonly more: (count: number, options?: ListMore) => ListMoreValue | null;
}

export interface ListMore {
  readonly entry?: (index: number) => Element | null | undefined;
}

export function useListPages<E extends Element = HTMLElement>(): ListPages<E> {
  const [drawn, setDrawn] = useState(LIST_PAGE);
  const { busy, press } = usePressAndFocus();
  const list = useRef<E>(null);
  return {
    drawn,
    list,
    more: (count, { entry = (index: number) => list.current?.children[index] } = {}) => {
      if (count <= drawn) return null;
      return {
        held: busy,
        left: count - drawn,
        onMore: () =>
          void press({
            draw: () => setDrawn(drawn + LIST_PAGE),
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

export function NoValue(): ReactNode {
  return (
    <span className={pageQuietText} {...pageChrome}>
      {CONTROL_LABELS.none}
    </span>
  );
}
