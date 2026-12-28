import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useLayoutEffect, useMemo } from "react";
import { useLocation } from "react-router-dom";

import { primarySpec, roleDocument } from "../../../api/issue-cache";
import { artifactBlocksQuery, issueStepsQuery } from "../../../api/queries";
import { card } from "../../../theme/shell-classes";
import { standsFailed } from "../../refs/reference-target";
import { PlanRunCards } from "../../steps/PlanRunCards";
import { useStepsCatchUp } from "../../steps/steps-catch-up";
import { useAddressTarget } from "../address-target";
import { drawnLine, firstLineOf } from "../first-line";
import { useOutlineEditing } from "../IssuePresetPanels";
import { issueAddress } from "../issue-address";
import { artifactsBySlug, documentOfNode } from "../issue-artifacts";
import { nodeWords } from "../issue-tree";
import { NoTooltips } from "../NoTooltips";
import { useOutlineReads } from "../outline-reads";
import { useOutlineRequest } from "../outline-request";
import { EMPTY_STATE_LINES } from "../page-words";
import { type PlanFailedRead, PlanFilterBody, type PlanReads } from "../plan-filter/PlanFilterBody";
import { presetView } from "../presets";
import type { SlotProps } from "../slot-props";
import { blocksKey } from "../tree-read-state";
import { useTellsAddressDrawn } from "./refused-reads";
import type { ViewSlotProps } from "./stage";

export function ViewPlanSlot({
  acts,
  issue,
  onAddressDrawn,
  route,
}: SlotProps & Partial<Pick<ViewSlotProps, "acts" | "onAddressDrawn">>): ReactNode {
  const { hash, search } = useLocation();
  const spec = primarySpec(issue);
  const address = issueAddress(route, search, hash, spec?.slug);
  const { failed: refusedLines, names, published, readsSettled, root } = useOutlineReads(issue);
  const artifact = roleDocument(issue, "plan");
  const planId = artifact?.id;
  const planBlocks = useQuery({ ...artifactBlocksQuery(planId ?? ""), enabled: false });
  const specId = spec?.id;
  const specBlocks = useQuery({ ...artifactBlocksQuery(specId ?? ""), enabled: false });
  const stepsRead = useQuery({ ...issueStepsQuery(issue.key), enabled: false, retry: false });
  const stepsFailed = stepsRead.isError || standsFailed(stepsRead);
  useStepsCatchUp(issue.key, true, "once-if-unread");
  const documentsAnswered =
    (planId === undefined || planBlocks.data !== undefined) &&
    (specId === undefined || specBlocks.data !== undefined);
  const answered = documentsAnswered && stepsRead.data !== undefined;
  const watched = [
    { id: planId, query: planBlocks, read: "plan" },
    { id: specId, query: specBlocks, read: "statements" },
  ] as const;
  const failed = [
    ...watched.flatMap(({ id, query, read }): PlanFailedRead[] =>
      id !== undefined && standsFailed(query)
        ? [
            {
              failure: query.errorUpdateCount,
              read,
              retry: query.refetch,
              retrying: query.isFetching,
            },
          ]
        : []
    ),
    ...(stepsFailed
      ? [
          {
            failure: stepsRead.errorUpdateCount,
            read: "steps",
            retry: stepsRead.refetch,
            retrying: stepsRead.isFetching,
          } satisfies PlanFailedRead,
        ]
      : []),
  ];
  const out =
    watched.some(
      ({ id, query }) =>
        id !== undefined && query.data === undefined && (query.isFetching || !standsFailed(query))
    ) ||
    (stepsRead.data === undefined && (stepsRead.isFetching || !stepsFailed));
  const reads: PlanReads =
    failed.length > 0
      ? { failed, held: documentsAnswered, out, state: "failed" }
      : answered
        ? { state: "answered" }
        : { state: "waiting" };
  const found = useAddressTarget(root, address).reveal;
  const reveal = useMemo(() => (found?.at(-1)?.type === "plan_task" ? found : undefined), [found]);
  const named = useMemo(() => {
    const node = reveal?.at(-1);
    return new Set(node === undefined ? [] : [node.id]);
  }, [reveal]);
  const whole = useMemo(() => presetView(root, "plan", "", named), [named, root]);
  const view = useMemo(
    () => (address.filter === "" ? whole : presetView(root, "plan", address.filter, named)),
    [address.filter, named, root, whole]
  );
  const own = watched.flatMap(({ id }) => (id === undefined ? [] : [blocksKey(id)]));
  const outlineTells = useTellsAddressDrawn(refusedLines, readsSettled, own, onAddressDrawn);
  const tells = outlineTells && (stepsRead.data !== undefined || stepsFailed);
  useLayoutEffect(() => {
    if (tells) onAddressDrawn?.(view.root.children.some(({ id }) => named.has(id)));
  }, [named, onAddressDrawn, tells, view.root]);
  const plan = whole.root.children;
  const artifacts = useMemo(() => artifactsBySlug(issue), [issue]);
  const runTasks = useMemo(
    () =>
      plan.flatMap((task) => {
        const doc = documentOfNode(task.id, artifacts);
        if (doc === undefined || doc.artifact.id !== planId || task.type !== "plan_task") return [];
        return [
          { id: doc.blockId, node: task.id, title: drawnLine(firstLineOf(nodeWords(task))) || "Task" },
        ];
      }),
    [artifacts, plan, planId]
  );
  const runTaskIds = useMemo(() => runTasks.map(({ id }) => id), [runTasks]);
  const visibleIds = new Set(view.root.children.map(({ id }) => id));
  const visibleRuns = runTasks.filter(({ node }) => visibleIds.has(node));
  const request = useOutlineRequest();
  const { onEditing, panels } = useOutlineEditing(issue);
  const isClosed = issue.closed_at !== null;
  return (
    <NoTooltips>
      {}
      <div className="mx-auto flex w-full max-w-[1300px] min-w-0 flex-col max-[761px]:max-w-[calc(100%-20px)]">
        <PlanFilterBody
          {...(acts === undefined ? {} : { addressActs: acts })}
          artifacts={artifacts}
          context={view.context}
          due={issue.due_date ?? undefined}
          emptyLine={address.filter === "" ? EMPTY_STATE_LINES.plan : EMPTY_STATE_LINES.no_match}
          filtered={address.filter !== ""}
          filtering={view.filtering}
          focusReveal
          holdsEscape={address.filter !== ""}
          isClosed={isClosed}
          issue={issue}
          namesLine={names}
          onEditing={onEditing}
          plan={plan}
          published={published}
          reads={reads}
          {...(request === undefined ? {} : { request })}
          reveal={reveal}
          root={view.root}
          rootRow={view.rootRow}
          runs={
            <PlanRunCards
              active
              artifact={artifact}
              cardsPending={planId !== undefined && planBlocks.isPending}
              documentPending={!documentsAnswered}
              following={acts}
              issueKey={issue.key}
              renderCards={(forTask) =>
                visibleRuns.length === 0 ? null : (
                  <ul aria-label="Plan tasks" className="space-y-3" data-testid="plan-tasks">
                    {visibleRuns.map(({ id, title }) => (
                      <li
                        className={`min-w-0 space-y-2 rounded-lg p-3 ${card}`}
                        data-plan-task={id}
                        key={id}
                      >
                        <p className="break-words text-sm">{title}</p>
                        {forTask(id).disclosure}
                      </li>
                    ))}
                  </ul>
                )
              }
              showNotice={false}
              showOther={address.filter === ""}
              showUnread={false}
              taskIds={runTaskIds}
            />
          }
          stepsRead={stepsRead.data}
        />
      </div>
      {panels}
    </NoTooltips>
  );
}
