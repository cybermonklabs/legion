import type { ReactNode } from "react";

import { RecipientPressAnchor } from "./RecipientPressAnchor";
import { useListWindow } from "./useListWindow";

/**
 * The list's own box: as tall as every item, drawn or not, so the scrollbar measures the list
 * rather than the part of it on screen, and each drawn item sits at the place the window
 * measured for it.
 *
 * The box owns the window, which is why it is a component of its own rather than part of the
 * page. The window's state moves with every scroll event the page hears, and the page groups,
 * sorts and filters every listed session on each of its own renders; here a scroll re-renders
 * this box alone, and what the page worked out - `items`, `kept`, `keptAside` and `children` -
 * is untouched by it.
 *
 * The box is a list, and each drawn item - a section's heading or a session's card - is one of its
 * items that says how many the whole list holds (`aria-setsize`) and its own place among them
 * (`aria-posinset`), so a screen reader hears the whole list and where it is in it rather than
 * the drawn items alone. A kept row it no longer holds is a hidden item, which it does not count.
 */
export function WindowedList<Item extends { readonly key: string }>({
  children,
  items,
  kept,
  keptAside,
}: {
  /** A heading or a row, as the page draws it. */
  children: (item: Item) => ReactNode;
  /** The page's list in the order it draws it, each item under the key it is drawn with. */
  items: readonly Item[];
  /** The items drawn wherever they have scrolled to (D1). */
  kept: ReadonlySet<string>;
  /** The kept rows the list no longer holds, which the page draws hidden. They ride after the
   *  drawn items in the one array: two arrays would be two slots, and a row moving between
   *  them would remount. */
  keptAside: readonly ReactNode[];
}): ReactNode {
  const list = useListWindow(
    items.map((item) => item.key),
    kept
  );
  return (
    <RecipientPressAnchor>
      <ul
        className="relative"
        data-agents-list=""
        ref={list.containerRef}
        style={{ height: `${list.height}px` }}
      >
        {[
          ...list.drawn.flatMap((index) => {
            const item = items[index];
            if (item === undefined) return [];
            return [
              <li
                aria-posinset={index + 1}
                aria-setsize={items.length}
                className="absolute inset-x-0 pb-3"
                data-row-key={item.key}
                key={item.key}
                style={{ top: `${list.tops[index] ?? 0}px` }}
              >
                {children(item)}
              </li>,
            ];
          }),
          ...keptAside,
        ]}
      </ul>
    </RecipientPressAnchor>
  );
}
