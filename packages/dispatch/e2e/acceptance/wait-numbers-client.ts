import {
  AnswerNotKeptError,
  ApiError,
  createApiClient,
  RequestTimeoutError,
  type WriteRequest,
} from "../../web/src/api/client";
import { SendStoppedError, writeUnderKey } from "../../web/src/features/writes/keyed-write";

interface KeyedWrite {
  readonly body: unknown;
  readonly deadline: number;
  readonly id: string;
  readonly key: string;
  readonly login: string;
  readonly method: "POST" | "PATCH";
  readonly path: string;
  readonly url: string;
}

function parseWrite(line: string): KeyedWrite {
  const value: unknown = JSON.parse(line);
  if (typeof value !== "object" || value === null) throw new Error("Expected a keyed write");
  const { body, deadline, id, key, login, method, path, url } = value as Record<string, unknown>;
  if (
    !Number.isSafeInteger(deadline) ||
    typeof deadline !== "number" ||
    typeof id !== "string" ||
    id.length === 0 ||
    typeof key !== "string" ||
    !/^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i.test(key) ||
    typeof login !== "string" ||
    login.length === 0 ||
    (method !== "POST" && method !== "PATCH") ||
    typeof path !== "string" ||
    !path.startsWith("/") ||
    typeof url !== "string"
  ) {
    throw new Error("Invalid keyed write");
  }
  return { body, deadline, id, key, login, method, path, url: new URL(url).href };
}

interface Ending {
  readonly ok: boolean;
  readonly status: number;
  readonly code: string;
  readonly error: string;
}

const pageWithNoScripts = { head: { querySelectorAll: () => [] }, visibilityState: "hidden" };
Object.assign(globalThis, { document: pageWithNoScripts });

function answerIn(error: unknown): Pick<Ending, "status" | "code"> {
  const answer = error instanceof SendStoppedError ? error.cause : error;
  return answer instanceof ApiError || answer instanceof AnswerNotKeptError
    ? { code: answer.code ?? "", status: answer.status }
    : { code: "", status: 0 };
}

async function send({ body, deadline, id, key, login, method, path, url }: KeyedWrite) {
  const request: WriteRequest = { body, method, path };
  const counts = { attempts: 0, refusals: 0, refusedAfterMs: 0, timeouts: 0 };
  let sentAt = 0;
  let status = 0;
  let lastFailure: unknown;

  const client = createApiClient(async (input, init) => {
    const headers = new Headers(init?.headers);
    headers.set("X-Dispatch-User", login);
    counts.attempts += 1;
    sentAt = performance.now();
    const response = await fetch(new URL(String(input), url), { ...init, headers });
    status = response.status;
    return response;
  });

  const stop = new AbortController();
  const timer = setTimeout(() => stop.abort(), Math.max(0, deadline - Date.now()));
  let ending: Ending;
  try {
    await writeUnderKey(
      async (bounds) => {
        lastFailure = undefined;
        try {
          return await client.send(request, bounds);
        } catch (error) {
          lastFailure = error;
          if (error instanceof RequestTimeoutError) counts.timeouts += 1;
          if (
            error instanceof ApiError &&
            error.status === 429 &&
            error.code === "EDIT_QUEUE_FULL"
          ) {
            counts.refusals += 1;
            const refusedAfterMs = Math.round(performance.now() - sentAt);
            counts.refusedAfterMs = Math.max(counts.refusedAfterMs, refusedAfterMs);
          }
          throw error;
        }
      },
      key,
      { carried: null, planned: request, signal: stop.signal }
    );
    const answer = lastFailure === undefined ? { code: "", status } : answerIn(lastFailure);
    ending = { ...answer, error: "", ok: true };
  } catch (error) {
    const last = error === lastFailure ? "" : ` Last attempt: ${lastFailure}`;
    ending = { ...answerIn(error), error: `${error}${last}`, ok: false };
  } finally {
    clearTimeout(timer);
  }
  process.stdout.write(`${JSON.stringify({ id, type: "result", ...ending, ...counts })}\n`);
}

const writes: Promise<void>[] = [];
try {
  for await (const line of console) {
    if (line.trim() === "") continue;
    writes.push(send(parseWrite(line)));
  }
} finally {
  await Promise.all(writes);
}
