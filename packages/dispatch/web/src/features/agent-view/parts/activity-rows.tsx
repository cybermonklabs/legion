import type { AgentStreamPlanChange, AgentStreamToolCallView } from "@legion/contracts";
import { Row } from "@legion/design/compositions";
import { type ReactNode, useContext, useId, useState } from "react";

import { DisclosureToggle } from "../../../components/DisclosureToggle";
import { TruncatedText } from "../../../components/TruncatedText";
import { textMutedOnCanvas } from "../../../theme/classes";
import { dangerText, textSecondaryOnCanvas } from "../../../theme/shell-classes";
import { isPlainClick } from "../../refs/picture-lightbox";
import type { AgentToolArtifact, CallChild } from "../conversation";
import { progressWords, SUBAGENT_STATE_WORDS } from "../plan-subagents";
import { AgentReadsContext } from "./agent-reads";
import { KindIcon } from "./kind-icon";
import { LeftOut, leftOutWords } from "./left-out";
import { PLAN_STATUS_WORDS, TOOL_STATUS_WORDS } from "./status-words";
import { SubagentState } from "./subagent-state";
import { ToolFallbackOpened } from "./tool-fallback";
import { keyedByWords } from "./word-keys";

interface CallProps {
  readonly argsText: string;
  readonly artifact: AgentToolArtifact;
  readonly toolCallId: string;
}

export function planChangeWords(
  changes: readonly AgentStreamPlanChange[],
  omitted: number | undefined
): string {
  const more =
    omitted === undefined || omitted === 0
      ? ""
      : ` · ${omitted} more ${omitted === 1 ? "change" : "changes"}`;
  if (changes.length === 0) return `No change${more}`;
  if (changes.every((change) => change.from === undefined && change.to !== undefined)) {
    const count = changes.length + (omitted ?? 0);
    return `Created ${count} ${count === 1 ? "task" : "tasks"}`;
  }
  const said = changes.map(({ content, from, to }) => {
    if (to === undefined) return `"${content}" removed`;
    if (from === undefined) return `"${content}" added`;
    return `"${content}" ${PLAN_STATUS_WORDS[to]}`;
  });
  return `${said.join(" · ")}${more}`;
}

export function planRowWords(artifact: AgentToolArtifact): string {
  const result = artifact.resultView?.kind === "plan" ? artifact.resultView : undefined;
  if (result?.changes !== undefined) return planChangeWords(result.changes, result.changesOmitted);
  const plan = result?.plan ?? (artifact.view?.kind === "plan" ? artifact.view.plan : undefined);
  if (plan === undefined) return TOOL_STATUS_WORDS[artifact.status];
  return plan.entries.length === 0 ? "No tasks" : progressWords(plan);
}

function CallRowRoot({
  artifact,
  children,
  toolCallId,
}: {
  artifact: AgentToolArtifact;
  children: ReactNode;
  toolCallId: string;
}): ReactNode {
  return (
    <div
      className="my-1 min-w-0"
      data-kind={artifact.kind}
      data-status={artifact.status}
      data-testid="agent-tool-call"
      data-tool-call-id={toolCallId}
    >
      {children}
    </div>
  );
}

interface ResultFold {
  readonly flip: () => void;
  readonly id: string;
  readonly open: boolean;
}

function useResultFold(): ResultFold {
  const [open, setOpen] = useState(false);
  const id = useId();
  return { flip: () => setOpen((shown) => !shown), id, open };
}

function ResultToggle({ fold }: { fold: ResultFold }): ReactNode {
  return (
    <DisclosureToggle
      controls={fold.open ? fold.id : undefined}
      expanded={fold.open}
      label="result"
      onToggle={fold.flip}
      testId="agent-tool-result-toggle"
    />
  );
}

function OpenedResult({ call, fold }: { call: CallProps; fold: ResultFold }): ReactNode {
  return fold.open ? (
    <ToolFallbackOpened argsText={call.argsText} artifact={call.artifact} id={fold.id} />
  ) : null;
}

export function PlanRow(call: CallProps): ReactNode {
  const { artifact, toolCallId } = call;
  const fold = useResultFold();
  const words = planRowWords(artifact);
  return (
    <CallRowRoot artifact={artifact} toolCallId={toolCallId}>
      <div
        className={`flex min-h-11 flex-wrap items-center gap-x-2 text-xs ${textSecondaryOnCanvas}`}
        data-testid="agent-plan-row"
      >
        <KindIcon kind="plan" />
        <span className="shrink-0">
          <span className="font-semibold">To-do</span> ·
        </span>{" "}
        {artifact.status === "failed" ? (
          <>
            <span className={`shrink-0 ${dangerText}`}>{TOOL_STATUS_WORDS.failed}</span>{" "}
            <ResultToggle fold={fold} />
          </>
        ) : (
          <TruncatedText className="min-w-0 flex-1" title={words}>
            {words}
          </TruncatedText>
        )}
      </div>
      <OpenedResult call={call} fold={fold} />
    </CallRowRoot>
  );
}

interface AskedTask {
  readonly title: string;
  readonly agent?: string;
}

function AgentName({ agent }: { agent: string | undefined }): ReactNode {
  return agent === undefined ? null : (
    <>
      <span className={`max-w-1/3 shrink-0 truncate text-xs ${textMutedOnCanvas}`}>
        {agent}
      </span>{" "}
    </>
  );
}

export function SubagentFacts({ child }: { child: CallChild }): ReactNode {
  return (
    <>
      <AgentName agent={child.agent} />
      <SubagentState state={child.state} />
    </>
  );
}

const NO_TRANSCRIPT = "no transcript recorded";

export function SubagentOpener({
  activity,
  child,
  children,
  onOpen,
}: {
  activity?: string | undefined;
  child: CallChild;
  children: ReactNode;
  onOpen: ((child: CallChild) => void) | undefined;
}): ReactNode {
  const open = child.transcript === undefined ? undefined : onOpen;
  return (
    <Row
      href={open === undefined ? undefined : `#subagent-${encodeURIComponent(child.id)}`}
      onNavigate={
        open === undefined
          ? undefined
          : (event) => {
              if (!isPlainClick(event.nativeEvent)) return;
              event.preventDefault();
              open(child);
            }
      }
      title={child.title}
      words={children}
    >
      {activity === undefined ? null : (
        <>
          {" "}
          <TruncatedText
            className={`block w-full min-w-0 text-xs ${textMutedOnCanvas}`}
            title={activity}
          >
            {activity}
          </TruncatedText>
        </>
      )}
      {open === undefined ? (
        <>
          {" "}
          <p className={`text-xs ${textMutedOnCanvas}`}>{NO_TRANSCRIPT}</p>
        </>
      ) : null}
    </Row>
  );
}

const SUBAGENT = "Subagent";

function SubagentHeading(): ReactNode {
  return (
    <>
      <KindIcon kind="subagent" />
      <span className="shrink-0 font-semibold">{SUBAGENT}</span>
    </>
  );
}

function SubagentRow({ child, children }: { child: CallChild; children?: ReactNode }): ReactNode {
  const reads = useContext(AgentReadsContext);
  return (
    <div
      className={`min-w-0 ${textSecondaryOnCanvas}`}
      data-state={child.state}
      data-subagent-id={child.id}
      data-testid="agent-subagent-row"
    >
      <SubagentOpener child={child} onOpen={reads?.openSubagent}>
        <SubagentHeading /> <SubagentFacts child={child} />
        {children === undefined ? null : <> {children}</>}
      </SubagentOpener>
    </div>
  );
}

function AskedTaskRow({ children, task }: { children?: ReactNode; task: AskedTask }): ReactNode {
  return (
    <div className={`min-w-0 ${textSecondaryOnCanvas}`} data-testid="agent-subagent-row">
      <Row
        title={task.title}
        words={
          <>
            <SubagentHeading /> <AgentName agent={task.agent} />
            {children}
          </>
        }
      />
    </div>
  );
}

type SubagentView = Extract<AgentStreamToolCallView, { kind: "subagent" }>;

function askedTasks(artifact: AgentToolArtifact): SubagentView | undefined {
  return artifact.children === undefined &&
    artifact.childrenOmitted === undefined &&
    artifact.view?.kind === "subagent" &&
    artifact.status !== "failed" &&
    artifact.status !== "incomplete"
    ? artifact.view
    : undefined;
}

export interface SubagentRows {
  readonly asked: boolean;
  readonly listed: readonly (readonly [key: string, each: CallChild | AskedTask])[];
  readonly omitted: number;
}

export function subagentRows(artifact: AgentToolArtifact): SubagentRows {
  const asked = askedTasks(artifact);
  return {
    asked: asked !== undefined,
    listed: [
      ...(artifact.children ?? []).map((child): [string, CallChild] => [child.id, child]),
      ...keyedByWords(asked?.tasks ?? [], (task) => task.title),
    ],
    omitted: artifact.childrenOmitted ?? asked?.omitted ?? 0,
  };
}

function subagentRowWords(each: CallChild | AskedTask, opens: boolean): string {
  return [
    SUBAGENT,
    each.title,
    ...(each.agent === undefined ? [] : [each.agent]),
    ...("state" in each ? [SUBAGENT_STATE_WORDS[each.state]] : []),
    ...("id" in each && (each.transcript === undefined || !opens) ? [NO_TRANSCRIPT] : []),
  ].join(" ");
}

function rowItem(asked: boolean): readonly [one: string, many: string] {
  return asked ? ["task", "tasks"] : ["subagent", "subagents"];
}

export function subagentCallWords(
  toolName: string,
  { asked, listed, omitted }: SubagentRows,
  opens: boolean
): string {
  const named = listed.map(([, each]) => subagentRowWords(each, opens));
  if (listed.length === 1 && omitted === 0) return named.join("");
  const count = listed.length + omitted;
  return [
    `${toolName} · ${asked ? "asks for" : "started"} ${count} ${count === 1 ? "subagent" : "subagents"}`,
    ...named,
    ...(omitted === 0 ? [] : [leftOutWords(omitted, rowItem(asked))]),
  ].join(" · ");
}

export function SubagentCall({
  call,
  rows: { asked, listed, omitted },
  toolName,
}: {
  call: CallProps;
  rows: SubagentRows;
  toolName: string;
}): ReactNode {
  const { artifact, toolCallId } = call;
  const fold = useResultFold();
  const rows = listed.length;
  const row = (after: ReactNode) => (key: string, each: CallChild | AskedTask) =>
    "id" in each ? (
      <SubagentRow child={each} key={key}>
        {after}
      </SubagentRow>
    ) : (
      <AskedTaskRow key={key} task={each}>
        {after}
      </AskedTaskRow>
    );
  const [only] = listed;
  if (only !== undefined && rows === 1 && omitted === 0) {
    return (
      <CallRowRoot artifact={artifact} toolCallId={toolCallId}>
        {row(<ResultToggle fold={fold} />)(...only)}
        <OpenedResult call={call} fold={fold} />
      </CallRowRoot>
    );
  }
  const count = rows + omitted;
  return (
    <CallRowRoot artifact={artifact} toolCallId={toolCallId}>
      <div
        className={`flex min-h-11 flex-wrap items-center gap-x-2 text-xs ${textSecondaryOnCanvas}`}
        data-testid="agent-subagent-call"
      >
        <KindIcon kind="subagent" />
        <span className="min-w-0">
          <span className="font-semibold">{toolName}</span> · {asked ? "asks for" : "started"}{" "}
          {count} {count === 1 ? "subagent" : "subagents"}
        </span>{" "}
        {artifact.status === "failed" ? (
          <>
            <span className={`shrink-0 ${dangerText}`}>{TOOL_STATUS_WORDS.failed}</span>{" "}
          </>
        ) : null}
        <ResultToggle fold={fold} />
      </div>
      <OpenedResult call={call} fold={fold} />
      <div className={`flex flex-col ${ROW_WORDS_INDENT}`}>
        {listed.map((entry) => row(undefined)(...entry))}
        <LeftOut count={omitted} item={rowItem(asked)} />
      </div>
    </CallRowRoot>
  );
}

export const ROW_WORDS_INDENT = "pl-6";
export const CALL_BOX_WORDS_INDENT = `ml-3 ${ROW_WORDS_INDENT}`;
