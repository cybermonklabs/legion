import type { ReactNode, RefObject } from "react";
import { createContext, useContext, useRef, useState } from "react";

import { type ListMoreValue, ShowMoreLabel } from "../../components/ShowMore";
import { SHOW_MORE_WORDS } from "../../components/show-more-words";
import { PHONE_VIEWPORT_QUERY, useMediaQuery } from "../../hooks/useDialog";
import { usePressAndFocus } from "../../hooks/usePressAndFocus";
import { pageQuietText } from "../../theme/shell-classes";
import { GROUP_LIST_PAGE, PHONE_GROUP_LIST_PAGE } from "./group-list-page";
import { authorText, pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";

const LIST_PAGE = 20;

export { GROUP_LIST_PAGE, PHONE_GROUP_LIST_PAGE } from "./group-list-page";

const ListPage = createContext(LIST_PAGE);

export const LIST_MORE_WORDS = { authorText, pageChrome, ...SHOW_MORE_WORDS };

export interface ListPages<E extends Element> {
  readonly drawn: number;
  readonly list: RefObject<E | null>;
  readonly more: (count: number, options?: ListMore) => ListMoreValue | null;
  readonly whole: (count: number) => void;
}

export interface ListMore {
  readonly entry?: (index: number) => Element | null | undefined;
}

export function useListPages<E extends Element = HTMLElement>(page?: number): ListPages<E> {
  const inherited = useContext(ListPage);
  const [pages, setPages] = useState(1);
  const { busy, press } = usePressAndFocus();
  const list = useRef<E>(null);
  const size = page ?? inherited;
  const drawn = pages * size;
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
            draw: () => setPages(pages + 1),
            focusTarget: () => entry(drawn),
          }),
        words: LIST_MORE_WORDS,
      };
    },
    whole: (count) => setPages((current) => Math.max(current, Math.ceil(count / size))),
  };
}

function useGroupListPage(): number {
  return useMediaQuery(PHONE_VIEWPORT_QUERY) ? PHONE_GROUP_LIST_PAGE : GROUP_LIST_PAGE;
}

export function useGroupListPages<E extends Element = HTMLElement>(): ListPages<E> {
  return useListPages<E>(useGroupListPage());
}

export function GroupListPages({ children }: { children: ReactNode }): ReactNode {
  return <ListPage value={useGroupListPage()}>{children}</ListPage>;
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
