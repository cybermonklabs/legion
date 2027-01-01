import type { RequestCredential } from "./bearer";
import { type DeadlineTimer, defaultDeadlineTimer } from "./dispatch-launcher-cli-shared";
import { parseV2Error } from "./dispatch-launcher-send";

const TASK_START_BASE_DELAY_MS = 1_000;
const TASK_START_TIMEOUT_MS = 90_000;

const TASK_JSON = "task.json";

export interface TaskStartIdentity {
  readonly issue: string;
  readonly task_key: string;
  readonly attempt: string;
  readonly launch: number;
  readonly binding_id: string;
  readonly team_run: string;
  readonly read_at: string;
}

export interface PendingLaunch {
  readonly attempt: string;
  readonly launch: number;
}

export type TaskStartResult =
  | {
      readonly ok: true;
      readonly text: string;
      readonly identity: TaskStartIdentity;
    }
  | {
      readonly ok: false;
      readonly reason: string;
      readonly conflict?: ConflictIdentity;
      readonly preserve?: boolean;
    };

export interface ConflictIdentity {
  readonly code?: string;
  readonly attempt?: string;
  readonly launch?: number;
  readonly reason: string;
}

export type { DeadlineTimer } from "./dispatch-launcher-cli-shared";

class DeadlineExceeded extends Error {}

function raceAbort<T>(p: Promise<T>, signal: AbortSignal): Promise<T> {
  if (signal.aborted) {
    p.catch(() => {});
    throw new DeadlineExceeded();
  }
  return new Promise<T>((resolve, reject) => {
    const onAbort = () => reject(new DeadlineExceeded());
    signal.addEventListener("abort", onAbort, { once: true });
    p.then(
      (v) => {
        signal.removeEventListener("abort", onAbort);
        resolve(v);
      },
      (e) => {
        signal.removeEventListener("abort", onAbort);
        reject(e);
      }
    );
  });
}

function defaultSleep(ms: number, signal?: AbortSignal): Promise<void> {
  return new Promise<void>((resolve) => {
    const onAbort = () => {
      clearTimeout(id);
      resolve();
    };
    const id = setTimeout(() => {
      signal?.removeEventListener("abort", onAbort);
      resolve();
    }, ms);
    if (signal?.aborted) {
      clearTimeout(id);
      resolve();
      return;
    }
    signal?.addEventListener("abort", onAbort, { once: true });
  });
}

function taskStartPath(sessionId: string): string {
  return `/api/internal/agents/${encodeURIComponent(sessionId)}/task`;
}

function buildQueryString(pending: readonly PendingLaunch[]): string {
  if (pending.length === 0) return "";
  const params = new URLSearchParams();
  for (const launch of new Set(pending.map((p) => `${p.attempt}:${p.launch}`))) {
    params.append("reported", launch);
  }
  return `?${params.toString()}`;
}

function isRetryableStatus(status: number): boolean {
  return status === 429 || status >= 500;
}

function parsed409(body: string): { attempt?: string; launch?: number } {
  try {
    const obj = JSON.parse(body);
    if (typeof obj === "object" && obj !== null) {
      return {
        attempt: typeof obj.attempt === "string" ? obj.attempt : undefined,
        launch:
          typeof obj.launch === "number" && Number.isInteger(obj.launch) ? obj.launch : undefined,
      };
    }
  } catch {}
  return {};
}

export async function authenticatedTaskStart(
  sessionId: string,
  login: () => Promise<
    { config: { url: string; credential: RequestCredential } } | { reason: string }
  >,
  pending: readonly PendingLaunch[],
  fetchImpl?: (...args: Parameters<typeof fetch>) => ReturnType<typeof fetch>,
  sleepImpl?: (ms: number) => Promise<void>,
  timerImpl?: DeadlineTimer
): Promise<TaskStartResult> {
  const timer = timerImpl ?? defaultDeadlineTimer;
  const ac = new AbortController();
  const guard = timer.schedule(TASK_START_TIMEOUT_MS, () => ac.abort());

  const fetchFn = fetchImpl ?? fetch;
  const sleepFn = sleepImpl ?? ((ms: number) => defaultSleep(ms, ac.signal));

  const secrets = new Set<string>();

  function redact(text: string): string {
    let cleaned = text;
    for (const s of secrets) {
      cleaned = cleaned.replaceAll(s, "[REDACTED]");
    }
    return cleaned;
  }

  function timedOut(): TaskStartResult {
    return { ok: false as const, reason: redact("task start: timed out") };
  }

  const queryString = buildQueryString(pending);
  const path = taskStartPath(sessionId);
  try {
    let resolution: Awaited<ReturnType<typeof login>>;
    try {
      resolution = await raceAbort(login(), ac.signal);
    } catch (error) {
      if (error instanceof DeadlineExceeded) return timedOut();
      return { ok: false, reason: "task start: cannot read the worker login" };
    }
    if ("reason" in resolution) return { ok: false, reason: resolution.reason };
    const { url: dispatchUrl, credential } = resolution.config;
    const url = `${dispatchUrl}${path}${queryString}`;
    for (let attempt_i = 0; ; attempt_i++) {
      if (ac.signal.aborted) return timedOut();

      if (attempt_i > 0) {
        const delay = TASK_START_BASE_DELAY_MS * 2 ** (attempt_i - 1);
        try {
          await raceAbort(sleepFn(delay), ac.signal);
        } catch (e) {
          if (e instanceof DeadlineExceeded) return timedOut();
          throw e;
        }
        if (ac.signal.aborted) return timedOut();
      }

      let headers: Readonly<Record<string, string>>;
      try {
        headers = await raceAbort(
          Promise.resolve(credential.headers("GET", url, sessionId, ac.signal)),
          ac.signal
        );
      } catch (e) {
        if (e instanceof DeadlineExceeded) return timedOut();
        return { ok: false as const, reason: redact("task start: credential exchange failed") };
      }
      if (ac.signal.aborted) return timedOut();

      const currentSecret = credential.secret();
      if (currentSecret !== "") secrets.add(currentSecret);

      let response: Response;
      try {
        response = await raceAbort(
          fetchFn(url, {
            method: "GET",
            headers,
            signal: ac.signal,
            redirect: "manual",
          }),
          ac.signal
        );
      } catch (e) {
        if (e instanceof DeadlineExceeded) return timedOut();
        continue;
      }

      if (isRetryableStatus(response.status)) {
        try {
          await raceAbort(response.text(), ac.signal);
        } catch {}
        if (ac.signal.aborted) return timedOut();
        continue;
      }

      let responseBody = "";
      try {
        responseBody = await raceAbort(response.text(), ac.signal);
      } catch (e) {
        if (e instanceof DeadlineExceeded) return timedOut();
        if (response.status === 200) continue;
      }

      if (response.status === 200) {
        if (ac.signal.aborted) return timedOut();

        let parsed: unknown;
        try {
          parsed = JSON.parse(responseBody);
        } catch {
          return { ok: false as const, reason: redact("task start: invalid response") };
        }
        if (typeof parsed !== "object" || parsed === null) {
          return { ok: false as const, reason: redact("task start: invalid response") };
        }
        const obj = parsed as Record<string, unknown>;
        const requiredStrings = [
          "issue",
          "task_key",
          "attempt",
          "binding_id",
          "team_run",
          "text",
          "read_at",
        ] as const;
        for (const field of requiredStrings) {
          if (typeof obj[field] !== "string" || (obj[field] as string) === "") {
            return {
              ok: false as const,
              reason: redact(`task start: response missing ${field}`),
            };
          }
        }
        if (
          typeof obj["launch"] !== "number" ||
          !Number.isInteger(obj["launch"]) ||
          obj["launch"] < 1
        ) {
          return {
            ok: false as const,
            reason: redact("task start: response has invalid launch"),
          };
        }
        if (
          typeof obj["read_at"] !== "string" ||
          Number.isNaN(Date.parse(obj["read_at"] as string))
        ) {
          return {
            ok: false as const,
            reason: redact("task start: response has invalid read_at"),
          };
        }

        const identity: TaskStartIdentity = {
          issue: obj["issue"] as string,
          task_key: obj["task_key"] as string,
          attempt: obj["attempt"] as string,
          launch: obj["launch"] as number,
          binding_id: obj["binding_id"] as string,
          team_run: obj["team_run"] as string,
          read_at: obj["read_at"] as string,
        };

        return { ok: true, text: obj["text"] as string, identity };
      }

      if (response.status === 401) {
        return { ok: false as const, reason: redact("task start: login refused") };
      }

      if (response.status === 404) {
        return {
          ok: false as const,
          reason: redact("no task is ready"),
          preserve: true,
        };
      }

      if (response.status === 403) {
        return { ok: false as const, reason: redact("task start: login refused") };
      }

      if (response.status === 409) {
        const v2 = parseV2Error(responseBody);
        const safeReason =
          v2.error !== undefined
            ? redact(v2.error)
            : v2.code !== undefined
              ? redact(v2.code)
              : "conflict";

        if (v2.code === "TASK_LAUNCH_TAKEN") {
          const conflict = parsed409(responseBody);
          return {
            ok: false as const,
            reason: redact(`task start: ${safeReason}`),
            conflict: {
              code: "TASK_LAUNCH_TAKEN",
              attempt: conflict.attempt,
              launch: conflict.launch,
              reason: safeReason,
            },
          };
        }

        return {
          ok: false as const,
          reason: redact("task start: conflict"),
        };
      }

      return { ok: false as const, reason: redact("task start: request refused") };
    }
  } finally {
    guard.cancel();
    ac.abort();
  }
}

export { buildQueryString, TASK_JSON, TASK_START_TIMEOUT_MS };
