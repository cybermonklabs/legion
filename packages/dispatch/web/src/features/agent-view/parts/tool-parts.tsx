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
import { callQuestions, type QuestionForm } from "../native-question";
import { CodeDiff } from "./code-diff";
import { SubagentList } from "./subagent-list";
import { TaskCard } from "./task-card";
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

/** What a capped list says of the items its publisher left out. */
function LeftOut({
  count,
  item,
}: {
  count: number | undefined;
  item: readonly [one: string, many: string];
}): ReactNode {
  if (count === undefined || count === 0) return null;
  return (
    <p className={`text-xs ${textMutedOnCanvas}`}>
      {count} more {count === 1 ? item[0] : item[1]} left out
    </p>
  );
}

function QuestionWords({ question }: { question: AgentStreamQuestion }): ReactNode {
  return (
    <>
      <p className="whitespace-pre-wrap [overflow-wrap:anywhere]">{question.question}</p>
      {question.choices.length === 0 ? null : (
        <ul className="list-disc pl-6">
          {question.choices.map((choice, index) => (
            // biome-ignore lint/suspicious/noArrayIndexKey: a choice has no id and may repeat another's words; the question's list never changes order.
            <li key={index}>{choice}</li>
          ))}
        </ul>
      )}
      <LeftOut count={question.omitted} item={["choice", "choices"]} />
    </>
  );
}

/** A form's questions, in its order, and how many more its publisher left out. */
function FormWords({ form }: { form: QuestionForm }): ReactNode {
  return (
    <>
      {form.questions.map((question, index) => (
        // biome-ignore lint/suspicious/noArrayIndexKey: a question has no id and may repeat another's words; the form's list never changes order.
        <QuestionWords key={index} question={question} />
      ))}
      <LeftOut count={form.omitted} item={["question", "questions"]} />
    </>
  );
}

/** A question that waits for the person in the session's own terminal, and how to answer it
 *  from here. `titled` where the call's header does not already say it is a question. */
function QuestionNotice({ form, titled }: { form: QuestionForm; titled: boolean }): ReactNode {
  return (
    <div className="space-y-2 pt-2 pb-1" data-testid="agent-native-question">
      {titled ? <p className="text-xs font-semibold">Question from the agent</p> : null}
      <FormWords form={form} />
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
  readonly title: string | undefined;
  readonly toolCallId: string;
}

/** A call that puts a question to the person (`AgentToolArtifact.question`): while it waits, the
 *  form stands under the header; once answered it is the generic call, its form one press away
 *  where it holds one. */
function QuestionCall({ call, label }: { call: CallProps; label: string }): ReactNode {
  const { argsText, artifact } = call;
  const { view } = artifact;
  const byName = artifact.question?.byName === true;
  const waiting = artifact.question?.waiting === true;
  // An older plugin's form is read from its arguments only while it waits, as before kinds.
  const form = useMemo(
    () => (!byName || waiting ? callQuestions({ argsText, byName, view }) : undefined),
    [argsText, byName, view, waiting]
  );
  return (
    <ToolFallback
      {...call}
      body={
        <>
          {form === undefined || waiting ? null : <FormWords form={form} />}
          <ToolFallbackResult output={artifact.output} />
        </>
      }
      label={label}
      notice={waiting && form !== undefined ? <QuestionNotice form={form} titled={byName} /> : null}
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
      done={artifact.status !== "pending" && artifact.status !== "in_progress"}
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
      <LeftOut count={diff?.omitted} item={["diff line", "diff lines"]} />
      {diff === undefined || artifact.isError ? (
        <ToolFallbackResult output={artifact.output} />
      ) : null}
    </>
  );
}

/** What a subagent call asked for, where no subagent of it is known, each task in a task card
 *  with no state: the call's own status says nothing of its children's, and a page whose server
 *  relays no `subagents` frame never learns one. Then how many tasks its publisher left out, and
 *  what it answered. */
function SubagentBody({ artifact }: { artifact: AgentToolArtifact }): ReactNode {
  const view =
    artifact.subagents === undefined && artifact.view?.kind === "subagent"
      ? artifact.view
      : undefined;
  return (
    <>
      {view === undefined || view.tasks.length === 0 ? null : (
        <div className="flex w-full flex-col gap-2" data-slot="subagent-list">
          {view.tasks.map((task, index) => (
            <TaskCard
              // biome-ignore lint/suspicious/noArrayIndexKey: a task the call asked for has no id until its runtime starts a child for it, and the call's list never changes order.
              key={index}
              subagent={task}
            />
          ))}
        </div>
      )}
      <LeftOut count={view?.omitted} item={["task", "tasks"]} />
      <ToolFallbackResult output={artifact.output} />
    </>
  );
}

/**
 * One call, drawn by its kind (`AgentToolArtifact.kind`), never by its tool's name: the terminal
 * for execute, the diff for edit, the to-do card for plan, the subagents' task cards for
 * subagent, the question for question, and the generic tool view for every other kind and for a
 * call with none. Its header names the kind and then the call's title, or its tool's name where
 * an older publisher sent no title; a call with no kind is headed by its tool's name. The one
 * name read for what to draw is `ask`, an older Oh My Pi plugin's question, which sends no kind
 * (`AgentToolArtifact.question`).
 */
export function ToolPart({
  argsText,
  artifact: raw,
  toolCallId,
  toolName,
}: Pick<ToolCallMessagePartProps, "argsText" | "artifact" | "toolCallId" | "toolName">): ReactNode {
  const artifact = artifactOf(raw);
  const title = artifact.kind === undefined ? artifact.title : (artifact.title ?? toolName);
  const call: CallProps = { argsText, artifact, title, toolCallId };
  if (artifact.question !== undefined) {
    return (
      <QuestionCall
        call={call}
        label={artifact.kind === undefined ? toolName : KIND_WORDS[artifact.kind]}
      />
    );
  }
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
            <>
              {artifact.subagents === undefined ? null : (
                <SubagentList subagents={artifact.subagents} />
              )}
              <LeftOut count={artifact.subagentsOmitted} item={["subagent", "subagents"]} />
            </>
          }
          body={<SubagentBody artifact={artifact} />}
          label={KIND_WORDS.subagent}
        />
      );
    case undefined:
      return <ToolFallback {...call} label={toolName} />;
    default:
      return <ToolFallback {...call} label={KIND_WORDS[artifact.kind]} />;
  }
}
