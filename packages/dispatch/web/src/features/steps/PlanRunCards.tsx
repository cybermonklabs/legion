import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type ReactNode,
  type RefObject,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { issueStepsQuery } from "../../api/queries";
import { owesRefresh } from "../../api/query-refresh";
import type { Artifact, IssueSteps, StepRecord } from "../../api/types";
import { abortOnReaderAct, focusForFollowing } from "../../components/reader-acts";
import { useAddressParams, usePageAddress } from "../../lib/page-address";
import { newestTimeFirst } from "../../lib/timestamps";
import { textMutedOnCanvas } from "../../theme/classes";
import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";
import { useStepsCatchUp } from "./steps-catch-up";
import { planRuns, stepVariant } from "./steps-model";
import { StepHistory, StepReadNotice, TaskSection, taskNeedsLine } from "./StepsTab";

interface RunVisit {
  readonly issueKey: string;
  readonly active: boolean;
  readonly task: string | undefined;
  readonly answersAtEntry: number;
  readonly readerActed: AbortController;
}

function RunDisclosure({
  addressed,
  addressedTask,
  children,
  following,
  label,
  placement,
  visit,
  onOpen,
}: {
  addressed: boolean;
  addressedTask?: string | undefined;
  following?: RefObject<AbortController | undefined> | undefined;
  children: ReactNode;
  label: string;
  placement: "loading" | "before-text" | "ready";
  visit: RunVisit;
  onOpen: () => void;
}): ReactNode {
  const disclosure = useRef<HTMLDetailsElement>(null);
  const manual = useRef({ readerMoved: false });
  const [openedBy, setOpenedBy] = useState<"address" | "reader" | null>(null);
  useEffect(() => {
    if (!addressed) {
      if (visit.task !== undefined) setOpenedBy((by) => (by === "address" ? null : by));
      return;
    }
    setOpenedBy("address");
    const signal = following?.current?.signal;
    if (signal?.aborted || visit.readerActed.signal.aborted) return;
    const summary = disclosure.current?.querySelector("summary");
    if (signal && summary) focusForFollowing(signal, summary, { preventScroll: true });
    disclosure.current?.scrollIntoView?.({ block: "start" });
  }, [addressed, addressedTask, following, visit]);
  useLayoutEffect(() => {
    const container = disclosure.current;
    if (openedBy === null || container === null) return;
    const fromAddress = openedBy === "address";
    if (
      fromAddress &&
      (!addressed || following?.current?.signal.aborted || visit.readerActed.signal.aborted)
    ) {
      return;
    }
    const landing =
      addressedTask === undefined
        ? container
        : [...container.querySelectorAll<HTMLElement>("[data-step-task]")].find(
            (section) => section.dataset.stepTask === addressedTask
          );
    const position = manual.current;
    if (!fromAddress && position.readerMoved) return;
    if (placement !== "loading") landing?.scrollIntoView?.({ block: "start" });
    if (fromAddress || placement === "ready") return;
    const stop = watchTheReadersScroll((scrolled) => {
      position.readerMoved ||= scrolled;
    });
    return () => {
      position.readerMoved ||= theReaderIsScrolling();
      stop();
    };
  }, [addressed, addressedTask, following, openedBy, placement, visit]);
  return (
    <details
      className="min-w-0 scroll-mt-20 space-y-2"
      open={openedBy !== null}
      onToggle={({ currentTarget }) => {
        if (currentTarget.open) {
          setOpenedBy((source) => source ?? (addressed ? "address" : "reader"));
          onOpen();
        } else {
          manual.current = { readerMoved: false };
          setOpenedBy(null);
        }
      }}
      ref={disclosure}
    >
      <summary className="w-fit cursor-pointer text-sm font-medium">{label}</summary>
      {openedBy !== null ? children : null}
    </details>
  );
}

function newestRun(steps: IssueSteps): StepRecord | undefined {
  let newest: StepRecord | undefined;
  for (const task of steps.tasks ?? []) {
    for (const run of task.steps ?? []) {
      if (
        newest === undefined ||
        run.generation > newest.generation ||
        (run.generation === newest.generation &&
          newestTimeFirst(
            run.started_at ?? run.ended_at ?? "",
            newest.started_at ?? newest.ended_at ?? ""
          ) < 0)
      ) {
        newest = run;
      }
    }
  }
  return newest;
}

interface TaskRuns {
  readonly disclosure: ReactNode;
  readonly recordedNeeds: boolean;
}

interface PlanRunCardsProps {
  active: boolean;
  artifact: Artifact | undefined;
  cardsPending: boolean;
  documentPending?: boolean;
  following?: RefObject<AbortController | undefined> | undefined;
  issueKey: string;
  renderCards: (forTask: (id: string) => TaskRuns) => ReactNode;
  showNotice?: boolean;
  showOther?: boolean;
  showUnread?: boolean;
  taskIds: readonly string[];
}

/** Reads and places Plan runs. All task IDs classify runs, while each caller draws its visible cards and owns its read notices. */
export function PlanRunCards(props: PlanRunCardsProps): ReactNode {
  const { pathname } = usePageAddress();
  const addressed = useAddressParams().get("task") || undefined;
  const bare = props.active && pathname.endsWith("/steps") && addressed === undefined;
  const [requested, setRequested] = useState(bare || addressed !== undefined);
  const read = props.active && (requested || bare || addressed !== undefined);
  return (
    <RunCards
      {...props}
      addressed={addressed}
      key={bare ? "bare" : "plan"}
      legacy={bare}
      read={read}
      receiveRuns={() => setRequested(true)}
    />
  );
}

function RunCards({
  active,
  addressed,
  artifact,
  cardsPending,
  documentPending = false,
  following,
  issueKey,
  legacy,
  read,
  receiveRuns,
  renderCards,
  showNotice = true,
  showOther = true,
  showUnread = true,
  taskIds,
}: PlanRunCardsProps & {
  addressed: string | undefined;
  legacy: boolean;
  read: boolean;
  receiveRuns: () => void;
}): ReactNode {
  const client = useQueryClient();
  const steps = issueStepsQuery(issueKey);
  const query = useQuery({ ...steps, enabled: false, notifyOnChangeProps: "all", retry: false });
  useStepsCatchUp(issueKey, read, "catch-up", addressed);
  const task = active ? addressed : undefined;
  const answers = client.getQueryState(steps.queryKey)?.dataUpdateCount ?? 0;
  const startVisit = (): RunVisit => ({
    active,
    answersAtEntry: answers,
    issueKey,
    readerActed: new AbortController(),
    task,
  });
  const [entered, enter] = useState(startVisit);
  let visit = entered;
  if (entered.active !== active || entered.task !== task || entered.issueKey !== issueKey) {
    visit = startVisit();
    enter(visit);
  }

  const planned = useMemo(() => new Set(taskIds), [taskIds]);
  const { current: runTasks, other: otherTasks } = useMemo(
    () => planRuns(query.data, artifact, planned),
    [artifact, planned, query.data]
  );
  const [chosen, choose] = useState<{ visit: RunVisit; target: string | undefined; other: boolean }>();
  const choice = chosen?.visit === visit ? chosen : undefined;
  useLayoutEffect(() => {
    if (!legacy && visit.task === undefined) return;
    const watch = abortOnReaderAct(() => visit.readerActed.abort());
    return () => watch.abort();
  }, [legacy, visit]);
  const ready = query.isSuccess && query.fetchStatus === "idle";
  useEffect(() => {
    if (
      !ready ||
      choice ||
      cardsPending ||
      answers <= visit.answersAtEntry ||
      (!legacy && visit.task === undefined)
    ) {
      return;
    }
    const observed = client
      .getQueryCache()
      .find({ exact: true, queryKey: issueStepsQuery(issueKey).queryKey });
    if (
      observed === undefined ||
      observed.state.fetchStatus !== "idle" ||
      owesRefresh(client, observed) ||
      query.data === undefined
    ) {
      return;
    }
    const newest = legacy ? newestRun(query.data) : undefined;
    const target = visit.task ?? newest?.task ?? taskIds[0];
    const card = target === undefined ? undefined : runTasks.get(target);
    const other =
      target === undefined ||
      !planned.has(target) ||
      (newest !== undefined && newest.plan_document?.artifact_id !== artifact?.id) ||
      (card?.runsElsewhere === true && card.rows.length === 0);
    choose({ other, target, visit });
  }, [
    answers,
    artifact,
    cardsPending,
    choice,
    client,
    issueKey,
    legacy,
    planned,
    query.data,
    ready,
    runTasks,
    taskIds,
    visit,
  ]);

  const target = choice?.target ?? visit.task;
  const otherAddressed =
    choice?.other ?? (!cardsPending && target !== undefined && !planned.has(target));
  const notice = showNotice ? <StepReadNotice issueKey={issueKey} query={query} /> : null;
  const awaitingTarget = legacy && choice === undefined;
  const disclosureNotice = awaitingTarget ? null : notice;
  const loadingRuns = query.data === undefined && !query.isError;
  const placement = (addressed: boolean) =>
    loadingRuns ? "loading" : addressed && documentPending ? "before-text" : "ready";
  const variant = query.data === undefined ? null : stepVariant(query.data);
  if (!showUnread && !read && !query.data?.tasks?.length) return null;
  return (
    <>
      {variant === null || (!showOther && !otherAddressed) ? null : (
        <p className={`text-sm ${textMutedOnCanvas}`}>{variant}</p>
      )}
      {awaitingTarget ? notice : null}
      {renderCards((id) => {
        const runs = runTasks.get(id);
        const selected = active && target === id && !otherAddressed;
        return {
          disclosure: (
            <RunDisclosure
              addressed={selected}
              following={following}
              label="Steps and runs"
              onOpen={receiveRuns}
              placement={placement(selected)}
              visit={visit}
            >
              {disclosureNotice}
              {query.data === undefined ? null : (
                <TaskSection task={runs ?? { needs: null, planned: [], rows: [], task: id }} />
              )}
            </RunDisclosure>
          ),
          recordedNeeds: runs !== undefined && taskNeedsLine(runs) !== null,
        };
      })}
      {showOther || otherAddressed ? (
        <RunDisclosure
          addressed={otherAddressed}
          addressedTask={otherAddressed ? target : undefined}
          following={following}
          label="Other task runs"
          onOpen={receiveRuns}
          placement={placement(otherAddressed)}
          visit={visit}
        >
          {disclosureNotice}
          {query.data === undefined ? null : <StepHistory tasks={otherTasks} />}
        </RunDisclosure>
      ) : null}
    </>
  );
}
