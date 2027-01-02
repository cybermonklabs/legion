import { describe, expect, test } from "bun:test";
import {
  authenticatedTaskStart,
  buildQueryString,
  type DeadlineTimer,
  type PendingLaunch,
  TASK_START_TIMEOUT_MS,
} from "../dispatch-launcher-task-start";
import { createFakeTimers } from "./launcher-test-support";
import { SESSION_ID, VALID_200_BODY } from "./task-start-test-support";

function fakeCredential(opts?: { delayFn?: () => void; secret?: string }) {
  const secretValue = opts?.secret ?? "";
  return {
    scheme: "Bearer" as const,
    async headers(_method?: string, _url?: string, _session?: string, _signal?: AbortSignal) {
      opts?.delayFn?.();
      return { Authorization: "Bearer tok" };
    },
    secret() {
      return secretValue;
    },
  };
}

describe("dispatch task start: monotonic deadline regressions", () => {
  test("delayed credential resolution counts toward 90s total", async () => {
    const clock = createFakeTimers();
    let callCount = 0;

    const result = await authenticatedTaskStart(
      SESSION_ID,
      async () => ({
        config: {
          url: "http://localhost:9999",
          credential: fakeCredential({ delayFn: () => clock.advance(80_000) }),
        },
      }),
      [],
      async () => {
        callCount++;
        clock.advance(15_000);
        throw new Error("timeout");
      },
      async () => {},
      clock.timer
    );

    expect(result.ok).toBe(false);
    if (!result.ok) {
      expect(result.reason).toContain("timed out");
    }
  });

  test("slow body read counts toward deadline and rejects late body", async () => {
    const clock = createFakeTimers();

    const result = await authenticatedTaskStart(
      SESSION_ID,
      async () => ({ config: { url: "http://localhost:9999", credential: fakeCredential() } }),
      [],
      async () => {
        return {
          status: 200,
          async text() {
            clock.advance(95_000);
            return JSON.stringify(VALID_200_BODY);
          },
          headers: new Headers(),
        } as unknown as Response;
      },
      async () => {},
      clock.timer
    );

    expect(result.ok).toBe(false);
    if (!result.ok) {
      expect(result.reason).toContain("timed out");
    }
  });

  test("interruptible backoff is capped by remaining deadline", async () => {
    const clock = createFakeTimers();
    const delays: number[] = [];
    let callCount = 0;

    const result = await authenticatedTaskStart(
      SESSION_ID,
      async () => ({ config: { url: "http://localhost:9999", credential: fakeCredential() } }),
      [],
      async () => {
        callCount++;
        clock.advance(1);
        return new Response("", { status: 503 });
      },
      async (ms) => {
        delays.push(ms);
        clock.advance(ms);
      },
      clock.timer
    );

    expect(result.ok).toBe(false);
    if (!result.ok) {
      expect(result.reason).toContain("timed out");
    }
    expect(callCount).toBe(12);
    expect(clock.now()).toBeGreaterThanOrEqual(TASK_START_TIMEOUT_MS);
  });

  test("backoff delay advances monotonic clock toward timeout", async () => {
    const clock = createFakeTimers();
    let callCount = 0;

    const result = await authenticatedTaskStart(
      SESSION_ID,
      async () => ({ config: { url: "http://localhost:9999", credential: fakeCredential() } }),
      [],
      async () => {
        callCount++;
        return new Response("", { status: 503 });
      },
      async (ms) => {
        clock.advance(ms);
      },
      clock.timer
    );

    expect(result.ok).toBe(false);
    if (!result.ok) {
      expect(result.reason).toContain("timed out");
    }
    expect(callCount).toBe(12);
    expect(clock.now()).toBeGreaterThanOrEqual(TASK_START_TIMEOUT_MS);
  });

  test("genuine partial last delay exceeds remaining time", async () => {
    const clock = createFakeTimers();
    const delays: number[] = [];
    let callCount = 0;

    const result = await authenticatedTaskStart(
      SESSION_ID,
      async () => ({ config: { url: "http://localhost:9999", credential: fakeCredential() } }),
      [],
      async () => {
        callCount++;
        return new Response("", { status: 503 });
      },
      async (ms) => {
        delays.push(ms);
        clock.advance(ms);
      },
      clock.timer
    );

    expect(result.ok).toBe(false);
    if (!result.ok) {
      expect(result.reason).toContain("timed out");
    }

    const lastDelay = delays[delays.length - 1];
    expect(lastDelay).toBe(10_000);

    const prevDelaySum = delays.slice(0, -1).reduce((a, b) => a + b, 0);
    expect(prevDelaySum).toBe(85_000);

    expect(lastDelay).toBeGreaterThan(TASK_START_TIMEOUT_MS - prevDelaySum);
  });
});

describe("dispatch task start: 401 no-retry regression", () => {
  test("401 at transport level makes exactly one fetch call", async () => {
    let callCount = 0;

    const result = await authenticatedTaskStart(
      SESSION_ID,
      async () => ({ config: { url: "http://localhost:9999", credential: fakeCredential() } }),
      [],
      async () => {
        callCount++;
        return new Response(JSON.stringify({ error: "denied" }), {
          status: 401,
        });
      },
      async () => {}
    );

    expect(result.ok).toBe(false);
    expect(callCount).toBe(1);
    if (!result.ok) {
      expect(result.reason).toContain("login refused");
    }
  });
});

describe("dispatch task start: retry exhaustion with deadline", () => {
  test("503 retries with increasing delay within 90s budget", async () => {
    const clock = createFakeTimers();
    let callCount = 0;
    const delays: number[] = [];
    const reuse: Array<boolean | undefined> = [];

    const result = await authenticatedTaskStart(
      SESSION_ID,
      async () => ({ config: { url: "http://localhost:9999", credential: fakeCredential() } }),
      [],
      async (_url, init) => {
        reuse.push(init?.keepalive);
        callCount++;
        return new Response("unavailable", { status: 503 });
      },
      async (ms) => {
        delays.push(ms);
        clock.advance(ms);
      },
      clock.timer
    );

    expect(result.ok).toBe(false);
    if (!result.ok) {
      expect(result.reason).toContain("timed out");
    }
    expect(callCount).toBe(12);
    expect(reuse).toEqual(Array(12).fill(false));
    expect(delays).toEqual([1_000, 2_000, 4_000, 8_000, ...Array(8).fill(10_000)]);
  });

  test.each([60_000, 75_000])(
    "a Dispatch that is back after %d ms gives the task to the same call",
    async (back) => {
      const clock = createFakeTimers();

      const result = await authenticatedTaskStart(
        SESSION_ID,
        async () => ({ config: { url: "http://localhost:9999", credential: fakeCredential() } }),
        [],
        async () =>
          clock.now() < back
            ? new Response("unavailable", { status: 503 })
            : new Response(JSON.stringify(VALID_200_BODY), { status: 200 }),
        async (ms) => {
          clock.advance(ms);
        },
        clock.timer
      );

      expect(result.ok).toBe(true);
      expect(clock.now() - back).toBeLessThanOrEqual(10_000);
    }
  );

  test("429 retries until deadline then reports timed out", async () => {
    const clock = createFakeTimers();
    let callCount = 0;

    const result = await authenticatedTaskStart(
      SESSION_ID,
      async () => ({ config: { url: "http://localhost:9999", credential: fakeCredential() } }),
      [],
      async () => {
        callCount++;
        return new Response("rate limited", { status: 429 });
      },
      async (ms) => {
        clock.advance(ms);
      },
      clock.timer
    );

    expect(result.ok).toBe(false);
    if (!result.ok) {
      expect(result.reason).toContain("timed out");
    }
    expect(callCount).toBe(12);
  });

  test("network error retries until deadline", async () => {
    const clock = createFakeTimers();
    let callCount = 0;

    const result = await authenticatedTaskStart(
      SESSION_ID,
      async () => ({ config: { url: "http://localhost:9999", credential: fakeCredential() } }),
      [],
      async () => {
        callCount++;
        throw new Error("ECONNREFUSED");
      },
      async (ms) => {
        clock.advance(ms);
      },
      clock.timer
    );

    expect(result.ok).toBe(false);
    if (!result.ok) {
      expect(result.reason).toContain("timed out");
    }
    expect(callCount).toBe(12);
  });
});

describe("dispatch task start: rejection race and timer lifetime", () => {
  test("fetch factory that aborts and rejects does not leak unhandled rejection", async () => {
    const clock = createFakeTimers();

    const result = await authenticatedTaskStart(
      SESSION_ID,
      async () => ({ config: { url: "http://localhost:9999", credential: fakeCredential() } }),
      [],
      async () => {
        clock.advance(TASK_START_TIMEOUT_MS + 1_000);
        throw new Error("fetch failed after deadline");
      },
      async () => {},
      clock.timer
    );

    expect(result.ok).toBe(false);
    if (!result.ok) {
      expect(result.reason).toContain("timed out");
    }
  });

  test("default sleep timer is cleared when deadline fires", async () => {
    let guardCancelled = false;
    const shortTimer: DeadlineTimer = {
      schedule(_ms, fn) {
        const id = setTimeout(fn, 20);
        return {
          cancel() {
            clearTimeout(id);
            guardCancelled = true;
          },
        };
      },
    };

    const result = await authenticatedTaskStart(
      SESSION_ID,
      async () => ({ config: { url: "http://localhost:9999", credential: fakeCredential() } }),
      [],
      async () => new Response("unavailable", { status: 503 }),
      undefined,
      shortTimer
    );

    expect(result.ok).toBe(false);
    if (!result.ok) {
      expect(result.reason).toContain("timed out");
    }
    expect(guardCancelled).toBe(true);
  });
});

describe("dispatch task start: query string parsed with URLSearchParams", () => {
  test("reported values round-trip through URLSearchParams", () => {
    const pending: PendingLaunch[] = [
      { attempt: "abc-123", launch: 1 },
      { attempt: "xyz-456", launch: 42 },
    ];
    const qs = buildQueryString(pending);
    expect(qs.startsWith("?")).toBe(true);

    const params = new URLSearchParams(qs.slice(1));
    const values = params.getAll("reported");
    expect(values).toHaveLength(2);
    expect(values).toContain("abc-123:1");
    expect(values).toContain("xyz-456:42");
  });

  test("special characters in attempt are encoded and decoded", () => {
    const qs = buildQueryString([{ attempt: "a+b=c&d", launch: 7 }]);
    const params = new URLSearchParams(qs.slice(1));
    const values = params.getAll("reported");
    expect(values).toEqual(["a+b=c&d:7"]);
  });

  test("duplicate attempts produce distinct reported entries", () => {
    const qs = buildQueryString([
      { attempt: "same", launch: 1 },
      { attempt: "same", launch: 2 },
    ]);
    const params = new URLSearchParams(qs.slice(1));
    const values = params.getAll("reported");
    expect(values).toHaveLength(2);
    expect(values).toContain("same:1");
    expect(values).toContain("same:2");
  });
});

test("a login read that never finishes shares the 90-second task deadline", async () => {
  const clock = createFakeTimers();
  let requests = 0;
  const pending = authenticatedTaskStart(
    SESSION_ID,
    () => new Promise<never>(() => {}),
    [],
    async () => {
      requests++;
      return Response.json(VALID_200_BODY);
    },
    undefined,
    clock.timer
  );
  clock.advance(90_000);
  expect(await pending).toEqual({ ok: false, reason: "task start: timed out" });
  expect(requests).toBe(0);
});

test("a failed worker login identifies the file error without disclosing the credential", async () => {
  let calls = 0;
  const result = await authenticatedTaskStart(
    SESSION_ID,
    async () => {
      throw Object.assign(new Error("synthetic-login-secret"), { code: "EACCES" });
    },
    [],
    async () => {
      calls++;
      return Response.json(VALID_200_BODY);
    }
  );
  expect(result).toEqual({ ok: false, reason: "cannot read the worker login (EACCES)" });
  expect(calls).toBe(0);
});
