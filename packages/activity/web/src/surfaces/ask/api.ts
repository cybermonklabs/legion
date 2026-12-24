import type { ZodType } from "zod";
import {
  type AskInput,
  type AskJob,
  type AskTranscript,
  askJobSchema,
  askTranscriptSchema,
} from "../../../../shared/ask";
import { errorSchema, type Selection, selectionParams } from "../../../../shared/contract";
import { ActivityReadError } from "../../api";

// The request may have reached the server, so the caller cannot tell whether it took effect.
export class AskNoResponseError extends Error {}

const jsonContent = { "Content-Type": "application/json" };
const invalidJob = "The server returned an invalid Ask response.";

async function request<T>(
  url: string,
  init: RequestInit,
  schema: ZodType<T>,
  invalid: string
): Promise<T> {
  let response: Response;
  try {
    response = await fetch(url, init);
  } catch (error) {
    if (init.signal?.aborted) throw error;
    throw new AskNoResponseError("Activity did not respond.");
  }
  const body: unknown = await response.json().catch(() => null);
  if (!response.ok) {
    const error = errorSchema.safeParse(body);
    if (error.success) throw new ActivityReadError(error.data.error.message, error.data.error.code);
    throw new Error(`The server returned HTTP ${response.status}.`);
  }
  const result = schema.safeParse(body);
  if (!result.success) throw new Error(invalid);
  return result.data;
}

export function startAsk(selection: Selection, input: AskInput): Promise<AskJob> {
  return request(
    `/api/ask?${selectionParams(selection)}`,
    { method: "POST", headers: jsonContent, body: JSON.stringify(input) },
    askJobSchema,
    invalidJob
  );
}

export function readAsk(id: string, signal: AbortSignal): Promise<AskJob> {
  return request(
    `/api/ask/status?${new URLSearchParams({ id })}`,
    { signal },
    askJobSchema,
    invalidJob
  );
}

export function cancelAsk(id: string): Promise<AskJob> {
  return request(
    `/api/ask/cancel?${new URLSearchParams({ id })}`,
    { method: "POST", headers: jsonContent },
    askJobSchema,
    invalidJob
  );
}

export function readTranscript(href: string, signal: AbortSignal): Promise<AskTranscript> {
  return request(
    href,
    { signal },
    askTranscriptSchema,
    "The server returned an invalid transcript response."
  );
}
