/*
 * The tool-fallback element, copied from assistant-ui's `tool-fallback.aui.tsx` at commit
 * 0d24bdb7bbcc51bba387a05439c3c0d0af413cf3:
 * https://github.com/assistant-ui/assistant-ui/blob/0d24bdb7bbcc51bba387a05439c3c0d0af413cf3/packages/ui/src/components/react/assistant-ui/elements/tool-fallback.aui.tsx
 * Its root, trigger, content, arguments and result are kept; the approval and interrupt parts,
 * which no Dispatch session sends, are dropped. The trigger reads the call's kind, status and
 * times from the call's `AgentToolArtifact` rather than from the library's part status, and the
 * states of the subagents the call started in place of its own status, its status is words rather
 * than an icon, it is as tall as the shared fold control, the result's images draw under the body,
 * the arguments sit behind a raw toggle, the icons are inline SVG and the classes are Dispatch's
 * theme tokens.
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

import type {
  AgentStreamSubagent,
  AgentStreamToolKind,
  AgentStreamToolStatus,
} from "@legion/contracts";
import { type ReactNode, useId, useState } from "react";

import { ChevronIcon, DisclosureToggle } from "../../../components/DisclosureToggle";
import { ScrollingText } from "../../../components/ScrollingText";
import { TruncatedText } from "../../../components/TruncatedText";
import { textMutedOnCanvas } from "../../../theme/classes";
import {
  borderDefault,
  calloutDangerBorder,
  dangerText,
  disclosureButtonText,
  surfaceBg,
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "../../../theme/shell-classes";
import type { AgentToolArtifact } from "../conversation";
import { SUBAGENT_STATE_WORDS } from "../plan-subagents";
import { formatDuration } from "./duration";
import { AgentImages } from "./image";
import { KindIcon } from "./kind-icon";

/** What a call's two boxes of text are called while each runs past its 16 rem and scrolls: the
 *  arguments the session called the tool with, and what the tool answered. */
export const TOOL_TEXT_NAMES = {
  arguments: "Tool call arguments",
  result: "Tool call result",
} as const;

/** A call's status as its header says it. */
export const TOOL_STATUS_WORDS: Readonly<Record<AgentStreamToolStatus, string>> = {
  completed: "completed",
  failed: "failed",
  in_progress: "in progress",
  incomplete: "incomplete",
  pending: "pending",
};

export const textBoxClasses = `max-h-(--container-3xs) overflow-auto rounded-md p-2 text-xs whitespace-pre-wrap ${surfaceMutedBg} ${textMutedOnSurfaceMuted}`;

/** The box one call draws in, which the thread's hooks find by its call's id. */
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

/** The order a call's subagents' states are counted in: those still at work first. */
const CHILD_STATE_ORDER = ["running", "pending", "failed", "incomplete", "completed"] as const;

/** How the subagents a call started stand, in words: one child's state, or how many stand in
 *  each state. The call's own status says only that it handed the work on. */
function childStates(subagents: readonly AgentStreamSubagent[]): string {
  const [only] = subagents;
  if (subagents.length === 1 && only !== undefined) return SUBAGENT_STATE_WORDS[only.state];
  return CHILD_STATE_ORDER.flatMap((state) => {
    const count = subagents.filter((subagent) => subagent.state === state).length;
    return count === 0 ? [] : [`${count} ${SUBAGENT_STATE_WORDS[state]}`];
  }).join(" · ");
}

/** The call's header and its fold: the kind's glyph, what the call is, its one-line title, its
 *  status in words, or its subagents' states where it started any that the view knows, and, once
 *  it ended, how long it ran. The status is plain text: a live region per call would read the
 *  whole thread aloud as it streams. */
function ToolFallbackTrigger({
  artifact,
  controls,
  label,
  onToggle,
  open,
  title,
}: {
  artifact: AgentToolArtifact;
  controls: string | undefined;
  label: string;
  onToggle: () => void;
  open: boolean;
  title: string | undefined;
}): ReactNode {
  const { endedAt, startedAt, status, subagents } = artifact;
  const ran = startedAt !== undefined && endedAt !== undefined ? endedAt - startedAt : undefined;
  const childFailed = subagents?.some((subagent) => subagent.state === "failed") === true;
  const failed = subagents === undefined ? status === "failed" : childFailed;
  return (
    <button
      aria-controls={controls}
      aria-expanded={open}
      className={`flex min-h-11 w-full items-center gap-2 text-left text-xs ${textSecondaryOnCanvas}`}
      data-slot="tool-fallback-trigger"
      data-testid="agent-tool-header"
      onClick={onToggle}
      type="button"
    >
      <KindIcon kind={artifact.kind} />
      {/* The spaces keep the header's words apart in its text, which a flex row's gaps do not. */}
      <span className="shrink-0 font-semibold">{label}</span>{" "}
      <TruncatedText className="min-w-0 flex-1" title={title}>
        {title}
      </TruncatedText>{" "}
      {subagents === undefined ? (
        <span className={`shrink-0 ${failed ? dangerText : textMutedOnCanvas}`}>
          {TOOL_STATUS_WORDS[status]}
        </span>
      ) : (
        // The children's states can outgrow a phone's row; they give up width before the title
        // does, and keep their whole words in the tooltip.
        <TruncatedText
          className={`max-w-1/3 ${failed ? dangerText : textMutedOnCanvas}`}
          title={childStates(subagents)}
        >
          {childStates(subagents)}
        </TruncatedText>
      )}
      {ran === undefined ? null : (
        <>
          {" "}
          <span className={`shrink-0 tabular-nums ${textMutedOnCanvas}`}>
            {formatDuration(ran)}
          </span>
        </>
      )}
      <span className={`shrink-0 ${disclosureButtonText}`}>
        <ChevronIcon expanded={open} />
      </span>
    </button>
  );
}

function ToolFallbackContent({ children, id }: { children: ReactNode; id: string }): ReactNode {
  return (
    <div className="flex flex-col gap-2 pb-2" data-slot="tool-fallback-content" id={id}>
      {children}
    </div>
  );
}

/** The call's arguments as the session sent them, behind a raw toggle: each kind draws what its
 *  structured fields say, and the raw text is there for a reader who wants it. */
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

/** What the tool answered, where it answered anything. */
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

/**
 * One call drawn as the generic tool view: its header, and, once the reader opens it, `body`
 * (what the tool answered, by default) and the raw toggle. `title` is the header's one line after
 * `label`. `notice` stands under the header whether the call is open or not; `after` stands under
 * the whole call. A call whose `body` is its point, as a to-do list is, opens by default; the
 * reader's press wins once they make one.
 */
export function ToolFallback({
  after,
  argsText,
  artifact,
  body,
  defaultOpen = false,
  label,
  notice,
  title,
  toolCallId,
}: {
  after?: ReactNode;
  argsText: string;
  artifact: AgentToolArtifact;
  body?: ReactNode;
  defaultOpen?: boolean;
  label: string;
  notice?: ReactNode;
  title: string | undefined;
  toolCallId: string;
}): ReactNode {
  const [pressed, setPressed] = useState<boolean>();
  const contentId = useId();
  const open = pressed ?? defaultOpen;
  const { images = [], imagesOmitted } = artifact;
  return (
    <ToolFallbackRoot kind={artifact.kind} status={artifact.status} toolCallId={toolCallId}>
      <ToolFallbackTrigger
        artifact={artifact}
        controls={open ? contentId : undefined}
        label={label}
        onToggle={() => setPressed(!open)}
        open={open}
        title={title}
      />
      {notice}
      {open ? (
        <ToolFallbackContent id={contentId}>
          {body ?? <ToolFallbackResult output={artifact.output} />}
          {images.length === 0 && imagesOmitted === undefined ? null : (
            <AgentImages images={images} omitted={imagesOmitted} />
          )}
          <ToolFallbackArgs argsText={argsText} />
        </ToolFallbackContent>
      ) : null}
      {after}
    </ToolFallbackRoot>
  );
}
