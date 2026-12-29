import type { ToolCallMessagePartProps } from "@assistant-ui/react";
import type {
  AgentStreamDiff,
  AgentStreamToolKind,
  AgentStreamToolStatus,
} from "@legion/contracts/agent-stream-tools";
import { type ReactNode, useId, useState } from "react";

import { DisclosureToggle } from "../../components/DisclosureToggle";
import { ScrollingText } from "../../components/ScrollingText";
import { TruncatedText } from "../../components/TruncatedText";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  calloutDangerBorder,
  surfaceBg,
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
  textPrimaryOnCanvas,
} from "../../theme/shell-classes";
import { type StateLook, SUBAGENT_LOOKS, useNow } from "./ActivityLists";
import { spanWords } from "./activity";
import { AgentImagesBlock } from "./agent-images-part";
import { CodeDiff } from "./assistant-ui/code-diff";
import { TerminalBlock } from "./assistant-ui/terminal-block";
import type { ToolFields, ToolThreadPart } from "./conversation";

export type ToolPartProps = ToolCallMessagePartProps &
  Pick<ToolThreadPart, "images" | "title" | "tool">;

interface SlotProps {
  readonly part: ToolPartProps;
  readonly tool: ToolFields;
}

export const TOOL_STATUS_LOOKS: Readonly<Record<AgentStreamToolStatus, StateLook>> = {
  pending: SUBAGENT_LOOKS.pending,
  in_progress: SUBAGENT_LOOKS.running,
  completed: SUBAGENT_LOOKS.completed,
  failed: SUBAGENT_LOOKS.failed,
  incomplete: SUBAGENT_LOOKS.incomplete,
};

export const RAW_ARGUMENTS_NAME = "Raw arguments";

const preClasses = `max-h-64 overflow-auto rounded-md p-2 text-xs whitespace-pre-wrap ${surfaceMutedBg} ${textMutedOnSurfaceMuted}`;

const KIND_MARKS: Partial<Record<AgentStreamToolKind, readonly string[]>> = {
  edit: ["M10.5 2.5l3 3L6 13H3v-3z", "M9 4l3 3"],
  execute: ["M2.5 3.5h11v9h-11z", "M5 6.5l2 1.5-2 1.5", "M8.5 10h2.5"],
};

export function KindMark({ kind }: { kind: AgentStreamToolKind }): ReactNode {
  const paths = KIND_MARKS[kind];
  if (paths === undefined) return null;
  return (
    <svg
      aria-hidden="true"
      className="size-4 shrink-0"
      data-kind-mark={kind}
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

function useRunningTime(tool: ToolFields): string | undefined {
  const running = tool.status === "in_progress" && tool.startedAt !== undefined;
  const now = useNow(running);
  return spanWords(tool.startedAt, tool.endedAt ?? (running ? now : undefined));
}

function RawArguments({ argsText }: { argsText: string }): ReactNode {
  const [open, setOpen] = useState(false);
  const id = useId();
  return (
    <div>
      <DisclosureToggle
        compact
        controls={id}
        expanded={open}
        label="raw"
        onToggle={() => setOpen((shown) => !shown)}
        testId="agent-tool-raw"
        textClassName={`text-xs ${textMutedOnCanvas}`}
      />
      <div id={id}>
        {open ? (
          <ScrollingText className={preClasses} name={RAW_ARGUMENTS_NAME}>
            {argsText === "" ? "(no arguments)" : argsText}
          </ScrollingText>
        ) : null}
      </div>
    </div>
  );
}

function ToolRow({
  children,
  facts = [],
  part,
  title,
  tool,
}: SlotProps & {
  children: ReactNode;
  facts?: readonly string[];
  title: string;
}): ReactNode {
  const [expanded, setExpanded] = useState(false);
  const bodyId = useId();
  const look = TOOL_STATUS_LOOKS[tool.status];
  const time = useRunningTime(tool);
  const failed = tool.status === "failed";
  return (
    <div
      className={`my-1 rounded-lg border px-3 py-1 ${surfaceBg} ${failed ? calloutDangerBorder : borderDefault}`}
      data-kind={tool.kind}
      data-status={tool.status}
      data-testid="agent-tool-call"
    >
      <DisclosureToggle
        controls={bodyId}
        expanded={expanded}
        onToggle={() => setExpanded((open) => !open)}
        testId="agent-tool-header"
      >
        <KindMark kind={tool.kind} />
        <TruncatedText className={`min-w-0 font-semibold ${textPrimaryOnCanvas}`} title={title}>
          {title}
        </TruncatedText>
        <span className={`shrink-0 ${look.tone ?? textMutedOnCanvas}`}>{look.word}</span>
        {facts.map((fact) => (
          <span className={`shrink-0 ${look.tone ?? textMutedOnCanvas}`} key={fact}>
            {fact}
          </span>
        ))}
        {time === undefined ? null : (
          <span className={`shrink-0 tabular-nums ${textMutedOnCanvas}`}>{time}</span>
        )}
      </DisclosureToggle>
      <div id={bodyId}>
        {expanded ? (
          <div className="flex flex-col gap-2 pt-1 pb-2" data-testid="agent-tool-body">
            {children}
            {part.images === undefined ? null : <AgentImagesBlock {...part.images} />}
            <RawArguments argsText={part.argsText} />
          </div>
        ) : null}
      </div>
    </div>
  );
}

function outputOf(part: ToolPartProps): string {
  const { result } = part;
  return typeof result === "string" ? result : result === undefined ? "" : String(result);
}

function PlainOutput({ text }: { text: string }): ReactNode {
  return text === "" ? null : (
    <ScrollingText className={preClasses} name="Tool call result" testId="agent-tool-result">
      {text}
    </ScrollingText>
  );
}

function ExecutePart({ part, tool }: SlotProps): ReactNode {
  const command = tool.call?.kind === "execute" ? tool.call : undefined;
  const exitCode = tool.result?.kind === "execute" ? tool.result.exitCode : undefined;
  const output = outputOf(part);
  return (
    <ToolRow
      facts={exitCode === undefined || exitCode === 0 ? [] : [`exit ${exitCode}`]}
      part={part}
      title={part.title ?? command?.command ?? part.toolName}
      tool={tool}
    >
      {command === undefined ? (
        <PlainOutput text={output} />
      ) : (
        <TerminalBlock command={command.command} cwd={command.cwd} output={output} />
      )}
    </ToolRow>
  );
}

function LeftOut({ count }: { count: number | undefined }): ReactNode {
  return count === undefined || count === 0 ? null : (
    <p className={`text-xs ${textMutedOnCanvas}`}>
      {count} more {count === 1 ? "line" : "lines"} not shown
    </p>
  );
}

function DiffBody({ diff }: { diff: AgentStreamDiff }): ReactNode {
  return (
    <>
      {diff.files.map((file, index) => (
        <CodeDiff file={file} key={`${file.path}-${index}`} />
      ))}
      <LeftOut count={diff.omitted} />
    </>
  );
}

function EditPart({ part, tool }: SlotProps): ReactNode {
  const call = tool.call?.kind === "edit" ? tool.call : undefined;
  const diff = (tool.result?.kind === "edit" ? tool.result.diff : undefined) ?? call?.diff;
  return (
    <ToolRow part={part} title={part.title ?? call?.path ?? part.toolName} tool={tool}>
      {diff === undefined ? null : <DiffBody diff={diff} />}
      {diff === undefined || tool.status !== "completed" ? (
        <PlainOutput text={outputOf(part)} />
      ) : null}
    </ToolRow>
  );
}

const TOOL_SLOTS: Partial<Record<AgentStreamToolKind, (props: SlotProps) => ReactNode>> = {
  edit: EditPart,
  execute: ExecutePart,
};

export function ToolSlot({
  children,
  part,
}: {
  children: ReactNode;
  part: ToolPartProps;
}): ReactNode {
  const { tool } = part;
  const Slot = tool === undefined ? undefined : TOOL_SLOTS[tool.kind];
  return Slot === undefined || tool === undefined ? children : <Slot part={part} tool={tool} />;
}
