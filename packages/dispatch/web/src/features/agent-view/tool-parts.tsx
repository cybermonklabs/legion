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
import { AgentImagesBlock } from "./agent-images-part";
import { CodeDiff } from "./assistant-ui/code-diff";
import { TerminalBlock } from "./assistant-ui/terminal-block";
import { ToolFallback } from "./assistant-ui/tool-fallback";
import type { ToolFields, ToolThreadPart } from "./conversation";
import { readNativeQuestion } from "./native-question";

export type ToolPartProps = ToolCallMessagePartProps &
  Pick<ToolThreadPart, "ended" | "images" | "title" | "tool">;

type RowFacts = Pick<ToolFields, "endedAt" | "startedAt" | "status"> & {
  readonly kind?: AgentStreamToolKind;
};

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

function useRunningTime(tool: RowFacts): string | undefined {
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
  tool: RowFacts;
}): ReactNode {
  const look = TOOL_STATUS_LOOKS[tool.status];
  const duration = useRunningTime(tool);
  return (
    <ToolFallback
      defaultOpen={defaultOpen}
      duration={duration}
      facts={facts}
      icon={<KindMark kind={tool.kind} />}
      kind={tool.kind}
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
          ...(call.path === undefined ? [] : [fact(`in ${call.path}`)]),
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

function OtherPart({ part, tool }: SlotProps): ReactNode {
  return <OutputRow part={part} tool={tool} />;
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
        <ul className="list-disc ps-5">
          {question.choices.map((choice, index) => (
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
            <QuestionWords key={`${index}-${question.question}`} question={question} />
          ))}
          <LeftOut count={call.omitted} many="questions" one="question" />
        </>
      )}
      <PlainOutput text={outputOf(part)} />
    </ToolRow>
  );
}

const TOOL_SLOTS: Partial<Record<AgentStreamToolKind, (props: SlotProps) => ReactNode>> = {
  edit: EditPart,
  execute: ExecutePart,
  fetch: FetchPart,
  other: OtherPart,
  question: QuestionPart,
  read: ReadPart,
  search: SearchPart,
};

export const ThreadTakesReplies = createContext(true);

function KindlessPart({ part }: { part: ToolPartProps }): ReactNode {
  const replies = useContext(ThreadTakesReplies);
  const asking = useAuiState(
    (state) =>
      part.toolName === "ask" &&
      part.result === undefined &&
      state.message.status?.type !== "running"
  );
  const question = useMemo(
    () => (asking ? readNativeQuestion(part.argsText) : undefined),
    [asking, part.argsText]
  );
  const status: AgentStreamToolStatus =
    part.result === undefined
      ? "in_progress"
      : (part.ended ?? (part.isError === true ? "failed" : "completed"));
  if (question !== undefined) {
    return (
      <ToolRow defaultOpen part={part} title={QUESTION_TITLE} tool={{ status }}>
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
      </ToolRow>
    );
  }
  return (
    <ToolRow part={part} title={part.title ?? part.toolName} tool={{ status }}>
      <PlainOutput text={outputOf(part)} />
    </ToolRow>
  );
}

export function ToolPart(part: ToolPartProps): ReactNode {
  const { tool } = part;
  if (tool === undefined) return <KindlessPart part={part} />;
  const Slot = TOOL_SLOTS[tool.kind] ?? OtherPart;
  return <Slot part={part} tool={tool} />;
}
