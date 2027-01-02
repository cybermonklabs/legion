/*
 * The tool-fallback element, copied from assistant-ui's `tool-fallback.tsx` at commit
 * 0d24bdb7bbcc51bba387a05439c3c0d0af413cf3:
 * https://github.com/assistant-ui/assistant-ui/blob/0d24bdb7bbcc51bba387a05439c3c0d0af413cf3/packages/ui/src/components/react/assistant-ui/elements/tool-fallback.tsx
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
import { type ReactNode, type Ref, useCallback, useId, useState } from "react";

import { TruncatedText } from "../../../components/TruncatedText";
import { textMutedOnCanvas } from "../../../theme/classes";
import {
  borderDefault,
  calloutDangerBorder,
  surfaceBg,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../../theme/shell-classes";
import { FOLD_LINE, useFoundOpens } from "../fold-line";

const OTHER_MARK = ["M3.5 8h.01", "M8 8h.01", "M12.5 8h.01"];

const KIND_MARKS: Partial<Record<AgentStreamToolKind, readonly string[]>> = {
  edit: ["M10.5 2.5l3 3L6 13H3v-3z", "M9 4l3 3"],
  execute: ["M2.5 3.5h11v9h-11z", "M5 6.5l2 1.5-2 1.5", "M8.5 10h2.5"],
  fetch: ["M8 2a6 6 0 1 0 0 12A6 6 0 0 0 8 2z", "M2 8h12", "M8 2c2 2 2 10 0 12c-2-2-2-10 0-12"],
  other: OTHER_MARK,
  question: [
    "M8 2a6 6 0 1 0 0 12A6 6 0 0 0 8 2z",
    "M6.3 6.3a1.8 1.8 0 1 1 2.4 1.7c-.5.2-.7.6-.7 1.1v.4",
    "M8 11.5h.01",
  ],
  read: ["M4 2.5h5.5l2.5 2.5v8.5H4z", "M9.5 2.5V5H12", "M6 8h4", "M6 10.5h4"],
  search: ["M7 3a4 4 0 1 0 0 8a4 4 0 0 0 0-8z", "M10 10l3.5 3.5"],
};

export function KindMark({ kind }: { kind: AgentStreamToolKind | undefined }): ReactNode {
  const paths = (kind === undefined ? undefined : KIND_MARKS[kind]) ?? OTHER_MARK;
  return (
    <svg
      aria-hidden="true"
      className="size-4 shrink-0"
      data-kind-mark={kind ?? "other"}
      fill="none"
      stroke="currentColor"
      strokeLinecap="round"
      strokeLinejoin="round"
      strokeWidth="1.5"
      viewBox="0 0 16 16"
    >
      {paths.map((path) => (
        <path d={path} key={path} />
      ))}
    </svg>
  );
}

export interface ToolFallbackStatus {
  readonly failed: boolean;
  readonly name: string;
  readonly tone?: string;
  readonly word: string;
}

function foundRow(found: Element): Element | null {
  return found.closest('[data-slot="tool-fallback-root"]');
}

export function ToolFallback({
  call,
  children,
  defaultOpen = false,
  duration,
  facts = [],
  held,
  kind,
  onOpenChange,
  open: controlledOpen,
  ref,
  status,
  title,
}: {
  call?: string;
  children: ReactNode;
  defaultOpen?: boolean;
  duration?: string;
  facts?: readonly string[];
  held?: string | undefined;
  kind?: AgentStreamToolKind;
  onOpenChange?: (open: boolean) => void;
  open?: boolean;
  ref?: Ref<HTMLDivElement>;
  status: ToolFallbackStatus;
  title: string;
}): ReactNode {
  const [toggled, setToggled] = useState<boolean>();
  const open = controlledOpen ?? toggled ?? defaultOpen;
  const contentId = useId();
  const opens = useCallback(() => {
    setToggled(true);
    onOpenChange?.(true);
  }, [onOpenChange]);
  const content = useFoundOpens(open, opens, foundRow);
  const tone = status.tone ?? textMutedOnCanvas;
  return (
    <div
      className={`my-1 rounded-lg border px-3 py-1 ${surfaceBg} ${status.failed ? calloutDangerBorder : borderDefault}`}
      data-tool-call-id={call}
      data-kind={kind}
      data-slot="tool-fallback-root"
      data-status={status.name}
      data-testid="agent-tool-call"
      ref={ref}
    >
      <div className={`${FOLD_LINE} ${textSecondaryOnCanvas}`}>
        <DisclosureButton
          aria-controls={contentId}
          data-testid="agent-tool-header"
          dense
          onClick={() => {
            setToggled(!open);
            onOpenChange?.(!open);
          }}
          open={open}
        >
          <KindMark kind={kind} />
          <TruncatedText className={`min-w-0 font-semibold ${textPrimaryOnCanvas}`} title={title}>
            {title}
          </TruncatedText>
          <span className={`shrink-0 ${tone}`}>{status.word}</span>
          {facts.map((fact) => (
            <span className={`shrink-0 ${tone}`} key={fact}>
              {fact}
            </span>
          ))}
          {duration === undefined ? null : (
            <span className={`shrink-0 tabular-nums ${textMutedOnCanvas}`}>{duration}</span>
          )}
        </DisclosureButton>
      </div>
      <div data-slot="tool-fallback-content" id={contentId} ref={content}>
        {open ? (
          <div className="flex flex-col gap-2 pt-1 pb-2" data-testid="agent-tool-body">
            {children}
          </div>
        ) : (
          held
        )}
      </div>
    </div>
  );
}
