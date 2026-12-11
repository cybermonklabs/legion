import { type ReactNode, useState } from "react";

import { focusVisibleRing } from "../../../theme/shell-classes";

/**
 * The memo's three sentences (root R8), drawn where the page draws the issue's summary: at the
 * head of the Contents pane from 1024 px, and above the outline below it, a phone included
 * (`slots/contents.tsx`'s `InShortSlot`). The memo is no row of any outline (R16.12), but its
 * surface keeps the memo block's stored identity, `nodeId`, wherever it is drawn, so an act on it
 * - a lens or a comment on its words - names the block, and a reader's focus can rest on it.
 *
 * Unfocused it draws no act, as an unfocused row draws none. With the focus on it, or on a
 * control inside it, it draws `focusedActs` beside its words: the Lens control and a
 * selected-text Comment stand there once their parts hand them in.
 */
export function MemoSurface({
  children,
  focusedActs,
  nodeId,
}: {
  /** The memo's sentences, whole, drawn as the block's words. */
  readonly children: ReactNode;
  /** The acts the focused memo takes, drawn only while the focus is within it. */
  readonly focusedActs?: ReactNode;
  /** The memo block's stored node id. */
  readonly nodeId: string;
}): ReactNode {
  const [focused, setFocused] = useState(false);
  return (
    <section
      aria-label="In short"
      className={`min-w-0 rounded-sm ${focusVisibleRing}`}
      data-memo-node-id={nodeId}
      data-memo-surface=""
      data-node-id={nodeId}
      onBlur={(event) => {
        const to = event.relatedTarget;
        if (!(to instanceof Node && event.currentTarget.contains(to))) setFocused(false);
      }}
      onFocus={() => setFocused(true)}
      // biome-ignore lint/a11y/noNoninteractiveTabindex: the memo is a node the reader's focus rests on, as a row's is, so its acts can appear.
      tabIndex={0}
    >
      <div className="min-w-0" data-node-words="">
        {children}
      </div>
      {focused && focusedActs !== undefined ? (
        <div className="mt-1 flex flex-wrap items-center gap-2" data-memo-acts="">
          {focusedActs}
        </div>
      ) : null}
    </section>
  );
}
