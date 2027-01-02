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

interface ShownDay {
  readonly value: string | null;
}

interface WaitingDay {
  readonly landed?: ShownDay;
  readonly out?: ShownDay & { readonly token: string };
}

type IssueDays = ReadonlyMap<string, WaitingDay>;

interface DayStore {
  readonly days: Map<string, IssueDays>;
  readonly listeners: Set<() => void>;
  readonly subscribe: (listener: () => void) => () => void;
}

const stores = new WeakMap<QueryClient, DayStore>();
let written = 0;

function tell(store: DayStore): void {
  for (const listener of [...store.listeners]) listener();
}

function readLanded(store: DayStore, issueKey: string): void {
  const held = store.days.get(issueKey);
  if (held === undefined || ![...held.values()].some((day) => day.landed !== undefined)) return;
  const kept = new Map<string, WaitingDay>();
  for (const [id, day] of held) if (day.out !== undefined) kept.set(id, { out: day.out });
  if (kept.size === 0) store.days.delete(issueKey);
  else store.days.set(issueKey, kept);
  tell(store);
}

function storeOf(client: QueryClient): DayStore {
  const known = stores.get(client);
  if (known !== undefined) return known;
  const listeners = new Set<() => void>();
  const store: DayStore = {
    days: new Map(),
    listeners,
    subscribe: (listener) => {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
  };
  stores.set(client, store);
  client.getQueryCache().subscribe((event) => {
    if (event.type !== "updated" || event.action.type !== "success") return;
    if (event.action.manual === true) return;
    const [scope, issueKey, part] = event.query.queryKey;
    if (scope !== "issue" || part !== "milestones" || typeof issueKey !== "string") return;
    readLanded(store, issueKey);
  });
  return store;
}

function change(
  client: QueryClient,
  detail: MilestoneDue,
  next: (day: WaitingDay | undefined) => WaitingDay | undefined
): void {
  const store = storeOf(client);
  const held = new Map(store.days.get(detail.issueKey));
  const day = next(held.get(detail.milestoneId));
  if (day === undefined || (day.out === undefined && day.landed === undefined)) {
    held.delete(detail.milestoneId);
  } else held.set(detail.milestoneId, day);
  if (held.size === 0) store.days.delete(detail.issueKey);
  else store.days.set(detail.issueKey, held);
  tell(store);
}

function laid(
  milestones: readonly MilestoneRead[] | undefined,
  held: IssueDays | undefined
): readonly MilestoneRead[] | undefined {
  if (milestones === undefined || held === undefined) return milestones;
  return milestones.map((one) => {
    const day = held.get(one.id);
    const shown = day?.out ?? day?.landed;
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
  change(client, detail, (day) => {
    if (day === undefined) return undefined;
    const landed = { value: detail.value };
    return day.out?.token === detail.token || day.out === undefined
      ? { landed }
      : { landed, out: day.out };
  });
  settle(client, detail.issueKey);
}

function dropped(client: QueryClient, detail: MilestoneDueWrite): void {
  change(client, detail, (day) =>
    day?.out?.token === detail.token
      ? day.landed === undefined
        ? undefined
        : { landed: day.landed }
      : day
  );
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
  change(client, detail, (day) => ({ ...day, out: { token, value } }));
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
