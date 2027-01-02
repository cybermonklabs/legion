/*
 * The tool-group element, copied from assistant-ui's `tool-group.tsx` at commit
 * 0d24bdb7bbcc51bba387a05439c3c0d0af413cf3:
 * https://github.com/assistant-ui/assistant-ui/blob/0d24bdb7bbcc51bba387a05439c3c0d0af413cf3/packages/ui/src/components/react/assistant-ui/elements/tool-group.tsx
 *
 * Under assistant-ui's MIT License (its `LICENSE` file, copied beside this one):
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

import type { AgentStreamToolKind } from "@legion/contracts/agent-stream-tools";
import { DisclosureButton } from "@legion/design/ui";
import { type ReactNode, type Ref, useId } from "react";

import { TruncatedText } from "../../../components/TruncatedText";
import { textMutedOnCanvas } from "../../../theme/classes";
import { borderDefault } from "../../../theme/shell-classes";
import { FOLD_LINE, holdUntilFound, useFoundOpens } from "../fold-line";
import { KindMark } from "./tool-fallback";

export interface GroupedToolCount {
  readonly count: number;
  readonly tone?: string;
  readonly word: string;
}

function foundCall(found: Element, box: HTMLElement): HTMLElement | undefined {
  const call = found instanceof HTMLElement ? found.dataset.toolCallId : undefined;
  if (call === undefined) return undefined;
  return [...box.querySelectorAll<HTMLElement>("[data-tool-call-id]")].find(
    (row) => row.dataset.toolCallId === call
  );
}

export function ToolGroup({
  children,
  counts,
  folded,
  kind,
  label,
  onOpenChange,
  open,
  ref,
}: {
  children: ReactNode;
  counts: readonly GroupedToolCount[];
  folded: readonly { readonly id: string; readonly words: string }[];
  kind: AgentStreamToolKind;
  label: string;
  onOpenChange: (open: boolean, found?: Element) => void;
  open: boolean;
  ref?: Ref<HTMLDivElement>;
}): ReactNode {
  const contentId = useId();
  const box = useFoundOpens(open, onOpenChange, foundCall);
  return (
    <div
      className="my-1"
      data-kind={kind}
      data-open={open ? "" : undefined}
      data-slot="tool-group"
      data-testid="agent-tool-run"
      ref={ref}
    >
      <div className={`${FOLD_LINE} ${textMutedOnCanvas}`}>
        <DisclosureButton
          aria-controls={contentId}
          data-testid="agent-tool-run-header"
          dense
          onClick={() => onOpenChange(!open)}
          open={open}
        >
          <KindMark kind={kind} />
          <TruncatedText className="min-w-0" title={label}>
            {label}
          </TruncatedText>
          {counts.map(({ count, tone, word }) => (
            <span className={`shrink-0 tabular-nums ${tone ?? textMutedOnCanvas}`} key={word}>
              {count === 0 ? word : `${count} ${word}`}
            </span>
          ))}
        </DisclosureButton>
      </div>
      <div className={open ? undefined : "whitespace-pre-line"} id={contentId} ref={box}>
        {open ? (
          <div className={`flex flex-col border-l pl-2 ${borderDefault}`}>{children}</div>
        ) : (
          folded.map(({ id, words }) => (
            <div data-tool-call-id={id} key={id} ref={holdUntilFound}>
              {words}
            </div>
          ))
        )}
      </div>
    </div>
  );
}
