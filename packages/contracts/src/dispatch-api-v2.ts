import { z } from "zod";

export type * from "./dispatch-api-v2.generated";

export interface WorkflowRunReportInput {
  readonly launch: number;
  readonly binding_id: string;
  readonly summary: string;
  readonly verdict?: "pass" | "fail";
  readonly commit?: string;
  readonly body?: string;
  readonly return_to?: number;
  readonly failed_tasks?: readonly string[];
}

export const WorkflowRunReportReceiptSchema = z.object({
  id: z.uuid(),
  issue: z.string().min(1),
  run: z.uuid(),
  launch: z.number().int().positive(),
  session: z.string().min(1),
  summary: z.string(),
  body: z.string(),
  status: z.enum(["accepted", "applied", "returned"]),
  verdict: z.string().optional(),
  commit: z.string().optional(),
  return_to: z.number().int().positive().optional(),
  failed_tasks: z.array(z.string()).optional(),
  reason: z.string().optional(),
  handoff_id: z.uuid().optional(),
  handoff_version: z.number().int().positive().optional(),
});

export type WorkflowRunReportReceipt = z.output<typeof WorkflowRunReportReceiptSchema>;
