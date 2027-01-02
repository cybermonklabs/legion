import {
  Kbd,
  Menu,
  MenuGroup,
  MenuGroupLabel,
  MenuItem,
  MenuPopup,
  PaletteScope,
} from "@legion/design/ui";
import { type ReactNode, useLayoutEffect, useRef, useState } from "react";

import { usePanelNesting } from "../../components/panel-nesting";
import { pageMenu, pageMenuItem } from "../../theme/classes";
import { LensMenu, type LensTarget } from "./analyses/LensMenu";
import { TREE_WORDS } from "./tree-words";

export type BulletAct =
  | "beside"
  | "criterion"
  | "write"
  | "edit"
  | "indent"
  | "outdent"
  | "reopen"
  | "delete"
  | "fold"
  | "copy"
  | "zoom";

export interface BulletItem {
  readonly act: BulletAct;
  readonly words: string;
  readonly keys?: string;
}

export function TreeBulletMenu({
  children,
  items,
  label,
  lens,
  onAct,
  onClose,
  row,
}: {
  readonly children: ReactNode;
  readonly label: string;
  readonly lens?: LensTarget;
  readonly items: readonly BulletItem[];
  readonly onAct: (act: BulletAct) => void;
  readonly onClose: () => void;
  readonly row: string;
}): ReactNode {
  const [popup, setPopup] = useState<HTMLDivElement | null>(null);
  const rowElement = useRef<HTMLElement | null>(null);
  useLayoutEffect(() => {
    rowElement.current = document.querySelector(`[data-tree-row="${CSS.escape(row)}"]`);
    popup?.querySelector<HTMLElement>('[role="menuitem"]')?.focus({ preventScroll: true });
  }, [popup, row]);
  usePanelNesting(popup, rowElement, onClose);
  const bullet = () => document.querySelector(`[data-tree-bullet="${CSS.escape(row)}"]`);
  const clicksBullet = (event: Event) =>
    event.target instanceof Node &&
    bullet()?.contains(event.target) === true &&
    !(event instanceof MouseEvent && event.button !== 0);
  return (
    <Menu
      highlightItemOnHover={false}
      onOpenChange={(open, { event, reason }) => {
        if (open || reason === "focus-out") return;
        if (reason === "outside-press" && clicksBullet(event)) return;
        onClose();
      }}
      open
      restoreFocusTo={() => false}
    >
      <PaletteScope name="page">
        <MenuPopup
          align="start"
          anchor={bullet}
          aria-label={`${TREE_WORDS.menu.label}: ${label}`}
          className={pageMenu}
          data-tree-menu=""
          onKeyDown={(event) => {
            if (event.key !== "Tab") return;
            event.preventBaseUIHandler();
            event.preventDefault();
            onClose();
          }}
          ref={setPopup}
        >
          <MenuGroup>
            <MenuGroupLabel data-tree-menu-head="">{children}</MenuGroupLabel>
            {items.map((item) => (
              <MenuItem
                className={pageMenuItem}
                closeOnClick={false}
                data-tree-menu-act={item.act}
                key={item.act}
                label={item.words}
                onClick={(event) => {
                  event.preventBaseUIHandler();
                  onAct(item.act);
                }}
              >
                <span className="min-w-0 grow truncate">{item.words}</span>
                {item.keys === undefined ? null : <Kbd>{item.keys}</Kbd>}
              </MenuItem>
            ))}
            {lens === undefined ? null : <LensMenu onClose={onClose} target={lens} />}
          </MenuGroup>
        </MenuPopup>
      </PaletteScope>
    </Menu>
  );
}
