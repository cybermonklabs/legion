import type { ReactNode } from "react";

import { BULLET, depthStyle, ROW_SPACE } from "./TreeRow";
import { TREE_WORDS } from "./tree-words";

export function TreeBlankLine({
  depth,
  onWrite,
}: {
  readonly depth: number;
  readonly onWrite: () => void;
}): ReactNode {
  return (
    // biome-ignore lint/plugin/native-control: the blank line is a row of the tree that takes the caret, with a bullet and no words; the design Button takes only a string child
    <button
      aria-label={TREE_WORDS.blankLine}
      className={`grid w-full cursor-text grid-cols-[14px_20px_minmax(0,1fr)] gap-x-1 rounded-md ${ROW_SPACE} pr-2 text-left any-pointer-coarse:min-h-11`}
      data-tree-blank=""
      onClick={onWrite}
      onMouseDown={(event) => event.preventDefault()}
      style={depthStyle(depth)}
      type="button"
    >
      <span
        aria-hidden
        className="col-start-2 row-start-1 grid h-[22px] w-5 place-items-center max-md:h-6"
      >
        <span className={`block size-[7px] bg-page-guide ${BULLET.post}`} />
      </span>
    </button>
  );
}
