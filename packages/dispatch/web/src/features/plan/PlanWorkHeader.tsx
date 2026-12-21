import {
  type InfiniteData,
  type UseQueryResult,
  useInfiniteQuery,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { type ReactNode, useState } from "react";

import { api, isNotOfferedYet } from "../../api/client";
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
import type { Agent } from "../../api/types";
import { Chip } from "../../components/Chip";
import { DisclosureToggle } from "../../components/DisclosureToggle";
import { heldPress } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import { dangerText, textMutedOnSurface } from "../../theme/shell-classes";
import { AgentName, useCachedAgentText } from "../refs/AgentName";
import { type AgentList, useAgentRows } from "../refs/agent-registry";
import { Timestamp } from "../refs/Timestamp";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { ownerStateWords, PlanRecordLink, WaitValue } from "./PlanItemDetails";

function SessionPicker({
  picked,
  onPick,
  registry,
}: {
  picked: string;
  onPick: (id: string) => void;
  registry: Pick<AgentList<Agent>, "agents" | "isError" | "isPending"> & {
    refetch: () => Promise<unknown>;
  };
}): ReactNode {
  const { agents, isError, isPending, refetch } = registry;
  const text = useCachedAgentText();
  return (
    <label className="flex min-w-0 max-w-full flex-wrap items-center gap-1.5 text-sm">
      Goal session
      <select
        className="min-w-0 max-w-full rounded-md border border-page-line bg-page-paper px-2 py-1"
        onChange={(event) => onPick(event.currentTarget.value)}
        onFocus={() => void refetch()}
        value={picked}
      >
        <option value="">{isPending ? "Loading sessions…" : "Choose a session"}</option>
        {agents.map((agent) => (
          <option key={agent.session_id} value={agent.session_id}>
            {text.sessionText(agent.session_id, agent.title)}
          </option>
        ))}
      </select>
      {isError ? <span role="alert">Could not load sessions.</span> : null}
      {!isPending && !isError && agents.length === 0 ? <span>No sessions connected.</span> : null}
    </label>
  );
}

function GoalControls({
  data,
  issue,
  closed,
}: {
  data: PlanItems;
  issue: string;
  closed: boolean;
}): ReactNode {
  const person = useQuery(whoAmIQuery()).data;
  const client = useQueryClient();
  const [session, setSession] = useState("");
  const goal = data.goal;
  const active = goal != null && !goal.ended_at;
  const choose = !active && !data.legion_managed;
  const canAct = person?.kind === "user" && (!closed || active);
  const registry = useAgentRows(canAct && choose);
  const picked = registry.agents.some(({ session_id }) => session_id === session) ? session : "";
  const write = useKeyedWrite<unknown, GoalAct>({
    inline: true,
    label: (act) => (act.kind === "stop" ? "Stop goal" : "Start goal"),
    onSuccess: async () => {
      await client.invalidateQueries({ exact: true, queryKey: planItemsKey(issue) });
      setSession("");
    },
    request: (act) => goalRequest(issue, act),
    target: () => `goal:${issue}`,
  });
  const holder = active ? goal?.holder : undefined;
  return (
    <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-2 text-sm">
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
      {canAct && choose ? (
        <SessionPicker onPick={setSession} picked={picked} registry={registry} />
      ) : null}
      {canAct ? (
        <Chip
          {...heldPress(write.isPending || (choose && !picked), () =>
            write.mutate(
              active
                ? { kind: "stop" }
                : choose
                  ? { kind: "start", session: picked }
                  : { kind: "start" }
            )
          )}
        >
          {active ? "Stop goal" : "Start goal"}
        </Chip>
      ) : null}
      {write.error ? (
        <p className={dangerText} role="alert">
          {write.error.message}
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
        {from?.reason === to.reason || !to.reason ? null : <li>{to.reason}</li>}
        {from?.requested_by?.link === to.requested_by?.link || !to.requested_by ? null : (
          <li>
            <PlanRecordLink
              label={`Requested by ${to.requested_by.person}`}
              reference={to.requested_by.link}
            />
          </li>
        )}
        {from?.decided_by?.link === to.decided_by?.link || !to.decided_by ? null : (
          <li>
            <PlanRecordLink
              label={`Decided by ${to.decided_by.person}`}
              reference={to.decided_by.link}
            />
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
  const latest = data.latest_check_in;
  return latest ? (
    <section aria-label="Plan check-ins" className="min-w-0 space-y-1 [overflow-wrap:anywhere]">
      <p className="whitespace-pre-wrap text-sm">
        <strong>Latest check-in:</strong> {latest.note}
      </p>
      <DisclosureToggle expanded={open} label="Check-in history" onToggle={() => setOpen(!open)} />
      {open ? (
        <>
          {history.isError ? (
            <QueryError
              message={history.error.message}
              onRetry={() => void history.refetch()}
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
            <Chip {...heldPress(history.isFetchingNextPage, () => void history.fetchNextPage())}>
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
  const failure =
    items.isError && !isNotOfferedYet(items.error) ? (
      <QueryError
        message={`Could not load Plan state: ${items.error.message}`}
        onRetry={() => void items.refetch()}
        retrying={items.isFetching}
      />
    ) : null;
  if (data === undefined) return failure;
  return (
    <section aria-label="Plan goal and check-ins" className="mb-2.5 min-w-0 space-y-2" key={issue}>
      {failure}
      <GoalControls closed={closed} data={data} issue={issue} />
      <CheckInHistory data={data} issue={issue} />
    </section>
  );
}
