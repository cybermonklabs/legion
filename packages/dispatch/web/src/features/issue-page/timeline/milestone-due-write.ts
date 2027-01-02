import type { MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { useMemo, useSyncExternalStore } from "react";

import { writeRequest } from "../../../api/client";
import { issueMilestonesQuery } from "../../../api/queries";
import { holdBackReads } from "../../../api/query-client";
import { shape } from "../../writes/tab-storage";
import { useWriteSelection, writesOf } from "../../writes/useWrites";
import { defineWriteKind, ofKind } from "../../writes/write-kind";
import { firstPress, isLive, type Write } from "../../writes/write-rows";
import { TIMELINE_WORDS } from "./timeline-words";

export interface MilestoneDue {
  readonly issueKey: string;
  readonly milestoneId: string;
  readonly value: string | null;
}

interface AcceptedDay {
  readonly acceptedAt: number;
  readonly id: number;
  readonly milestoneId: string;
  readonly pressed: number;
  readonly value: string | null;
}

interface DayStore {
  readonly accepted: Map<string, readonly AcceptedDay[]>;
  readonly listeners: Set<() => void>;
  readonly readsBegun: Map<string, number>;
  readonly subscribe: (listener: () => void) => () => void;
}

const stores = new WeakMap<QueryClient, DayStore>();
let moment = 0;

function tell(store: DayStore): void {
  for (const listener of [...store.listeners]) listener();
}

function keep(store: DayStore, issueKey: string, days: readonly AcceptedDay[]): void {
  if (days.length === 0) store.accepted.delete(issueKey);
  else store.accepted.set(issueKey, days);
  tell(store);
}

function readLanded(store: DayStore, issueKey: string): void {
  const days = store.accepted.get(issueKey);
  const begun = store.readsBegun.get(issueKey);
  if (days === undefined || begun === undefined) return;
  const kept = days.filter((day) => day.acceptedAt >= begun);
  if (kept.length !== days.length) keep(store, issueKey, kept);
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
    accepted: new Map(),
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

function dueWritesOf(rows: readonly Write[], issueKey: string): readonly Write<MilestoneDue>[] {
  return rows.flatMap((row) => {
    const due = ofKind(row, milestoneDueWrite);
    return due?.detail.issueKey === issueKey && (isLive(due) || due.status === "made") ? [due] : [];
  });
}

function laid(
  milestones: readonly MilestoneRead[] | undefined,
  writes: readonly Write<MilestoneDue>[],
  accepted: readonly AcceptedDay[] | undefined
): readonly MilestoneRead[] | undefined {
  if (milestones === undefined) return milestones;
  const days = [
    ...(accepted ?? []),
    ...writes.map((write) => ({
      id: write.id,
      milestoneId: write.detail.milestoneId,
      pressed: firstPress(write),
      value: write.detail.value,
    })),
  ];
  if (days.length === 0) return milestones;
  const newest = new Map<string, (typeof days)[number]>();
  for (const day of days) {
    const held = newest.get(day.milestoneId);
    if (
      held === undefined ||
      day.pressed - held.pressed > 0 ||
      (day.pressed === held.pressed && day.id >= held.id)
    ) {
      newest.set(day.milestoneId, day);
    }
  }
  return milestones.map((one) => {
    const day = newest.get(one.id);
    return day === undefined ? one : { ...one, due_date: day.value };
  });
}

export function laidOver(
  client: QueryClient,
  issueKey: string,
  milestones: readonly MilestoneRead[] | undefined
): readonly MilestoneRead[] | undefined {
  return laid(
    milestones,
    dueWritesOf(writesOf(client).rows(), issueKey),
    storeOf(client).accepted.get(issueKey)
  );
}

export function useMilestonesShown(
  issueKey: string,
  milestones: readonly MilestoneRead[] | undefined
): readonly MilestoneRead[] | undefined {
  const store = storeOf(useQueryClient());
  const accepted = useSyncExternalStore(store.subscribe, () => store.accepted.get(issueKey));
  const writes = useWriteSelection(`milestone-due:${issueKey}`, [{ kind: DUE_KIND }], (rows) =>
    dueWritesOf(rows, issueKey)
  );
  return useMemo(() => laid(milestones, writes, accepted), [accepted, milestones, writes]);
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

function accepted(client: QueryClient, write: Write<MilestoneDue>): void {
  const store = storeOf(client);
  const { issueKey, milestoneId, value } = write.detail;
  moment += 1;
  const day = { acceptedAt: moment, id: write.id, milestoneId, pressed: firstPress(write), value };
  keep(store, issueKey, [
    ...(store.accepted.get(issueKey) ?? []).filter((one) => one.id !== write.id),
    day,
  ]);
  settle(client, issueKey);
}

const DUE_KIND = "milestone-due";

const milestoneDueWrite = defineWriteKind<MilestoneDue>({
  kept: shape.record({
    issueKey: shape.string,
    milestoneId: shape.string,
    value: shape.nullable(shape.string),
  }),
  landed: (client, write) => accepted(client, write),
  name: DUE_KIND,
  refused: (client, write) => settle(client, write.detail.issueKey),
  undone: (client, write) => settle(client, write.detail.issueKey),
});

export function writeMilestoneDue(client: QueryClient, detail: MilestoneDue, name: string): void {
  const { issueKey, milestoneId, value } = detail;
  const queryKey = issueMilestonesQuery(issueKey).queryKey;
  const release = holdBackReads(client, { keys: [queryKey] });
  writesOf(client)
    .run({
      detail,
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
