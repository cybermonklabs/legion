import { z } from "zod";
import type {
  IssueWorkflowSnapshot,
  ResultPullRequest,
  TaskCIFailure,
  TaskSlot,
} from "./dispatch-api-v2.generated";
import { PlanTaskFixesDefectSchema, TaskSlotCancelReasonSchema } from "./dispatch-verified-close";
import { lazySchema } from "./lazy-schema";

const key = /* @__PURE__ */ lazySchema("key", () => z.string().min(1));
const revision = /* @__PURE__ */ lazySchema("revision", () => z.number().int().nonnegative());
const timestamp = /* @__PURE__ */ lazySchema("timestamp", () => z.iso.datetime({ offset: true }));

const issueTask = /* @__PURE__ */ lazySchema("issueTask", () =>
  z.object({ issue: key, task_key: key })
);
const issueState = /* @__PURE__ */ lazySchema("issueState", () =>
  z.object({ issue: key, status: key, open: z.boolean() })
);
const personAction = /* @__PURE__ */ lazySchema("personAction", () =>
  z.object({
    event_id: z.number().int().positive(),
    sequence: revision,
    at: timestamp,
    actor: z.looseObject({ kind: key, id: key }),
  })
);

const approval = /* @__PURE__ */ lazySchema("approval", () =>
  z.object({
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
  })
);

const ask = /* @__PURE__ */ lazySchema("ask", () =>
  z.looseObject({
    id: z.uuid(),
    revision,
    state: z.enum(["open", "answered", "resolved"]),
    opened: personAction.nullable(),
    wait: z
      .object({
        id: key,
        ask_revision: revision,
        deadline: timestamp.optional(),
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
  })
);

const notice = /* @__PURE__ */ lazySchema("notice", () =>
  z.looseObject({
    id: key,
    kind: z.enum(["message", "comment", "thread", "wait_answer"]),
    source_id: key,
    recipient: key,
    state: z.enum(["pending", "queued", "sent", "unread"]),
    owed_at: timestamp,
  })
);

const taskBrief = /* @__PURE__ */ lazySchema("taskBrief", () =>
  z.looseObject({
    text: z.string().optional(),
    guidance: z.object({ skills: z.string(), docs: z.string() }),
    role_prompt: z.string().nullable(),
  })
);

const openingPullRequest = /* @__PURE__ */ lazySchema("openingPullRequest", () =>
  z.object({
    repository: key,
    number: z.number().int().positive(),
    merge_commit: z.string().optional(),
    pull_id: z.number().int().positive().optional(),
    repository_id: z.number().int().positive().optional(),
  } satisfies Record<keyof ResultPullRequest, z.ZodType>)
);

// Dispatch answers these facts in the same issue snapshot as the generated plan and attempt records.
// Loose objects preserve fields owned by the existing OpenAPI components.
// The facts schema reads the shapes of verified-close schemas that are built lazily, so it is
// built on first use too: nothing builds a lazy schema when the module loads.
const facts = /* @__PURE__ */ lazySchema("workflowSnapshotFacts", () =>
  z.object({
    issue: key,
    revision,
    status: key,
    labeled: z.boolean(),
    approval,
    parent: issueTask.nullable(),
    opening_pull_request: openingPullRequest.nullable(),
    plan: z
      .looseObject({
        production_check_role: key.optional(),
        tasks: z.array(taskBrief.extend(PlanTaskFixesDefectSchema.shape)).nullable(),
      })
      .nullable(),
    tasks: z.array(
      z.looseObject({
        ...TaskSlotCancelReasonSchema.shape,
        key,
        role: key,
        serves: key.nullable(),
        merge_occurrence: key.nullable(),
        readiness_revision: revision,
        release_required: z.boolean().optional(),
        ready: z.boolean(),
        launch_ready: z.boolean(),
        child: issueState.nullable(),
      })
    ),
    attempts: z.array(z.looseObject({ definition: taskBrief })),
    children: z.array(issueState.extend({ task_key: key, labeled: z.boolean() })),
    asks: z.array(ask),
    people: z.looseObject({ notices: z.array(notice) }),
    admission: z.object({ eligible: z.boolean(), rank: key.nullable(), blocked_by: z.array(key) }),
    ci_failures: z.array(z.looseObject({ log_url: z.url().nullable() })),
  })
);

export const WorkflowSnapshotFactsSchema = /* @__PURE__ */ lazySchema(
  "workflowSnapshotFactsLoose",
  () => facts.loose()
);

type Facts = z.output<typeof facts>;
type PlanFacts = NonNullable<Facts["plan"]>;
type SnapshotPlan = NonNullable<IssueWorkflowSnapshot["plan"]>;
type WorkflowPlan = Omit<SnapshotPlan, "tasks"> & {
  production_check_role?: PlanFacts["production_check_role"];
  tasks:
    | (NonNullable<SnapshotPlan["tasks"]>[number] & NonNullable<PlanFacts["tasks"]>[number])[]
    | null;
};

export type WorkflowSnapshot = Omit<IssueWorkflowSnapshot, keyof Facts> &
  Omit<Facts, "plan" | "tasks" | "attempts" | "ci_failures"> & {
    plan: WorkflowPlan | null;
    tasks: (TaskSlot & Facts["tasks"][number])[];
    attempts: (IssueWorkflowSnapshot["attempts"][number] & Facts["attempts"][number])[];
    ci_failures: (TaskCIFailure & Facts["ci_failures"][number])[];
  };
