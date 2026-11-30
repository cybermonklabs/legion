import { useQueries, useQuery } from "@tanstack/react-query";
import { type ReactNode, useLayoutEffect, useMemo } from "react";
import { useLocation } from "react-router-dom";

import { primarySpec, roleDocument } from "../../../api/issue-cache";
import { issueQuery, issueStepsQuery } from "../../../api/queries";
import type { IssueDetails } from "../../../api/types";
import { standsFailed } from "../../refs/reference-target";
import { useStepsCatchUp } from "../../steps/steps-catch-up";
import { useAddressTarget } from "../address-target";
import { useOutlineEditing } from "../IssuePresetPanels";
import { issueAddress } from "../issue-address";
import { artifactsBySlug } from "../issue-artifacts";
import { NoTooltips } from "../NoTooltips";
import { blocksKey, useOutlineReads } from "../outline-reads";
import { useOutlineRequest } from "../outline-request";
import { EMPTY_STATE_LINES } from "../page-words";
import { type PlanFailedRead, PlanFilterBody, type PlanReads } from "../plan-filter/PlanFilterBody";
import { presetView } from "../presets";
import type { SlotProps } from "../slot-props";
import { useBlocksRunning } from "../tree-read/tree-read";
import { NextViewPage } from "../tree-read/view-read";
import { useTellsAddressDrawn } from "./refused-reads";
import type { ViewSlotProps } from "./stage";
import { usePublishViewReadings } from "./view-readings";

/**
 * The Plan view: the plan's tasks as a Gantt chart, with one control in the view's first line
 * that draws them as ordered steps instead (`plan-filter/PlanFilterBody.tsx`). The steps are the
 * outline's own rows, so their props are built as `slots/body.tsx` builds the outline's, from the
 * Plan view of the issue's one tree (`presetView`), and a row of them is edited in its
 * document's one editor as a row of the outline is (`useOutlineEditing`). Two things differ from
 * the outline's: the address's node is the view's only where it is a task, and the view is
 * handed the whole plan beside what the words filter left of it, for the order.
 *
 * The chart is also drawn from three reads of the view's own (dispatch://INFRA-5519 R6,
 * Reading 14 of its plan): the issue's steps read, whose records give the tasks their actual
 * times, and the read of each issue a task of the whole plan needs, whose close is its row's end.
 * Each is read only where an event moved it or the cache holds no answer of it, so the view's
 * reads follow events and never the age of an answer: the steps read once as the view mounts or
 * the page is shown again, where the cache holds no answer of it or an event marked it stale,
 * and with the Steps tab's catch-up on each refresh that reaches it
 * (`features/steps/steps-catch-up.ts`); each issue read under the issue query's key, and never
 * stale by age.
 */
export function ViewPlanSlot({
  issue,
  onAddressDrawn,
  route,
}: SlotProps & Partial<Pick<ViewSlotProps, "onAddressDrawn">>): ReactNode {
  const { hash, search } = useLocation();
  const spec = primarySpec(issue);
  const address = issueAddress(route, search, hash, spec?.slug);
  // The tree, the line of each read it is built from that stands refused, and whether every one
  // of those reads has settled (`useOutlineReads`), each under the key and with the freshness the
  // tree reads it by, so they cost no request of their own; what the page publishes of its
  // batched names read, which the body hands its rows in the render that draws them
  // (`published`), so none of them reads a reference the page asks for; and the outline's names
  // line while those reads stand failed (`names`), which the body draws over its tree, since
  // every reference its bars and steps draw waits on those names.
  const {
    blocksOf,
    names,
    published,
    readsSettled: outlineSettled,
    refused: refusedLines,
    root,
  } = useOutlineReads(issue);
  // The view waits on the reads of the two documents it draws from: the plan's blocks, which are
  // its tasks, and the spec's, which are the statements a task serves; and on the issue's steps
  // read, which the chart's actual bars come from.
  //
  // Each of the two is watched under the key `useIssueTree` fills, by an observer that
  // `useIssueTree` mounts (`useOutlineReads`' `blocksOf`): under the Plan filter the plan's
  // blocks are Plan's own view read and the spec's the outline read, each a read of the tree
  // kept fresh by its own rule (`TREE_FRESH`). So the view sends no request of its own and sees
  // whatever the tree's observer fetches; `refetch` still fetches, which is what Retry asks. A
  // document the issue does not name needs no read.
  //
  // A read has answered where it holds data, whatever its status, and has failed where it stands
  // failed (`refs/reference-target.ts`'s `standsFailed`, the one rule, which says why neither
  // is read from the status). The failed read draws one line, which stays while the read runs
  // again or waits for the network, its Retry busy while it runs (`retrying`), and says each
  // failure again (`failure`). The view draws its tasks, its switch and its empty line once both
  // documents' reads hold data and the steps read holds data or stands failed, so it never says
  // the issue has no plan tasks before they are in, nor draws a task as one Legion never ran
  // before Legion's runs are in; until then its tree holds nothing, and the read that failed is
  // one line over the tree, with a Retry that reads again each refused read (`PlanFilterBody`),
  // one line for both documents. The steps read refused is a line of its own, whose Retry asks it
  // alone again, and hides no row (Reading 13 of INFRA-5519's plan). The view stays mounted
  // through all of it, as the outline does (`slots/body.tsx`), so no read takes from the reader
  // the press of "Steps", the focused row and its mark, a step being edited, or the address's
  // step having taken the focus, which it takes once.
  const planId = roleDocument(issue, "plan")?.id;
  // Each with whether the read that holds it runs (`useBlocksRunning`): the plan's own view read
  // and the outline read, each from an observer of its own.
  const planBlocks = { ...blocksOf("plan"), isFetching: useBlocksRunning(issue.key, "plan") };
  const specId = spec?.id;
  const specBlocks = { ...blocksOf("spec"), isFetching: useBlocksRunning(issue.key, "spec") };
  // The steps read, held as the Steps tab holds it: never enabled, so it fetches nothing on its
  // own, and asked by `useStepsCatchUp` alone, once as the view mounts or the page is shown again
  // where the cache holds no answer of it or an event marked it stale, and with the catch-up on
  // each refresh that reaches it; a refused read is asked again by its Retry, not by the app's
  // retry policy, whose retries no unmount could stop.
  const stepsRead = useQuery({ ...issueStepsQuery(issue.key), enabled: false, retry: false });
  useStepsCatchUp(issue.key, true, "once-if-unread");
  const documentsAnswered =
    (planId === undefined || planBlocks.data !== undefined) &&
    (specId === undefined || specBlocks.data !== undefined);
  const answered = documentsAnswered && stepsRead.data !== undefined;
  // The stage acts on the first answer about the address. An outline that has settled cannot
  // tell whether Plan draws the task while Plan's own answer, or the steps read, is still out.
  const readsSettled =
    outlineSettled &&
    (planId === undefined || planBlocks.data !== undefined || standsFailed(planBlocks)) &&
    (stepsRead.data !== undefined || standsFailed(stepsRead));
  // The two reads' refusals are one line with one Retry (`retry`): the statements' where
  // the issue names a spec, else the plan's.
  const watched = [
    { id: specId === undefined ? planId : undefined, query: planBlocks, read: "plan" },
    { id: specId, query: specBlocks, read: "statements" },
  ] as const;
  // The one line's Retry reads again each of the two reads that stands refused, and is busy while
  // either runs.
  const retry = (): void => {
    for (const query of [planBlocks, specBlocks]) if (standsFailed(query)) void query.refetch();
  };
  const failed = [
    ...watched.flatMap(({ id, query, read }): PlanFailedRead[] =>
      id !== undefined && standsFailed(query)
        ? [
            {
              failure: query.errorUpdateCount,
              read,
              retry,
              retrying: planBlocks.isFetching || specBlocks.isFetching,
            },
          ]
        : []
    ),
    ...(standsFailed(stepsRead)
      ? [
          {
            failure: stepsRead.errorUpdateCount,
            read: "steps",
            retry: () => void stepsRead.refetch(),
            retrying: stepsRead.isFetching,
          } satisfies PlanFailedRead,
        ]
      : []),
  ];
  // A read is still out where it holds no answer and either runs - its first read, or a refused
  // read running again - or has not failed yet. A refused read that waits for its Retry, or for
  // the network (paused), is not out.
  const out =
    watched.some(
      ({ id, query }) =>
        id !== undefined && query.data === undefined && (query.isFetching || !standsFailed(query))
    ) ||
    (stepsRead.data === undefined && (stepsRead.isFetching || !standsFailed(stepsRead)));
  const reads: PlanReads =
    failed.length > 0
      ? { failed, held: documentsAnswered, out, state: "failed" }
      : answered
        ? { state: "answered" }
        : { state: "waiting" };
  // The address's own node, resolved against the whole tree as the outline resolves it
  // (`useAddressTarget`, `slots/body.tsx`): a step it names takes the focus.
  const found = useAddressTarget(root.views?.trees?.plan ?? root, address).reveal;
  // Plan draws no node but a task, so the address's node is kept in the view, and given the
  // focus, only where it is a task. `presetView` keeps a named node of any kind (`presets.ts`'s
  // `filterView`), as `AddressedNode.named` names it: handed every node, `/plan?comment=<id>`
  // would draw the comment as a bar and `/plan#b-<statement>` the statement as a bar with its
  // tasks under it, out of the chart. Handed the node only where it is a task, both draw every
  // task and no other node, as `/plan` does.
  const reveal = useMemo(() => (found?.at(-1)?.type === "plan_task" ? found : undefined), [found]);
  const named = useMemo(() => {
    const node = reveal?.at(-1);
    return new Set(node === undefined ? [] : [node.id]);
  }, [reveal]);
  // The whole plan's tasks, with no words filter on: the chart's rows and their times are worked
  // out from every task of the plan, and the words filter chooses which of them the view draws.
  // With no words filter on it is the view's own.
  const whole = useMemo(() => presetView(root, "plan", "", named), [named, root]);
  const view = useMemo(
    () => (address.filter === "" ? whole : presetView(root, "plan", address.filter, named)),
    [address.filter, named, root, whole]
  );
  // The steps a step needs, the statement it stands under and the others it serves are named by
  // the page's names, which the whole plan's view names where only its own tree holds them
  // (`PresetView.readings`).
  usePublishViewReadings(whole.readings);
  // Whether the view draws a row of the node the address names, which the stage is told by the
  // rule for refused reads (`useTellsAddressDrawn`). The view draws a line of its own for the
  // plan's blocks and the spec's (`watched`). It draws a row for a task alone - a step of the
  // chart or of the steps, or the row of the cycle that holds it - and none for a statement, a
  // comment or any other node, so where the view may tell, it says it draws the node where the
  // address names a task it keeps (`reveal`). It says so before the browser paints, so where the
  // reads were held as the view was drawn, as on Back to its address, no chart is painted in the
  // outline's place. Drawn outside the stage, the slot is handed no call and tells no one.
  const own = watched.flatMap(({ id }) => (id === undefined ? [] : [blocksKey(id)]));
  const tells = useTellsAddressDrawn(refusedLines, readsSettled, own, onAddressDrawn);
  useLayoutEffect(() => {
    if (tells) onAddressDrawn?.(view.root.children.some(({ id }) => named.has(id)));
  }, [named, onAddressDrawn, tells, view.root]);
  const plan = whole.root.children;
  // Each issue a task of the whole plan needs (`TreeNode.neededIssues`), read under the issue
  // query's own key and never stale by age, as `askThreadQuery` is for a read only an event moves:
  // a view mounted again sends no read of it, an event of that issue that reaches the page
  // refreshes it, and a needed issue whose events do not reach the page shows its close on the
  // next load. One that is out or refused leaves its row labelled by its key, with no known end.
  const neededKeys = useMemo(
    () => [...new Set(plan.flatMap((node) => node.neededIssues ?? []))],
    [plan]
  );
  const neededReads = useQueries({
    combine: answeredIssues,
    queries: neededKeys.map((key) => ({
      ...issueQuery(key),
      staleTime: Number.POSITIVE_INFINITY,
    })),
  });
  const issues = useMemo(
    () => new Map(neededReads.map((one) => [one.key, one] as const)),
    [neededReads]
  );
  const artifacts = useMemo(() => artifactsBySlug(issue), [issue]);
  const request = useOutlineRequest();
  // The document a step is being edited in, and that document's one editor, which the view draws
  // for the row to take onto its own stage: `IssuePresetPanels.tsx`'s `useOutlineEditing`, as the
  // outline's body reads it (`slots/body.tsx`).
  const { onEditing, panels } = useOutlineEditing(issue);
  const isClosed = issue.closed_at !== null;
  return (
    <NoTooltips>
      {/* The view's box, the prototype's `.plan`: at most 1300 px, in the middle of the column,
          and at 760 px and below the column less 10 px at each side. That is `max-[761px]:`,
          since Tailwind writes `max-[N]:` as `(width < N)` and 760 px itself is a phone. */}
      <div className="mx-auto flex w-full max-w-[1300px] min-w-0 flex-col max-[761px]:max-w-[calc(100%-20px)]">
        <PlanFilterBody
          artifacts={artifacts}
          context={view.context}
          emptyLine={address.filter === "" ? EMPTY_STATE_LINES.plan : EMPTY_STATE_LINES.no_match}
          filtered={address.filter !== ""}
          focusReveal
          // The words filter's Escape comes before the view is left.
          holdsEscape={address.filter !== ""}
          isClosed={isClosed}
          issue={issue}
          issues={issues}
          namesLine={names}
          onEditing={onEditing}
          plan={plan}
          published={published}
          reads={reads}
          {...(request === undefined ? {} : { request })}
          reveal={reveal}
          root={view.root}
          rootRow={view.rootRow}
          stepsRead={stepsRead.data}
        />
        {/* While the view read answers a next page, the control that reads it (R15). */}
        <NextViewPage filter="plan" issueKey={issue.key} />
      </div>
      {panels}
    </NoTooltips>
  );
}

/** The issue reads among `results` that hold an answer. TanStack Query shares its answer from one
 *  render to the next while they are the same, so the chart's rows are worked out again only when
 *  an issue read answers anew. */
function answeredIssues(
  results: readonly { readonly data: IssueDetails | undefined }[]
): readonly IssueDetails[] {
  return results.flatMap((result) => (result.data === undefined ? [] : [result.data]));
}
