/*
 * The reasoning element, copied from assistant-ui's `reasoning.tsx` and `reasoning.aui.tsx` at
 * commit 0d24bdb7bbcc51bba387a05439c3c0d0af413cf3:
 * https://github.com/assistant-ui/assistant-ui/blob/0d24bdb7bbcc51bba387a05439c3c0d0af413cf3/packages/ui/src/components/react/assistant-ui/elements/reasoning.tsx
 * https://github.com/assistant-ui/assistant-ui/blob/0d24bdb7bbcc51bba387a05439c3c0d0af413cf3/packages/ui/src/components/react/assistant-ui/elements/reasoning.aui.tsx
 * Its root's `defaultOpen` is kept, which `Reasoning` sets open: only the reader's press folds the
 * part, and their next press opens it. The trigger is the shared fold control, which names how
 * long the view watched the reasoning stream where it did; the content is `ReasoningBody`, drawn
 * only while open. The variants, the fades, the bottom-pinned preview, the scroll lock and the
 * animations, which Dispatch does not draw, are dropped.
 *
 * Under assistant-ui's MIT License (its `LICENSE` file):
 *
 * MIT License
 *
 * Copyright (c) 2026 AgentbaseAI Inc.
 *
 * Permission is hereby granted, free of charge, to any person obtaining a copy
 * of this software and associated documentation files (the "Software"), to deal
 * in the Software without restriction, including without limitation the rights
 * to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
 * copies of the Software, and to permit persons to whom the Software is
 * furnished to do so, subject to the following conditions:
 *
 * The above copyright notice and this permission notice shall be included in all
 * copies or substantial portions of the Software.
 *
 * THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
 * IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
 * FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
 * AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
 * LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
 * OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
 * SOFTWARE.
 */

import { type ReactNode, useId, useState } from "react";

import { DisclosureToggle } from "../../../components/DisclosureToggle";
import { textMutedOnCanvas } from "../../../theme/classes";
import { borderDefault } from "../../../theme/shell-classes";
import { heldWords } from "../../refs/held-text";
import type { ReferenceNameLookup } from "../../refs/markdown-engine";
import { heldLines, ReasoningBody } from "../reasoning-body";
import { type Held, type Inset, within, XS_LINE_PX } from "../turn-frames";

/** A reasoning part's frame and the px it takes down the turn: the words' size and muted ink,
 *  set on it so a held block and a formatted body, each a `.dispatch-markdown` that inherits its
 *  size, line height and ink, draw alike. */
export const REASONING_ROOT = { className: `my-1 text-xs ${textMutedOnCanvas}`, down: 8 } as const;

/** The bar a held turn's reasoning stands beside, and how much narrower it makes the words. */
export const REASONING_BAR: Inset = {
  across: 2 + 12,
  className: `border-l-2 pl-3 ${borderDefault}`,
  down: 0,
};

/** What a part's toggle reads where the view did not watch it stream. */
const REASONING_LABEL = "Reasoning";

/** A reasoning part in its turn's held form (`HeldTurn`), in a column `width` px wide: what its
 *  toggle reads, and its words without their Markdown marks, its references drawn by the `names`
 *  known (`heldWords`), muted beside a bar, the block saying it is held and its formatting owed. */
export function heldReasoning(
  text: string,
  width: number | null,
  names: ReferenceNameLookup | undefined
): Held {
  const words = heldWords(text, names);
  return {
    height:
      REASONING_ROOT.down +
      XS_LINE_PX * (1 + heldLines(words, within(width, REASONING_BAR.across))),
    node: (
      <div className={REASONING_ROOT.className}>
        <p className="font-medium">{REASONING_LABEL}</p>
        <div
          className={`${REASONING_BAR.className} whitespace-pre-wrap [overflow-wrap:anywhere]`}
          data-markdown-held="true"
          data-markdown-pending="true"
        >
          {words}
        </div>
      </div>
    ),
  };
}

/**
 * One reasoning part: `streaming` while the session writes it, `seconds` how long the view
 * watched it stream where it did, `text` its words, and `defaultOpen` whether it is open before
 * the reader presses its toggle.
 */
export function ReasoningRoot({
  defaultOpen = false,
  seconds,
  streaming,
  text,
}: {
  defaultOpen?: boolean;
  seconds: number | undefined;
  streaming: boolean;
  text: string;
}): ReactNode {
  const [open, setOpen] = useState(defaultOpen);
  const contentId = useId();
  return (
    <div
      className={REASONING_ROOT.className}
      data-slot="reasoning-root"
      data-testid="agent-reasoning"
    >
      <DisclosureToggle
        controls={contentId}
        expanded={open}
        label={
          streaming
            ? "Thinking…"
            : seconds === undefined
              ? REASONING_LABEL
              : `Thought for ${seconds} s`
        }
        onToggle={() => setOpen((was) => !was)}
        testId="agent-reasoning-toggle"
      />
      {open ? <ReasoningBody id={contentId} text={text} /> : <div id={contentId} />}
    </div>
  );
}
