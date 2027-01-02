import { afterEach, describe, expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { sendToDispatch } from "../dispatch-launcher-send";
import { readSavedAnswer } from "../dispatch-saved-request";
import { sendClock } from "./launcher-test-support";

const dirs: string[] = [];

afterEach(() => {
  for (const dir of dirs.splice(0)) {
    rmSync(dir, { recursive: true, force: true });
  }
});

function tempDir(): string {
  const dir = mkdtempSync(join(tmpdir(), "send-safety-"));
  dirs.push(dir);
  return dir;
}

function echoKeyResponse(init: RequestInit | undefined, body: string, status: number): Response {
  const headers: Record<string, string> = { "Content-Type": "application/json" };
  const reqHeaders = init?.headers;
  if (reqHeaders) {
    const h = new Headers(reqHeaders as HeadersInit);
    const key = h.get("Idempotency-Key");
    if (key) headers["Idempotency-Key"] = key;
  }
  return new Response(body, { status, headers });
}

function noEchoResponse(body: string, status: number): Response {
  return new Response(body, {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

const canary = `xdp_secret_credential_${crypto.randomUUID()}`;

function credArgs(savedDir: string) {
  return {
    method: "POST" as const,
    path: "/api/internal/issues/INFRA-100/runs/attempt-abc/reports",
    key: crypto.randomUUID(),
    body: '{"test": true}',
    savedDir,
    config: async () => ({
      config: {
        enabled: true as const,
        url: "http://localhost:1",
        credential: {
          scheme: "Bearer" as const,
          headers: async () => ({ Authorization: `Bearer ${canary}` }),
          secret: () => canary,
        },
      },
    }),
  };
}

describe("sendToDispatch: credential in response body", () => {
  test("final answer whose body contains credential: no-answer, no answer file", async () => {
    const testDir = tempDir();
    const args = credArgs(testDir);
    const outcome = await sendToDispatch({
      ...args,
      fetchImpl: async (_url, init) =>
        echoKeyResponse(init, JSON.stringify({ code: "RUN_REPORT_CONFLICT", error: canary }), 409),
    });
    expect(outcome.kind).toBe("no-answer");
    if (outcome.kind === "no-answer") {
      expect(outcome.detail).not.toContain(canary);
      expect(outcome.detail).toBe("response contained credential");
    }
    expect(readSavedAnswer(testDir, args.key)).toBeUndefined();
  });

  test("final answer without credential: written byte-for-byte", async () => {
    const testDir = tempDir();
    const args = credArgs(testDir);
    const exactBody = JSON.stringify({
      code: "RUN_REPORT_CONFLICT",
      error: "ordinary conflict",
    });
    const outcome = await sendToDispatch({
      ...args,
      fetchImpl: async (_url, init) => echoKeyResponse(init, exactBody, 409),
    });
    expect(outcome.kind).toBe("final");
    if (outcome.kind === "final") {
      expect(outcome.body).toBe(exactBody);
    }
    const saved = readSavedAnswer(testDir, args.key);
    expect(saved).toBeDefined();
    if (saved !== undefined) {
      expect(saved.body).toBe(exactBody);
    }
  });

  test("credential in response code field: redacted in not-yet detail and code", async () => {
    const testDir = tempDir();
    const args = credArgs(testDir);
    const outcome = await sendToDispatch({
      ...args,
      fetchImpl: async (_url, init) =>
        echoKeyResponse(init, JSON.stringify({ code: canary, error: "ordinary" }), 403),
    });
    expect(outcome.kind).toBe("not-yet");
    if (outcome.kind === "not-yet") {
      expect(outcome.detail).not.toContain(canary);
      expect(outcome.detail).toContain("[REDACTED]");
      expect(outcome.code).not.toBe(canary);
    }
  });

  test("credential in error field of not-yet: redacted", async () => {
    const testDir = tempDir();
    const args = credArgs(testDir);
    const outcome = await sendToDispatch({
      ...args,
      fetchImpl: async (_url, init) =>
        echoKeyResponse(
          init,
          JSON.stringify({
            code: "RUN_REPORT_FORBIDDEN",
            error: `token ${canary} invalid`,
          }),
          403
        ),
    });
    expect(outcome.kind).toBe("not-yet");
    if (outcome.kind === "not-yet") {
      expect(outcome.detail).not.toContain(canary);
      expect(outcome.detail).toContain("[REDACTED]");
    }
  });

  test("credential in raw response body of final answer: blocked", async () => {
    const testDir = tempDir();
    const args = credArgs(testDir);
    const outcome = await sendToDispatch({
      ...args,
      fetchImpl: async (_url, init) => echoKeyResponse(init, `error: ${canary}`, 500),
    });
    expect(outcome.kind).toBe("no-answer");
    if (outcome.kind === "no-answer") {
      expect(outcome.detail).not.toContain(canary);
    }
    expect(readSavedAnswer(testDir, args.key)).toBeUndefined();
  });
});

describe("sendToDispatch: uncoded gateway errors", () => {
  test("uncoded 503 with key echo: no-answer", async () => {
    const testDir = tempDir();
    const args = credArgs(testDir);
    const outcome = await sendToDispatch({
      ...args,
      fetchImpl: async (_url, init) => echoKeyResponse(init, "{}", 503),
    });
    expect(outcome.kind).toBe("no-answer");
    if (outcome.kind === "no-answer") {
      expect(outcome.detail).toContain("503");
    }
  });

  test("uncoded 502 with key echo: no-answer", async () => {
    const testDir = tempDir();
    const args = credArgs(testDir);
    const outcome = await sendToDispatch({
      ...args,
      fetchImpl: async (_url, init) =>
        echoKeyResponse(init, JSON.stringify({ error: "offline" }), 502),
    });
    expect(outcome.kind).toBe("no-answer");
  });

  test("uncoded 504 with key echo: no-answer", async () => {
    const testDir = tempDir();
    const args = credArgs(testDir);
    const outcome = await sendToDispatch({
      ...args,
      fetchImpl: async (_url, init) => echoKeyResponse(init, "{}", 504),
    });
    expect(outcome.kind).toBe("no-answer");
  });

  test("uncoded 502 without key echo: no-answer", async () => {
    const testDir = tempDir();
    const args = credArgs(testDir);
    const outcome = await sendToDispatch({
      ...args,
      fetchImpl: async () => noEchoResponse("proxy error", 502),
    });
    expect(outcome.kind).toBe("no-answer");
  });

  test("coded 503 with retriesUnderKey: not-yet with structured code", async () => {
    const testDir = tempDir();
    const args = credArgs(testDir);
    const outcome = await sendToDispatch({
      ...args,
      fetchImpl: async (_url, init) =>
        echoKeyResponse(
          init,
          JSON.stringify({
            code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
            error: "pr not found",
          }),
          503
        ),
    });
    expect(outcome.kind).toBe("not-yet");
    if (outcome.kind === "not-yet") {
      expect(outcome.code).toBe("RUN_REPORT_PULL_IDENTITY_UNAVAILABLE");
    }
  });
});

describe("sendToDispatch: connection and body failures", () => {
  test("broken connection: no-answer", async () => {
    const testDir = tempDir();
    const args = credArgs(testDir);
    const outcome = await sendToDispatch({
      ...args,
      fetchImpl: async () => {
        throw new Error("ECONNREFUSED");
      },
    });
    expect(outcome.kind).toBe("no-answer");
    if (outcome.kind === "no-answer") {
      expect(outcome.detail).toBe("send failed");
    }
  });

  test("broken response with key echo: no-answer with sent:true", async () => {
    const testDir = tempDir();
    const args = credArgs(testDir);
    const outcome = await sendToDispatch({
      ...args,
      fetchImpl: async (_url, init) => {
        const headers: Record<string, string> = {
          "Content-Type": "application/json",
        };
        if (init?.headers) {
          const h = new Headers(init.headers as HeadersInit);
          const k = h.get("Idempotency-Key");
          if (k) headers["Idempotency-Key"] = k;
        }
        return {
          status: 200,
          headers: new Headers(headers),
          text: async () => {
            throw new Error("broken");
          },
        } as unknown as Response;
      },
    });
    expect(outcome.kind).toBe("no-answer");
    if (outcome.kind === "no-answer") {
      expect(outcome.detail).toBe("response interrupted");
      expect(outcome.sent).toBe(true);
    }
    expect(readSavedAnswer(testDir, args.key)).toBeUndefined();
  });

  test("stalled response body with key echo: no-answer with sent:true", async () => {
    const clock = sendClock();
    const testDir = tempDir();
    const args = credArgs(testDir);
    const waiting = sendToDispatch({
      ...args,
      timerImpl: clock.timer,
      fetchImpl: async (_url, init) => {
        const signal = init?.signal;

        const headers: Record<string, string> = {
          "Content-Type": "application/json",
        };
        if (init?.headers) {
          const h = new Headers(init.headers as HeadersInit);
          const k = h.get("Idempotency-Key");
          if (k) headers["Idempotency-Key"] = k;
        }
        const response = new Response(
          new ReadableStream({
            start(controller) {
              controller.enqueue(new TextEncoder().encode("{"));
              signal?.addEventListener("abort", () => controller.error(signal.reason));
            },
          }),
          { status: 200, headers }
        );
        const read = response.text.bind(response);
        response.text = () => {
          clock.blocked(signal);
          return read();
        };
        return response;
      },
    });
    await clock.expire();
    const outcome = await waiting;
    expect(outcome.kind).toBe("no-answer");
    if (outcome.kind === "no-answer") {
      expect(outcome.detail).toContain("response body timed out");
      expect(outcome.sent).toBe(true);
    }
    expect(readSavedAnswer(testDir, args.key)).toBeUndefined();
  });

  test("interrupted body without key echo: no-answer", async () => {
    const clock = sendClock();
    const testDir = tempDir();
    const args = credArgs(testDir);
    const waiting = sendToDispatch({
      ...args,
      timerImpl: clock.timer,
      fetchImpl: async (_url, init) => {
        const signal = init?.signal;

        const response = new Response(
          new ReadableStream({
            start(controller) {
              controller.enqueue(new TextEncoder().encode("{"));
              signal?.addEventListener("abort", () => controller.error(signal.reason));
            },
          }),
          { status: 200 }
        );
        const read = response.text.bind(response);
        response.text = () => {
          clock.blocked(signal);
          return read();
        };
        return response;
      },
    });
    await clock.expire();
    const outcome = await waiting;
    expect(outcome.kind).toBe("no-answer");
    if (outcome.kind === "no-answer") {
      expect(outcome.detail).toContain("response body timed out");
    }
  });
});

describe("sendToDispatch: not-yet code field", () => {
  test("403 with known code: code field set to that code", async () => {
    const testDir = tempDir();
    const args = credArgs(testDir);
    const outcome = await sendToDispatch({
      ...args,
      fetchImpl: async (_url, init) =>
        echoKeyResponse(init, JSON.stringify({ code: "RUN_REPORT_FORBIDDEN" }), 403),
    });
    expect(outcome.kind).toBe("not-yet");
    if (outcome.kind === "not-yet") {
      expect(outcome.code).toBe("RUN_REPORT_FORBIDDEN");
    }
  });

  test("409 KEY_COMMITTED: code field set", async () => {
    const testDir = tempDir();
    const args = credArgs(testDir);
    const outcome = await sendToDispatch({
      ...args,
      fetchImpl: async (_url, init) =>
        echoKeyResponse(init, JSON.stringify({ code: "KEY_COMMITTED" }), 409),
    });
    expect(outcome.kind).toBe("not-yet");
    if (outcome.kind === "not-yet") {
      expect(outcome.code).toBe("KEY_COMMITTED");
    }
  });

  test("broken response with key echo: no code field, no saved answer", async () => {
    const testDir = tempDir();
    const args = credArgs(testDir);
    const outcome = await sendToDispatch({
      ...args,
      fetchImpl: async (_url, init) => {
        const headers: Record<string, string> = {
          "Content-Type": "application/json",
        };
        if (init?.headers) {
          const h = new Headers(init.headers as HeadersInit);
          const k = h.get("Idempotency-Key");
          if (k) headers["Idempotency-Key"] = k;
        }
        return {
          status: 200,
          headers: new Headers(headers),
          text: async () => {
            throw new Error("broken");
          },
        } as unknown as Response;
      },
    });
    expect(outcome.kind).toBe("no-answer");
    if (outcome.kind === "no-answer") {
      expect(outcome.detail).toBe("response interrupted");
      expect(outcome.sent).toBe(true);
    }
    expect(readSavedAnswer(testDir, args.key)).toBeUndefined();
  });
});

describe("sendToDispatch: idempotency key not overridden by credential", () => {
  test("credential that sets Idempotency-Key does not override saved key", async () => {
    const testDir = tempDir();
    const savedKey = crypto.randomUUID();
    const capturedKeys: string[] = [];

    const outcome = await sendToDispatch({
      method: "POST",
      path: "/api/internal/issues/INFRA-100/runs/attempt-abc/reports",
      key: savedKey,
      body: '{"test": true}',
      savedDir: testDir,
      config: async () => ({
        config: {
          enabled: true as const,
          url: "http://localhost:1",
          credential: {
            scheme: "Bearer" as const,
            headers: async () => ({
              Authorization: "Bearer tok",
              "Idempotency-Key": "wrong",
            }),
            secret: () => "",
          },
        },
      }),
      fetchImpl: async (_url, init) => {
        const h = new Headers(init?.headers as HeadersInit);
        const k = h.get("Idempotency-Key");
        if (k) capturedKeys.push(k);
        return new Response('{"accepted":true}', {
          status: 200,
          headers: { "Content-Type": "application/json", "Idempotency-Key": savedKey },
        });
      },
    });

    expect(capturedKeys[0]).toBe(savedKey);
    expect(outcome.kind).toBe("final");
  });

  test("credential with lowercase idempotency-key still loses to saved key", async () => {
    const testDir = tempDir();
    const savedKey = crypto.randomUUID();
    const capturedKeys: string[] = [];

    const outcome = await sendToDispatch({
      method: "POST",
      path: "/api/internal/issues/INFRA-100/runs/attempt-abc/reports",
      key: savedKey,
      body: "{}",
      savedDir: testDir,
      config: async () => ({
        config: {
          enabled: true as const,
          url: "http://localhost:1",
          credential: {
            scheme: "Bearer" as const,
            headers: async () => ({
              Authorization: "Bearer tok",
              "idempotency-key": "wrong-lower",
            }),
            secret: () => "",
          },
        },
      }),
      fetchImpl: async (_url, init) => {
        const h = new Headers(init?.headers as HeadersInit);
        const k = h.get("Idempotency-Key");
        if (k) capturedKeys.push(k);
        return new Response('{"accepted":true}', {
          status: 200,
          headers: { "Content-Type": "application/json", "Idempotency-Key": savedKey },
        });
      },
    });

    expect(capturedKeys[0]).toBe(savedKey);
    expect(outcome.kind).toBe("final");
  });
});

describe("sendToDispatch: empty or whitespace code", () => {
  test("empty code on 503 is uncoded no-answer", async () => {
    const testDir = tempDir();
    const args = credArgs(testDir);
    const outcome = await sendToDispatch({
      ...args,
      fetchImpl: async (_url, init) => echoKeyResponse(init, JSON.stringify({ code: "" }), 503),
    });
    expect(outcome.kind).toBe("no-answer");
    if (outcome.kind === "no-answer") {
      expect(outcome.detail).toContain("503");
    }
  });

  test("whitespace-only code on 502 is uncoded no-answer", async () => {
    const testDir = tempDir();
    const args = credArgs(testDir);
    const outcome = await sendToDispatch({
      ...args,
      fetchImpl: async (_url, init) => echoKeyResponse(init, JSON.stringify({ code: "  " }), 502),
    });
    expect(outcome.kind).toBe("no-answer");
  });

  test("whitespace-only code on 504 is uncoded no-answer", async () => {
    const testDir = tempDir();
    const args = credArgs(testDir);
    const outcome = await sendToDispatch({
      ...args,
      fetchImpl: async (_url, init) => echoKeyResponse(init, JSON.stringify({ code: "\t" }), 504),
    });
    expect(outcome.kind).toBe("no-answer");
  });
});

describe("sendToDispatch: sent indicator", () => {
  test("keyed final has sent:true", async () => {
    const testDir = tempDir();
    const args = credArgs(testDir);
    const outcome = await sendToDispatch({
      ...args,
      fetchImpl: async (_url, init) =>
        echoKeyResponse(init, JSON.stringify({ accepted: true }), 200),
    });
    expect(outcome.kind).toBe("final");
    expect(outcome.sent).toBe(true);
  });

  test("broken response with key echo has sent:true", async () => {
    const testDir = tempDir();
    const args = credArgs(testDir);
    const outcome = await sendToDispatch({
      ...args,
      fetchImpl: async (_url, init) => {
        const headers: Record<string, string> = {
          "Content-Type": "application/json",
        };
        if (init?.headers) {
          const h = new Headers(init.headers as HeadersInit);
          const k = h.get("Idempotency-Key");
          if (k) headers["Idempotency-Key"] = k;
        }
        return {
          status: 200,
          headers: new Headers(headers),
          text: async () => {
            throw new Error("broken");
          },
        } as unknown as Response;
      },
    });
    expect(outcome.kind).toBe("no-answer");
    if (outcome.kind === "no-answer") {
      expect(outcome.detail).toBe("response interrupted");
      expect(outcome.sent).toBe(true);
    }
    expect(readSavedAnswer(testDir, args.key)).toBeUndefined();
  });

  test("unkeyed body timeout has no sent", async () => {
    const clock = sendClock();
    const testDir = tempDir();
    const args = credArgs(testDir);
    const waiting = sendToDispatch({
      ...args,
      timerImpl: clock.timer,
      fetchImpl: async (_url, init) => {
        const signal = init?.signal;
        clock.blocked(signal);
        return new Response(
          new ReadableStream({
            start(controller) {
              controller.enqueue(new TextEncoder().encode("{"));
              signal?.addEventListener("abort", () => controller.error(signal.reason));
            },
          }),
          { status: 200 }
        );
      },
    });
    await clock.expire();
    const outcome = await waiting;
    expect(outcome.kind).toBe("no-answer");
    expect(outcome.sent).toBeUndefined();
  });

  test("interrupted body with key echo: no-answer with sent:true", async () => {
    const testDir = tempDir();
    const args = credArgs(testDir);
    const outcome = await sendToDispatch({
      ...args,
      fetchImpl: async (_url, init) => {
        const headers: Record<string, string> = {
          "Content-Type": "application/json",
        };
        if (init?.headers) {
          const h = new Headers(init.headers as HeadersInit);
          const k = h.get("Idempotency-Key");
          if (k) headers["Idempotency-Key"] = k;
        }
        return {
          status: 200,
          headers: new Headers(headers),
          text: async () => {
            throw new Error("broken");
          },
        } as unknown as Response;
      },
    });
    expect(outcome.kind).toBe("no-answer");
    if (outcome.kind === "no-answer") {
      expect(outcome.detail).toBe("response interrupted");
      expect(outcome.sent).toBe(true);
    }
  });

  test("interrupted body without key echo: no-answer without sent", async () => {
    const testDir = tempDir();
    const args = credArgs(testDir);
    const outcome = await sendToDispatch({
      ...args,
      fetchImpl: async () =>
        ({
          status: 200,
          headers: new Headers(),
          text: async () => {
            throw new Error("broken");
          },
        }) as unknown as Response,
    });
    expect(outcome.kind).toBe("no-answer");
    if (outcome.kind === "no-answer") {
      expect(outcome.detail).toBe("response interrupted");
      expect(outcome.sent).toBeUndefined();
    }
  });

  test("wrong response key: no sent", async () => {
    const testDir = tempDir();
    const args = credArgs(testDir);
    const outcome = await sendToDispatch({
      ...args,
      fetchImpl: async () =>
        new Response("{}", {
          status: 200,
          headers: { "Content-Type": "application/json", "Idempotency-Key": "wrong" },
        }),
    });
    expect(outcome.kind).toBe("no-answer");
    expect(outcome.sent).toBeUndefined();
  });

  test("no-key-echo not-yet has no sent", async () => {
    const testDir = tempDir();
    const args = credArgs(testDir);
    const outcome = await sendToDispatch({
      ...args,
      fetchImpl: async () => noEchoResponse(JSON.stringify({ code: "SOME_CODE" }), 503),
    });
    expect(outcome.kind).toBe("not-yet");
    expect(outcome.sent).toBeUndefined();
  });
});

describe("sendToDispatch: JSON-escaped credential detection", () => {
  test("credential with unicode escape in JSON error field: blocked", async () => {
    const testDir = tempDir();
    const secret = `xdp_json_escape_${crypto.randomUUID()}`;
    const requestKey = crypto.randomUUID();
    const outcome = await sendToDispatch({
      method: "POST",
      path: "/api/internal/issues/INFRA-100/runs/attempt-abc/reports",
      key: requestKey,
      body: "{}",
      savedDir: testDir,
      config: async () => ({
        config: {
          enabled: true as const,
          url: "http://localhost:1",
          credential: {
            scheme: "Bearer" as const,
            headers: async () => ({ Authorization: `Bearer ${secret}` }),
            secret: () => secret,
          },
        },
      }),
      fetchImpl: async (_url, init) => {
        const headers: Record<string, string> = {
          "Content-Type": "application/json",
        };
        if (init?.headers) {
          const h = new Headers(init.headers as HeadersInit);
          const k = h.get("Idempotency-Key");
          if (k) headers["Idempotency-Key"] = k;
        }
        const serialized = JSON.stringify({
          code: "RUN_REPORT_CONFLICT",
          error: `token ${secret} is invalid`,
        });
        const body = serialized.replace("x", "\\u0078");
        expect(body).not.toContain(secret);
        expect(JSON.parse(body).error).toContain(secret);
        return new Response(body, { status: 409, headers });
      },
    });
    expect(outcome.kind).toBe("no-answer");
    if (outcome.kind === "no-answer") {
      expect(outcome.detail).not.toContain(secret);
    }
    expect(readSavedAnswer(testDir, requestKey)).toBeUndefined();
  });

  test("legitimate final answer preserved when no credential", async () => {
    const testDir = tempDir();
    const args = credArgs(testDir);
    const exactBody = JSON.stringify({
      code: "RUN_REPORT_CONFLICT",
      error: "ordinary error with special chars: \n\t",
    });
    const outcome = await sendToDispatch({
      ...args,
      fetchImpl: async (_url, init) => echoKeyResponse(init, exactBody, 409),
    });
    expect(outcome.kind).toBe("final");
    if (outcome.kind === "final") {
      expect(outcome.body).toBe(exactBody);
      expect(outcome.sent).toBe(true);
    }
  });
});

describe("sendToDispatch: credential in JSON property name", () => {
  test("credential with unicode escape in JSON object key: blocked, no saved file", async () => {
    const testDir = tempDir();
    const secret = `xdp_key_escape_${crypto.randomUUID()}`;
    const requestKey = crypto.randomUUID();
    const outcome = await sendToDispatch({
      method: "POST",
      path: "/api/internal/issues/INFRA-100/runs/attempt-abc/reports",
      key: requestKey,
      body: "{}",
      savedDir: testDir,
      config: async () => ({
        config: {
          enabled: true as const,
          url: "http://localhost:1",
          credential: {
            scheme: "Bearer" as const,
            headers: async () => ({ Authorization: `Bearer ${secret}` }),
            secret: () => secret,
          },
        },
      }),
      fetchImpl: async (_url, init) => {
        const headers: Record<string, string> = {
          "Content-Type": "application/json",
        };
        if (init?.headers) {
          const h = new Headers(init.headers as HeadersInit);
          const k = h.get("Idempotency-Key");
          if (k) headers["Idempotency-Key"] = k;
        }
        const inner = JSON.stringify({ [secret]: "ok" });
        const body = `{"nested":${inner.replace("x", "\\u0078")}}`;
        expect(body).not.toContain(secret);
        expect(Object.keys(JSON.parse(body).nested)).toContain(secret);
        return new Response(body, { status: 409, headers });
      },
    });
    expect(outcome.kind).toBe("no-answer");
    if (outcome.kind === "no-answer") {
      expect(outcome.detail).not.toContain(secret);
    }
    expect(readSavedAnswer(testDir, requestKey)).toBeUndefined();
  });

  test("ordinary response without credential in key: preserved", async () => {
    const testDir = tempDir();
    const args = credArgs(testDir);
    const exactBody = JSON.stringify({ ordinary_key: "ordinary_value", nested: { deep: true } });
    const outcome = await sendToDispatch({
      ...args,
      fetchImpl: async (_url, init) => echoKeyResponse(init, exactBody, 200),
    });
    expect(outcome.kind).toBe("final");
    if (outcome.kind === "final") {
      expect(outcome.body).toBe(exactBody);
      expect(outcome.sent).toBe(true);
    }
    const saved = readSavedAnswer(testDir, args.key);
    expect(saved).toBeDefined();
    if (saved !== undefined) {
      expect(saved.body).toBe(exactBody);
    }
  });
});

test("a saved PUT disables connection reuse for its single-use login proof", async () => {
  const args = credArgs(tempDir());
  const reuse: Array<boolean | undefined> = [];
  const result = await sendToDispatch({
    ...args,
    fetchImpl: async (_url, init) => {
      reuse.push(init?.keepalive);
      return echoKeyResponse(init, "{}", 200);
    },
  });
  expect(result.kind).toBe("final");
  expect(reuse).toEqual([false]);
});

test("a control character cannot hide a credential in a coded 403 reason", async () => {
  const args = credArgs(tempDir());
  const split = `${canary.slice(0, 7)}\u001b${canary.slice(7)}`;
  const result = await sendToDispatch({
    ...args,
    fetchImpl: async (_url, init) =>
      echoKeyResponse(
        init,
        JSON.stringify({ code: "RUN_REPORT_FORBIDDEN", error: `retry ${split}` }),
        403
      ),
  });
  expect(result.kind).toBe("not-yet");
  if (result.kind === "not-yet") {
    expect(result.reason).toBe("retry [REDACTED]");
    expect(result.reason?.replace(/\p{Cc}/gu, "")).not.toContain(canary);
    expect(result.detail.replace(/\p{Cc}/gu, "")).not.toContain(canary);
  }
});

test("a control character cannot hide a credential in an echoed 503", async () => {
  const args = credArgs(tempDir());
  const split = `${canary.slice(0, 7)}\u001b${canary.slice(7)}`;
  const result = await sendToDispatch({
    ...args,
    fetchImpl: async (_url, init) =>
      echoKeyResponse(
        init,
        JSON.stringify({ code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE", error: `retry ${split}` }),
        503
      ),
  });
  expect(result.kind).toBe("no-answer");
  if (result.kind === "no-answer") expect(result.detail).toBe("response contained credential");
  expect(readSavedAnswer(args.savedDir, args.key)).toBeUndefined();
});

test("a control character cannot hide a credential in a saved refusal", async () => {
  const args = credArgs(tempDir());
  const split = `${canary.slice(0, 7)}\n${canary.slice(7)}`;
  const result = await sendToDispatch({
    ...args,
    fetchImpl: async (_url, init) =>
      echoKeyResponse(init, JSON.stringify({ error: `invalid ${split}` }), 400),
  });
  expect(result.kind).toBe("no-answer");
  expect(readSavedAnswer(args.savedDir, args.key)).toBeUndefined();
});
