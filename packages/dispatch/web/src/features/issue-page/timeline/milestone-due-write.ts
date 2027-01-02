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
  readonly before: string | null;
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

function putBack(client: QueryClient, detail: MilestoneDueWrite): void {
  showDue(client, detail.issueKey, detail.milestoneId, detail.before);
  settle(client, detail.issueKey);
}

const milestoneDueWrite = defineWriteKind<MilestoneDueWrite>({
  kept: shape.record({
    before: shape.nullable(shape.string),
    issueKey: shape.string,
    milestoneId: shape.string,
    value: shape.nullable(shape.string),
  }),
  landed: (client, write) => settle(client, write.detail.issueKey),
  name: "milestone-due",
  refused: (client, write) => putBack(client, write.detail),
  undone: (client, write) => putBack(client, write.detail),
});

export function writeMilestoneDue(client: QueryClient, detail: MilestoneDue, name: string): void {
  const { issueKey, milestoneId, value } = detail;
  const queryKey = issueMilestonesQuery(issueKey).queryKey;
  const before =
    client.getQueryData<MilestoneRead[]>(queryKey)?.find((one) => one.id === milestoneId)
      ?.due_date ?? null;
  const release = holdBackReads(client, { keys: [queryKey] });
  showDue(client, issueKey, milestoneId, value);
  writesOf(client)
    .run({
      detail: { ...detail, before },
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
