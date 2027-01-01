import { moveKeys } from "@legion/proof-editor/outliner-keys";

import { keyTokens } from "../shell/keymap";
import type { BulletItem } from "./TreeBulletMenu";
import type { MoveWay } from "./tree-move-places";
import { TREE_WORDS } from "./tree-words";

const WAYS: readonly MoveWay[] = ["up", "down", "indent", "outdent"];

/** The menu's moves a row or a line may take, in the order Move up, Move down, Indent, Outdent,
 *  each with the keys that do it. */
export function moveItems(may: (way: MoveWay) => boolean): readonly BulletItem[] {
  const keys = moveKeys();
  const shown: Readonly<Record<MoveWay, string>> = {
    down: keyTokens(keys.down).join(" "),
    indent: "Tab",
    outdent: "Shift+Tab",
    up: keyTokens(keys.up).join(" "),
  };
  return WAYS.filter(may).map((way) => ({
    act: way,
    keys: shown[way],
    words: TREE_WORDS.menu[way],
  }));
}
