/*
 * The code-diff element, copied from assistant-ui's `code-diff.tsx` at commit
 * 0d24bdb7bbcc51bba387a05439c3c0d0af413cf3:
 * https://github.com/assistant-ui/assistant-ui/blob/0d24bdb7bbcc51bba387a05439c3c0d0af413cf3/packages/ui/src/components/react/assistant-ui/elements/code-diff.tsx
 * It draws one file of an edit's `AgentStreamDiff`, a line of each hunk's starts above its lines,
 * and says each line's kind in words for a screen reader; its lines wrap rather than scroll, its
 * colours are Dispatch's theme tokens, and its entrance animation, which Dispatch does not
 * draw, is dropped.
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

import type { AgentStreamDiffFile, AgentStreamDiffLine } from "@legion/contracts";
import type { ReactNode } from "react";

import {
  diffAddedBg,
  diffAddedText,
  diffRemovedBg,
  diffRemovedText,
  textMutedOnCanvas,
} from "../../../theme/classes";
import { borderDefault, surfaceBg } from "../../../theme/shell-classes";

const GUTTER: Readonly<Record<AgentStreamDiffLine["kind"], string>> = {
  added: "+",
  context: "",
  removed: "−",
};

const SPOKEN: Readonly<Record<AgentStreamDiffLine["kind"], string>> = {
  added: "added: ",
  context: "",
  removed: "removed: ",
};

const TONE: Readonly<Record<AgentStreamDiffLine["kind"], string>> = {
  added: `${diffAddedBg} ${diffAddedText}`,
  context: textMutedOnCanvas,
  removed: `${diffRemovedBg} ${diffRemovedText}`,
};

export function CodeDiff({ file }: { file: AgentStreamDiffFile }): ReactNode {
  let additions = 0;
  let deletions = 0;
  for (const hunk of file.hunks) {
    for (const line of hunk.lines) {
      if (line.kind === "added") additions += 1;
      else if (line.kind === "removed") deletions += 1;
    }
  }
  return (
    <div
      className={`w-full overflow-hidden rounded-md border pb-2 font-mono text-xs ${surfaceBg} ${borderDefault}`}
      data-slot="code-diff"
      data-testid="agent-diff"
    >
      <div className="flex items-center justify-between gap-3 px-3 pt-2">
        <span className="min-w-0 break-words">{file.path}</span>
        <span className={`shrink-0 tabular-nums ${textMutedOnCanvas}`}>
          +{additions} −{deletions}
        </span>
      </div>
      {file.hunks.map((hunk) => (
        <div className="pt-2" key={`${hunk.oldStart}:${hunk.newStart}`}>
          <div className={`px-3 ${textMutedOnCanvas}`}>
            @@ −{hunk.oldStart} +{hunk.newStart} @@
          </div>
          {hunk.lines.map((line, index) => (
            <div
              className={`flex px-3 break-words whitespace-pre-wrap ${TONE[line.kind]}`}
              key={index}
            >
              <span aria-hidden="true" className="w-4 shrink-0 select-none">
                {GUTTER[line.kind]}
              </span>
              <span className="min-w-0">
                <span className="sr-only">{SPOKEN[line.kind]}</span>
                {line.text}
              </span>
            </div>
          ))}
        </div>
      ))}
    </div>
  );
}
