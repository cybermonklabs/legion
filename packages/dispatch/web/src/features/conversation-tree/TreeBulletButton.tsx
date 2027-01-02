import type { ReactNode } from "react";

import { TREE_WORDS } from "./tree-words";

export function TreeBulletButton({
  children,
  open,
  row,
}: {
  readonly children: ReactNode;
  readonly open: boolean;
  readonly row: string;
}): ReactNode {
  return (
    // biome-ignore lint/plugin/native-control: the bullet is an icon that opens the row's menu; the design Button takes only a string child
    <button
      aria-expanded={open}
      aria-haspopup="menu"
      aria-label={TREE_WORDS.menu.label}
      className="grid h-[22px] w-5 place-items-center max-md:h-6"
      data-tree-bullet={row}
      onMouseDown={(event) => event.preventDefault()}
      tabIndex={-1}
      type="button"
    >
      {children}
    </button>
  );
}
