import { z } from "zod";
import type { IssueWorkflowSnapshot, TaskCIFailure, TaskSlot } from "./dispatch-api-v2.generated";

const key = z.string().min(1);
const revision = z.number().int().nonnegative();
const timestamp = z.iso.datetime({ offset: true });

const issueTask = z.object({ issue: key, task_key: key });
const issueState = z.object({ issue: key, status: key, open: z.boolean() });
const personAction = z.object({
  event_id: z.number().int().positive(),
  sequence: revision,
  at: timestamp,
  actor: z.looseObject({ kind: key, id: key }),
});

const approval = z.object({
  required: z.boolean(),
  approved: z.boolean(),
  cited: z.array(
    z.object({
      artifact_id: key,
      name: key,
      version: z.number().int().positive(),
      approved: z.boolean(),
    })
  ),
  revision,
});

const ask = z.looseObject({
  id: z.uuid(),
  revision,
  state: z.enum(["open", "answered", "resolved"]),
  opened: personAction.nullable(),
  wait: z
    .object({
      id: key,
      ask_revision: revision,
      task_key: key.nullable(),
      attempt: z.uuid().nullable(),
      declared: personAction,
      answered: personAction.nullable(),
      answer: z
        .looseObject({
          user: key,
          selected: z.array(z.string()).nullable(),
          text: z.string().nullable(),
          at: timestamp,
        })
        .nullable(),
      acknowledged_event_id: z.number().int().positive().nullable(),
    })
    .nullable(),
});

const notice = z.looseObject({
  id: key,
  kind: z.enum(["message", "comment", "thread", "wait_answer"]),
  source_id: key,
  recipient: key,
  state: z.enum(["pending", "queued", "sent", "unread"]),
  owed_at: timestamp,
});

// Dispatch answers these facts in the same issue snapshot as the generated plan and attempt records.
// Loose objects preserve fields owned by the existing OpenAPI components.
const facts = z.object({
  issue: key,
  revision,
  status: key,
  labeled: z.boolean(),
  approval,
  parent: issueTask.nullable(),
  tasks: z.array(
    z.looseObject({
      key,
      role: key,
      serves: key.nullable(),
      merge_occurrence: key.nullable(),
      readiness_revision: revision,
      ready: z.boolean(),
      launch_ready: z.boolean(),
      child: issueState.nullable(),
    })
  ),
  children: z.array(issueState.extend({ task_key: key, labeled: z.boolean() })),
  asks: z.array(ask),
  people: z.looseObject({ notices: z.array(notice) }),
  admission: z.object({ eligible: z.boolean(), rank: key.nullable(), blocked_by: z.array(key) }),
  ci_failures: z.array(z.looseObject({ log_url: z.url().nullable() })),
});

export const WorkflowSnapshotFactsSchema = facts.loose();

type Facts = z.output<typeof facts>;
export type WorkflowSnapshot = Omit<IssueWorkflowSnapshot, keyof Facts> &
  Omit<Facts, "tasks" | "ci_failures"> & {
    tasks: (TaskSlot & Facts["tasks"][number])[];
    ci_failures: (TaskCIFailure & Facts["ci_failures"][number])[];
  };
