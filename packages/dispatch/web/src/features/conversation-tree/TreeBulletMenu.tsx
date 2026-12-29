import { type ReactNode, useEffect, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";

import { pageMenu } from "../../theme/classes";
import { roveFocus } from "../shell/roving";
import { TREE_WORDS } from "./tree-words";

export type BulletAct = "write" | "edit" | "indent" | "outdent" | "delete" | "fold" | "zoom";

export interface BulletItem {
  readonly act: BulletAct;
  readonly words: string;
  readonly keys?: string;
}

const ITEM =
  "flex min-h-8 items-center gap-3 rounded-[6px] px-2 py-1 text-left text-sm text-page-ink hover:bg-page-mark focus-visible:bg-page-mark focus-visible:outline-none";

/** The menu a press on a row's bullet opens, as the prototype's openBulletMenu draws it: what the
 *  reader may do to this row, each with the key that does the same thing. It stands in the page
 *  itself, not in the row, so the pane that holds the outline cannot cut it off, and it is placed
 *  at the bullet and kept inside the window, as the prototype's placePop puts it. */
export function TreeBulletMenu({
  head,
  items,
  onAct,
  onClose,
  row,
}: {
  readonly head: string;
  readonly items: readonly BulletItem[];
  readonly onAct: (act: BulletAct) => void;
  readonly onClose: () => void;
  readonly row: string;
}): ReactNode {
  const menu = useRef<HTMLDivElement>(null);
  const [place, setPlace] = useState<{ readonly left: number; readonly top: number }>();
  useLayoutEffect(() => {
    const box = menu.current;
    const bullet = document.querySelector(`[data-tree-bullet="${CSS.escape(row)}"]`);
    if (box === null) return;
    const at = bullet?.getBoundingClientRect();
    if (at !== undefined) {
      const width = box.offsetWidth;
      const height = box.offsetHeight;
      const page = document.documentElement.clientWidth;
      const room = window.innerHeight;
      const below = at.bottom + 4 + height <= room - 4;
      const above = at.top - 4 - height >= 4;
      const wanted = below || !above ? at.bottom + 4 : at.top - 4 - height;
      setPlace({
        left: window.scrollX + Math.max(8, Math.min(at.left, page - width - 8)),
        top: window.scrollY + Math.max(4, Math.min(wanted, room - height - 4)),
      });
    }
    /** The menu takes the focus where it already stands, not where it was drawn first: a focus
        that scrolls would throw a scrolled page to the top and leave the menu off screen. */
    box.querySelector<HTMLElement>('[role="menuitem"]')?.focus({ preventScroll: true });
  }, [row]);
  useEffect(() => {
    const pressed = (event: PointerEvent) => {
      const box = menu.current;
      if (box !== null && event.target instanceof Node && !box.contains(event.target)) onClose();
    };
    document.addEventListener("pointerdown", pressed, true);
    return () => document.removeEventListener("pointerdown", pressed, true);
  }, [onClose]);
  return createPortal(
    // biome-ignore lint/plugin/native-control: the bullet menu's own popup frame, which keeps the keys of a menu; the design popup takes no menu role
    <div
      aria-label={`${TREE_WORDS.menu.label}: ${head}`}
      className={`${pageMenu} mt-0 max-w-[20rem]`}
      data-tree-menu=""
      onKeyDown={(event) => {
        if (event.key === "Escape" || event.key === "Tab") {
          event.preventDefault();
          onClose();
          return;
        }
        if (event.key !== "ArrowDown" && event.key !== "ArrowUp") return;
        event.preventDefault();
        roveFocus(
          [...event.currentTarget.querySelectorAll<HTMLElement>('[role="menuitem"]')],
          event.target instanceof HTMLElement ? event.target : null,
          event.key === "ArrowDown" ? 1 : -1
        );
      }}
      ref={menu}
      role="menu"
      style={{ left: place?.left ?? 8, top: place?.top ?? 4 }}
    >
      <p className="px-2 pb-1 text-xs text-page-quiet" data-tree-menu-head="">
        {head}
      </p>
      {items.map((item) => (
        // biome-ignore lint/plugin/native-control: a menu item with its key beside its words; the design Button takes only a string child
        <button
          className={ITEM}
          data-tree-menu-act={item.act}
          key={item.act}
          onClick={() => onAct(item.act)}
          onMouseDown={(event) => event.preventDefault()}
          role="menuitem"
          type="button"
        >
          <span className="min-w-0 grow truncate">{item.words}</span>
          {item.keys === undefined ? null : (
            <kbd className="shrink-0 font-sans text-xs text-page-quiet">{item.keys}</kbd>
          )}
        </button>
      ))}
    </div>,
    document.body
  );
}
