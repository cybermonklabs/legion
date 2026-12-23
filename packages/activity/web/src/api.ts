import type { ZodType } from "zod";
import { errorSchema, type Selection, selectionParams } from "../../shared/contract";

export class ActivityReadError extends Error {
  constructor(
    message: string,
    readonly code: string
  ) {
    super(message);
  }
}

export function isStaleGeneration(error: Error | null) {
  return error instanceof ActivityReadError && error.code === "stale_generation";
}

export async function readActivity<T extends { receipt: Selection & { generation: string } }>(
  path: string,
  schema: ZodType<T>,
  selection: Selection,
  signal: AbortSignal,
  query: Record<string, string> = {}
): Promise<T> {
  const params = selectionParams(selection);
  for (const [key, value] of Object.entries(query)) params.set(key, value);
  const response = await fetch(`${path}?${params}`, { signal });
  const body: unknown = await response.json().catch(() => null);
  if (!response.ok) {
    const error = errorSchema.safeParse(body);
    if (error.success) throw new ActivityReadError(error.data.error.message, error.data.error.code);
    throw new Error(`The server returned HTTP ${response.status}.`);
  }
  const result = schema.safeParse(body);
  if (!result.success) throw new Error("The server returned an invalid activity response.");
  if (query.generation && query.generation !== result.data.receipt.generation) {
    throw new ActivityReadError("The data changed. Reload the Timeline.", "stale_generation");
  }
  return result.data;
}
