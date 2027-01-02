import type { MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { useMemo, useSyncExternalStore } from "react";

import { writeRequest } from "../../../api/client";
import { issueMilestonesQuery } from "../../../api/queries";
import { holdBackReads } from "../../../api/query-client";
import { shape } from "../../writes/tab-storage";
import { writesOf } from "../../writes/useWrites";
import { defineWriteKind, ofKind } from "../../writes/write-kind";
import { isLive } from "../../writes/write-rows";
import { TIMELINE_WORDS } from "./timeline-words";

export interface MilestoneDue {
  readonly issueKey: string;
  readonly milestoneId: string;
  readonly value: string | null;
}

interface MilestoneDueWrite extends MilestoneDue {
  readonly token: string;
}

interface WaitingDay {
  readonly acceptedAt?: number;
  readonly token: string;
  readonly value: string | null;
}

type IssueDays = ReadonlyMap<string, readonly WaitingDay[]>;

interface DayStore {
  readonly days: Map<string, IssueDays>;
  readonly listeners: Set<() => void>;
  readonly readsBegun: Map<string, number>;
  readonly subscribe: (listener: () => void) => () => void;
}

const stores = new WeakMap<QueryClient, DayStore>();
let written = 0;
let moment = 0;

function tell(store: DayStore): void {
  for (const listener of [...store.listeners]) listener();
}

function put(store: DayStore, issueKey: string, held: Map<string, readonly WaitingDay[]>): void {
  for (const [id, days] of held) if (days.length === 0) held.delete(id);
  if (held.size === 0) store.days.delete(issueKey);
  else store.days.set(issueKey, held);
  tell(store);
}

function readLanded(store: DayStore, issueKey: string): void {
  const held = store.days.get(issueKey);
  const begun = store.readsBegun.get(issueKey);
  if (held === undefined || begun === undefined) return;
  const stale = (day: WaitingDay) => day.acceptedAt !== undefined && day.acceptedAt < begun;
  if (![...held.values()].some((days) => days.some(stale))) return;
  put(
    store,
    issueKey,
    new Map([...held].map(([id, days]) => [id, days.filter((day) => !stale(day))]))
  );
}

function milestonesIssue(queryKey: readonly unknown[]): string | undefined {
  const [scope, issueKey, part] = queryKey;
  return scope === "issue" && part === "milestones" && typeof issueKey === "string"
    ? issueKey
    : undefined;
}

function storeOf(client: QueryClient): DayStore {
  const known = stores.get(client);
  if (known !== undefined) return known;
  const listeners = new Set<() => void>();
  const store: DayStore = {
    days: new Map(),
    listeners,
    readsBegun: new Map(),
    subscribe: (listener) => {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
  };
  stores.set(client, store);
  client.getQueryCache().subscribe((event) => {
    if (event.type !== "updated") return;
    const issueKey = milestonesIssue(event.query.queryKey);
    if (issueKey === undefined) return;
    if (event.action.type === "fetch") {
      moment += 1;
      store.readsBegun.set(issueKey, moment);
    } else if (event.action.type === "success" && event.action.manual !== true) {
      readLanded(store, issueKey);
    }
  });
  return store;
}

function change(
  client: QueryClient,
  detail: MilestoneDue,
  next: (days: readonly WaitingDay[]) => readonly WaitingDay[]
): void {
  const store = storeOf(client);
  const held = new Map(store.days.get(detail.issueKey));
  held.set(detail.milestoneId, next(held.get(detail.milestoneId) ?? []));
  put(store, detail.issueKey, held);
}

function laid(
  milestones: readonly MilestoneRead[] | undefined,
  held: IssueDays | undefined
): readonly MilestoneRead[] | undefined {
  if (milestones === undefined || held === undefined) return milestones;
  return milestones.map((one) => {
    const shown = held.get(one.id)?.at(-1);
    return shown === undefined ? one : { ...one, due_date: shown.value };
  });
}

export function laidOver(
  client: QueryClient,
  issueKey: string,
  milestones: readonly MilestoneRead[] | undefined
): readonly MilestoneRead[] | undefined {
  return laid(milestones, storeOf(client).days.get(issueKey));
}

export function useMilestonesShown(
  issueKey: string,
  milestones: readonly MilestoneRead[] | undefined
): readonly MilestoneRead[] | undefined {
  const store = storeOf(useQueryClient());
  const held = useSyncExternalStore(store.subscribe, () => store.days.get(issueKey));
  return useMemo(() => laid(milestones, held), [held, milestones]);
}

function readAgain(client: QueryClient, issueKey: string): void {
  void client.invalidateQueries({
    exact: true,
    queryKey: issueMilestonesQuery(issueKey).queryKey,
  });
}

function dueWritesOut(client: QueryClient, issueKey: string): boolean {
  return writesOf(client)
    .rows()
    .some((row) => {
      const due = ofKind(row, milestoneDueWrite);
      return due?.detail.issueKey === issueKey && isLive(due);
    });
}

function settle(client: QueryClient, issueKey: string): void {
  if (!dueWritesOut(client, issueKey)) readAgain(client, issueKey);
}

function accepted(client: QueryClient, detail: MilestoneDueWrite): void {
  moment += 1;
  const at = moment;
  change(client, detail, (days) =>
    days.map((day) => (day.token === detail.token ? { ...day, acceptedAt: at } : day))
  );
  settle(client, detail.issueKey);
}

function dropped(client: QueryClient, detail: MilestoneDueWrite): void {
  change(client, detail, (days) => days.filter((day) => day.token !== detail.token));
  settle(client, detail.issueKey);
}

const milestoneDueWrite = defineWriteKind<MilestoneDueWrite>({
  kept: shape.record({
    issueKey: shape.string,
    milestoneId: shape.string,
    token: shape.string,
    value: shape.nullable(shape.string),
  }),
  landed: (client, write) => accepted(client, write.detail),
  name: "milestone-due",
  refused: (client, write) => dropped(client, write.detail),
  undone: (client, write) => dropped(client, write.detail),
});

export function writeMilestoneDue(client: QueryClient, detail: MilestoneDue, name: string): void {
  const { issueKey, milestoneId, value } = detail;
  const queryKey = issueMilestonesQuery(issueKey).queryKey;
  written += 1;
  const token = `${performance.timeOrigin}:${written}`;
  change(client, detail, (days) => [...days, { token, value }]);
  const release = holdBackReads(client, { keys: [queryKey] });
  writesOf(client)
    .run({
      detail: { ...detail, token },
      issue: issueKey,
      kind: milestoneDueWrite,
      label: TIMELINE_WORDS.milestone_due_write(name, issueKey),
      presentation: "indicator",
      request: writeRequest(
        "patch",
        "/api/v2/issues/{key}",
        { key: issueKey },
        { milestones: { [milestoneId]: { due_date: value } } }
      ),
      target: `milestone-due:${issueKey}:${milestoneId}`,
    })
    .catch(() => {})
    .finally(release);
}
