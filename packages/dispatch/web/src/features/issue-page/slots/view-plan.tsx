import type { StepRecord } from "@legion/contracts";
import { CONTROL_GAP, DisclosureButton } from "@legion/design/ui";
import { hashKey, useQuery } from "@tanstack/react-query";
import {
  type ReactNode,
  type RefObject,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { useLocation } from "react-router-dom";
import { primarySpec, roleDocument } from "../../../api/issue-cache";
import { useRowAnswer } from "../../../api/page-error";
import {
  artifactBlocksQuery,
  issueMilestonesQuery,
  issueStepsQuery,
  issueTimelineQuery,
} from "../../../api/queries";
import { abortOnReaderAct } from "../../../components/reader-acts";
import { useRowReads } from "../../../hooks/row-reads";
import { newestRun, planRuns } from "../../plan/plan-runs";
import { useRunsFold } from "../../plan/runs-fold";
import { standsFailed } from "../../refs/reference-target";
import { StepHistory, TaskSection } from "../../steps/StepsTab";
import { useStepsCatchUp } from "../../steps/steps-catch-up";
import { useAddressTarget } from "../address-target";
import { drawnLine, firstLineOf } from "../first-line";
import { IssuePresetPanels, useOutlineEditing } from "../IssuePresetPanels";
import { landOnRow } from "../IssueTree";
import { issueAddress } from "../issue-address";
import { artifactsBySlug, documentOfNode } from "../issue-artifacts";
import { nodeWords } from "../issue-tree";
import { NoTooltips } from "../NoTooltips";
import { useOutlineReads } from "../outline-reads";
import { useOutlineRequest } from "../outline-request";
import { EMPTY_STATE_LINES } from "../page-words";
import {
  type PlanFailedRead,
  PlanFilterBody,
  type PlanReads,
  type PlanStepsRead,
} from "../plan-filter/PlanFilterBody";
import { presetView } from "../presets";
import type { SlotProps } from "../slot-props";
import { blocksKey } from "../tree-read-state";
import { treeReadKeys } from "../useIssueTree";
import { useTellsAddressDrawn } from "./refused-reads";
import type { ViewSlotProps } from "./stage";

export function ViewPlanSlot({
  acts,
  issue,
  onAddressDrawn,
  route,
}: SlotProps & Partial<Pick<ViewSlotProps, "acts" | "onAddressDrawn">>): ReactNode {
  const { hash, key: arrival, search, state } = useLocation();
  const spec = primarySpec(issue);
  const address = issueAddress(route, search, hash, spec?.slug);
  const artifact = roleDocument(issue, "plan");
  const planId = artifact?.id;
  const specId = spec?.id;
  const own = [planId, specId].flatMap((id) => (id === undefined ? [] : [blocksKey(id)]));
  const {
    failed: refusedLines,
    names,
    published,
    readsSettled,
    root,
  } = useOutlineReads(issue, own);
  useRowReads([
    ...treeReadKeys(issue),
    issueStepsQuery(issue.key).queryKey,
    issueTimelineQuery(issue.key).queryKey,
    issueMilestonesQuery(issue.key).queryKey,
  ]);
  const planQuery = artifactBlocksQuery(planId ?? "");
  const planBlocks = useRowAnswer(planQuery.queryKey, useQuery({ ...planQuery, enabled: false }));
  const specQuery = artifactBlocksQuery(specId ?? "");
  const specBlocks = useRowAnswer(specQuery.queryKey, useQuery({ ...specQuery, enabled: false }));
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
  const watched = [
    { id: planId, query: planBlocks, read: "plan" },
    { id: specId, query: specBlocks, read: "statements" },
  ] as const;
  const failed = watched.flatMap(({ id, query, read }): PlanFailedRead[] =>
    id !== undefined && standsFailed(query)
      ? [
          {
            error: query.error,
            failure: query.errorUpdateCount,
            hashes: [hashKey(artifactBlocksQuery(id).queryKey)],
            read,
            retry: query.refetch,
            retrying: query.fetchStatus !== "idle",
          },
        ]
      : []
  );
  const out = watched.some(
    ({ id, query }) =>
      id !== undefined && query.data === undefined && (query.isFetching || !standsFailed(query))
  );
  const reads: PlanReads =
    failed.length > 0
      ? { failed, held: documentsAnswered, out, state: "failed" }
      : documentsAnswered
        ? { state: "answered" }
        : { state: "waiting" };
  const retried = useRef<AbortController | undefined>(undefined);
  const panel = useRef<HTMLDivElement>(null);
  useEffect(() => () => retried.current?.abort(), []);
  const stepsState: PlanStepsRead = standsFailed(stepsRead)
    ? {
        failed: {
          error: stepsRead.error,
          failure: stepsRead.errorUpdateCount,
          hashes: [hashKey(issueStepsQuery(issue.key).queryKey)],
          read: "steps",
          retry: () => {
            retried.current?.abort();
            const grant = abortOnReaderAct();
            retried.current = grant;
            document.addEventListener(
              "focusin",
              ({ target }) => {
                if (!(target instanceof Node && panel.current?.contains(target) === true)) {
                  grant.abort();
                }
              },
              { capture: true, signal: grant.signal }
            );
            void stepsRead.refetch();
          },
          retrying: stepsRead.fetchStatus !== "idle",
        },
        state: "failed",
      }
    : stepsRead.data !== undefined
      ? { state: "answered" }
      : stepsRead.isFetched
        ? { state: "runs-again" }
        : { state: "waiting" };
  const savedSteps = state?.fromSteps === true;
  const fromSteps = savedSteps && address.task === undefined;
  const [latest, setLatest] = useState<{ arrival: string; run: StepRecord | undefined }>();
  if (fromSteps && latest?.arrival !== arrival && stepsRead.data !== undefined) {
    setLatest({ arrival, run: newestRun(stepsRead.data) });
  }
  const legacy = fromSteps && latest?.arrival === arrival ? latest : undefined;
  const legacyRun = legacy?.run;
  const taskIds = useMemo(
    () =>
      new Set(
        (planBlocks.data ?? []).flatMap((block) => (block.type === "plan_task" ? [block.id] : []))
      ),
    [planBlocks.data]
  );
  const { cardRuns, otherTasks } = useMemo(
    () => planRuns(stepsRead.data, artifact, taskIds),
    [artifact, stepsRead.data, taskIds]
  );
  const task =
    legacy === undefined ? address.task : (legacyRun?.task ?? taskIds.values().next().value);
  const cardRows = task === undefined ? undefined : cardRuns.get(task)?.rows;
  const opensOther =
    legacyRun === undefined
      ? (cardRows?.length ?? 0) === 0
      : !cardRows?.some((row) => row.id === legacyRun.id);
  const otherTask = opensOther ? otherTasks.find((rows) => rows.task === task) : undefined;
  const found = useAddressTarget(root, {
    target:
      task !== undefined && artifact !== undefined
        ? { document: artifact.slug, id: task, kind: "block" }
        : address.target,
  }).reveal;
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
  const outlineTells = useTellsAddressDrawn(refusedLines, readsSettled, own, onAddressDrawn);
  const tells =
    outlineTells && (!fromSteps || stepsRead.data !== undefined || standsFailed(stepsRead));
  useLayoutEffect(() => {
    if (tells) onAddressDrawn?.(fromSteps || view.root.children.some(({ id }) => named.has(id)));
  }, [fromSteps, named, onAddressDrawn, tells, view.root]);
  const plan = whole.root.children;
  const artifacts = useMemo(() => artifactsBySlug(issue), [issue]);
  const request = useOutlineRequest();
  const { onEditing, panels } = useOutlineEditing(issue);
  const isClosed = issue.closed_at !== null;
  const revealedDocument =
    reveal === undefined ? undefined : documentOfNode(reveal.at(-1)?.id ?? "", artifacts);
  const blockTask =
    task === undefined &&
    revealedDocument !== undefined &&
    revealedDocument.artifact.id === planId &&
    view.root.children.some((node) => named.has(node.id))
      ? revealedDocument.blockId
      : undefined;
  const landTask =
    address.task !== undefined &&
    task === address.task &&
    taskIds.has(task) &&
    otherTask === undefined &&
    view.root.children.some((node) => documentOfNode(node.id, artifacts)?.blockId === task)
      ? task
      : undefined;
  const opensChart = (lands: (task: string) => boolean): boolean =>
    task !== undefined
      ? landTask !== undefined && lands(landTask)
      : blockTask === undefined
        ? !fromSteps
        : lands(blockTask);
  return (
    <NoTooltips>
      {}
      <div
        className="mx-auto flex w-full max-w-[1300px] min-w-0 flex-col max-[761px]:max-w-[calc(100%-20px)]"
        ref={panel}
      >
        <PlanFilterBody
          {...(acts === undefined ? {} : { addressActs: acts })}
          artifacts={artifacts}
          context={view.context}
          emptyLine={address.filter === "" ? EMPTY_STATE_LINES.plan : EMPTY_STATE_LINES.no_match}
          filtered={address.filter !== ""}
          filtering={view.filtering}
          focusReveal
          holdsEscape={address.filter !== ""}
          isClosed={isClosed}
          issue={issue}
          landTask={landTask}
          namesLine={names}
          onEditing={onEditing}
          plan={plan}
          published={published}
          reads={reads}
          stepsNeeded={(lands) => !opensChart(lands)}
          stepsRead={stepsState}
          {...(request === undefined ? {} : { request })}
          reveal={savedSteps || address.task !== undefined ? undefined : reveal}
          root={view.root}
          rootRow={view.rootRow}
        >
          {(steps, lands) => {
            const chartOpens = opensChart(lands);
            if (!answered || (!steps && chartOpens)) return null;
            const cardTask = task ?? (chartOpens ? undefined : blockTask);
            const cards = view.root.children.flatMap((node) => {
              const document = documentOfNode(node.id, artifacts);
              if (document === undefined || document.artifact.id !== planId) return [];
              const id = document.blockId;
              const rows = cardRuns.get(id);
              const addressed = cardTask === id && otherTask === undefined;
              if (!addressed && (!steps || rows === undefined)) return [];
              return (
                <RunDetails
                  arrival={addressed ? arrival : undefined}
                  key={node.id}
                  label="Steps and runs"
                  replaced={id === task && otherTask !== undefined}
                  task={{ id, words: drawnLine(firstLineOf(nodeWords(node))) || id }}
                >
                  <AddressedRuns
                    acts={acts}
                    arrival={addressed ? arrival : undefined}
                    retried={retried}
                  >
                    <TaskSection task={rows ?? { needs: null, planned: [], rows: [], task: id }} />
                  </AddressedRuns>
                </RunDetails>
              );
            });
            const bareEmpty = fromSteps && task === undefined;
            const addressedOther = otherTask !== undefined || bareEmpty;
            const showOther = addressedOther || (address.filter === "" && otherTasks.length > 0);
            if (cards.length === 0 && !showOther) return null;
            return (
              <div className={`mt-2 flex min-w-0 flex-col ${CONTROL_GAP}`}>
                {cards}
                {showOther ? (
                  <RunDetails
                    arrival={addressedOther ? arrival : undefined}
                    label="Other task runs"
                    replaced={task !== undefined && taskIds.has(task) && !addressedOther}
                  >
                    {otherTasks.length === 0 ? (
                      <AddressedRuns
                        acts={acts}
                        arrival={addressedOther ? arrival : undefined}
                        retried={retried}
                      >
                        <StepHistory hasPlan={artifact !== undefined} tasks={otherTasks} />
                      </AddressedRuns>
                    ) : (
                      <div className="min-w-0 space-y-4">
                        {otherTasks.map((rows) => (
                          <AddressedRuns
                            acts={acts}
                            retried={retried}
                            arrival={rows === otherTask ? arrival : undefined}
                            key={rows.task}
                          >
                            <TaskSection standalone task={rows} />
                          </AddressedRuns>
                        ))}
                      </div>
                    )}
                  </RunDetails>
                ) : null}
              </div>
            );
          }}
        </PlanFilterBody>
      </div>
      <IssuePresetPanels {...panels} />
    </NoTooltips>
  );
}

function RunDetails({
  arrival,
  children,
  label,
  replaced,
  task,
}: {
  arrival: string | undefined;
  children: ReactNode;
  label: string;
  replaced: boolean;
  task?: { id: string; words: string };
}): ReactNode {
  const { expanded, press } = useRunsFold(arrival, replaced);
  return (
    <div className="min-w-0 space-y-2" data-plan-task={task?.id} data-testid="plan-runs">
      <div className="flex text-sm font-medium">
        <DisclosureButton onClick={press} open={expanded} size="page">
          {task === undefined ? (
            label
          ) : (
            <span className="min-w-0 break-words">
              <span>{label}</span> · {task.words}
            </span>
          )}
        </DisclosureButton>
      </div>
      {expanded ? children : null}
    </div>
  );
}

function AddressedRuns({
  acts,
  arrival,
  children,
  retried,
}: {
  acts: RefObject<AbortController | undefined> | undefined;
  arrival: string | undefined;
  children: ReactNode;
  retried: RefObject<AbortController | undefined>;
}): ReactNode {
  const section = useRef<HTMLDivElement>(null);
  const held = useRef<AbortController | undefined>(undefined);
  useEffect(() => {
    const row = section.current;
    if (arrival === undefined || row === null) return;
    const again = retried.current?.signal;
    const following = again !== undefined && !again.aborted ? again : acts?.current?.signal;
    if (following?.aborted === true) return;
    const frame = requestAnimationFrame(() => landOnRow(row, held, undefined, following));
    return () => {
      cancelAnimationFrame(frame);
      held.current?.abort();
    };
  }, [acts, arrival, retried]);
  return (
    <div ref={section} tabIndex={-1}>
      {children}
    </div>
  );
}
