import {
  type MessagePrimitive,
  type ToolCallMessagePartProps,
  useAuiState,
} from "@assistant-ui/react";
import type {
  AgentStreamQuestion,
  AgentStreamToolKind,
  AgentStreamToolStatus,
} from "@legion/contracts";
import { type ReactNode, useMemo } from "react";

import { textMutedOnCanvas } from "../../../theme/classes";
import { textSecondaryOnCanvas } from "../../../theme/shell-classes";
import { MODE_LABELS } from "../../conversation/delivery";
import type { AgentToolArtifact } from "../conversation";
import { callQuestion } from "../native-question";
import { CodeDiff } from "./code-diff";
import { SubagentList } from "./subagent-list";
import { TerminalBlock } from "./terminal-block";
import { TodoList } from "./todo-list";
import { TOOL_STATUS_WORDS, ToolFallback, ToolFallbackResult } from "./tool-fallback";
import { ToolGroup } from "./tool-group";

/** What each kind is called in a call's header and in a run of calls. */
export const KIND_WORDS: Readonly<Record<AgentStreamToolKind, string>> = {
  edit: "Edit",
  execute: "Run",
  fetch: "Fetch",
  other: "Tool",
  plan: "To-do list",
  question: "Question from the agent",
  read: "Read",
  search: "Search",
  subagent: "Subagents",
};

/** What a part that `toThreadMessages` did not make carries: no kind and no status known. */
const NO_ARTIFACT: AgentToolArtifact = Object.freeze({ isError: false, status: "pending" });

/** A call's artifact: `toThreadMessages` writes every call's as an `AgentToolArtifact`. */
function artifactOf(artifact: unknown): AgentToolArtifact {
  return (artifact as AgentToolArtifact | undefined) ?? NO_ARTIFACT;
}

/** The kinds whose consecutive calls fold into one run. A to-do list, the subagents a call
 *  starts and a question waiting for the person each stay in view on their own. */
const RUN_KINDS = ["read", "edit", "search", "execute", "fetch", "other"] as const;

type ToolRunKey = `group-${(typeof RUN_KINDS)[number]}`;

/** `MessagePrimitive.GroupedParts`' grouping: consecutive calls of one kind of `RUN_KINDS` form a
 *  run, and every other part stands on its own. */
export const groupToolRuns: MessagePrimitive.GroupedParts.Props<ToolRunKey>["groupBy"] = (part) => {
  if (part.type !== "tool-call") return null;
  const { kind } = artifactOf(part.artifact);
  const run = RUN_KINDS.find((known) => known === kind);
  return run === undefined ? null : [`group-${run}`];
};

export function isToolRun(part: {
  readonly type: string;
}): part is MessagePrimitive.GroupedParts.GroupPart<ToolRunKey> {
  return RUN_KINDS.some((kind) => part.type === `group-${kind}`);
}

/** The order a run's statuses are counted in. */
const SUMMARY_ORDER: readonly AgentStreamToolStatus[] = [
  "failed",
  "in_progress",
  "pending",
  "incomplete",
  "completed",
];

/** A run of calls of one kind (`groupToolRuns`): `Read ×4` and how many of them stand in each
 *  status, in words. */
export function ToolRun({
  children,
  group,
}: {
  children: ReactNode;
  group: MessagePrimitive.GroupedParts.GroupPart<ToolRunKey>;
}): ReactNode {
  const kind = RUN_KINDS.find((known) => group.type === `group-${known}`) ?? "other";
  // One string, for `useAuiState`'s `Object.is`: the run's statuses in its order.
  const statuses = useAuiState((state) =>
    group.indices
      .map((index) => {
        const part = state.message.parts[index];
        return part?.type === "tool-call" ? artifactOf(part.artifact).status : "pending";
      })
      .join(" ")
  );
  const counted = statuses.split(" ");
  const summary = SUMMARY_ORDER.flatMap((status) => {
    const count = counted.filter((each) => each === status).length;
    return count === 0 ? [] : [`${count} ${TOOL_STATUS_WORDS[status]}`];
  }).join(" · ");
  return (
    <ToolGroup
      count={group.indices.length}
      label={`${KIND_WORDS[kind]} ×${group.indices.length}`}
      summary={summary}
    >
      {children}
    </ToolGroup>
  );
}

function QuestionWords({ question }: { question: AgentStreamQuestion }): ReactNode {
  return (
    <>
      <p className="whitespace-pre-wrap [overflow-wrap:anywhere]">{question.question}</p>
      {question.choices.length === 0 ? null : (
        <ul className="list-disc pl-6">
          {question.choices.map((choice, index) => (
            <li key={index}>{choice}</li>
          ))}
        </ul>
      )}
    </>
  );
}

/** A question that waits for the person in the session's own terminal, and how to answer it
 *  from here. `titled` where the call's header does not already say it is a question. */
function QuestionNotice({
  question,
  titled,
}: {
  question: AgentStreamQuestion;
  titled: boolean;
}): ReactNode {
  return (
    <div className="space-y-2 pt-2 pb-1" data-testid="agent-native-question">
      {titled ? <p className="text-xs font-semibold">Question from the agent</p> : null}
      <QuestionWords question={question} />
      <p className={`text-xs ${textSecondaryOnCanvas}`}>
        Reply in the message box with Delivery mode set to <strong>{MODE_LABELS.steer}</strong>. If
        this question stays here after your message is sent, the form is still open, and the agent
        reads your message only once the form is answered or closed where the session runs.
      </p>
    </div>
  );
}

interface CallProps {
  readonly argsText: string;
  readonly artifact: AgentToolArtifact;
  readonly toolCallId: string;
}

/** A `question` call, or an older Oh My Pi plugin's `ask` call, which sends no kind: while it
 *  waits, the question stands under the header; once answered it is the generic call, its
 *  question one press away where its view holds one. */
function QuestionCall({
  call,
  label,
  toolName,
  waiting,
}: {
  call: CallProps;
  label: string;
  toolName: string;
  waiting: boolean;
}): ReactNode {
  const { argsText, artifact } = call;
  const { kind, view } = artifact;
  const kinded = kind === "question";
  // An older plugin's form is read from its arguments only while it waits, as before kinds.
  const question = useMemo(
    () =>
      kinded || waiting
        ? callQuestion({ argsText, artifact: { kind, view }, toolName })
        : undefined,
    [argsText, kind, kinded, toolName, view, waiting]
  );
  return (
    <ToolFallback
      {...call}
      body={
        <>
          {question === undefined || waiting ? null : <QuestionWords question={question} />}
          <ToolFallbackResult output={artifact.output} />
        </>
      }
      label={label}
      notice={
        waiting && question !== undefined ? (
          <QuestionNotice question={question} titled={!kinded} />
        ) : null
      }
    />
  );
}

/** What an execute call ran and printed, with its exit code once it ended. */
function ExecuteBody({ artifact }: { artifact: AgentToolArtifact }): ReactNode {
  const view = artifact.view?.kind === "execute" ? artifact.view : undefined;
  const result = artifact.resultView?.kind === "execute" ? artifact.resultView : undefined;
  return (
    <TerminalBlock
      command={view?.command}
      cwd={view?.cwd}
      done={artifact.output !== undefined || artifact.status === "incomplete"}
      exitCode={result?.exitCode}
      output={artifact.output}
    />
  );
}

/** An edit's diff, the applied one from its result, else the one its arguments ask for, and what
 *  the tool answered where it applied none or failed. */
function EditBody({ artifact }: { artifact: AgentToolArtifact }): ReactNode {
  const diff =
    artifact.resultView?.kind === "edit"
      ? artifact.resultView.diff
      : artifact.view?.kind === "edit"
        ? artifact.view.diff
        : undefined;
  return (
    <>
      {diff?.files.map((file) => (
        <CodeDiff file={file} key={file.path} />
      ))}
      {diff?.omitted === undefined ? null : (
        <p className={`text-xs ${textMutedOnCanvas}`}>
          {diff.omitted} more diff {diff.omitted === 1 ? "line" : "lines"} left out
        </p>
      )}
      {diff === undefined || artifact.isError ? (
        <ToolFallbackResult output={artifact.output} />
      ) : null}
    </>
  );
}

/** What a subagent call asked for, where no subagent of it is known yet, and what it answered. */
function SubagentBody({ artifact }: { artifact: AgentToolArtifact }): ReactNode {
  const tasks =
    artifact.subagents === undefined && artifact.view?.kind === "subagent"
      ? artifact.view.tasks
      : [];
  return (
    <>
      {tasks.length === 0 ? null : (
        <ul className="flex flex-col gap-1 text-xs">
          {tasks.map((task, index) => (
            <li key={index}>
              {task.title}
              {task.agent === undefined ? null : (
                <span className={textMutedOnCanvas}> · {task.agent}</span>
              )}
            </li>
          ))}
        </ul>
      )}
      <ToolFallbackResult output={artifact.output} />
    </>
  );
}

/**
 * One call, drawn by its kind (`AgentToolArtifact.kind`), never by its tool's name: the terminal
 * for execute, the diff for edit, the to-do card for plan, the subagents' task cards for
 * subagent, the question for question, and the generic tool view for every other kind and for a
 * call with none. The one name read is `ask`, an older Oh My Pi plugin's question, which sends no
 * kind.
 */
export function ToolPart({
  argsText,
  artifact: raw,
  toolCallId,
  toolName,
}: Pick<ToolCallMessagePartProps, "argsText" | "artifact" | "toolCallId" | "toolName">): ReactNode {
  const artifact = artifactOf(raw);
  const streaming = useAuiState((state) => state.message.status?.type === "running");
  const call: CallProps = { argsText, artifact, toolCallId };
  const waiting =
    !streaming && (artifact.status === "pending" || artifact.status === "in_progress");
  switch (artifact.kind) {
    case "execute":
      return (
        <ToolFallback
          {...call}
          body={<ExecuteBody artifact={artifact} />}
          label={KIND_WORDS.execute}
        />
      );
    case "edit":
      return (
        <ToolFallback {...call} body={<EditBody artifact={artifact} />} label={KIND_WORDS.edit} />
      );
    case "plan": {
      const plan =
        artifact.resultView?.kind === "plan"
          ? artifact.resultView.plan
          : artifact.view?.kind === "plan"
            ? artifact.view.plan
            : undefined;
      return (
        <ToolFallback
          {...call}
          body={plan === undefined ? undefined : <TodoList plan={plan} />}
          defaultOpen={plan !== undefined}
          label={KIND_WORDS.plan}
        />
      );
    }
    case "subagent":
      return (
        <ToolFallback
          {...call}
          after={
            artifact.subagents === undefined ? null : (
              <SubagentList subagents={artifact.subagents} />
            )
          }
          body={<SubagentBody artifact={artifact} />}
          label={KIND_WORDS.subagent}
        />
      );
    case "question":
      return (
        <QuestionCall
          call={call}
          label={KIND_WORDS.question}
          toolName={toolName}
          waiting={waiting}
        />
      );
    case undefined:
      return toolName === "ask" ? (
        <QuestionCall call={call} label={toolName} toolName={toolName} waiting={waiting} />
      ) : (
        <ToolFallback {...call} label={toolName} />
      );
    default:
      return <ToolFallback {...call} label={KIND_WORDS[artifact.kind]} />;
  }
}
