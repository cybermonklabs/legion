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

function milestonesOf(answer: unknown): MilestoneRead[] | undefined {
  if (typeof answer !== "object" || answer === null) return undefined;
  const listed: unknown = Reflect.get(answer, "milestones");
  return Array.isArray(listed) ? (listed as MilestoneRead[]) : undefined;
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

const milestoneDueWrite = defineWriteKind<MilestoneDue>({
  kept: shape.record({
    issueKey: shape.string,
    milestoneId: shape.string,
    value: shape.nullable(shape.string),
  }),
  landed: (client, write, answer) => {
    const { issueKey } = write.detail;
    if (dueWritesOut(client, issueKey)) return;
    const listed = milestonesOf(answer);
    if (listed === undefined) {
      readAgain(client, issueKey);
      return;
    }
    client.setQueryData(issueMilestonesQuery(issueKey).queryKey, listed);
  },
  name: "milestone-due",
  refused: (client, write) => readAgain(client, write.detail.issueKey),
  undone: (client, write) => readAgain(client, write.detail.issueKey),
});

export function writeMilestoneDue(client: QueryClient, detail: MilestoneDue, name: string): void {
  const { issueKey, milestoneId, value } = detail;
  const queryKey = issueMilestonesQuery(issueKey).queryKey;
  const release = holdBackReads(client, { keys: [queryKey] });
  replaceQueryData<MilestoneRead[]>(client, queryKey, (current) =>
    current?.map((one) => (one.id === milestoneId ? { ...one, due_date: value } : one))
  );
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
