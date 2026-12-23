/*
 * The tool-fallback element, copied from assistant-ui's `tool-fallback.aui.tsx` at commit
 * 0d24bdb7bbcc51bba387a05439c3c0d0af413cf3:
 * https://github.com/assistant-ui/assistant-ui/blob/0d24bdb7bbcc51bba387a05439c3c0d0af413cf3/packages/ui/src/components/react/assistant-ui/elements/tool-fallback.aui.tsx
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

import type { AgentStreamToolKind, AgentStreamToolStatus } from "@legion/contracts";
import { Row } from "@legion/design/compositions";
import { type ReactNode, useId, useState } from "react";

import { DisclosureToggle } from "../../../components/DisclosureToggle";
import { ScrollingText } from "../../../components/ScrollingText";
import { TruncatedText } from "../../../components/TruncatedText";
import { textMutedOnCanvas } from "../../../theme/classes";
import {
  borderDefault,
  calloutDangerBorder,
  dangerText,
  surfaceBg,
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "../../../theme/shell-classes";
import type { AgentToolArtifact } from "../conversation";
import type { QuestionForm } from "../native-question";
import { formatDuration } from "./duration";
import { AgentImages } from "./image";
import { KindIcon } from "./kind-icon";
import { QuestionNotice } from "./question-form";
import { TOOL_STATUS_WORDS } from "./status-words";

export const TOOL_TEXT_NAMES = {
  arguments: "Tool call arguments",
  result: "Tool call result",
} as const;

export const textBoxClasses = `max-h-(--container-3xs) overflow-auto rounded-md p-2 text-xs whitespace-pre-wrap ${surfaceMutedBg} ${textMutedOnSurfaceMuted}`;

function ToolFallbackRoot({
  children,
  kind,
  status,
  toolCallId,
}: {
  children: ReactNode;
  kind: AgentStreamToolKind | undefined;
  status: AgentStreamToolStatus;
  toolCallId: string;
}): ReactNode {
  return (
    <div
      className={`my-1 min-w-0 rounded-lg border px-3 py-1 ${surfaceBg} ${status === "failed" ? calloutDangerBorder : borderDefault}`}
      data-kind={kind}
      data-slot="tool-fallback-root"
      data-status={status}
      data-testid="agent-tool-call"
      data-tool-call-id={toolCallId}
    >
      {children}
    </div>
  );
}

/** The fold's name: the call's title, after the kind's word unless the title already starts
 *  with it. */
function foldName(label: string, title: string | undefined): string {
  if (title === undefined) return label;
  const [first = ""] = title.split(/\s/, 1);
  return first.toLowerCase() === label.toLowerCase() ? title : `${label} ${title}`;
}

function ToolFallbackTrigger({
  artifact,
  controls,
  label,
  onToggle,
  open,
  title,
}: {
  artifact: AgentToolArtifact;
  controls: string;
  label: string;
  onToggle: () => void;
  open: boolean;
  title: string | undefined;
}): ReactNode {
  const { endedAt, startedAt, status } = artifact;
  const ran = startedAt !== undefined && endedAt !== undefined ? endedAt - startedAt : undefined;
  return (
    <Row
      data-slot="tool-fallback-trigger"
      data-testid="agent-tool-header"
      fold={{ controls, expanded: open, label: foldName(label, title), onToggle }}
      title={label}
      words={
        <>
          <KindIcon kind={artifact.kind} />
          {/* A width of 0 leaves the title out of the line's least width: the line keeps the
              kind, the status and the time whole and cuts the title. */}
          <span
            className={`w-0 min-w-0 flex-1 truncate text-xs ${textSecondaryOnCanvas}`}
            data-slot="tool-fallback-title"
            title={title}
          >
            {title}
          </span>{" "}
          <span
            className={`shrink-0 text-xs ${status === "failed" ? dangerText : textMutedOnCanvas}`}
            data-slot="tool-fallback-status"
          >
            {TOOL_STATUS_WORDS[status]}
          </span>
          {ran === undefined ? null : (
            <>
              {" "}
              <span className={`shrink-0 text-xs tabular-nums ${textMutedOnCanvas}`}>
                {formatDuration(ran)}
              </span>
            </>
          )}
        </>
      }
    />
  );
}

function ToolFallbackContent({ children, id }: { children: ReactNode; id: string }): ReactNode {
  return (
    <div className="flex flex-col gap-2 pb-2" data-slot="tool-fallback-content" id={id}>
      {children}
    </div>
  );
}

function ToolFallbackArgs({ argsText }: { argsText: string }): ReactNode {
  const [shown, setShown] = useState(false);
  const argsId = useId();
  return (
    <div data-slot="tool-fallback-args">
      <DisclosureToggle
        controls={shown ? argsId : undefined}
        expanded={shown}
        label={shown ? "Hide raw arguments" : "Show raw arguments"}
        onToggle={() => setShown((open) => !open)}
        testId="agent-tool-raw-toggle"
        textClassName={textSecondaryOnSurface}
      />
      {shown ? (
        <div id={argsId}>
          <ScrollingText className={textBoxClasses} name={TOOL_TEXT_NAMES.arguments}>
            {argsText === "" ? "(no arguments)" : argsText}
          </ScrollingText>
        </div>
      ) : null}
    </div>
  );
}

export function ToolFallbackResult({ output }: { output: string | undefined }): ReactNode {
  if (output === undefined || output === "") return null;
  return (
    <ScrollingText
      className={textBoxClasses}
      name={TOOL_TEXT_NAMES.result}
      testId="agent-tool-result"
    >
      {output}
    </ScrollingText>
  );
}

export function ToolFallbackOpened({
  argsText,
  artifact,
  children,
  id,
}: {
  argsText: string;
  artifact: AgentToolArtifact;
  children?: ReactNode;
  id: string;
}): ReactNode {
  const { images = [], imagesOmitted } = artifact;
  return (
    <ToolFallbackContent id={id}>
      {children ?? <ToolFallbackResult output={artifact.output} />}
      {images.length === 0 && imagesOmitted === undefined ? null : (
        <AgentImages images={images} omitted={imagesOmitted} />
      )}
      <ToolFallbackArgs argsText={argsText} />
    </ToolFallbackContent>
  );
}

export function ToolFallback({
  argsText,
  artifact,
  children,
  label,
  question,
  title,
  toolCallId,
}: {
  argsText: string;
  artifact: AgentToolArtifact;
  children?: ReactNode;
  label: string;
  question?: { readonly form: QuestionForm; readonly titled: boolean };
  title: string | undefined;
  toolCallId: string;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const contentId = useId();
  return (
    <ToolFallbackRoot kind={artifact.kind} status={artifact.status} toolCallId={toolCallId}>
      <ToolFallbackTrigger
        artifact={artifact}
        controls={contentId}
        label={label}
        onToggle={() => setOpen(!open)}
        open={open}
        title={title}
      />
      {question === undefined ? null : (
        <QuestionNotice form={question.form} titled={question.titled} />
      )}
      {open ? (
        <ToolFallbackOpened argsText={argsText} artifact={artifact} id={contentId}>
          {children}
        </ToolFallbackOpened>
      ) : null}
    </ToolFallbackRoot>
  );
}
