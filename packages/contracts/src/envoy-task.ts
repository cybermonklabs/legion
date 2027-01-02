import { z } from "zod";
import { lazySchema } from "./lazy-schema";

export const TASK_MODE = "task";
// A task receipt names this delivery when the listener stored the task as an ordinary message,
// because the recipient could not take it as a native task.
export const TASK_MESSAGE_DELIVERY = "message";
export const TASK_SEND_PATH = "/v1/messages/task";
export const TASK_CLAIM_PATH = "/v1/messages/task/claim";
export const TASK_RECEIPT_PATH = "/v1/messages/task/receipt";
export const TASK_CAPABILITY = "agent-task-v1";
export const TASK_SUBJECT_PREFIX = "envoy.task.v1.";
export const TASK_ACCEPTED = "agent-task-accepted";

const taskID = /^agent-task-[a-f0-9]{64}$/;
const receiveKey = /^[a-f0-9]{64}$/;

export const TaskWakeSchema = /* @__PURE__ */ lazySchema("TaskWakeSchema", () =>
  z.strictObject({ task_id: z.string().regex(taskID) })
);

const claimFields = () => ({
  session_id: z.string().min(1),
  client_instance_id: z.string().min(1),
  task_id: z.string().regex(taskID),
  receive_key: z.string().regex(receiveKey),
});

export const TaskClaimRequestSchema = /* @__PURE__ */ lazySchema("TaskClaimRequestSchema", () =>
  z.strictObject(claimFields())
);

export const TaskReceiptRequestSchema = /* @__PURE__ */ lazySchema("TaskReceiptRequestSchema", () =>
  z.strictObject({ ...claimFields(), offer_id: z.string().min(1), outcome: z.literal(TASK_ACCEPTED) })
);

export const TaskFrameSchema = /* @__PURE__ */ lazySchema("TaskFrameSchema", () =>
  z.strictObject({
    delivery: z.literal(TASK_MODE),
    source_session: z.string().min(1),
    target_session: z.string().min(1),
    message: z.string().refine((body) => {
      const start = body.trimStart();
      return start !== "" && !start.startsWith("/") && !start.startsWith("!");
    }),
    call_id: z.string().min(1),
    task_id: z.string().regex(taskID),
    instance: z.string().min(1),
    read_only: z.boolean(),
    offer_id: z.string().min(1),
  })
);

export const TaskReceiptSchema = /* @__PURE__ */ lazySchema("TaskReceiptSchema", () =>
  z.strictObject({
    delivery: z.enum([TASK_MODE, TASK_MESSAGE_DELIVERY]),
    task_id: z.string().regex(taskID),
    recipient: z.string().min(1),
  })
);

export type TaskFrame = z.infer<typeof TaskFrameSchema>;
export type TaskReceipt = z.infer<typeof TaskReceiptSchema>;
export type TaskClaimRequest = z.infer<typeof TaskClaimRequestSchema>;
export type TaskReceiptRequest = z.infer<typeof TaskReceiptRequestSchema>;
