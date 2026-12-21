import { parseBlockPointerValue } from "@legion/contracts/dispatch-block-ref";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";

import type { PlanItem } from "../../api/plan-items";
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
import { AdditionalPlanWork, PlanItemDetails, PlanRunsStatus } from "./PlanItemDetails";
import { PlanWorkHeader } from "./PlanWorkHeader";
import { joinPlanWork, type PlanStepTask, type PlanWorkRow, usePlanWork } from "./plan-work";

/** The `block[]` attribute `name` of `block` as the pointers it holds; empty for a block that
 *  carries none and for a value the server would refuse, which no stored block holds. A pointer
 *  value is text; only a `minutes` attribute's value is a number. */
function pointers(block: ArtifactBlock, name: string): readonly string[] {
  const value = block.attributes?.find((attribute) => attribute.name === name)?.value;
  return typeof value === "string" ? (parseBlockPointerValue(value) ?? []) : [];
}

/** A block a pointer names, drawn as its own words once the graph answers them and as the
 *  reference's short form until then; a pointer that names nothing shows as the text it is. The
 *  words are the label every link to a reference shows (`useReferenceLabel`), so an empty block
 *  never draws an empty link. A pointer is the block's address. Every block here is a
 *  document's - the task's own, and what its pointers name, which is never a block of a comment
 *  or a message (`parseBlockPointerValue`) - so no link here prints a post. */
function BlockLink({ reference }: { reference: string }): ReactNode {
  const route = parseNodeReference(reference);
  const { text } = useReferenceLabel(route, useReferenceTarget(route, { text: false }), true);
  return <ReferenceLink label={text} reference={reference} />;
}

/** One side of a task's pointers: the requirements it serves, or the tasks it needs. */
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

/** One task of the plan: its own link, what it serves, what it needs, and what points at it. */
function Task({ row, task }: { row: PlanWorkRow | undefined; task: PlanTask }): ReactNode {
  return (
    <li className={`space-y-2 rounded-lg p-3 ${card}`} data-testid="plan-task">
      <BlockLink reference={task.reference} />
      <Pointers label="Serves" references={task.serves} testId="plan-task-serves" />
      <Pointers label="Needs" references={task.needs} testId="plan-task-needs" />
      {row === undefined ? null : <PlanItemDetails row={row} />}
      <BlockReferences reference={task.reference} />
    </li>
  );
}

/** One `plan_task` of the plan as the list draws it: its reference and its two pointer sets,
 *  each parsed once per read of the blocks rather than on every render of the tab, which stays
 *  mounted and re-renders on every live event of the issue. */
interface PlanTask {
  readonly id: string;
  readonly reference: string;
  readonly serves: readonly string[];
  readonly needs: readonly string[];
}

function Tasks({
  artifact,
  items,
  markEmpty,
  steps,
}: {
  artifact: Artifact | undefined;
  items: readonly PlanItem[] | undefined;
  markEmpty: boolean;
  steps: readonly PlanStepTask[];
}): ReactNode {
  // The same key the document's own block read uses, so a tab opened after the document is
  // already answered.
  const blocks = useQuery({
    ...artifactBlocksQuery(artifact?.id ?? ""),
    enabled: artifact !== undefined,
  });
  const data = blocks.data;
  const tasks = useMemo<readonly PlanTask[]>(() => {
    if (data === undefined || artifact === undefined) {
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
  const joined = useMemo(
    () => joinPlanWork(new Set(tasks.map(({ id }) => id)), items, steps, artifact),
    [artifact, items, steps, tasks]
  );
  const additional = <AdditionalPlanWork extra={joined.extra} unmatched={joined.unmatched} />;
  if (artifact === undefined) return additional;

  if (blocks.isPending) {
    return (
      <p className={textMutedOnCanvas} data-testid="plan-loading">
        Loading tasks…
      </p>
    );
  }
  const readError = blocks.isError ? (
    <p className={dangerText} data-testid="plan-error">
      Could not load the plan's tasks.
    </p>
  ) : null;
  if (tasks.length === 0) {
    if (readError !== null || joined.extra.length > 0 || joined.unmatched.length > 0) {
      return (
        <>
          {readError}
          {additional}
        </>
      );
    }
    return (
      <div data-testid="plan-no-tasks">
        <EmptyState
          // The tab's first screen is the plan document's first words; a plan with none paints
          // this line in their place (`lib/first-load.ts`).
          elementTiming={markEmpty ? "issue-panel-empty" : undefined}
          // Drawn anew once marked: Element Timing reports only a mark present at the paint.
          key={markEmpty ? "marked" : "unmarked"}
          label="Plan tasks empty state"
          message="This plan marks no tasks."
        />
      </div>
    );
  }

  return (
    <>
      {readError}
      <ul aria-label="Plan tasks" className="space-y-3" data-testid="plan-tasks">
        {tasks.map((task) => (
          <Task key={task.id} row={joined.byBlock.get(task.id)} task={task} />
        ))}
      </ul>
      {additional}
    </>
  );
}

/**
 * The issue's plan document whole - `children`, which the page renders - with the plan review's
 * approval beside it and, under it, each `plan_task` of the plan with the requirements it serves
 * and the tasks it needs. An issue with no plan document shows the command that makes one.
 */
export function PlanTab({
  active = true,
  artifact,
  children,
  documentHasWords,
  isClosed = false,
  issueKey,
}: RoleDocumentTabProps): ReactNode {
  const work = usePlanWork(issueKey, active);
  const header = active ? (
    <>
      <PlanWorkHeader closed={isClosed} issue={issueKey} items={work.items} />
      <PlanRunsStatus steps={work.steps} variant={work.variant} />
    </>
  ) : null;
  const tasks = (
    <Tasks
      artifact={artifact}
      items={work.items.data?.items}
      markEmpty={documentHasWords === false}
      steps={work.tasks}
    />
  );
  if (artifact === undefined) {
    return (
      <div data-testid="plan-empty">
        {header}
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
        {tasks}
      </div>
    );
  }

  return (
    <section className="space-y-4" data-testid="plan-tab">
      {header}
      <div className="flex flex-wrap items-center gap-2" data-testid="plan-approval">
        <ApprovalChip artifact={artifact} />
      </div>
      {children}
      {tasks}
    </section>
  );
}
