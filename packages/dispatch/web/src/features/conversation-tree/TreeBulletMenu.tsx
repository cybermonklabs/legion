import { type ReactNode, useEffect, useLayoutEffect, useRef, useState } from "react";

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
 *  reader may do to this row, each with the key that does the same thing. */
export function TreeBulletMenu({
  head,
  items,
  onAct,
  onClose,
}: {
  readonly head: string;
  readonly items: readonly BulletItem[];
  readonly onAct: (act: BulletAct) => void;
  readonly onClose: () => void;
}): ReactNode {
  const menu = useRef<HTMLDivElement>(null);
  const [above, setAbove] = useState(false);
  useLayoutEffect(() => {
    const box = menu.current;
    if (box === null) return;
    const place = box.getBoundingClientRect();
    setAbove(place.bottom > window.innerHeight - 8 && place.top - place.height > 8);
    box.querySelector<HTMLElement>('[role="menuitem"]')?.focus();
  }, []);
  useEffect(() => {
    const pressed = (event: PointerEvent) => {
      const box = menu.current;
      if (box !== null && event.target instanceof Node && !box.contains(event.target)) onClose();
    };
    document.addEventListener("pointerdown", pressed, true);
    return () => document.removeEventListener("pointerdown", pressed, true);
  }, [onClose]);
  return (
    // biome-ignore lint/plugin/native-control: the bullet menu's own popup frame, which keeps the keys of a menu; the design popup takes no menu role
    <div
      aria-label={`${TREE_WORDS.menu.label}: ${head}`}
      className={`${pageMenu} left-0 min-w-[14rem] max-w-[20rem] ${above ? "bottom-full mb-1 top-auto" : ""}`}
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
    </div>
  );
}
