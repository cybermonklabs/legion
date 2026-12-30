import { type ToolCallMessagePartProps, useAuiState } from "@assistant-ui/react";
import type {
  AgentStreamDiff,
  AgentStreamQuestion,
  AgentStreamToolCallView,
  AgentStreamToolKind,
  AgentStreamToolStatus,
} from "@legion/contracts/agent-stream-tools";
import { createContext, type ReactNode, useContext, useId, useMemo, useState } from "react";

import { DisclosureToggle } from "../../components/DisclosureToggle";
import { ScrollingText } from "../../components/ScrollingText";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { MODE_LABELS } from "../conversation/delivery";
import { type StateLook, SUBAGENT_LOOKS, useNow } from "./ActivityLists";
import { spanWords } from "./activity";
import { joinedChildren, PlanLine, SubagentLines } from "./activity-rows";
import { AgentImagesBlock } from "./agent-images-part";
import { CodeDiff } from "./assistant-ui/code-diff";
import { TerminalBlock } from "./assistant-ui/terminal-block";
import { ToolFallback } from "./assistant-ui/tool-fallback";
import type { ToolFields, ToolThreadPart } from "./conversation";
import { readNativeQuestion } from "./native-question";
import { LiveSubagents, SeenSubagents } from "./subagent-opener";
import { useToolRowOpen } from "./tool-run-store";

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

export const TOOL_RESULT_NAME = "Tool call result";

const preClasses = `max-h-64 overflow-auto rounded-md p-2 text-xs whitespace-pre-wrap ${surfaceMutedBg} ${textMutedOnSurfaceMuted}`;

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
  defaultOpen = false,
  facts = [],
  part,
  title,
  tool,
}: {
  children: ReactNode;
  defaultOpen?: boolean;
  facts?: readonly string[];
  part: ToolPartProps;
  title: string;
  tool: ToolFields;
}): ReactNode {
  const [toggled, setToggled] = useToolRowOpen(part.toolCallId);
  const look = TOOL_STATUS_LOOKS[tool.status];
  const duration = useRunningTime(tool);
  return (
    <ToolFallback
      duration={duration}
      facts={facts}
      kind={tool.kind}
      onOpenChange={setToggled}
      open={toggled ?? defaultOpen}
      status={{
        failed: tool.status === "failed",
        name: tool.status,
        tone: look.tone,
        word: look.word,
      }}
      title={title}
    >
      {children}
      {part.images === undefined ? null : <AgentImagesBlock {...part.images} />}
      <RawArguments argsText={part.argsText} />
    </ToolFallback>
  );
}

function outputOf(part: ToolPartProps): string {
  const { result } = part;
  return typeof result === "string" ? result : result === undefined ? "" : String(result);
}

function PlainOutput({ text }: { text: string }): ReactNode {
  return text === "" ? null : (
    <ScrollingText className={preClasses} name={TOOL_RESULT_NAME} testId="agent-tool-result">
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

function LeftOut({
  count,
  many = "lines",
  one = "line",
}: {
  count: number | undefined;
  many?: string;
  one?: string;
}): ReactNode {
  return count === undefined || count === 0 ? null : (
    <p className={`text-xs ${textMutedOnCanvas}`}>
      {count} more {count === 1 ? one : many} not shown
    </p>
  );
}

function DiffBody({ diff }: { diff: AgentStreamDiff }): ReactNode {
  return (
    <>
      {diff.files.map((file, index) => (
        // biome-ignore lint/suspicious/noArrayIndexKey: a diff can name one path twice, so a file's place is its identity
        <CodeDiff file={file} key={`${file.path}-${index}`} />
      ))}
      <LeftOut count={diff.omitted} />
    </>
  );
}

function changesNoLine(diff: AgentStreamDiff): boolean {
  return diff.files.every((file) =>
    file.hunks.every((hunk) => hunk.lines.every((line) => line.kind === "context"))
  );
}

function EditPart({ part, tool }: SlotProps): ReactNode {
  const call = tool.call?.kind === "edit" ? tool.call : undefined;
  const diff = (tool.result?.kind === "edit" ? tool.result.diff : undefined) ?? call?.diff;
  return (
    <ToolRow part={part} title={part.title ?? call?.path ?? part.toolName} tool={tool}>
      {diff === undefined ? null : <DiffBody diff={diff} />}
      {diff === undefined || changesNoLine(diff) || tool.status !== "completed" ? (
        <PlainOutput text={outputOf(part)} />
      ) : null}
    </ToolRow>
  );
}

interface Fact {
  readonly value: string;
  readonly words: string;
}

function CallFacts({ facts }: { facts: readonly Fact[] }): ReactNode {
  return facts.length === 0 ? null : (
    <ul className="flex flex-wrap gap-x-3 gap-y-1 text-xs" data-testid="agent-tool-facts">
      {facts.map((fact) => (
        <li
          className={`min-w-0 [overflow-wrap:anywhere] ${textSecondaryOnCanvas}`}
          data-testid="agent-tool-fact"
          key={fact.words}
        >
          {fact.words}
        </li>
      ))}
    </ul>
  );
}

function OutputRow({
  facts = [],
  named,
  part,
  tool,
}: SlotProps & { facts?: readonly Fact[]; named?: string | undefined }): ReactNode {
  const title = part.title ?? named ?? part.toolName;
  return (
    <ToolRow part={part} title={title} tool={tool}>
      <CallFacts facts={facts.filter((fact) => fact.value !== title)} />
      <PlainOutput text={outputOf(part)} />
    </ToolRow>
  );
}

function viewOf<Kind extends AgentStreamToolCallView["kind"]>(
  tool: ToolFields,
  kind: Kind
): Extract<AgentStreamToolCallView, { kind: Kind }> | undefined {
  const { call } = tool;
  return call?.kind === kind
    ? (call as Extract<AgentStreamToolCallView, { kind: Kind }>)
    : undefined;
}

function fact(words: string, value = words): Fact {
  return { value, words };
}

function linesWords(line: number | undefined, limit: number | undefined): string | undefined {
  if (line !== undefined && limit !== undefined) return `lines ${line} to ${line + limit - 1}`;
  if (line !== undefined) return `from line ${line}`;
  if (limit !== undefined) return `first ${limit} ${limit === 1 ? "line" : "lines"}`;
  return undefined;
}

function ReadPart({ part, tool }: SlotProps): ReactNode {
  const call = viewOf(tool, "read");
  const lines = linesWords(call?.line, call?.limit);
  const facts =
    call === undefined ? [] : [fact(call.path), ...(lines === undefined ? [] : [fact(lines)])];
  return <OutputRow facts={facts} named={call?.path} part={part} tool={tool} />;
}

function SearchPart({ part, tool }: SlotProps): ReactNode {
  const call = viewOf(tool, "search");
  const facts =
    call === undefined
      ? []
      : [
          fact(`for ${call.query}`, call.query),
          ...(call.path === undefined ? [] : [fact(`in ${call.path}`, call.path)]),
        ];
  return <OutputRow facts={facts} named={call?.query} part={part} tool={tool} />;
}

function FetchPart({ part, tool }: SlotProps): ReactNode {
  const call = viewOf(tool, "fetch");
  const facts = [
    ...(call?.url === undefined ? [] : [fact(call.url)]),
    ...(call?.query === undefined ? [] : [fact(`for ${call.query}`, call.query)]),
  ];
  return <OutputRow facts={facts} named={call?.url ?? call?.query} part={part} tool={tool} />;
}

export const QUESTION_TITLE = "Question from the agent";

function QuestionWords({ question }: { question: AgentStreamQuestion }): ReactNode {
  return (
    <div className="space-y-1" data-testid="agent-question">
      <p className="whitespace-pre-wrap [overflow-wrap:anywhere]">{question.question}</p>
      {question.multiple === undefined ? null : (
        <p className={`text-xs ${textSecondaryOnCanvas}`}>
          {question.multiple ? "Choose one or more" : "Choose one"}
        </p>
      )}
      {question.choices.length === 0 ? null : (
        <ul className="list-disc ps-4">
          {question.choices.map((choice, index) => (
            // biome-ignore lint/suspicious/noArrayIndexKey: a form can offer one choice twice, so a choice's place is its identity
            <li className="[overflow-wrap:anywhere]" key={`${index}-${choice}`}>
              {choice}
            </li>
          ))}
        </ul>
      )}
      <LeftOut count={question.omitted} many="choices" one="choice" />
    </div>
  );
}

function QuestionPart({ part, tool }: SlotProps): ReactNode {
  const call = viewOf(tool, "question");
  const waiting = tool.status === "pending" || tool.status === "in_progress";
  return (
    <ToolRow defaultOpen={waiting} part={part} title={QUESTION_TITLE} tool={tool}>
      {call === undefined ? null : (
        <>
          {[call.question, ...(call.more ?? [])].map((question, index) => (
            // biome-ignore lint/suspicious/noArrayIndexKey: a form can ask one question twice, so a question's place is its identity
            <QuestionWords key={`${index}-${question.question}`} question={question} />
          ))}
          <LeftOut count={call.omitted} many="questions" one="question" />
        </>
      )}
      <PlainOutput text={outputOf(part)} />
    </ToolRow>
  );
}

function PlanPart({ part, tool }: SlotProps): ReactNode {
  const shown = tool.result?.kind === "plan" ? tool.result : undefined;
  return shown?.changes === undefined ? (
    <PlainPart part={part} tool={tool} />
  ) : (
    <PlanLine
      changes={shown.changes}
      omitted={shown.changesOmitted}
      status={tool.status}
      toolCallId={part.toolCallId}
    />
  );
}

function SubagentPart({ part, tool }: SlotProps): ReactNode {
  const live = useContext(LiveSubagents);
  const sent = tool.result?.kind === "subagent" ? tool.result : undefined;
  const seen = useContext(SeenSubagents);
  const subagents = useMemo(
    () => joinedChildren(sent?.children ?? [], live, seen, part.toolCallId),
    [live, part.toolCallId, seen, sent]
  );
  const added = subagents.length - (sent?.children.length ?? 0);
  const omitted = Math.max(0, (sent?.omitted ?? 0) - added);
  if (subagents.length === 0 && omitted === 0) return <PlainPart part={part} tool={tool} />;
  const text = outputOf(part);
  return (
    <SubagentLines
      omitted={omitted}
      status={tool.status}
      subagents={subagents}
      toolCallId={part.toolCallId}
      toolName={part.toolName}
    >
      {text === "" ? undefined : <PlainOutput text={text} />}
    </SubagentLines>
  );
}

const TOOL_SLOTS: Partial<Record<AgentStreamToolKind, (props: SlotProps) => ReactNode>> = {
  edit: EditPart,
  execute: ExecutePart,
  fetch: FetchPart,
  other: PlainPart,
  plan: PlanPart,
  question: QuestionPart,
  read: ReadPart,
  search: SearchPart,
  subagent: SubagentPart,
};

export const ThreadTakesReplies = createContext(true);

function PlainPart({ part, tool }: SlotProps): ReactNode {
  const replies = useContext(ThreadTakesReplies);
  const asking = useAuiState(
    (state) =>
      !tool.kindSent &&
      part.toolName === "ask" &&
      part.result === undefined &&
      state.message.status?.type !== "running"
  );
  const question = useMemo(
    () => (asking ? readNativeQuestion(part.argsText) : undefined),
    [asking, part.argsText]
  );
  return (
    <ToolRow
      defaultOpen={question !== undefined}
      part={part}
      title={question === undefined ? (part.title ?? part.toolName) : QUESTION_TITLE}
      tool={tool}
    >
      {question === undefined ? (
        <PlainOutput text={outputOf(part)} />
      ) : (
        <div className="space-y-2" data-testid="agent-native-question">
          <p className="whitespace-pre-wrap [overflow-wrap:anywhere]">{question}</p>
          <p className={`text-xs ${textSecondaryOnCanvas}`}>
            {replies ? (
              <>
                Reply in the message box with Delivery mode set to{" "}
                <strong>{MODE_LABELS.steer}</strong>. If this question stays here after your message
                is sent, the form is still open, and the agent reads your message only once the form
                is answered or closed where the session runs.
              </>
            ) : (
              "This question is answered only where the session runs."
            )}
          </p>
        </div>
      )}
    </ToolRow>
  );
}

export function ToolPart(part: ToolPartProps): ReactNode {
  const tool = part.tool ?? {
    kindSent: false,
    status: part.result === undefined ? "in_progress" : part.isError ? "failed" : "completed",
  };
  const Slot = (tool.kind === undefined ? undefined : TOOL_SLOTS[tool.kind]) ?? PlainPart;
  return <Slot part={part} tool={tool} />;
}
