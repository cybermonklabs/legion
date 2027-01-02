import { afterEach, describe, expect, test } from "bun:test";
import {
  chmodSync,
  closeSync,
  existsSync,
  mkdtempSync,
  openSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  isAllowedReportPath,
  isAnswerNotKept,
  isFinalAnswer,
  isKeyCommitted,
  isSafeKey,
  listPendingRequests,
  newestUncountedReport,
  newIdempotencyKey,
  readSavedAnswer,
  readSavedRequest,
  type SavedReportFields,
  type SavedWaitFields,
  saveAnswer,
  saveRequest,
  writeTaskFile,
} from "../dispatch-saved-request";

const dirs: string[] = [];

afterEach(() => {
  for (const dir of dirs.splice(0)) {
    rmSync(dir, { recursive: true, force: true });
  }
});

function tempDir(): string {
  const dir = mkdtempSync(join(tmpdir(), "saved-request-test-"));
  dirs.push(dir);
  return dir;
}

function sampleReport(overrides: Partial<SavedReportFields> = {}): SavedReportFields {
  return {
    key: newIdempotencyKey(),
    kind: "report",
    method: "POST",
    path: `/api/internal/issues/INFRA-100/runs/${overrides.attempt ?? "attempt-1"}/reports`,
    body: JSON.stringify({ status: "DONE", text: "All passed." }),
    issue: "INFRA-100",
    attempt: "attempt-1",
    launch: 1,
    binding_id: "bind-1",
    session: "session-1",
    saved_at: new Date().toISOString(),
    ...overrides,
  };
}

function sampleWait(overrides: Partial<SavedWaitFields> = {}): SavedWaitFields {
  const key = overrides.key ?? newIdempotencyKey();
  return {
    key,
    kind: "wait",
    method: "PUT",
    path: `/api/internal/issues/INFRA-100/waits/${key}`,
    body: JSON.stringify({
      task_wait: { waiting_on: "approval from reviewer", wake_at: "2026-12-29T12:00:00Z" },
    }),
    own_job: false,
    issue: "INFRA-100",
    attempt: "attempt-1",
    launch: 1,
    binding_id: "bind-1",
    session: "session-1",
    saved_at: new Date().toISOString(),
    ...overrides,
  };
}

describe("isAllowedReportPath", () => {
  test("accepts a plural reports path", () => {
    expect(isAllowedReportPath("/api/internal/issues/INFRA-100/runs/attempt-1/reports")).toBe(true);
  });

  test("rejects the address that an older command saved", () => {
    expect(isAllowedReportPath("/api/v2/issues/INFRA-100/runs/attempt-1/reports")).toBe(false);
  });

  test("rejects a report path with extra segments", () => {
    expect(isAllowedReportPath("/api/internal/issues/INFRA-100/runs/attempt-1/reports/extra")).toBe(
      false
    );
  });

  test("rejects a comment endpoint", () => {
    expect(isAllowedReportPath("/api/v1/issues/INFRA-100/comments")).toBe(false);
  });
});

describe("saveRequest and readSavedRequest", () => {
  test("only the plural report endpoint for this issue and attempt can be saved for POST", () => {
    const dir = tempDir();
    for (const path of [
      "/api/internal/issues/INFRA-100/runs/attempt-1/report",
      "/api/internal/issues/INFRA-101/runs/attempt-1/reports",
      "/api/internal/issues/INFRA-100/runs/attempt-2/reports",
      "/api/v1/issues/INFRA-100/comments",
    ]) {
      const report = sampleReport({ path });
      expect(() => saveRequest(dir, report)).toThrow();
      expect(existsSync(join(dir, `${report.key}.json`))).toBe(false);
    }
  });

  test("saving an answer retains both files and removes the report from the pending list", () => {
    const dir = tempDir();
    const fields = sampleReport();
    const saved = saveRequest(dir, fields);
    const answer = { status: 200, body: "ok", at: new Date().toISOString() };
    saveAnswer(dir, fields.key, answer);
    expect(readSavedRequest(join(dir, `${fields.key}.json`))).toEqual(saved);
    expect(JSON.parse(readFileSync(join(dir, `${fields.key}.answer.json`), "utf8"))).toEqual(
      answer
    );
    expect(listPendingRequests(dir, "report")).toEqual([]);
  });
  test("saves and reads a report round-trip with attempt field", () => {
    const dir = tempDir();
    const fields = sampleReport();
    const saved = saveRequest(dir, fields);
    expect(saved.v).toBe(1);
    expect(saved.key).toBe(fields.key);
    expect(saved.attempt).toBe("attempt-1");
    expect(saved.launch).toBe(1);
    expect(saved.session).toBe("session-1");
    expect(saved.method).toBe("POST");

    const filePath = join(dir, `${fields.key}.json`);
    expect(existsSync(filePath)).toBe(true);

    const read = readSavedRequest(filePath);
    expect(read.key).toBe(fields.key);
    expect(read.kind).toBe("report");
    expect(read.body).toBe(fields.body);
    expect(read.attempt).toBe("attempt-1");
    expect(read.path).toBe("/api/internal/issues/INFRA-100/runs/attempt-1/reports");
    expect(read.launch).toBe(1);
  });

  test("saves and reads a wait round-trip with waiting_on and wake_at body", () => {
    const dir = tempDir();
    const fields = sampleWait();
    const saved = saveRequest(dir, fields);
    expect(saved.v).toBe(1);
    expect(saved.kind).toBe("wait");
    expect(saved.method).toBe("PUT");
    expect(saved.path).toBe(`/api/internal/issues/INFRA-100/waits/${fields.key}`);

    const filePath = join(dir, `${fields.key}.json`);
    const read = readSavedRequest(filePath);
    expect(read.kind).toBe("wait");
    const parsedBody = JSON.parse(read.body);
    expect(parsedBody.task_wait.waiting_on).toBe("approval from reviewer");
    expect(parsedBody.task_wait.wake_at).toBe("2026-12-29T12:00:00Z");
  });

  test("a request that an older command saved is pending, and is read as it was saved", () => {
    const dir = tempDir();
    const report = { v: 1 as const, ...sampleReport({ body: '{ "launch" : 1 }' }), number: 6 };
    const wait = { v: 1 as const, ...sampleWait({ body: '{ "task_wait" : {} }' }), number: 7 };
    const olderReport = {
      ...report,
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/runs/attempt-1/reports",
    };
    const olderWait = { ...wait, path: `/api/v2/issues/INFRA-100/workflow/waits/${wait.key}` };
    for (const request of [olderReport, olderWait])
      writeFileSync(join(dir, `${request.key}.json`), JSON.stringify(request));
    expect(listPendingRequests(dir, "report")).toEqual([olderReport]);
    expect(listPendingRequests(dir, "wait")).toEqual([olderWait]);
    expect(saveRequest(dir, sampleReport()).number).toBe(8);
  });

  test("an address under the other method, or an older one of another task, cannot be read", () => {
    const dir = tempDir();
    const report = sampleReport();
    const file = join(dir, `${report.key}.json`);
    for (const change of [
      { method: "PUT" },
      { path: "/api/v2/issues/INFRA-100/runs/attempt-1/reports" },
      { method: "PUT", path: "/api/v2/issues/INFRA-100/runs/attempt-2/reports" },
      { method: "PUT", path: "/api/v2/issues/INFRA-100/runs/attempt-1/report" },
    ]) {
      writeFileSync(file, JSON.stringify({ v: 1, ...report, ...change }));
      expect(() => readSavedRequest(file)).toThrow("invalid saved request");
    }
  });

  test("a wait may omit its sequence number but must specify whether it is the agent's job", () => {
    const dir = tempDir();
    const { own_job: _flag, ...fields } = sampleWait();
    const file = join(dir, `${fields.key}.json`);
    writeFileSync(file, JSON.stringify({ v: 1, ...fields }));
    expect(() => readSavedRequest(file)).toThrow("own_job");
    expect(listPendingRequests(dir, "wait")).toEqual([]);
    writeFileSync(file, JSON.stringify({ v: 1, ...fields, own_job: false }));
    const read = readSavedRequest(file);
    expect(read.body).toBe(fields.body);
    expect(read.kind === "wait" && read.own_job).toBe(false);
    expect(read.number).toBeUndefined();
    expect(listPendingRequests(dir, "wait")).toEqual([read]);
  });

  test("invalid launch, verb, path, time and byte count cannot identify a saved request", () => {
    const dir = tempDir();
    const wait = sampleWait();
    const file = join(dir, `${wait.key}.json`);
    for (const change of [
      { launch: 0 },
      { method: "GET" },
      { path: wait.path + "/other" },
      { own_job: 1 },
      { saved_at: "tomorrow" },
      { number: -1 },
      { body: "x".repeat(983_040) },
    ]) {
      writeFileSync(file, JSON.stringify({ v: 1, ...wait, ...change }));
      expect(() => readSavedRequest(file)).toThrow();
    }
  });

  test("a redirect, a committed key and a missing replay body keep the request pending", () => {
    const dir = tempDir();
    const report = saveRequest(dir, sampleReport());
    for (const [status, code] of [
      [302, ""],
      [409, "KEY_COMMITTED"],
      [200, "ANSWER_NOT_KEPT"],
    ] as const) {
      const answer = { status, body: JSON.stringify({ code }), at: new Date().toISOString() };
      writeFileSync(join(dir, `${report.key}.answer.json`), JSON.stringify(answer));
      expect(listPendingRequests(dir, "report")).toEqual([report]);
    }
  });

  for (const field of ["method", "path"] as const) {
    test(`a wait without its ${field} cannot be read as a saved request`, () => {
      const dir = tempDir();
      const saved = saveRequest(dir, sampleWait());
      const file = join(dir, `${saved.key}.json`);
      const record = JSON.parse(readFileSync(file, "utf8"));
      delete record[field];
      writeFileSync(file, JSON.stringify(record));
      expect(() => readSavedRequest(file)).toThrow(`missing field ${field}`);
    });
  }

  test("the saved file holds no credential", () => {
    const dir = tempDir();
    const fields = sampleReport();
    saveRequest(dir, fields);
    const filePath = join(dir, `${fields.key}.json`);
    const raw = readFileSync(filePath, "utf8");
    expect(raw).not.toContain("Bearer");
    expect(raw).not.toContain("token");
    expect(raw).not.toContain("credential");
  });

  test("throws on missing file", () => {
    expect(() => readSavedRequest("/nonexistent/file.json")).toThrow();
  });

  test("throws when attempt field is missing", () => {
    const dir = tempDir();
    const fields = sampleReport();
    saveRequest(dir, fields);
    const filePath = join(dir, `${fields.key}.json`);
    const raw = JSON.parse(readFileSync(filePath, "utf8"));
    delete raw.attempt;
    writeFileSync(filePath, JSON.stringify(raw));
    expect(() => readSavedRequest(filePath)).toThrow("missing field attempt");
  });

  test("throws when session field is missing", () => {
    const dir = tempDir();
    const fields = sampleReport();
    saveRequest(dir, fields);
    const filePath = join(dir, `${fields.key}.json`);
    const raw = JSON.parse(readFileSync(filePath, "utf8"));
    delete raw.session;
    writeFileSync(filePath, JSON.stringify(raw));
    expect(() => readSavedRequest(filePath)).toThrow("missing field session");
  });

  test("accepts unknown optional fields without error", () => {
    const dir = tempDir();
    const fields = sampleReport();
    saveRequest(dir, fields);
    const filePath = join(dir, `${fields.key}.json`);
    const raw = JSON.parse(readFileSync(filePath, "utf8"));
    raw.future_field = "some_value";
    writeFileSync(filePath, JSON.stringify(raw));
    const read = readSavedRequest(filePath);
    expect(read.key).toBe(fields.key);
  });

  test("throws when launch is a string instead of a number", () => {
    const dir = tempDir();
    const key = newIdempotencyKey();
    writeFileSync(
      join(dir, `${key}.json`),
      JSON.stringify({
        v: 1,
        key,
        kind: "report",
        method: "POST",
        path: "/api/internal/issues/INFRA-1/runs/attempt-1/reports",
        body: "{}",
        issue: "INFRA-1",
        attempt: "attempt-1",
        launch: "5",
        binding_id: "b-1",
        session: "s-1",
        saved_at: "2026-12-28T00:00:00Z",
      })
    );
    expect(() => readSavedRequest(join(dir, `${key}.json`))).toThrow("launch");
  });

  test("throws when launch is a floating-point number", () => {
    const dir = tempDir();
    const key = newIdempotencyKey();
    writeFileSync(
      join(dir, `${key}.json`),
      JSON.stringify({
        v: 1,
        key,
        kind: "report",
        method: "POST",
        path: "/api/internal/issues/INFRA-1/runs/attempt-1/reports",
        body: "{}",
        issue: "INFRA-1",
        attempt: "attempt-1",
        launch: 1.5,
        binding_id: "b-1",
        session: "s-1",
        saved_at: "2026-12-28T00:00:00Z",
      })
    );
    expect(() => readSavedRequest(join(dir, `${key}.json`))).toThrow("launch");
  });
});

describe("saveAnswer and readSavedAnswer", () => {
  test("saves and reads an answer", () => {
    const dir = tempDir();
    const key = newIdempotencyKey();
    const answer = { status: 200, body: '{"ok":true}', at: "2026-12-28T06:52:42Z" };
    saveAnswer(dir, key, answer);
    const read = readSavedAnswer(dir, key);
    expect(read).not.toBeUndefined();
    expect(read?.status).toBe(200);
    expect(read?.body).toBe('{"ok":true}');
    expect(read?.at).toBe("2026-12-28T06:52:42Z");
  });

  test("a coded 403 after login cannot settle a saved request", () => {
    const dir = tempDir();
    const key = newIdempotencyKey();
    const at = new Date().toISOString();
    saveAnswer(dir, key, {
      status: 403,
      body: JSON.stringify({ code: "RUN_REPORT_FORBIDDEN" }),
      at,
    });
    expect(readSavedAnswer(dir, key)).toBeUndefined();
  });

  test("returns undefined when no answer exists", () => {
    const dir = tempDir();
    expect(readSavedAnswer(dir, "nonexistent-key")).toBeUndefined();
  });
});

describe("isFinalAnswer (follows retriesUnderKey)", () => {
  test("2xx is final", () => {
    expect(isFinalAnswer(200, undefined)).toBe(true);
    expect(isFinalAnswer(201, undefined)).toBe(true);
  });

  test("400, 403, 404, 410, 422 are final", () => {
    for (const status of [400, 403, 404, 410, 422]) {
      expect(isFinalAnswer(status, undefined)).toBe(true);
    }
  });

  test("401 authentication failure is retriable (not final)", () => {
    expect(isFinalAnswer(401, undefined)).toBe(false);
  });

  test("408, 429 are retriable (not final)", () => {
    expect(isFinalAnswer(408, undefined)).toBe(false);
    expect(isFinalAnswer(429, undefined)).toBe(false);
  });

  test("5xx is retriable (not final)", () => {
    expect(isFinalAnswer(500, undefined)).toBe(false);
    expect(isFinalAnswer(502, undefined)).toBe(false);
    expect(isFinalAnswer(503, undefined)).toBe(false);
  });

  test("503 CHECK_STATES_UNSETTLED is final (not retried)", () => {
    expect(isFinalAnswer(503, "CHECK_STATES_UNSETTLED")).toBe(true);
  });

  test("409 KEY_IN_FLIGHT is retriable (not final)", () => {
    expect(isFinalAnswer(409, "KEY_IN_FLIGHT")).toBe(false);
  });

  test("404 NO_ROUTE says nothing of the issue, so it is not final", () => {
    expect(isFinalAnswer(404, "NO_ROUTE")).toBe(false);
    expect(isFinalAnswer(404, "ISSUE_NOT_FOUND")).toBe(true);
  });

  test("409 KEY_COMMITTED needs a retry under the same key", () => {
    expect(isFinalAnswer(409, "KEY_COMMITTED")).toBe(false);
  });
});

describe("isKeyCommitted", () => {
  test("true for 409 KEY_COMMITTED", () => {
    expect(isKeyCommitted(409, "KEY_COMMITTED")).toBe(true);
  });

  test("false for other codes", () => {
    expect(isKeyCommitted(409, "KEY_IN_FLIGHT")).toBe(false);
    expect(isKeyCommitted(200, "KEY_COMMITTED")).toBe(false);
  });
});

describe("isAnswerNotKept", () => {
  test("true for replayed 2xx with ANSWER_NOT_KEPT code", () => {
    expect(isAnswerNotKept(200, "ANSWER_NOT_KEPT")).toBe(true);
  });

  test("non-200 success without replay information also stays pending", () => {
    expect(isAnswerNotKept(202, "ANSWER_NOT_KEPT")).toBe(true);
  });

  test("false for non-2xx", () => {
    expect(isAnswerNotKept(409, "ANSWER_NOT_KEPT")).toBe(false);
  });
});

describe("listPendingRequests", () => {
  test("returns empty for nonexistent directory", () => {
    expect(listPendingRequests("/nonexistent/dir")).toEqual([]);
  });

  test("lists requests without answers", () => {
    const dir = tempDir();
    const r1 = sampleReport();
    const r2 = sampleReport();
    saveRequest(dir, r1);
    saveRequest(dir, r2);
    saveAnswer(dir, r1.key, { status: 200, body: "ok", at: new Date().toISOString() });
    const pending = listPendingRequests(dir);
    expect(pending).toHaveLength(1);
    expect(pending[0]?.key).toBe(r2.key);
  });
});

describe("listPendingRequests for reports", () => {
  test("returns only pending reports, not waits", () => {
    const dir = tempDir();
    const report = sampleReport();
    const wait = sampleWait();
    saveRequest(dir, report);
    saveRequest(dir, wait);
    const pending = listPendingRequests(dir, "report");
    expect(pending).toHaveLength(1);
    expect(pending[0]?.key).toBe(report.key);
  });

  test("a malformed answer file does not hide a report from pending", () => {
    const dir = tempDir();
    const report = sampleReport();
    saveRequest(dir, report);
    writeFileSync(join(dir, `${report.key}.answer.json`), "not valid json\n");
    const pending = listPendingRequests(dir, "report");
    expect(pending).toHaveLength(1);
    expect(pending[0]?.key).toBe(report.key);
  });

  test("an answer file with missing required fields does not hide a report", () => {
    const dir = tempDir();
    const report = sampleReport();
    saveRequest(dir, report);
    writeFileSync(join(dir, `${report.key}.answer.json`), JSON.stringify({}) + "\n");
    const pending = listPendingRequests(dir, "report");
    expect(pending).toHaveLength(1);
    expect(pending[0]?.key).toBe(report.key);
  });

  test("a valid answer file correctly hides a report from pending", () => {
    const dir = tempDir();
    const report = sampleReport();
    saveRequest(dir, report);
    saveAnswer(dir, report.key, { status: 200, body: '{"ok":true}', at: new Date().toISOString() });
    const pending = listPendingRequests(dir, "report");
    expect(pending).toHaveLength(0);
  });
});

describe("listPendingRequests for waits", () => {
  test("returns only pending waits, not reports", () => {
    const dir = tempDir();
    const report = sampleReport();
    const wait = sampleWait();
    saveRequest(dir, report);
    saveRequest(dir, wait);
    const pending = listPendingRequests(dir, "wait");
    expect(pending).toHaveLength(1);
    expect(pending[0]?.key).toBe(wait.key);
  });
});

describe("newestUncountedReport", () => {
  test("equal sequence numbers use the timestamp before the key and the key for equal times", () => {
    const earlier = "2026-12-01T00:00:00.000Z";
    const later = "2026-12-02T00:00:00.000Z";
    for (const [first, second, time, expected] of [
      ["z", "a", later, "a"],
      ["a", "z", earlier, "z"],
      ["z", "a", earlier, "z"],
      ["a-", "a", earlier, "a-"],
    ] as const) {
      const dir = tempDir();
      for (const [key, saved_at] of [
        [first, earlier],
        [second, time],
      ] as const) {
        const file = { ...sampleReport({ key, saved_at }), v: 1, number: 3 };
        writeFileSync(join(dir, `${key}.json`), `${JSON.stringify(file)}\n`);
      }
      expect(newestUncountedReport(dir, "attempt-1", 2)).toBe(join(dir, `${expected}.json`));
    }
  });

  test("a 2xx ANSWER_NOT_KEPT answer does not count", () => {
    const dir = tempDir();
    const report = sampleReport({ attempt: "attempt-1", launch: 1 });
    saveRequest(dir, report);
    saveAnswer(dir, report.key, {
      status: 200,
      body: JSON.stringify({ code: "ANSWER_NOT_KEPT" }),
      at: new Date().toISOString(),
    });
    const newest = newestUncountedReport(dir, "attempt-1", 2);
    expect(newest).not.toBeUndefined();
    expect(newest).toContain(report.key);
  });

  test("a 2xx historical answer does not count", () => {
    const dir = tempDir();
    const report = sampleReport({ attempt: "attempt-1", launch: 1 });
    saveRequest(dir, report);
    saveAnswer(dir, report.key, {
      status: 200,
      body: JSON.stringify({ status: "historical" }),
      at: new Date().toISOString(),
    });
    const newest = newestUncountedReport(dir, "attempt-1", 2);
    expect(newest).not.toBeUndefined();
    expect(newest).toContain(report.key);
  });

  test("a 2xx with a kept answer counts (not returned)", () => {
    const dir = tempDir();
    const report = sampleReport({ attempt: "attempt-1", launch: 1 });
    saveRequest(dir, report);
    saveAnswer(dir, report.key, {
      status: 200,
      body: JSON.stringify({ status: "accepted" }),
      at: new Date().toISOString(),
    });
    const newest = newestUncountedReport(dir, "attempt-1", 2);
    expect(newest).toBeUndefined();
  });

  test("a non-2xx answer does not count", () => {
    const dir = tempDir();
    const report = sampleReport({ attempt: "attempt-1", launch: 1 });
    saveRequest(dir, report);
    saveAnswer(dir, report.key, {
      status: 409,
      body: JSON.stringify({ code: "KEY_COMMITTED" }),
      at: new Date().toISOString(),
    });
    const newest = newestUncountedReport(dir, "attempt-1", 2);
    expect(newest).not.toBeUndefined();
    expect(newest).toContain(report.key);
  });

  test("a report without an answer does not count", () => {
    const dir = tempDir();
    const report = sampleReport({ attempt: "attempt-1", launch: 1 });
    saveRequest(dir, report);
    const newest = newestUncountedReport(dir, "attempt-1", 2);
    expect(newest).not.toBeUndefined();
    expect(newest).toContain(report.key);
  });

  test("excludes reports from a different attempt", () => {
    const dir = tempDir();
    const report = sampleReport({ attempt: "attempt-other", launch: 1 });
    saveRequest(dir, report);
    const newest = newestUncountedReport(dir, "attempt-1", 2);
    expect(newest).toBeUndefined();
  });

  test("excludes reports from current or later launch", () => {
    const dir = tempDir();
    const report = sampleReport({ attempt: "attempt-1", launch: 2 });
    saveRequest(dir, report);
    const newest = newestUncountedReport(dir, "attempt-1", 2);
    expect(newest).toBeUndefined();
  });
});

describe("newIdempotencyKey", () => {
  test("gives keys whose order is the order of their saves", () => {
    const keys = Array.from({ length: 50 }, newIdempotencyKey);
    expect([...keys].sort()).toEqual(keys);
    for (const key of keys) expect(key).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-/);
  });
});

describe("isSafeKey (directory traversal guard)", () => {
  test("accepts a UUID", () => {
    expect(isSafeKey(newIdempotencyKey())).toBe(true);
  });

  test("accepts alphanumeric with hyphens and dots", () => {
    expect(isSafeKey("abc-123.def")).toBe(true);
  });

  test("rejects empty string", () => {
    expect(isSafeKey("")).toBe(false);
  });

  test("rejects ../", () => {
    expect(isSafeKey("../etc/passwd")).toBe(false);
  });

  test("rejects ..", () => {
    expect(isSafeKey("..")).toBe(false);
  });

  test("rejects embedded ..", () => {
    expect(isSafeKey("ok..nope")).toBe(false);
  });

  test("rejects /", () => {
    expect(isSafeKey("a/b")).toBe(false);
  });

  test("rejects null byte", () => {
    expect(isSafeKey("key\x00evil")).toBe(false);
  });

  test("rejects leading dot", () => {
    expect(isSafeKey(".hidden")).toBe(false);
  });

  test("rejects leading hyphen", () => {
    expect(isSafeKey("-dashed")).toBe(false);
  });
});

describe("key validation in saveRequest", () => {
  test("rejects a key containing path separator", () => {
    const dir = tempDir();
    const fields = sampleReport({ key: "../../escape" });
    expect(() => saveRequest(dir, fields)).toThrow("not a safe filename component");
  });

  test("rejects a key containing ..", () => {
    const dir = tempDir();
    const fields = sampleReport({ key: "a..b" });
    expect(() => saveRequest(dir, fields)).toThrow("not a safe filename component");
  });
});

describe("key validation in readSavedRequest", () => {
  test("rejects a key containing path separator read from disk", () => {
    const dir = tempDir();
    const filePath = join(dir, "traversal.json");
    writeFileSync(
      filePath,
      JSON.stringify({
        v: 1,
        key: "../escape",
        kind: "report",
        method: "POST",
        path: "/api/internal/issues/INFRA-1/runs/attempt-1/reports",
        body: "{}",
        issue: "INFRA-1",
        attempt: "attempt-1",
        launch: 1,
        binding_id: "b-1",
        session: "s-1",
        saved_at: "2026-12-28T00:00:00Z",
      })
    );
    expect(() => readSavedRequest(filePath)).toThrow("not a safe filename component");
  });
});

describe("key validation in saveAnswer", () => {
  test("rejects a key containing path separator", () => {
    const dir = tempDir();
    expect(() =>
      saveAnswer(dir, "../escape", { status: 200, body: "ok", at: "2026-12-28T00:00:00Z" })
    ).toThrow("not a safe filename component");
  });
});

test("a directory open failure cannot replace the task before the error", () => {
  const dir = tempDir();
  const path = join(dir, "task.json");
  writeFileSync(path, "prior task");
  chmodSync(dir, 0o300);
  try {
    let readable = false;
    try {
      closeSync(openSync(dir, "r"));
      readable = true;
    } catch {}
    const save = () =>
      writeTaskFile(dir, {
        state: "failed",
        session: "new",
        reason: "test failure",
        at: new Date().toISOString(),
      });
    if (readable) {
      save();
      expect(JSON.parse(readFileSync(path, "utf8")).state).toBe("failed");
    } else {
      expect(save).toThrow();
      expect(readFileSync(path, "utf8")).toBe("prior task");
    }
  } finally {
    chmodSync(dir, 0o700);
  }
});
