/*
 * The reasoning element, copied from assistant-ui's `reasoning.tsx` and `reasoning.aui.tsx` at
 * commit 0d24bdb7bbcc51bba387a05439c3c0d0af413cf3:
 * https://github.com/assistant-ui/assistant-ui/blob/0d24bdb7bbcc51bba387a05439c3c0d0af413cf3/packages/ui/src/components/react/assistant-ui/elements/reasoning.tsx
 * https://github.com/assistant-ui/assistant-ui/blob/0d24bdb7bbcc51bba387a05439c3c0d0af413cf3/packages/ui/src/components/react/assistant-ui/elements/reasoning.aui.tsx
 * Its root's rule is kept: open while the reasoning streams, folded once it is done, and the
 * reader's first press holds whatever the turn does after it. The trigger is the shared fold
 * control, which names how long the view watched the reasoning stream where it did; the content
 * draws only while open. The variants, the fades, the bottom-pinned preview, the scroll lock and
 * the animations, which Dispatch does not draw, are dropped.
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

/**
 * One reasoning part: `streaming` while the session writes it, `seconds` how long the view
 * watched it stream where it did, and `children` its words, drawn only while it is open.
 */
export function ReasoningRoot({
  children,
  seconds,
  streaming,
}: {
  children: ReactNode;
  seconds: number | undefined;
  streaming: boolean;
}): ReactNode {
  const [userOpen, setUserOpen] = useState<boolean>();
  const open = userOpen ?? streaming;
  const contentId = useId();
  return (
    <div className="my-1" data-slot="reasoning-root" data-testid="agent-reasoning">
      <DisclosureToggle
        controls={contentId}
        expanded={open}
        label={
          streaming ? "Thinking…" : seconds === undefined ? "Reasoning" : `Thought for ${seconds} s`
        }
        onToggle={() => setUserOpen(!open)}
        testId="agent-reasoning-toggle"
      />
      <div className={`text-xs ${textMutedOnCanvas}`} data-slot="reasoning-content" id={contentId}>
        {open ? children : null}
      </div>
    </div>
  );
}
