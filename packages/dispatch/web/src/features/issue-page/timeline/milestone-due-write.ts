import type { MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import type { QueryClient } from "@tanstack/react-query";

import { writeRequest } from "../../../api/client";
import { issueMilestonesQuery } from "../../../api/queries";
import { holdBackReads, replaceQueryData } from "../../../api/query-client";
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

interface PendingDay {
  readonly confirmed: string | null;
  readonly token: string;
}

const pendingDays = new WeakMap<QueryClient, Map<string, PendingDay>>();
let written = 0;

function pendingOf(client: QueryClient): Map<string, PendingDay> {
  const held = pendingDays.get(client) ?? new Map<string, PendingDay>();
  pendingDays.set(client, held);
  return held;
}

function slotOf(detail: MilestoneDue): string {
  return `${detail.issueKey}\u0000${detail.milestoneId}`;
}

function confirmedIn(answer: unknown, detail: MilestoneDue): string | null {
  if (typeof answer !== "object" || answer === null) return detail.value;
  const listed: unknown = Reflect.get(answer, "milestones");
  if (!Array.isArray(listed)) return detail.value;
  const one = (listed as Partial<MilestoneRead>[]).find((each) => each.id === detail.milestoneId);
  return one?.due_date === undefined ? detail.value : one.due_date;
}

function showDue(
  client: QueryClient,
  issueKey: string,
  milestoneId: string,
  value: string | null
): void {
  replaceQueryData<MilestoneRead[]>(client, issueMilestonesQuery(issueKey).queryKey, (current) =>
    current?.map((one) => (one.id === milestoneId ? { ...one, due_date: value } : one))
  );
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

function accepted(client: QueryClient, detail: MilestoneDueWrite, answer: unknown): void {
  const held = pendingOf(client);
  const slot = slotOf(detail);
  const pending = held.get(slot);
  if (pending?.token === detail.token) held.delete(slot);
  else if (pending !== undefined) {
    held.set(slot, { ...pending, confirmed: confirmedIn(answer, detail) });
  }
  settle(client, detail.issueKey);
}

function dropped(client: QueryClient, detail: MilestoneDueWrite): void {
  const held = pendingOf(client);
  const slot = slotOf(detail);
  const pending = held.get(slot);
  if (pending?.token === detail.token) {
    held.delete(slot);
    showDue(client, detail.issueKey, detail.milestoneId, pending.confirmed);
  }
  settle(client, detail.issueKey);
}

const milestoneDueWrite = defineWriteKind<MilestoneDueWrite>({
  kept: shape.record({
    issueKey: shape.string,
    milestoneId: shape.string,
    token: shape.string,
    value: shape.nullable(shape.string),
  }),
  landed: (client, write, answer) => accepted(client, write.detail, answer),
  name: "milestone-due",
  refused: (client, write) => dropped(client, write.detail),
  undone: (client, write) => dropped(client, write.detail),
});

export function writeMilestoneDue(client: QueryClient, detail: MilestoneDue, name: string): void {
  const { issueKey, milestoneId, value } = detail;
  const queryKey = issueMilestonesQuery(issueKey).queryKey;
  const held = pendingOf(client);
  const slot = slotOf(detail);
  const prior = held.get(slot);
  const confirmed =
    prior === undefined
      ? (client.getQueryData<MilestoneRead[]>(queryKey)?.find((one) => one.id === milestoneId)
          ?.due_date ?? null)
      : prior.confirmed;
  written += 1;
  const token = `${performance.timeOrigin}:${written}`;
  held.set(slot, { confirmed, token });
  const release = holdBackReads(client, { keys: [queryKey] });
  showDue(client, issueKey, milestoneId, value);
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
