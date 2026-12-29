import { dlopen, FFIType } from "bun:ffi";
import { afterEach, describe, expect, test } from "bun:test";
import { closeSync, mkdtempSync, openSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { IDEMPOTENCY_REPLAYED_HEADER } from "@legion/contracts/dispatch-api-constants";
import { bearerCredential, type RequestCredential } from "../bearer";
import { brokerCredential } from "../broker-credential";
import {
  parseResendArgv,
  RESEND_COMMAND,
  resendHelp,
  resendSavedRequest,
} from "../dispatch-resend";
import {
  newIdempotencyKey,
  readSavedAnswer,
  readSavedRequest,
  reportReceiptPath,
  type SavedReportFields,
  type SavedWaitFields,
  saveAnswer,
  saveRequest,
} from "../dispatch-saved-request";
import { brokerStandIns } from "./broker-stand-ins";

const flockLib = process.platform === "darwin" ? "/usr/lib/libSystem.B.dylib" : "libc.so.6";
const { flock: flockSyscall } = dlopen(flockLib, {
  flock: { args: [FFIType.i32, FFIType.i32], returns: FFIType.i32 },
}).symbols;
const LOCK_EX = 2;
const LOCK_NB = 4;

const dirs: string[] = [];

afterEach(() => {
  for (const dir of dirs.splice(0)) {
    rmSync(dir, { recursive: true, force: true });
  }
});

function tempDir(): string {
  const dir = mkdtempSync(join(tmpdir(), "resend-test-"));
  dirs.push(dir);
  return dir;
}

function sampleReport(
  dir: string,
  overrides: Partial<SavedReportFields> = {}
): {
  filePath: string;
  fields: SavedReportFields;
} {
  const issue = overrides.issue ?? "INFRA-100";
  const attempt = overrides.attempt ?? "attempt-1";
  const fields: SavedReportFields = {
    key: newIdempotencyKey(),
    kind: "report",
    method: "PUT",
    path: `/api/v2/issues/${issue}/runs/${attempt}/reports`,
    body: JSON.stringify({ status: "DONE", text: "All passed." }),
    issue,
    attempt,
    launch: 1,
    binding_id: "bind-1",
    session: "session-1",
    saved_at: new Date().toISOString(),
    ...overrides,
  };
  saveRequest(dir, fields);
  return { filePath: join(dir, `${fields.key}.json`), fields };
}

function sampleWait(dir: string): {
  filePath: string;
  fields: SavedWaitFields;
} {
  const fields: SavedWaitFields = {
    key: newIdempotencyKey(),
    kind: "wait",
    body: JSON.stringify({ waiting_on: "approval", wake_at: "2026-12-29T12:00:00Z" }),
    issue: "INFRA-100",
    attempt: "attempt-1",
    launch: 1,
    binding_id: "bind-1",
    session: "session-1",
    saved_at: new Date().toISOString(),
  };
  saveRequest(dir, fields);
  return { filePath: join(dir, `${fields.key}.json`), fields };
}

describe("parseResendArgv", () => {
  test("returns help on empty args", () => {
    expect(parseResendArgv([])).toEqual({ filePath: undefined, help: true });
  });

  test("returns help on --help", () => {
    expect(parseResendArgv(["--help"])).toEqual({ filePath: undefined, help: true });
  });

  test("returns the file path", () => {
    const result = parseResendArgv(["/tmp/saved/key.json"]);
    expect(result.filePath).toBe("/tmp/saved/key.json");
    expect(result.help).toBe(false);
  });
});

describe("resendHelp", () => {
  test("covers the protocol: report-only, idempotent, receipt fallback", () => {
    const help = resendHelp();
    expect(help).toMatch(/report/i);
    expect(help).toMatch(/declare-wait|waits.*launcher/);
    expect(help).toContain("KEY_COMMITTED");
    expect(help).toContain("ANSWER_NOT_KEPT");
  });

  test("describes the daemon handoff from contract line 124/138", () => {
    const help = resendHelp();
    expect(help).toMatch(/daemon/);
    expect(help).toMatch(/original session/);
    expect(help).toMatch(/session field/);
  });
});

describe("RESEND_COMMAND", () => {
  test("is resend", () => {
    expect(RESEND_COMMAND).toBe("resend");
  });
});

describe("resendSavedRequest", () => {
  test("sends the saved body with exact original bytes and original key", async () => {
    const dir = tempDir();
    const { filePath, fields } = sampleReport(dir);

    let sentKey = "";
    let sentBody = "";
    let sentMethod = "";
    let sentUrl = "";

    const result = await resendSavedRequest(filePath, {
      credential: bearerCredential("test-token"),
      dispatchUrl: "http://dispatch.test",
      fetchImpl: async (input, init) => {
        sentUrl = String(input);
        sentMethod = init?.method ?? "GET";
        const headers = init?.headers;
        if (headers && typeof headers === "object" && !Array.isArray(headers)) {
          sentKey = (headers as Record<string, string>)["Idempotency-Key"] ?? "";
        }
        sentBody = typeof init?.body === "string" ? init.body : "";
        return new Response(JSON.stringify({ receipt: "r-1" }), { status: 200 });
      },
    });

    expect(result.sent).toBe(true);
    expect(result.alreadyAnswered).toBe(false);
    expect(result.refusalReason).toBeUndefined();
    expect(result.receiptFetched).toBe(false);
    expect(sentKey).toBe(fields.key);
    expect(sentBody).toBe(fields.body);
    expect(sentMethod).toBe("PUT");
    expect(sentUrl).toBe(`http://dispatch.test${fields.path}`);
    expect(result.answer?.status).toBe(200);

    const persisted = readSavedAnswer(dir, fields.key);
    expect(persisted?.status).toBe(200);
  });

  test("refuses to resend a wait (reports only)", async () => {
    const dir = tempDir();
    const { filePath } = sampleWait(dir);

    const result = await resendSavedRequest(filePath, {
      credential: bearerCredential("test-token"),
      dispatchUrl: "http://dispatch.test",
      fetchImpl: async () => {
        throw new Error("should not be called");
      },
    });

    expect(result.sent).toBe(false);
    expect(result.refusalReason).toContain("only reports can be resent");
  });

  test("returns alreadyAnswered when an answer file exists", async () => {
    const dir = tempDir();
    const { filePath, fields } = sampleReport(dir);
    saveAnswer(dir, fields.key, {
      status: 200,
      body: '{"receipt":"r-1"}',
      at: "2026-12-28T07:00:00Z",
    });

    const result = await resendSavedRequest(filePath, {
      credential: bearerCredential("test-token"),
      dispatchUrl: "http://dispatch.test",
      fetchImpl: async () => {
        throw new Error("should not be called");
      },
    });

    expect(result.sent).toBe(false);
    expect(result.alreadyAnswered).toBe(true);
    expect(result.answer?.status).toBe(200);
  });

  test("refuses a path not in the report endpoint allowlist", async () => {
    const dir = tempDir();
    const { filePath } = sampleReport(dir, {
      path: "/api/v1/issues/INFRA-100/comments",
    });

    const result = await resendSavedRequest(filePath, {
      credential: bearerCredential("test-token"),
      dispatchUrl: "http://dispatch.test",
    });

    expect(result.sent).toBe(false);
    expect(result.refusalReason).toContain("not in the report endpoint allowlist");
  });

  test("does not save a 5xx non-final answer", async () => {
    const dir = tempDir();
    const { filePath, fields } = sampleReport(dir);

    await resendSavedRequest(filePath, {
      credential: bearerCredential("test-token"),
      dispatchUrl: "http://dispatch.test",
      fetchImpl: async () => new Response(JSON.stringify({ code: "UNAVAILABLE" }), { status: 503 }),
    });

    expect(readSavedAnswer(dir, fields.key)).toBeUndefined();
  });

  test("does not save a 401 (retriable auth failure)", async () => {
    const dir = tempDir();
    const { filePath, fields } = sampleReport(dir);

    const result = await resendSavedRequest(filePath, {
      credential: bearerCredential("expired-token"),
      dispatchUrl: "http://dispatch.test",
      fetchImpl: async () =>
        new Response(JSON.stringify({ code: "UNAUTHORIZED" }), { status: 401 }),
    });

    expect(result.sent).toBe(true);
    expect(result.answer?.status).toBe(401);
    expect(readSavedAnswer(dir, fields.key)).toBeUndefined();
  });

  test("does not save 409 KEY_IN_FLIGHT (retriable)", async () => {
    const dir = tempDir();
    const { filePath, fields } = sampleReport(dir);

    await resendSavedRequest(filePath, {
      credential: bearerCredential("test-token"),
      dispatchUrl: "http://dispatch.test",
      fetchImpl: async () =>
        new Response(JSON.stringify({ code: "KEY_IN_FLIGHT" }), {
          status: 409,
          headers: { "Retry-After": "1" },
        }),
    });

    expect(readSavedAnswer(dir, fields.key)).toBeUndefined();
  });

  test("on 409 KEY_COMMITTED fetches receipt with GET and saves it", async () => {
    const dir = tempDir();
    const { filePath, fields } = sampleReport(dir);

    let callCount = 0;
    const result = await resendSavedRequest(filePath, {
      credential: bearerCredential("test-token"),
      dispatchUrl: "http://dispatch.test",
      fetchImpl: async (input, init) => {
        callCount++;
        if (callCount === 1) {
          expect(init?.method).toBe("PUT");
          return new Response(JSON.stringify({ code: "KEY_COMMITTED" }), { status: 409 });
        }
        expect(init?.method).toBe("GET");
        expect(String(input)).toBe(`http://dispatch.test${reportReceiptPath(fields.path)}`);
        return new Response(JSON.stringify({ receipt: "r-recovered" }), { status: 200 });
      },
    });

    expect(result.sent).toBe(true);
    expect(result.receiptFetched).toBe(true);
    expect(result.answer?.status).toBe(200);
    expect(callCount).toBe(2);

    const persisted = readSavedAnswer(dir, fields.key);
    expect(persisted?.status).toBe(200);
    expect(persisted?.body).toContain("r-recovered");
  });

  test("on ANSWER_NOT_KEPT fetches receipt with GET and saves it", async () => {
    const dir = tempDir();
    const { filePath, fields } = sampleReport(dir);

    let callCount = 0;
    const result = await resendSavedRequest(filePath, {
      credential: bearerCredential("test-token"),
      dispatchUrl: "http://dispatch.test",
      fetchImpl: async (_input, init) => {
        callCount++;
        if (callCount === 1) {
          expect(init?.method).toBe("PUT");
          return new Response(JSON.stringify({ code: "ANSWER_NOT_KEPT" }), {
            status: 200,
            headers: { [IDEMPOTENCY_REPLAYED_HEADER]: "true" },
          });
        }
        expect(init?.method).toBe("GET");
        return new Response(JSON.stringify({ receipt: "r-fresh" }), { status: 200 });
      },
    });

    expect(result.sent).toBe(true);
    expect(result.receiptFetched).toBe(true);
    expect(callCount).toBe(2);

    const persisted = readSavedAnswer(dir, fields.key);
    expect(persisted?.body).toContain("r-fresh");
  });

  test("saves a final 409 KEY_REUSED answer (not KEY_COMMITTED)", async () => {
    const dir = tempDir();
    const { filePath, fields } = sampleReport(dir);

    await resendSavedRequest(filePath, {
      credential: bearerCredential("test-token"),
      dispatchUrl: "http://dispatch.test",
      fetchImpl: async () => new Response(JSON.stringify({ code: "KEY_REUSED" }), { status: 422 }),
    });

    const persisted = readSavedAnswer(dir, fields.key);
    expect(persisted?.status).toBe(422);
  });

  test("refuses when the file cannot be read", async () => {
    const result = await resendSavedRequest("/nonexistent/file.json", {
      credential: bearerCredential("test-token"),
      dispatchUrl: "http://dispatch.test",
    });

    expect(result.sent).toBe(false);
    expect(result.refusalReason).toContain("cannot read saved request");
  });

  test("uses identical bytes: the body sent matches the body saved exactly", async () => {
    const dir = tempDir();
    const originalBody = JSON.stringify({
      status: "DONE",
      text: "Report with unicode: \u00e9\u00e8\u00ea and newlines\n\nend.",
    });
    const { filePath } = sampleReport(dir, { body: originalBody });

    let capturedBody = "";
    await resendSavedRequest(filePath, {
      credential: bearerCredential("test-token"),
      dispatchUrl: "http://dispatch.test",
      fetchImpl: async (_input, init) => {
        capturedBody = typeof init?.body === "string" ? init.body : "";
        return new Response(JSON.stringify({ receipt: "r-2" }), { status: 200 });
      },
    });

    expect(capturedBody).toBe(originalBody);
  });

  test("a live flock holder prevents concurrent resend", async () => {
    const dir = tempDir();
    const { filePath } = sampleReport(dir);

    const lockFd = openSync(`${filePath}.lock`, "a");
    expect(flockSyscall(lockFd, LOCK_EX | LOCK_NB)).toBe(0);

    try {
      let httpHits = 0;
      const lockedResult = await resendSavedRequest(filePath, {
        credential: bearerCredential("test-token"),
        dispatchUrl: "http://dispatch.test",
        fetchImpl: async () => {
          httpHits++;
          return new Response("{}", { status: 200 });
        },
      });
      expect(lockedResult.sent).toBe(false);
      expect(lockedResult.refusalReason).toContain("lock");
      expect(httpHits).toBe(0);
    } finally {
      closeSync(lockFd);
    }
  });

  test("resend succeeds after flock holder exits (kernel releases)", async () => {
    const dir = tempDir();
    const { filePath } = sampleReport(dir);

    const lockFd = openSync(`${filePath}.lock`, "a");
    expect(flockSyscall(lockFd, LOCK_EX | LOCK_NB)).toBe(0);
    closeSync(lockFd);

    const result = await resendSavedRequest(filePath, {
      credential: bearerCredential("test-token"),
      dispatchUrl: "http://dispatch.test",
      fetchImpl: async () => new Response(JSON.stringify({ receipt: "r-3" }), { status: 200 }),
    });

    expect(result.sent).toBe(true);
    expect(result.answer?.status).toBe(200);
  });

  test("final answer written under the lock is visible to subsequent resend", async () => {
    const dir = tempDir();
    const { filePath } = sampleReport(dir);

    await resendSavedRequest(filePath, {
      credential: bearerCredential("test-token"),
      dispatchUrl: "http://dispatch.test",
      fetchImpl: async () => new Response(JSON.stringify({ receipt: "r-final" }), { status: 200 }),
    });

    let httpHits = 0;
    const result = await resendSavedRequest(filePath, {
      credential: bearerCredential("test-token"),
      dispatchUrl: "http://dispatch.test",
      fetchImpl: async () => {
        httpHits++;
        return new Response("{}", { status: 200 });
      },
    });

    expect(result.alreadyAnswered).toBe(true);
    expect(result.sent).toBe(false);
    expect(httpHits).toBe(0);
  });

  test("earlier attempt / no current assignment: resend with original fields", async () => {
    const dir = tempDir();
    const { filePath, fields } = sampleReport(dir, {
      attempt: "earlier-attempt",
      launch: 2,
      binding_id: "earlier-binding",
      session: "earlier-session",
    });

    let sentKey = "";
    const result = await resendSavedRequest(filePath, {
      credential: bearerCredential("current-token"),
      dispatchUrl: "http://dispatch.test",
      fetchImpl: async (_input, init) => {
        const headers = init?.headers;
        if (headers && typeof headers === "object" && !Array.isArray(headers)) {
          sentKey = (headers as Record<string, string>)["Idempotency-Key"] ?? "";
        }
        return new Response(JSON.stringify({ receipt: "r-4" }), { status: 200 });
      },
    });

    expect(result.sent).toBe(true);
    expect(sentKey).toBe(fields.key);
  });

  test("control: 503 CHECK_STATES_UNSETTLED is saved as final (not retried)", async () => {
    const dir = tempDir();
    const { filePath, fields } = sampleReport(dir);

    await resendSavedRequest(filePath, {
      credential: bearerCredential("test-token"),
      dispatchUrl: "http://dispatch.test",
      fetchImpl: async () =>
        new Response(JSON.stringify({ code: "CHECK_STATES_UNSETTLED" }), { status: 503 }),
    });

    const persisted = readSavedAnswer(dir, fields.key);
    expect(persisted).not.toBeUndefined();
    expect(persisted?.status).toBe(503);
  });

  test("legacy singular /report path replays at plural /reports", async () => {
    const dir = tempDir();
    const { filePath, fields } = sampleReport(dir, {
      path: "/api/v2/issues/INFRA-100/runs/attempt-1/report",
    });

    let sentUrl = "";
    let sentBody = "";
    let sentKey = "";
    let sentMethod = "";
    const result = await resendSavedRequest(filePath, {
      credential: bearerCredential("test-token"),
      dispatchUrl: "http://dispatch.test",
      fetchImpl: async (input, init) => {
        sentUrl = String(input);
        sentMethod = init?.method ?? "";
        sentBody = (init?.body as string) ?? "";
        const headers = init?.headers;
        if (headers && typeof headers === "object" && !Array.isArray(headers)) {
          sentKey = (headers as Record<string, string>)["Idempotency-Key"] ?? "";
        }
        return new Response(JSON.stringify({ receipt: "ok" }), { status: 200 });
      },
    });

    expect(result.sent).toBe(true);
    expect(sentUrl).toBe("http://dispatch.test/api/v2/issues/INFRA-100/runs/attempt-1/reports");
    expect(sentMethod).toBe("PUT");
    expect(sentBody).toBe(fields.body);
    expect(sentKey).toBe(fields.key);
  });

  test("legacy singular /report receipt GET still uses singular /report", async () => {
    const dir = tempDir();
    const { filePath } = sampleReport(dir, {
      path: "/api/v2/issues/INFRA-100/runs/attempt-1/report",
    });

    let callCount = 0;
    let receiptUrl = "";
    const result = await resendSavedRequest(filePath, {
      credential: bearerCredential("test-token"),
      dispatchUrl: "http://dispatch.test",
      fetchImpl: async (input, init) => {
        callCount++;
        if (callCount === 1) {
          expect(init?.method).toBe("PUT");
          return new Response(JSON.stringify({ code: "KEY_COMMITTED" }), { status: 409 });
        }
        expect(init?.method).toBe("GET");
        receiptUrl = String(input);
        return new Response(JSON.stringify({ receipt: "legacy-receipt" }), { status: 200 });
      },
    });

    expect(result.sent).toBe(true);
    expect(result.receiptFetched).toBe(true);
    expect(callCount).toBe(2);
    expect(receiptUrl).toBe("http://dispatch.test/api/v2/issues/INFRA-100/runs/attempt-1/report");
  });

  test("control: mismatched issue still refused for legacy path", async () => {
    const dir = tempDir();
    const { filePath } = sampleReport(dir, {
      path: "/api/v2/issues/INFRA-100/runs/attempt-1/report",
      issue: "INFRA-999",
    });

    const result = await resendSavedRequest(filePath, {
      credential: bearerCredential("test-token"),
      dispatchUrl: "http://dispatch.test",
    });

    expect(result.sent).toBe(false);
    expect(result.refusalReason).toContain("issue");
  });

  test("control: concurrent resend of legacy path is locked out", async () => {
    const dir = tempDir();
    const { filePath } = sampleReport(dir, {
      path: "/api/v2/issues/INFRA-100/runs/attempt-1/report",
    });

    const lockPath = `${filePath}.lock`;
    const lockFd = openSync(lockPath, "a");
    try {
      expect(flockSyscall(lockFd, LOCK_EX | LOCK_NB)).toBe(0);

      const result = await resendSavedRequest(filePath, {
        credential: bearerCredential("test-token"),
        dispatchUrl: "http://dispatch.test",
      });

      expect(result.sent).toBe(false);
      expect(result.refusalReason).toContain("lock");
    } finally {
      closeSync(lockFd);
    }
  });

  test("control: death-before-answer on legacy path preserves saved file", async () => {
    const dir = tempDir();
    const { filePath, fields } = sampleReport(dir, {
      path: "/api/v2/issues/INFRA-100/runs/attempt-1/report",
    });

    try {
      await resendSavedRequest(filePath, {
        credential: bearerCredential("test-token"),
        dispatchUrl: "http://dispatch.test",
        fetchImpl: async () => {
          throw new Error("connection reset");
        },
      });
    } catch {}

    const savedAfter = readSavedRequest(filePath);
    expect(savedAfter.key).toBe(fields.key);
    expect(savedAfter.body).toBe(fields.body);
    expect(savedAfter.path).toBe("/api/v2/issues/INFRA-100/runs/attempt-1/report");
    expect(readSavedAnswer(dir, fields.key)).toBeUndefined();
  });
});

describe("broker credential loopback in resend", () => {
  const {
    podEnvironment,
    stubBroker,
    stubDispatch,
    tempDir: brokerTempDir,
  } = brokerStandIns("resend-broker");

  function brokerSampleReport(dir: string): {
    filePath: string;
    fields: SavedReportFields;
  } {
    const fields: SavedReportFields = {
      key: newIdempotencyKey(),
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/runs/attempt-1/reports",
      body: JSON.stringify({ status: "DONE", text: "Broker test." }),
      issue: "INFRA-100",
      attempt: "attempt-1",
      launch: 1,
      binding_id: "bind-broker",
      session: "broker-session",
      saved_at: new Date().toISOString(),
    };
    saveRequest(dir, fields);
    return { filePath: join(dir, `${fields.key}.json`), fields };
  }

  test("DPoP proof sent on PUT report", async () => {
    const dir = brokerTempDir();
    const { filePath } = brokerSampleReport(dir);
    const broker = stubBroker(300);
    const dispatch = stubDispatch();
    const env = podEnvironment(broker.url, dispatch.url);
    const credential = brokerCredential(env, "broker-session");

    let receivedAuth = "";
    let receivedDPoP = "";
    const result = await resendSavedRequest(filePath, {
      credential,
      dispatchUrl: dispatch.url,
      fetchImpl: async (input, init) => {
        const url = String(input);
        const method = init?.method ?? "GET";
        const headers = init?.headers as Record<string, string> | undefined;
        receivedAuth = headers?.Authorization ?? "";
        receivedDPoP = headers?.DPoP ?? "";
        if (method === "PUT") {
          return new Response(JSON.stringify({ receipt: "r-dpop" }), { status: 200 });
        }
        return new Response(JSON.stringify({ receipt: "r-dpop-get" }), { status: 200 });
      },
    });

    expect(result.sent).toBe(true);
    expect(receivedAuth).toMatch(/^DPoP /);
    expect(receivedAuth).not.toMatch(/^Bearer /);
    expect(receivedDPoP.length).toBeGreaterThan(0);
    expect(broker.trades.length).toBeGreaterThanOrEqual(1);
  });

  test("DPoP proof sent on GET receipt", async () => {
    const dir = brokerTempDir();
    const { filePath } = brokerSampleReport(dir);
    const broker = stubBroker(300);
    const dispatch = stubDispatch();
    const env = podEnvironment(broker.url, dispatch.url);
    const credential = brokerCredential(env, "broker-session");

    const receivedMethods: string[] = [];
    const receivedAuths: string[] = [];
    const receivedDPoPs: string[] = [];
    const receivedUrls: string[] = [];
    const result = await resendSavedRequest(filePath, {
      credential,
      dispatchUrl: dispatch.url,
      fetchImpl: async (input, init) => {
        const method = init?.method ?? "GET";
        const headers = init?.headers as Record<string, string> | undefined;
        receivedMethods.push(method);
        receivedAuths.push(headers?.Authorization ?? "");
        receivedDPoPs.push(headers?.DPoP ?? "");
        receivedUrls.push(String(input));
        if (method === "PUT") {
          return new Response(JSON.stringify({ code: "KEY_COMMITTED" }), { status: 409 });
        }
        return new Response(JSON.stringify({ receipt: "r-fetched" }), { status: 200 });
      },
    });

    expect(result.sent).toBe(true);
    expect(result.receiptFetched).toBe(true);
    expect(receivedMethods).toEqual(["PUT", "GET"]);
    expect(receivedUrls[0]).not.toBe(receivedUrls[1]);
    for (const auth of receivedAuths) {
      expect(auth).toMatch(/^DPoP /);
    }
    expect(receivedDPoPs[0].length).toBeGreaterThan(0);
    expect(receivedDPoPs[1].length).toBeGreaterThan(0);
    expect(receivedDPoPs[0]).not.toBe(receivedDPoPs[1]);
  });

  test("broker secret redacted from resend error", async () => {
    const dir = brokerTempDir();
    const { filePath } = brokerSampleReport(dir);
    const broker = stubBroker(300);
    const dispatch = stubDispatch();
    const env = podEnvironment(broker.url, dispatch.url);
    const credential = brokerCredential(env, "broker-session");

    const result = await resendSavedRequest(filePath, {
      credential,
      dispatchUrl: dispatch.url,
      fetchImpl: async (_input, init) => {
        const headers = init?.headers as Record<string, string> | undefined;
        const auth = headers?.Authorization ?? "";
        const secret = auth.replace("DPoP ", "");
        return new Response(JSON.stringify({ code: "FORBIDDEN", error: `bad token ${secret}` }), {
          status: 403,
        });
      },
    });

    expect(result.sent).toBe(true);
    if (result.answer !== undefined) {
      const bodyHasRedacted = result.answer.body.includes("[REDACTED]");
      expect(bodyHasRedacted).toBe(true);
      for (const trade of broker.trades) {
        const bodyLeaks = result.answer.body.includes(trade.token);
        expect(bodyLeaks).toBe(false);
      }
    }
  });

  test("server error echoing credential is redacted in saved answer", async () => {
    const dir = brokerTempDir();
    const { filePath } = brokerSampleReport(dir);
    const broker = stubBroker(300);
    const dispatch = stubDispatch();
    const env = podEnvironment(broker.url, dispatch.url);
    const credential = brokerCredential(env, "broker-session");

    const result = await resendSavedRequest(filePath, {
      credential,
      dispatchUrl: dispatch.url,
      fetchImpl: async (_input, init) => {
        const headers = init?.headers as Record<string, string> | undefined;
        const auth = headers?.Authorization ?? "";
        const secret = auth.replace("DPoP ", "");
        return new Response(
          JSON.stringify({ code: "INTERNAL_ERROR", error: `auth failed with ${secret}` }),
          { status: 500 }
        );
      },
    });

    expect(result.sent).toBe(true);
    if (result.answer !== undefined) {
      const bodyHasRedacted = result.answer.body.includes("[REDACTED]");
      expect(bodyHasRedacted).toBe(true);
      for (const trade of broker.trades) {
        const bodyLeaks = result.answer.body.includes(trade.token);
        expect(bodyLeaks).toBe(false);
      }
    }
  });

  test("receipt GET echoing credential is redacted before saving", async () => {
    const dir = brokerTempDir();
    const { filePath, fields } = brokerSampleReport(dir);
    const broker = stubBroker(300);
    const dispatch = stubDispatch();
    const env = podEnvironment(broker.url, dispatch.url);
    const credential = brokerCredential(env, "broker-session");

    const result = await resendSavedRequest(filePath, {
      credential,
      dispatchUrl: dispatch.url,
      fetchImpl: async (_input, init) => {
        const method = init?.method ?? "GET";
        const headers = init?.headers as Record<string, string> | undefined;
        const auth = headers?.Authorization ?? "";
        const secret = auth.replace("DPoP ", "");
        if (method === "PUT") {
          return new Response(JSON.stringify({ code: "KEY_COMMITTED" }), { status: 409 });
        }
        return new Response(JSON.stringify({ receipt: "r-1", debug: `token was ${secret}` }), {
          status: 200,
        });
      },
    });

    expect(result.sent).toBe(true);
    expect(result.receiptFetched).toBe(true);
    if (result.answer !== undefined) {
      const bodyHasRedacted = result.answer.body.includes("[REDACTED]");
      expect(bodyHasRedacted).toBe(true);
      for (const trade of broker.trades) {
        const bodyLeaks = result.answer.body.includes(trade.token);
        expect(bodyLeaks).toBe(false);
      }
    }
    const savedAnswer = readSavedAnswer(dir, fields.key);
    if (savedAnswer !== undefined) {
      for (const trade of broker.trades) {
        const savedLeaks = savedAnswer.body.includes(trade.token);
        expect(savedLeaks).toBe(false);
      }
    }
  });
});

describe("credential rotation redaction on exception", () => {
  function rotatingCredential(secrets: string[]): RequestCredential {
    let callIndex = 0;
    let current = "";
    return {
      scheme: "Bearer",
      headers: () => {
        current = secrets[callIndex] ?? secrets[secrets.length - 1];
        callIndex += 1;
        return { Authorization: `Bearer ${current}` };
      },
      secret: () => current,
    };
  }

  test("exception after rotation redacts both presented secrets", async () => {
    const dir = tempDir();
    const { filePath } = sampleReport(dir);
    const secretA = "uuid-A-XVNBQWKLRTZMPYSDCFHJ";
    const secretB = "uuid-B-GHJTMWXRQKPYLVZSDNCF";
    const marker = "receipt-fetch-network-failure";
    const credential = rotatingCredential([secretA, secretB]);

    let threw = false;
    try {
      await resendSavedRequest(filePath, {
        credential,
        dispatchUrl: "http://localhost:9999",
        fetchImpl: async (_input, init) => {
          const method = init?.method ?? "GET";
          if (method === "PUT") {
            return new Response(JSON.stringify({ code: "KEY_COMMITTED" }), { status: 409 });
          }
          throw new Error(`${marker} ${secretA} ${secretB}`);
        },
      });
    } catch (error) {
      threw = true;
      const msg = error instanceof Error ? error.message : String(error);
      const msgLeaksA = msg.includes(secretA);
      expect(msgLeaksA).toBe(false);
      const msgLeaksB = msg.includes(secretB);
      expect(msgLeaksB).toBe(false);
      const msgKeepsMarker = msg.includes(marker);
      expect(msgKeepsMarker).toBe(true);
      const msgHasRedacted = msg.includes("[REDACTED]");
      expect(msgHasRedacted).toBe(true);
    }
    expect(threw).toBe(true);
  });

  test("report catch receives redacted error from resend", async () => {
    const dir = tempDir();
    const { filePath } = sampleReport(dir);
    const secretA = "uuid-A-WKPLRTZXVNBQMYSDCFHJ";
    const secretB = "uuid-B-RTZGHJTMWXQKPYLVZNBF";
    const marker = "report-network-failure";
    const credential = rotatingCredential([secretA, secretB]);

    let caughtMessage = "";
    try {
      await resendSavedRequest(filePath, {
        credential,
        dispatchUrl: "http://localhost:9999",
        fetchImpl: async (_input, init) => {
          const method = init?.method ?? "GET";
          if (method === "PUT") {
            return new Response(JSON.stringify({ code: "KEY_COMMITTED" }), { status: 409 });
          }
          throw new Error(`${marker} ${secretA} ${secretB}`);
        },
      });
    } catch (error) {
      caughtMessage = error instanceof Error ? error.message : String(error);
    }
    const outerLeaksA = caughtMessage.includes(secretA);
    expect(outerLeaksA).toBe(false);
    const outerLeaksB = caughtMessage.includes(secretB);
    expect(outerLeaksB).toBe(false);
    const outerKeepsMarker = caughtMessage.includes(marker);
    expect(outerKeepsMarker).toBe(true);
  });
});

describe("stale credential retry and transient receipt guard", () => {
  function staleRetryCredential(
    tokens: string[]
  ): RequestCredential & { staleCalls: number; presented: string[] } {
    let callIndex = 0;
    let current = "";
    const presented: string[] = [];
    const cred: RequestCredential & { staleCalls: number; presented: string[] } = {
      scheme: "Bearer",
      staleCalls: 0,
      presented,
      headers: () => {
        current = tokens[callIndex] ?? tokens[tokens.length - 1];
        callIndex += 1;
        presented.push(current);
        return { Authorization: `Bearer ${current}` };
      },
      stale: () => {
        cred.staleCalls += 1;
      },
      secret: () => current,
    };
    return cred;
  }

  test("PUT 401 retries once with fresh credential", async () => {
    const dir = tempDir();
    const { filePath, fields } = sampleReport(dir);
    const staleToken = "stale-PUT-ABCDEFGHIJKLMNOPQRST";
    const freshToken = "fresh-PUT-ZYXWVUTSRQPONMLKJIHG";
    const credential = staleRetryCredential([staleToken, freshToken]);

    const receivedKeys: string[] = [];
    const receivedBodies: string[] = [];
    let putCount = 0;
    const result = await resendSavedRequest(filePath, {
      credential,
      dispatchUrl: "http://localhost:9999",
      fetchImpl: async (_input, init) => {
        const headers = init?.headers as Record<string, string> | undefined;
        receivedKeys.push(headers?.["Idempotency-Key"] ?? "");
        receivedBodies.push((init?.body as string) ?? "");
        putCount += 1;
        if (putCount === 1) {
          return new Response(JSON.stringify({ code: "UNAUTHORIZED" }), { status: 401 });
        }
        return new Response(JSON.stringify({ receipt: "r-1" }), { status: 200 });
      },
    });

    expect(result.sent).toBe(true);
    expect(result.answer?.status).toBe(200);
    expect(putCount).toBe(2);
    expect(credential.staleCalls).toBe(1);
    const keysMatch = receivedKeys[0] === receivedKeys[1] && receivedKeys[0] === fields.key;
    expect(keysMatch).toBe(true);
    const bodiesMatch = receivedBodies[0] === receivedBodies[1];
    expect(bodiesMatch).toBe(true);
    const staleLeaks = (result.answer?.body ?? "").includes(staleToken);
    expect(staleLeaks).toBe(false);
    const freshLeaks = (result.answer?.body ?? "").includes(freshToken);
    expect(freshLeaks).toBe(false);
  });

  test("GET receipt 401 retries once with fresh credential", async () => {
    const dir = tempDir();
    const { filePath } = sampleReport(dir);
    const putToken = "put-GET401-ABCDEFGHIJKLMNOPQRST";
    const staleGetToken = "staleG-ZYXWVUTSRQPONMLKJIHGF";
    const freshGetToken = "freshG-MNOPQRSTUVWXYZABCDEFG";
    const credential = staleRetryCredential([putToken, staleGetToken, freshGetToken]);

    let getCount = 0;
    const result = await resendSavedRequest(filePath, {
      credential,
      dispatchUrl: "http://localhost:9999",
      fetchImpl: async (_input, init) => {
        const method = init?.method ?? "GET";
        if (method === "PUT") {
          return new Response(JSON.stringify({ code: "KEY_COMMITTED" }), { status: 409 });
        }
        getCount += 1;
        if (getCount === 1) {
          return new Response(JSON.stringify({ code: "UNAUTHORIZED" }), { status: 401 });
        }
        return new Response(JSON.stringify({ receipt: "r-fetched" }), { status: 200 });
      },
    });

    expect(result.sent).toBe(true);
    expect(result.receiptFetched).toBe(true);
    expect(result.answer?.status).toBe(200);
    expect(getCount).toBe(2);
    expect(credential.staleCalls).toBe(1);
    const bodyLeaksPut = (result.answer?.body ?? "").includes(putToken);
    expect(bodyLeaksPut).toBe(false);
    const bodyLeaksStale = (result.answer?.body ?? "").includes(staleGetToken);
    expect(bodyLeaksStale).toBe(false);
    const bodyLeaksFresh = (result.answer?.body ?? "").includes(freshGetToken);
    expect(bodyLeaksFresh).toBe(false);
  });

  test("repeated PUT 401 is not persisted as final answer", async () => {
    const dir = tempDir();
    const { filePath, fields } = sampleReport(dir);
    const tokenA = "repeat401-ABCDEFGHIJKLMNOPQRST";
    const tokenB = "repeat401-ZYXWVUTSRQPONMLKJIHG";
    const credential = staleRetryCredential([tokenA, tokenB]);

    const result = await resendSavedRequest(filePath, {
      credential,
      dispatchUrl: "http://localhost:9999",
      fetchImpl: async () => {
        return new Response(JSON.stringify({ code: "UNAUTHORIZED" }), { status: 401 });
      },
    });

    expect(result.sent).toBe(true);
    expect(result.answer?.status).toBe(401);
    const persisted = readSavedAnswer(dir, fields.key);
    const notPersisted = persisted === undefined;
    expect(notPersisted).toBe(true);
  });

  test("transient receipt 401 not persisted, successful resend works", async () => {
    const dir = tempDir();
    const { filePath, fields } = sampleReport(dir);
    const tokenA = "transR401-ABCDEFGHIJKLMNOPQRST";
    const tokenB = "transR401-ZYXWVUTSRQPONMLKJIHG";
    const tokenC = "transR401-MNOPQRSTUVWXYZABCDEF";

    let credential = staleRetryCredential([tokenA, tokenB, tokenC]);
    const result1 = await resendSavedRequest(filePath, {
      credential,
      dispatchUrl: "http://localhost:9999",
      fetchImpl: async (_input, init) => {
        const method = init?.method ?? "GET";
        if (method === "PUT") {
          return new Response(JSON.stringify({ code: "KEY_COMMITTED" }), { status: 409 });
        }
        return new Response(JSON.stringify({ code: "UNAUTHORIZED" }), { status: 401 });
      },
    });

    expect(result1.sent).toBe(true);
    expect(result1.answer?.status).toBe(401);
    const persistedAfterFirst = readSavedAnswer(dir, fields.key);
    const firstNotPersisted = persistedAfterFirst === undefined;
    expect(firstNotPersisted).toBe(true);

    const tokenD = "resend2-ABCDEFGHIJKLMNOPQRSTUV";
    const tokenE = "resend2-ZYXWVUTSRQPONMLKJIHGFE";
    credential = staleRetryCredential([tokenD, tokenE]);
    const result2 = await resendSavedRequest(filePath, {
      credential,
      dispatchUrl: "http://localhost:9999",
      fetchImpl: async (_input, init) => {
        const method = init?.method ?? "GET";
        if (method === "PUT") {
          return new Response(JSON.stringify({ code: "KEY_COMMITTED" }), { status: 409 });
        }
        return new Response(JSON.stringify({ receipt: "delivered" }), { status: 200 });
      },
    });

    expect(result2.sent).toBe(true);
    expect(result2.receiptFetched).toBe(true);
    expect(result2.answer?.status).toBe(200);
    const persistedAfterSecond = readSavedAnswer(dir, fields.key);
    const secondPersisted = persistedAfterSecond !== undefined;
    expect(secondPersisted).toBe(true);
    expect(persistedAfterSecond?.status).toBe(200);
    const savedLeaksD = (persistedAfterSecond?.body ?? "").includes(tokenD);
    expect(savedLeaksD).toBe(false);
    const savedLeaksE = (persistedAfterSecond?.body ?? "").includes(tokenE);
    expect(savedLeaksE).toBe(false);
  });

  test("transient 5xx receipt not persisted as final answer", async () => {
    const dir = tempDir();
    const { filePath, fields } = sampleReport(dir);
    const credential = staleRetryCredential(["tok5xx-ABCDEFGHIJKLMNOPQRST"]);

    const result = await resendSavedRequest(filePath, {
      credential,
      dispatchUrl: "http://localhost:9999",
      fetchImpl: async (_input, init) => {
        const method = init?.method ?? "GET";
        if (method === "PUT") {
          return new Response(JSON.stringify({ code: "KEY_COMMITTED" }), { status: 409 });
        }
        return new Response("internal error", { status: 500 });
      },
    });

    expect(result.sent).toBe(true);
    expect(result.answer?.status).toBe(500);
    const persisted = readSavedAnswer(dir, fields.key);
    const notPersisted = persisted === undefined;
    expect(notPersisted).toBe(true);
  });

  test("unchanged request key and body across PUT retry", async () => {
    const dir = tempDir();
    const { filePath, fields } = sampleReport(dir);
    const credential = staleRetryCredential([
      "keyBody-ABCDEFGHIJKLMNOPQRSTUV",
      "keyBody-ZYXWVUTSRQPONMLKJIHGFE",
    ]);

    const receivedKeys: string[] = [];
    const receivedBodies: string[] = [];
    let putCount = 0;
    await resendSavedRequest(filePath, {
      credential,
      dispatchUrl: "http://localhost:9999",
      fetchImpl: async (_input, init) => {
        const headers = init?.headers as Record<string, string> | undefined;
        receivedKeys.push(headers?.["Idempotency-Key"] ?? "");
        receivedBodies.push((init?.body as string) ?? "");
        putCount += 1;
        if (putCount === 1) {
          return new Response(JSON.stringify({ code: "UNAUTHORIZED" }), { status: 401 });
        }
        return new Response(JSON.stringify({ receipt: "ok" }), { status: 200 });
      },
    });

    expect(putCount).toBe(2);
    const keyUnchanged = receivedKeys[0] === fields.key && receivedKeys[1] === fields.key;
    expect(keyUnchanged).toBe(true);
    const bodyUnchanged = receivedBodies[0] === receivedBodies[1];
    expect(bodyUnchanged).toBe(true);
    const bodyMatchesOriginal = receivedBodies[0] === fields.body;
    expect(bodyMatchesOriginal).toBe(true);
  });

  test("all rotated secrets redacted across PUT and GET retries", async () => {
    const dir = tempDir();
    const { filePath } = sampleReport(dir);
    const tokens = [
      "rotAll-AAAAABBBBBCCCCCDDDDDE",
      "rotAll-FFFFGGGGGHHHHHJJJJJKK",
      "rotAll-LLLLLMMMMMNNNNNOOOOOP",
      "rotAll-QQQQQRRRRRSSSSSTTTTTU",
    ];
    const credential = staleRetryCredential(tokens);

    const result = await resendSavedRequest(filePath, {
      credential,
      dispatchUrl: "http://localhost:9999",
      fetchImpl: async (_input, init) => {
        const method = init?.method ?? "GET";
        const headers = init?.headers as Record<string, string> | undefined;
        const auth = headers?.Authorization ?? "";
        const secret = auth.replace("Bearer ", "");
        if (method === "PUT") {
          if (credential.presented.length <= 1) {
            return new Response(JSON.stringify({ code: "UNAUTHORIZED", echo: secret }), {
              status: 401,
            });
          }
          return new Response(JSON.stringify({ code: "KEY_COMMITTED" }), { status: 409 });
        }
        if (credential.presented.length <= 3) {
          return new Response(JSON.stringify({ code: "UNAUTHORIZED", echo: secret }), {
            status: 401,
          });
        }
        return new Response(JSON.stringify({ receipt: "done", echo: secret }), { status: 200 });
      },
    });

    expect(result.sent).toBe(true);
    expect(result.receiptFetched).toBe(true);
    expect(result.answer?.status).toBe(200);
    for (const token of tokens) {
      const bodyLeaks = (result.answer?.body ?? "").includes(token);
      expect(bodyLeaks).toBe(false);
    }
  });
});

describe("file read under lock ordering", () => {
  test("lock held with absent data file refuses with lock error, not read error", async () => {
    const dir = tempDir();
    // Use a file path that does NOT exist as a data file
    const absentFilePath = join(dir, "absent-request.json");

    // Create and hold the lock file
    const lockFd = openSync(`${absentFilePath}.lock`, "a");
    expect(flockSyscall(lockFd, LOCK_EX | LOCK_NB)).toBe(0);

    try {
      let httpHits = 0;
      const result = await resendSavedRequest(absentFilePath, {
        credential: bearerCredential("test-token"),
        dispatchUrl: "http://dispatch.test",
        fetchImpl: async () => {
          httpHits++;
          return new Response("{}", { status: 200 });
        },
      });

      expect(result.sent).toBe(false);
      // After fix: lock check comes first, so error mentions "lock"
      // Before fix: file read comes first, so error mentions "cannot read"
      expect(result.refusalReason).toContain("lock");
      expect(httpHits).toBe(0);
    } finally {
      closeSync(lockFd);
    }
  });

  test("re-read under lock sees current file content", async () => {
    const dir = tempDir();
    const { filePath, fields } = sampleReport(dir);

    // Now overwrite the file with a different body (simulating replacement before lock)
    const replacedBody = JSON.stringify({ replaced: true, launch: 1, binding_id: "bind-1" });
    const replacedKey = newIdempotencyKey();
    const replacedFields: SavedReportFields = {
      ...fields,
      body: replacedBody,
      key: replacedKey,
    };
    // Write to the same path so the read (wherever it happens) sees the new content
    writeFileSync(filePath, `${JSON.stringify({ v: 1, ...replacedFields })}\n`);

    let sentBody = "";
    let sentKey = "";
    const result = await resendSavedRequest(filePath, {
      credential: bearerCredential("test-token"),
      dispatchUrl: "http://dispatch.test",
      fetchImpl: async (_input, init) => {
        sentBody = typeof init?.body === "string" ? init.body : "";
        const headers = init?.headers;
        if (headers && typeof headers === "object" && !Array.isArray(headers)) {
          sentKey = (headers as Record<string, string>)["Idempotency-Key"] ?? "";
        }
        return new Response(JSON.stringify({ ok: true }), { status: 200 });
      },
    });

    expect(result.sent).toBe(true);
    // The sent body and key must match the CURRENT file content (replaced), not the original
    expect(sentBody).toBe(replacedBody);
    expect(sentKey).toBe(replacedKey);
  });
});
