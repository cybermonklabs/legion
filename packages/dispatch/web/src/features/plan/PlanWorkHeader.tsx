import {
  type InfiniteData,
  type UseQueryResult,
  useInfiniteQuery,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { type ReactNode, useEffect, useRef, useState } from "react";

import { ApiError, api } from "../../api/client";
import {
  type GoalAct,
  goalRequest,
  type PlanCheckIn,
  type PlanCheckIns,
  type PlanItems,
  planItemsKey,
  planUpdatesKey,
} from "../../api/plan-items";
import { whoAmIQuery } from "../../api/queries";
import { Chip } from "../../components/Chip";
import { DisclosureToggle } from "../../components/DisclosureToggle";
import { ARM_ON_PRESS, useFocusPlace } from "../../components/focus-place";
import { heldPress, useHeldThroughAnswer } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import { dangerText, textMutedOnSurface } from "../../theme/shell-classes";
import { AgentRecipientList } from "../agents/AgentRecipientList";
import { AgentName } from "../refs/AgentName";
import { registeredAgent, useAgentRows } from "../refs/agent-registry";
import { Timestamp } from "../refs/Timestamp";
import { shape } from "../writes/tab-storage";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { defineWriteKind, isLive, useWrites } from "../writes/write-store";
import {
  ownerStateWords,
  PlanDropDecisionLink,
  PlanRecordLink,
  WaitValue,
} from "./PlanItemDetails";

interface GoalWrite {
  readonly issue: string;
  readonly stoppedGoalId: string | null;
}

const goalWrite = defineWriteKind<GoalWrite>({
  kept: shape.record({ issue: shape.string, stoppedGoalId: shape.nullable(shape.string) }),
  landed: (client, { detail: { issue, stoppedGoalId } }) => {
    const queryKey = planItemsKey(issue);
    const target = { exact: true, queryKey };
    if (stoppedGoalId !== null) {
      // Publish the stop even when no header is mounted. A read sent before it could restore
      // the stopped goal, so cancel that read before updating the cached goal and asking again.
      void client.cancelQueries(target);
      const items = client.getQueryData<PlanItems>(queryKey);
      if (items?.goal?.goal_id === stoppedGoalId) {
        client.setQueryData(queryKey, { ...items, goal: null });
      }
    }
    return client.invalidateQueries(target);
  },
  name: "plan-goal",
});

function GoalControls({
  data,
  issue,
  closed,
  itemsReady,
}: {
  data: PlanItems;
  issue: string;
  closed: boolean;
  itemsReady: boolean;
}): ReactNode {
  const person = useQuery(whoAmIQuery()).data;
  const client = useQueryClient();
  const writes = useWrites();
  const [session, setSession] = useState<string>();
  const [conflict, setConflict] = useState<ApiError | null>(null);
  const goal = data.goal && !data.goal.ended_at ? data.goal : null;
  const canAct = person?.kind === "user";
  const canPick = canAct && !closed && !data.legion_managed;
  const moving = canPick && goal?.holder?.kind === "session";
  const choosing = canPick && (goal === null || moving);
  const holder = goal?.holder;
  const holderSession = holder?.session_id ?? undefined;
  // The picker fetches the registry. Read the same rows to hold the action if a pick disappears.
  const { agents } = useAgentRows(false);
  const picked =
    choosing &&
    session !== undefined &&
    session !== holderSession &&
    registeredAgent(agents, session)
      ? session
      : undefined;
  const subject = `goal:${issue}`;
  const write = useKeyedWrite<unknown, GoalAct, unknown, GoalWrite>({
    detail: (act) => ({ issue, stoppedGoalId: act.kind === "stop" ? act.goalId : null }),
    drawnFor: subject,
    inline: true,
    kind: goalWrite,
    label: (act) => {
      switch (act.kind) {
        case "move":
          return "Move goal";
        case "start":
          return "Start goal";
        case "stop":
          return "Stop goal";
      }
    },
    request: (act) => goalRequest(issue, act),
    subject: () => subject,
    target: () => subject,
  });
  useEffect(
    () =>
      writes.onOutcome((outcome) => {
        if (outcome.write.subject !== subject) return;
        if (outcome.kind === "landed") {
          setSession(undefined);
          return;
        }
        if (
          outcome.kind !== "refused" ||
          !(outcome.refusal instanceof ApiError) ||
          outcome.refusal.status !== 409
        ) {
          return;
        }
        setConflict(outcome.refusal);
        setSession(undefined);
        void client.invalidateQueries({ exact: true, queryKey: planItemsKey(issue) });
      }),
    [client, issue, subject, writes]
  );
  const pendingWrite = useHeldThroughAnswer(write.isPending || write.keptPending);
  const pending = pendingWrite || !itemsReady;
  const controls = useRef<HTMLDivElement>(null);
  const noteFocus = useFocusPlace(
    () => controls.current,
    () => null
  );
  const error = conflict ?? write.error;
  const goalId = goal?.goal_id;
  const send = (act: GoalAct) => {
    // A click can reach this render after a landing has already changed the cached goal.
    const latest = client.getQueryState<PlanItems>(planItemsKey(issue));
    if (
      latest?.fetchStatus !== "idle" ||
      latest.status !== "success" ||
      latest.data?.goal !== data.goal ||
      writes.picked({ subject }).some(isLive)
    ) {
      return;
    }
    setConflict(null);
    write.mutate(act);
  };
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: this records focus for presses on the controls inside it.
    <div
      className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-2 text-sm"
      {...ARM_ON_PRESS}
      onFocus={noteFocus}
      ref={controls}
    >
      {holder ? (
        <span className="min-w-0 [overflow-wrap:anywhere]">
          Goal holder:{" "}
          {holder.session_id ? (
            <AgentName sessionId={holder.session_id} storedTitle={undefined} />
          ) : (
            "Architect"
          )}
        </span>
      ) : null}
      {choosing ? (
        <AgentRecipientList
          ariaDisabled={pending}
          excludeSessionId={holderSession}
          label="Goal session"
          mode="single"
          onPick={setSession}
          value={picked}
        />
      ) : null}
      {moving ? (
        <Chip
          {...heldPress(pending || picked === undefined, () => {
            if (picked !== undefined) send({ kind: "move", session: picked });
          })}
        >
          Move goal
        </Chip>
      ) : null}
      {/* Keep the same focused button when a successful write changes its next action. */}
      {canAct && (goal !== null || !closed) ? (
        <Chip
          {...heldPress(
            pending || (goal === null ? choosing && picked === undefined : !goalId),
            () => {
              if (goal === null) {
                send(picked === undefined ? { kind: "start" } : { kind: "start", session: picked });
              } else if (goalId) {
                send({ kind: "stop", goalId });
              }
            }
          )}
        >
          {goal === null ? "Start goal" : "Stop goal"}
        </Chip>
      ) : null}
      {error ? (
        <p className={dangerText} role="alert">
          {error.message}
        </p>
      ) : null}
    </div>
  );
}

function ChangedItem({
  change,
}: {
  change: NonNullable<PlanCheckIn["changes"]>[number];
}): ReactNode {
  const { from, to } = change;
  return (
    <li>
      <span className="font-semibold">{to.title || change.item_id}</span>
      <ul className="ml-3">
        {from?.state === to.state || to.state === undefined ? null : (
          <li>
            State: {from?.state ? `${ownerStateWords[from.state]} → ` : ""}
            {ownerStateWords[to.state]}
          </li>
        )}
        {from?.holder_session === to.holder_session ? null : (
          <li>
            Holder:{" "}
            {from?.holder_session ? (
              <AgentName sessionId={from.holder_session} storedTitle={undefined} />
            ) : (
              "Unassigned"
            )}
            {" → "}
            {to.holder_session ? (
              <AgentName sessionId={to.holder_session} storedTitle={undefined} />
            ) : (
              "Unassigned"
            )}
          </li>
        )}
        {from?.waits_on?.kind === to.waits_on?.kind &&
        from?.waits_on?.ref === to.waits_on?.ref ? null : (
          <li>Wait: {to.waits_on ? <WaitValue wait={to.waits_on} /> : "Cleared"}</li>
        )}
        {from?.check_at === to.check_at ? null : (
          <li>Check again: {to.check_at ? <Timestamp at={to.check_at} /> : "Cleared"}</li>
        )}
        {from?.evidence_url === to.evidence_url ? null : (
          <li>
            {to.evidence_url ? (
              <PlanRecordLink label="Evidence" reference={to.evidence_url} />
            ) : (
              "Evidence cleared"
            )}
          </li>
        )}
        {from?.reason === to.reason ? null : (
          <li>
            {/* plan-drop-reason */}
            {to.reason || "Reason cleared"}
          </li>
        )}
        {from?.requested_by?.link === to.requested_by?.link &&
        from?.requested_by?.person === to.requested_by?.person ? null : (
          <li>
            {to.requested_by ? (
              <PlanRecordLink
                label={`Requested by ${to.requested_by.person}`}
                reference={to.requested_by.link}
              />
            ) : (
              "Requester cleared"
            )}
          </li>
        )}
        {from?.decided_by?.link === to.decided_by?.link &&
        from?.decided_by?.person === to.decided_by?.person &&
        from?.decided_by?.confirmed === to.decided_by?.confirmed ? null : (
          <li>
            {to.decided_by ? <PlanDropDecisionLink decision={to.decided_by} /> : "Decision cleared"}
          </li>
        )}
      </ul>
    </li>
  );
}

function CheckInHistory({ data, issue }: { data: PlanItems; issue: string }): ReactNode {
  const [open, setOpen] = useState(false);
  const history = useInfiniteQuery<
    PlanCheckIns,
    Error,
    InfiniteData<PlanCheckIns>,
    readonly string[],
    number | undefined
  >({
    enabled: open,
    getNextPageParam: (page) => page.next_before ?? undefined,
    initialPageParam: undefined as number | undefined,
    queryFn: ({ pageParam }) => api.listPlanUpdates(issue, pageParam),
    queryKey: planUpdatesKey(issue),
  });
  const section = useRef<HTMLElement>(null);
  const noteFocus = useFocusPlace(
    () => section.current,
    () => null
  );
  const paging = useHeldThroughAnswer(history.isFetchingNextPage);
  const latest = data.latest_check_in;
  return latest ? (
    <section
      aria-label="Plan check-ins"
      className="min-w-0 space-y-1 [overflow-wrap:anywhere]"
      {...ARM_ON_PRESS}
      onFocus={noteFocus}
      ref={section}
    >
      <p className="whitespace-pre-wrap text-sm">
        <strong>Latest check-in:</strong> {latest.note}
      </p>
      <DisclosureToggle expanded={open} label="Check-in history" onToggle={() => setOpen(!open)} />
      {open ? (
        <>
          {history.isError ? (
            <QueryError
              message={history.error.message}
              onRetry={
                history.isFetchNextPageError
                  ? () => void history.fetchNextPage({ cancelRefetch: false })
                  : () => void history.refetch({ cancelRefetch: false })
              }
              retryLabel={
                history.isFetchNextPageError ? "Retry older check-ins" : "Retry check-in history"
              }
              retrying={history.isFetching}
            />
          ) : null}
          {history.isPending ? (
            <p role="status" className="text-sm">
              Loading check-ins…
            </p>
          ) : null}
          <ol aria-label="Check-in entries" className="space-y-2">
            {history.data?.pages.flatMap((page) =>
              (page.items ?? []).map((entry) => (
                <li className="space-y-1 rounded-md border border-page-line p-2" key={entry.seq}>
                  <p className={`text-xs ${textMutedOnSurface}`}>
                    <AgentName actor={entry.actor} /> · <Timestamp at={entry.at} />
                  </p>
                  <p className="whitespace-pre-wrap text-sm">{entry.note}</p>
                  <ul className="space-y-1 text-xs">
                    {entry.changes?.map((change) => (
                      <ChangedItem change={change} key={change.item_id} />
                    ))}
                  </ul>
                </li>
              ))
            )}
          </ol>
          {history.hasNextPage ? (
            <Chip
              {...heldPress(
                history.isFetching || paging,
                () => void history.fetchNextPage({ cancelRefetch: false })
              )}
            >
              Older check-ins
            </Chip>
          ) : null}
        </>
      ) : null}
    </section>
  ) : null;
}

export function PlanWorkHeader({
  closed,
  issue,
  items,
}: {
  closed: boolean;
  issue: string;
  items: UseQueryResult<PlanItems>;
}): ReactNode {
  const data = items.data;
  const failure = items.isError ? (
    <QueryError
      message={`Could not load Plan state: ${items.error.message}`}
      onRetry={() => void items.refetch({ cancelRefetch: false })}
      retrying={items.isFetching}
    />
  ) : null;
  if (data === undefined) return failure;
  return (
    <section aria-label="Plan goal and check-ins" className="mb-2.5 min-w-0 space-y-2" key={issue}>
      {failure}
      <GoalControls
        closed={closed}
        data={data}
        issue={issue}
        itemsReady={items.isSuccess && items.fetchStatus === "idle"}
      />
      <CheckInHistory data={data} issue={issue} />
    </section>
  );
}
