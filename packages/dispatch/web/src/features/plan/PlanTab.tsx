import { parseBlockPointerValue } from "@legion/contracts/dispatch-block-ref";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";

import { artifactBlocksQuery } from "../../api/queries";
import type { Artifact, ArtifactBlock } from "../../api/types";
import { EmptyState } from "../../components/EmptyState";
import { textMutedOnCanvas } from "../../theme/classes";
import { card, dangerText, textMutedOnSurface } from "../../theme/shell-classes";
import { ReplacingUploadNote } from "../artifacts/ArtifactUpload";
import { ApprovalChip } from "../doc/ApprovalChip";
import type { RoleDocumentTabProps } from "../issue-page/role-document-tab";
import { withBlock } from "../refs/block-reference";
import { BlockReferences } from "../refs/ReferencedBy";
import { ReferenceLink } from "../refs/ReferenceLink";
import { useReferenceLabel, useReferenceTarget } from "../refs/reference-target";
import { buildDispatchReference, documentRoute, parseNodeReference } from "../refs/routes";
import { EngineWorkTasks } from "../steps/EngineWorkTasks";

function pointers(block: ArtifactBlock, name: string): readonly string[] {
  const value = block.attributes?.find((attribute) => attribute.name === name)?.value;
  return typeof value === "string" ? (parseBlockPointerValue(value) ?? []) : [];
}

function BlockLink({ reference }: { reference: string }): ReactNode {
  const route = parseNodeReference(reference);
  const { text } = useReferenceLabel(route, useReferenceTarget(route, { text: false }), true);
  return <ReferenceLink label={text} reference={reference} />;
}

function Pointers({
  label,
  references,
  testId,
}: {
  label: string;
  references: readonly string[];
  testId: string;
}): ReactNode {
  return (
    <div className="flex flex-wrap items-baseline gap-x-2 gap-y-1" data-testid={testId}>
      <span className={`text-xs font-medium ${textMutedOnSurface}`}>{label}</span>
      {references.length === 0 ? (
        <span className={`text-sm ${textMutedOnSurface}`}>none</span>
      ) : (
        references.map((reference) => <BlockLink key={reference} reference={reference} />)
      )}
    </div>
  );
}

function Task({ task }: { task: PlanTask }): ReactNode {
  return (
    <li className={`space-y-2 rounded-lg p-3 ${card}`} data-testid="plan-task">
      <BlockLink reference={task.reference} />
      <Pointers label="Serves" references={task.serves} testId="plan-task-serves" />
      <Pointers label="Needs" references={task.needs} testId="plan-task-needs" />
      <BlockReferences reference={task.reference} />
    </li>
  );
}

interface PlanTask {
  readonly id: string;
  readonly reference: string;
  readonly serves: readonly string[];
  readonly needs: readonly string[];
}

function Tasks({ artifact, markEmpty }: { artifact: Artifact; markEmpty: boolean }): ReactNode {
  const blocks = useQuery(artifactBlocksQuery(artifact.id));
  const data = blocks.data;
  const tasks = useMemo<readonly PlanTask[]>(() => {
    if (data === undefined) {
      return [];
    }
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

  if (blocks.isPending) {
    return (
      <p className={textMutedOnCanvas} data-testid="plan-loading">
        Loading tasks…
      </p>
    );
  }
  if (blocks.isError) {
    return (
      <p className={dangerText} data-testid="plan-error">
        Could not load the plan's tasks.
      </p>
    );
  }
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
      {tasks.map((task) => (
        <Task key={task.id} task={task} />
      ))}
    </ul>
  );
}

export function PlanTab({
  artifact,
  children,
  documentHasWords,
  engine,
  issueKey,
}: RoleDocumentTabProps): ReactNode {
  if (artifact === undefined && engine) {
    return <EngineWorkTasks issueKey={issueKey} />;
  }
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
      </div>
    );
  }

  return (
    <section className="space-y-4" data-testid="plan-tab">
      <div className="flex flex-wrap items-center gap-2" data-testid="plan-approval">
        <ApprovalChip artifact={artifact} />
      </div>
      {children}
      {engine ? (
        <EngineWorkTasks issueKey={issueKey} />
      ) : (
        <Tasks artifact={artifact} markEmpty={documentHasWords === false} />
      )}
    </section>
  );
}
