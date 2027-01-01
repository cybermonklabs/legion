import type { ReactNode } from "react";

import { type BulletAct, type BulletItem, TreeBulletMenu } from "./TreeBulletMenu";
import type { Line } from "./tree-lines";
import { TREE_WORDS } from "./tree-words";

export function TreeLineBullet({
  children,
  hands,
  items,
  line,
  open,
}: {
  readonly children: ReactNode;
  readonly hands: {
    readonly menuAct: (key: string, act: BulletAct) => void;
    readonly closeMenu: (key: string) => void;
  };
  readonly items: readonly BulletItem[];
  readonly line: Line;
  readonly open: boolean;
}): ReactNode {
  const words = line.text.trim().split("\n")[0] ?? "";
  const label = words === "" ? TREE_WORDS.kinds[line.kind] : words;
  return (
    <span className="relative col-start-2 row-start-1">
      {/* biome-ignore lint/plugin/native-control: the bullet is an icon that opens the line's menu; the design Button takes only a string child */}
      <button
        aria-expanded={open}
        aria-haspopup="menu"
        aria-label={TREE_WORDS.menu.label}
        className="grid h-[22px] w-5 place-items-center max-md:h-6"
        data-tree-bullet={line.key}
        onMouseDown={(event) => event.preventDefault()}
        tabIndex={-1}
        type="button"
      >
        {children}
      </button>
      {open ? (
        <TreeBulletMenu
          items={items}
          label={label}
          onAct={(act) => hands.menuAct(line.key, act)}
          onClose={() => hands.closeMenu(line.key)}
          row={line.key}
        >
          {label}
        </TreeBulletMenu>
      ) : null}
    </span>
  );
}
