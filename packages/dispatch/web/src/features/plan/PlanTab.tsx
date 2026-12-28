import { parseBlockPointerValue } from "@legion/contracts/dispatch-block-ref";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";

import { artifactBlocksQuery, referenceTargetsQuery } from "../../api/queries";
import type { Artifact, ArtifactBlock, ReferenceTarget } from "../../api/types";
import { EmptyState } from "../../components/EmptyState";
import { textMutedOnCanvas } from "../../theme/classes";
import { card, dangerText, textMutedOnSurface } from "../../theme/shell-classes";
import { ReplacingUploadNote } from "../artifacts/ArtifactUpload";
import { ApprovalChip } from "../doc/ApprovalChip";
import type { RoleDocumentTabProps } from "../issue-page/role-document-tab";
import { withBlock } from "../refs/block-reference";
import { postDeletion } from "../refs/post-marks";
import { BlockReferences } from "../refs/ReferencedBy";
import { ReferenceLink } from "../refs/ReferenceLink";
import { EVENT_FRESH, useReferenceHeadline, useReferenceLabel } from "../refs/reference-target";
import { buildDispatchReference, documentRoute, parseNodeReference } from "../refs/routes";
import { PlanRunCards } from "../steps/PlanRunCards";

function pointers(block: ArtifactBlock, name: string): readonly string[] {
  const value = block.attributes?.find((attribute) => attribute.name === name)?.value;
  return typeof value === "string" ? (parseBlockPointerValue(value) ?? []) : [];
}

function BlockLink({
  reference,
  target,
}: {
  reference: string;
  target: ReferenceTarget | undefined;
}): ReactNode {
  const route = parseNodeReference(reference);
  const pinned = route !== undefined && "block" in route && route.block?.pin !== undefined;
  const present = target?.gone ? undefined : target;
  const headline = useReferenceHeadline(
    route,
    pinned ? target?.pin?.text_tree : present?.text_tree,
    pinned ? target?.pin?.text : present?.name
  );
  const { text } = useReferenceLabel(
    route,
    {
      cited: undefined,
      deleted: postDeletion(target),
      edited: target?.edited_at ?? null,
      missing: target?.gone ?? false,
      refused: false,
      title: headline?.text,
    },
    true
  );
  return <ReferenceLink label={text} reference={reference} />;
}

function Pointers({
  label,
  references,
  targets,
  testId,
}: {
  label: string;
  references: readonly string[];
  targets: ReadonlyMap<string, ReferenceTarget>;
  testId: string;
}): ReactNode {
  return (
    <div className="flex flex-wrap items-baseline gap-x-2 gap-y-1" data-testid={testId}>
      <span className={`text-xs font-medium ${textMutedOnSurface}`}>{label}</span>
      {references.length === 0 ? (
        <span className={`text-sm ${textMutedOnSurface}`}>none</span>
      ) : (
        references.map((reference) => (
          <BlockLink key={reference} reference={reference} target={targets.get(reference)} />
        ))
      )}
    </div>
  );
}

function Task({
  recordedNeeds,
  task,
  runs,
  targets,
}: {
  recordedNeeds: boolean;
  task: PlanTask;
  runs: ReactNode;
  targets: ReadonlyMap<string, ReferenceTarget>;
}): ReactNode {
  return (
    <li
      className={`space-y-2 rounded-lg p-3 ${card}`}
      data-plan-task={task.id}
      data-testid="plan-task"
    >
      <BlockLink reference={task.reference} target={targets.get(task.reference)} />
      <Pointers
        label="Serves"
        references={task.serves}
        targets={targets}
        testId="plan-task-serves"
      />
      {task.needs.length > 0 || !recordedNeeds ? (
        <Pointers
          label="Needs"
          references={task.needs}
          targets={targets}
          testId="plan-task-needs"
        />
      ) : null}
      <BlockReferences reference={task.reference} />
      {runs}
    </li>
  );
}

interface PlanTask {
  readonly id: string;
  readonly reference: string;
  readonly serves: readonly string[];
  readonly needs: readonly string[];
}

function PlanTasks({
  active,
  artifact,
  documentPending = false,
  issueKey,
  markEmpty,
}: {
  active: boolean;
  artifact: Artifact | undefined;
  documentPending?: boolean;
  issueKey: string;
  markEmpty: boolean;
}): ReactNode {
  const blocks = useQuery({
    ...artifactBlocksQuery(artifact?.id ?? ""),
    enabled: artifact !== undefined,
  });
  const data = blocks.isError ? undefined : blocks.data;
  const tasks = useMemo<readonly PlanTask[]>(() => {
    if (data === undefined || artifact === undefined) return [];
    const document = documentRoute(artifact);
    return data
      .filter((block) => block.type === "plan_task")
      .flatMap((block) => {
        const route = withBlock(document, block.id);
        return route === undefined
          ? []
          : [
              {
                id: block.id,
                reference: buildDispatchReference(route),
                serves: pointers(block, "serves"),
                needs: pointers(block, "needs"),
              },
            ];
      });
  }, [artifact, data]);
  const taskIds = useMemo(() => tasks.map(({ id }) => id), [tasks]);
  const names = useMemo(() => {
    const refs = tasks.flatMap((task) => [task.reference, ...task.serves, ...task.needs]);
    return referenceTargetsQuery(refs);
  }, [tasks]);
  const named = useQuery({ ...names, ...EVENT_FRESH }).data;
  const targets = useMemo(
    () => new Map(named?.targets.map((target) => [target.ref, target])),
    [named]
  );
  const loadingCards = artifact !== undefined && blocks.isPending;
  return (
    <PlanRunCards
      active={active}
      artifact={artifact}
      cardsPending={loadingCards}
      documentPending={documentPending}
      issueKey={issueKey}
      renderCards={(forTask) => {
        if (loadingCards) {
          return (
            <p className={textMutedOnCanvas} data-testid="plan-loading">
              Loading tasks…
            </p>
          );
        }
        if (artifact !== undefined && blocks.isError) {
          return (
            <p className={dangerText} data-testid="plan-error">
              Could not load the plan's tasks.
            </p>
          );
        }
        if (artifact === undefined) return null;
        if (tasks.length === 0) {
          return (
            <div data-testid="plan-no-tasks">
              <EmptyState
                elementTiming={markEmpty ? "issue-panel-empty" : undefined}
                key={markEmpty ? "marked" : "unmarked"}
                label="Plan tasks empty state"
                message="This plan marks no tasks."
              />
            </div>
          );
        }
        return (
          <ul aria-label="Plan tasks" className="space-y-3" data-testid="plan-tasks">
            {tasks.map((task) => {
              const { disclosure, recordedNeeds } = forTask(task.id);
              return (
                <Task
                  key={task.id}
                  recordedNeeds={recordedNeeds}
                  runs={disclosure}
                  targets={targets}
                  task={task}
                />
              );
            })}
          </ul>
        );
      }}
      taskIds={taskIds}
    />
  );
}

export function PlanTab({
  active = true,
  artifact,
  children,
  documentHasWords,
  issueKey,
}: RoleDocumentTabProps): ReactNode {
  if (artifact === undefined) {
    return (
      <div data-testid="plan-empty">
        <EmptyState
          elementTiming="issue-panel-empty"
          action={
            <>
              <code>{`dispatch artifact --issue ${issueKey} --name plan.md`}</code>
              <ReplacingUploadNote />
            </>
          }
          label="Plan empty state"
          message={`${issueKey} has no plan document. Make one with:`}
        />
        <PlanTasks active={active} artifact={artifact} issueKey={issueKey} markEmpty={false} />
      </div>
    );
  }

  return (
    <section className="space-y-4" data-testid="plan-tab">
      <div className="flex flex-wrap items-center gap-2" data-testid="plan-approval">
        <ApprovalChip artifact={artifact} />
      </div>
      {children}
      <PlanTasks
        active={active}
        artifact={artifact}
        documentPending={documentHasWords === undefined}
        issueKey={issueKey}
        markEmpty={documentHasWords === false}
      />
    </section>
  );
}
