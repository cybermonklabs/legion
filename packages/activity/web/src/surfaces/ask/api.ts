import type { ZodType } from "zod";
import {
  type AskInput,
  type AskJob,
  type AskTranscript,
  askJobSchema,
  askTranscriptSchema,
} from "../../../../shared/ask";
import { type Selection, selectionParams } from "../../../../shared/contract";
import {
  ActivityReadError,
  fetchActivity,
  noteAccessRefusal,
  readActivityResponse,
  refusesAccess,
  untilWarm,
} from "../../api";

// The request may have reached the server, so the caller cannot tell whether it took effect.
export class AskNoResponseError extends Error {}

const jsonContent = { "Content-Type": "application/json" };
const invalidJob = "The server returned an invalid Ask response.";

/** The service is warming, busy or without a read worker: the question can be sent again later. */
export function isBusy(error: unknown) {
  return (
    error instanceof ActivityReadError && ["busy", "warming", "unavailable"].includes(error.code)
  );
}

async function request<T>(
  url: string,
  init: RequestInit,
  schema: ZodType<T>,
  invalid: string,
  repeatable = false
): Promise<T> {
  let response: Response;
  try {
    // A read or a cancel is safe to send again, so it waits out a warming, busy or unavailable
    // service as other Activity reads do. A new question is not: the first send may have started it.
    response = repeatable
      ? await untilWarm(url, { ...init, signal: init.signal ?? new AbortController().signal })
      : await fetchActivity(url, init);
  } catch (error) {
    if (init.signal?.aborted) throw error;
    throw new AskNoResponseError("Activity did not respond.");
  }
  return readActivityResponse(response, schema, invalid, init.signal);
}

/** A question that a withdrawal ended is a refusal too, though the read of its status succeeded. */
async function job(url: string, init: RequestInit, repeatable = false): Promise<AskJob> {
  const answer = await request(url, init, askJobSchema, invalidJob, repeatable);
  if (answer.status === "failed" && refusesAccess(answer.error.code)) noteAccessRefusal();
  return answer;
}

export function startAsk(selection: Selection, input: AskInput): Promise<AskJob> {
  return job(`/api/ask?${selectionParams(selection)}`, {
    method: "POST",
    headers: jsonContent,
    body: JSON.stringify(input),
  });
}

export function readAsk(id: string, signal: AbortSignal): Promise<AskJob> {
  return job(`/api/ask/status?${new URLSearchParams({ id })}`, { signal }, true);
}

export function cancelAsk(id: string): Promise<AskJob> {
  return job(
    `/api/ask/cancel?${new URLSearchParams({ id })}`,
    { method: "POST", headers: jsonContent },
    true
  );
}

export function readTranscript(href: string, signal: AbortSignal): Promise<AskTranscript> {
  return request(
    href,
    { signal },
    askTranscriptSchema,
    "The server returned an invalid transcript response.",
    true
  );
}
