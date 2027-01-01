import { afterEach, describe, expect, test } from "bun:test";
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  isAllowedReportPath,
  isAnswerNotKept,
  isFinalAnswer,
  isKeyCommitted,
  isSafeKey,
  listPendingReports,
  listPendingRequests,
  listPendingWaits,
  newIdempotencyKey,
  readSavedAnswer,
  readSavedRequest,
  removeSavedPair,
  reportPathFields,
  reportReceiptPath,
  reportSubmitPath,
  type SavedReportFields,
  type SavedWaitFields,
  saveAnswer,
  saveRequest,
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
    method: "PUT",
    path: "/api/v2/issues/INFRA-100/runs/attempt-1/reports",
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
    path: `/api/v2/issues/INFRA-100/workflow/waits/${key}`,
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
    expect(isAllowedReportPath("/api/v2/issues/INFRA-100/runs/attempt-1/reports")).toBe(true);
  });

  test("accepts a singular report path (pre-change saved files)", () => {
    expect(isAllowedReportPath("/api/v2/issues/INFRA-100/runs/attempt-1/report")).toBe(true);
  });

  test("rejects a report path with extra segments", () => {
    expect(isAllowedReportPath("/api/v2/issues/INFRA-100/runs/attempt-1/reports/extra")).toBe(
      false
    );
  });

  test("rejects a comment endpoint", () => {
    expect(isAllowedReportPath("/api/v1/issues/INFRA-100/comments")).toBe(false);
  });
});

describe("reportReceiptPath", () => {
  test("converts plural reports to singular report for GET receipt", () => {
    expect(reportReceiptPath("/api/v2/issues/INFRA-100/runs/attempt-1/reports")).toBe(
      "/api/v2/issues/INFRA-100/runs/attempt-1/report"
    );
  });

  test("leaves singular report path unchanged (pre-change saved files)", () => {
    expect(reportReceiptPath("/api/v2/issues/INFRA-100/runs/attempt-1/report")).toBe(
      "/api/v2/issues/INFRA-100/runs/attempt-1/report"
    );
  });
});

describe("reportSubmitPath", () => {
  test("converts singular report to plural reports for PUT submission", () => {
    expect(reportSubmitPath("/api/v2/issues/INFRA-100/runs/attempt-1/report")).toBe(
      "/api/v2/issues/INFRA-100/runs/attempt-1/reports"
    );
  });

  test("leaves plural reports path unchanged (current saved files)", () => {
    expect(reportSubmitPath("/api/v2/issues/INFRA-100/runs/attempt-1/reports")).toBe(
      "/api/v2/issues/INFRA-100/runs/attempt-1/reports"
    );
  });
});

describe("reportPathFields", () => {
  test("extracts issue and attempt from plural reports path", () => {
    const fields = reportPathFields("/api/v2/issues/INFRA-100/runs/attempt-1/reports");
    expect(fields).toEqual({ issue: "INFRA-100", attempt: "attempt-1" });
  });

  test("extracts issue and attempt from singular report path (pre-change saved files)", () => {
    const fields = reportPathFields("/api/v2/issues/INFRA-100/runs/attempt-1/report");
    expect(fields).toEqual({ issue: "INFRA-100", attempt: "attempt-1" });
  });

  test("returns undefined for non-report paths", () => {
    expect(reportPathFields("/api/v1/issues/INFRA-100/comments")).toBeUndefined();
  });
});

describe("saveRequest and readSavedRequest", () => {
  test("saves and reads a report round-trip with attempt field", () => {
    const dir = tempDir();
    const fields = sampleReport();
    const saved = saveRequest(dir, fields);
    expect(saved.v).toBe(1);
    expect(saved.key).toBe(fields.key);
    expect(saved.attempt).toBe("attempt-1");
    expect(saved.launch).toBe(1);
    expect(saved.session).toBe("session-1");
    expect(saved.method).toBe("PUT");

    const filePath = join(dir, `${fields.key}.json`);
    expect(existsSync(filePath)).toBe(true);

    const read = readSavedRequest(filePath);
    expect(read.key).toBe(fields.key);
    expect(read.kind).toBe("report");
    expect(read.body).toBe(fields.body);
    expect(read.attempt).toBe("attempt-1");
    expect(read.launch).toBe(1);
  });

  test("saves and reads a wait round-trip with waiting_on and wake_at body", () => {
    const dir = tempDir();
    const fields = sampleWait();
    const saved = saveRequest(dir, fields);
    expect(saved.v).toBe(1);
    expect(saved.kind).toBe("wait");
    expect(saved.method).toBe("PUT");
    expect(saved.path).toContain("/workflow/waits/");

    const filePath = join(dir, `${fields.key}.json`);
    const read = readSavedRequest(filePath);
    expect(read.kind).toBe("wait");
    const parsedBody = JSON.parse(read.body);
    expect(parsedBody.task_wait.waiting_on).toBe("approval from reviewer");
    expect(parsedBody.task_wait.wake_at).toBe("2026-12-29T12:00:00Z");
  });

  test("an older wait retains its body without an ownership flag or number", () => {
    const dir = tempDir();
    const { own_job: _flag, ...fields } = sampleWait();
    const file = join(dir, `${fields.key}.json`);
    writeFileSync(file, JSON.stringify({ v: 1, ...fields }));
    const read = readSavedRequest(file);
    expect(read.body).toBe(fields.body);
    expect(read.own_job).toBeUndefined();
    expect(read.number).toBeUndefined();
    expect(listPendingWaits(dir)).toEqual([file]);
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

  test("409 KEY_COMMITTED is final (handled separately with receipt GET)", () => {
    expect(isFinalAnswer(409, "KEY_COMMITTED")).toBe(true);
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
    expect(isAnswerNotKept(200, true, { code: "ANSWER_NOT_KEPT" })).toBe(true);
  });

  test("false when not replayed", () => {
    expect(isAnswerNotKept(200, false, { code: "ANSWER_NOT_KEPT" })).toBe(false);
  });

  test("false for non-2xx", () => {
    expect(isAnswerNotKept(409, true, { code: "ANSWER_NOT_KEPT" })).toBe(false);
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
    expect(pending[0]).toContain(r2.key);
  });
});

describe("listPendingReports", () => {
  test("returns only pending reports, not waits", () => {
    const dir = tempDir();
    const report = sampleReport();
    const wait = sampleWait();
    saveRequest(dir, report);
    saveRequest(dir, wait);
    const pending = listPendingReports(dir);
    expect(pending).toHaveLength(1);
    expect(pending[0]).toContain(report.key);
  });
});

describe("listPendingWaits", () => {
  test("returns only pending waits, not reports", () => {
    const dir = tempDir();
    const report = sampleReport();
    const wait = sampleWait();
    saveRequest(dir, report);
    saveRequest(dir, wait);
    const pending = listPendingWaits(dir);
    expect(pending).toHaveLength(1);
    expect(pending[0]).toContain(wait.key);
  });
});

describe("removeSavedPair", () => {
  test("removes request and answer files", () => {
    const dir = tempDir();
    const fields = sampleReport();
    saveRequest(dir, fields);
    saveAnswer(dir, fields.key, { status: 200, body: "ok", at: new Date().toISOString() });
    expect(existsSync(join(dir, `${fields.key}.json`))).toBe(true);
    expect(existsSync(join(dir, `${fields.key}.answer.json`))).toBe(true);
    removeSavedPair(dir, fields.key);
    expect(existsSync(join(dir, `${fields.key}.json`))).toBe(false);
    expect(existsSync(join(dir, `${fields.key}.answer.json`))).toBe(false);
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
        method: "PUT",
        path: "/api/v2/issues/INFRA-1/runs/attempt-1/reports",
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
