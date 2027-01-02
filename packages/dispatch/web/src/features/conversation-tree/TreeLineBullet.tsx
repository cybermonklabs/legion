import type { ReactNode } from "react";

import { TreeBulletButton } from "./TreeBulletButton";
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
      <TreeBulletButton open={open} row={line.key}>
        {children}
      </TreeBulletButton>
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
