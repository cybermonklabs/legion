import type { ZodType, z } from "zod";
import {
  effectCaseRequestSchema,
  effectCasesSchema,
  effectMergeSchema,
  type effectRequestSchema,
  effectResponseSchema,
} from "../../../../server/surfaces/change-effect/contract";
import { errorSchema } from "../../../../shared/contract";
import { apiRoutes } from "../../../../shared/page-markers";
import { ActivityReadError, untilWarmWithoutWindow } from "../../api";

const endpoint = apiRoutes.changeEffect;
export type EffectRequest = z.infer<typeof effectRequestSchema>;

// Like the other surfaces, a read waits while the service warms and tries a busy or unavailable
// answer again a few times.
async function read<T>(
  path: string,
  schema: ZodType<T>,
  init: RequestInit & { signal: AbortSignal }
): Promise<T> {
  const response = await untilWarmWithoutWindow(path, init);
  const body: unknown = await response.json().catch(() => null);
  if (!response.ok) {
    const error = errorSchema.safeParse(body);
    if (error.success) throw new ActivityReadError(error.data.error.message, error.data.error.code);
    throw new Error(`The server returned HTTP ${response.status}.`);
  }
  const result = schema.safeParse(body);
  if (!result.success) throw new Error("The server returned an invalid change effect response.");
  return result.data;
}

export function readCases(signal: AbortSignal) {
  return read(`${endpoint}/cases`, effectCasesSchema, { signal });
}

export function readMerge(repository: string, number: string, signal: AbortSignal) {
  const query = new URLSearchParams({ repository, number });
  return read(`${endpoint}/merge?${query}`, effectMergeSchema, { signal });
}

export async function readEffect(request: EffectRequest, signal: AbortSignal) {
  if ("case" in request && !effectCaseRequestSchema.safeParse(request).success) {
    throw new Error("Enter a valid historical case ID in the link.");
  }
  return read(endpoint, effectResponseSchema, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(request),
    signal,
  });
}
