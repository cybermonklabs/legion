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

import { type ReactNode, useId, useState } from "react";

import { DisclosureToggle } from "../../../components/DisclosureToggle";
import { TruncatedText } from "../../../components/TruncatedText";
import { textMutedOnCanvas } from "../../../theme/classes";
import {
  borderDefault,
  calloutDangerBorder,
  surfaceBg,
  textPrimaryOnCanvas,
} from "../../../theme/shell-classes";

export interface ToolFallbackStatus {
  readonly failed: boolean;
  readonly name: string;
  readonly tone?: string;
  readonly word: string;
}

export function ToolFallback({
  children,
  defaultOpen = false,
  duration,
  facts = [],
  icon,
  kind,
  status,
  title,
}: {
  children: ReactNode;
  defaultOpen?: boolean;
  duration?: string;
  facts?: readonly string[];
  icon: ReactNode;
  kind?: string;
  status: ToolFallbackStatus;
  title: string;
}): ReactNode {
  const [toggled, setToggled] = useState<boolean>();
  const open = toggled ?? defaultOpen;
  const contentId = useId();
  const tone = status.tone ?? textMutedOnCanvas;
  return (
    <div
      className={`my-1 rounded-lg border px-3 py-1 ${surfaceBg} ${status.failed ? calloutDangerBorder : borderDefault}`}
      data-kind={kind}
      data-slot="tool-fallback-root"
      data-status={status.name}
      data-testid="agent-tool-call"
    >
      <DisclosureToggle
        controls={contentId}
        expanded={open}
        onToggle={() => setToggled(!open)}
        testId="agent-tool-header"
      >
        {icon}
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
      </DisclosureToggle>
      <div data-slot="tool-fallback-content" id={contentId}>
        {open ? (
          <div className="flex flex-col gap-2 pt-1 pb-2" data-testid="agent-tool-body">
            {children}
          </div>
        ) : null}
      </div>
    </div>
  );
}
