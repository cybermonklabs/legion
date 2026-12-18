/*
 * The tool-group element, copied from assistant-ui's `tool-group.aui.tsx` and `tool-group.tsx`
 * at commit 0d24bdb7bbcc51bba387a05439c3c0d0af413cf3:
 * https://github.com/assistant-ui/assistant-ui/blob/0d24bdb7bbcc51bba387a05439c3c0d0af413cf3/packages/ui/src/components/react/assistant-ui/elements/tool-group.aui.tsx
 * https://github.com/assistant-ui/assistant-ui/blob/0d24bdb7bbcc51bba387a05439c3c0d0af413cf3/packages/ui/src/components/react/assistant-ui/elements/tool-group.tsx
 * Its root, trigger and content are one component here: the trigger is the shared fold control,
 * labelled with the run's kind and count beside the run's statuses in words, as `tool-group.tsx`
 * sums them, and the content keeps its calls in the page while folded, hidden. A run of one call
 * draws the call alone, in the same element, so the call keeps its place when a second joins it.
 * The variants, the scroll lock and the animations, which Dispatch does not draw, are dropped.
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

/**
 * A run of calls of one kind, folded under `label` (`Read ×4`) and `summary`, the run's statuses
 * in words. `count` below two draws the one call as it is.
 */
export function ToolGroup({
  children,
  count,
  label,
  summary,
}: {
  children: ReactNode;
  count: number;
  label: string;
  summary: string;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const contentId = useId();
  const grouped = count > 1;
  return (
    <div data-slot="tool-group" data-testid={grouped ? "agent-tool-group" : undefined}>
      {grouped ? (
        <div className="flex flex-wrap items-center gap-x-2">
          <DisclosureToggle
            controls={contentId}
            expanded={open}
            label={label}
            onToggle={() => setOpen((shown) => !shown)}
            testId="agent-tool-group-toggle"
          />
          <span className={`text-xs ${textMutedOnCanvas}`}>{summary}</span>
        </div>
      ) : null}
      <div
        className={grouped ? `border-l pl-3 ${borderDefault}` : undefined}
        hidden={grouped && !open}
        id={contentId}
      >
        {children}
      </div>
    </div>
  );
}
