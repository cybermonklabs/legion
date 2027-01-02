import { afterEach, describe, expect, test } from "bun:test";
import { readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import {
  readSavedRequest,
  SAVED_REQUEST_SIZE_LIMIT,
  type SavedReportFields,
  type SavedWaitFields,
  saveRequest,
} from "../dispatch-saved-request";
import { cleanupAll, tempDir } from "./launcher-test-support";

afterEach(cleanupAll);

function reportFields(overrides?: Partial<SavedReportFields>): SavedReportFields {
  return {
    key: crypto.randomUUID(),
    kind: "report",
    method: "POST",
    path: "/api/internal/issues/TEST-1/runs/attempt-1/reports",
    body: "{}",
    issue: "TEST-1",
    attempt: "attempt-1",
    launch: 5,
    binding_id: crypto.randomUUID(),
    session: crypto.randomUUID(),
    saved_at: new Date().toISOString(),
    ...overrides,
  };
}

function waitFields(overrides?: Partial<SavedWaitFields>): SavedWaitFields {
  const key = overrides?.key ?? crypto.randomUUID();
  return {
    key,
    kind: "wait",
    method: "PUT",
    path: `/api/internal/issues/TEST-1/waits/${key}`,
    body: JSON.stringify({ task_wait: { waiting_on: "approval" } }),
    own_job: true,
    issue: "TEST-1",
    attempt: "attempt-1",
    launch: 5,
    binding_id: crypto.randomUUID(),
    session: crypto.randomUUID(),
    saved_at: new Date().toISOString(),
    ...overrides,
  };
}

describe("saveRequest numbering", () => {
  test("first save in empty directory gets number 1", () => {
    const dir = tempDir();
    const saved = saveRequest(dir, reportFields());
    expect(saved.number).toBe(1);
  });

  test("sequential saves increment number", () => {
    const dir = tempDir();
    const a = saveRequest(dir, reportFields());
    const b = saveRequest(dir, reportFields());
    const c = saveRequest(dir, reportFields());
    expect(a.number).toBe(1);
    expect(b.number).toBe(2);
    expect(c.number).toBe(3);
  });

  test("answer files do not affect numbering", () => {
    const dir = tempDir();
    const a = saveRequest(dir, reportFields());
    writeFileSync(
      join(dir, `${a.key}.answer.json`),
      JSON.stringify({ status: 200, body: "{}", at: new Date().toISOString(), number: 55 }) + "\n"
    );
    const b = saveRequest(dir, reportFields());
    expect(b.number).toBe(2);
  });

  test("task.json does not affect numbering", () => {
    const dir = tempDir();
    const a = saveRequest(dir, reportFields());
    writeFileSync(
      join(dir, "task.json"),
      JSON.stringify({ v: 1, state: "started", number: 55 }) + "\n"
    );
    const b = saveRequest(dir, reportFields());
    expect(b.number).toBe(2);
  });

  test("metadata-only files with only v and number do not affect numbering", () => {
    const dir = tempDir();
    const a = saveRequest(dir, reportFields());
    writeFileSync(join(dir, "metadata.json"), JSON.stringify({ v: 1, number: 55 }) + "\n");
    const b = saveRequest(dir, reportFields());
    expect(b.number).toBe(2);
  });

  test("partial files missing required fields do not affect numbering", () => {
    const dir = tempDir();
    const a = saveRequest(dir, reportFields());
    const partialKey = crypto.randomUUID();
    writeFileSync(
      join(dir, `${partialKey}.json`),
      JSON.stringify({ v: 1, kind: "report", key: partialKey, number: 55 }) + "\n"
    );
    const b = saveRequest(dir, reportFields());
    expect(b.number).toBe(2);
  });

  test("legacy requests without number count as 0", () => {
    const dir = tempDir();
    const a = saveRequest(dir, reportFields());
    const legacyKey = crypto.randomUUID();
    const legacyFields = reportFields({ key: legacyKey });
    writeFileSync(join(dir, `${legacyKey}.json`), JSON.stringify({ v: 1, ...legacyFields }) + "\n");
    const b = saveRequest(dir, reportFields());
    expect(b.number).toBe(2);
  });

  test("valid saved requests with number are counted", () => {
    const dir = tempDir();
    const a = saveRequest(dir, reportFields());
    const existingKey = crypto.randomUUID();
    const existing = { v: 1, ...reportFields({ key: existingKey }), number: 9 };
    writeFileSync(join(dir, `${existingKey}.json`), JSON.stringify(existing) + "\n");
    const b = saveRequest(dir, reportFields());
    expect(b.number).toBe(10);
  });

  test("wait requests are also counted for numbering", () => {
    const dir = tempDir();
    const waitKey = crypto.randomUUID();
    const existing = {
      v: 1,
      ...waitFields({ key: waitKey }),
      number: 7,
    };
    writeFileSync(join(dir, `${waitKey}.json`), JSON.stringify(existing) + "\n");
    const a = saveRequest(dir, reportFields());
    expect(a.number).toBe(8);
  });

  test("answered requests are still counted for numbering", () => {
    const dir = tempDir();
    const saved = saveRequest(dir, reportFields());
    writeFileSync(
      join(dir, `${saved.key}.answer.json`),
      JSON.stringify({ status: 200, body: "{}", at: new Date().toISOString() }) + "\n"
    );
    const b = saveRequest(dir, reportFields());
    expect(b.number).toBe(2);
  });
});

describe("saveRequest unsafe integer guard", () => {
  test("throws when max number is at Number.MAX_SAFE_INTEGER", () => {
    const dir = tempDir();
    const existingKey = crypto.randomUUID();
    const existing = {
      v: 1,
      ...reportFields({ key: existingKey }),
      number: Number.MAX_SAFE_INTEGER,
    };
    writeFileSync(join(dir, `${existingKey}.json`), JSON.stringify(existing) + "\n");
    expect(() => saveRequest(dir, reportFields())).toThrow("MAX_SAFE_INTEGER");
  });

  test("throws when max number exceeds Number.MAX_SAFE_INTEGER", () => {
    const dir = tempDir();
    const existingKey = crypto.randomUUID();
    const existing = {
      v: 1,
      ...reportFields({ key: existingKey }),
      number: Number.MAX_SAFE_INTEGER + 1,
    };
    writeFileSync(join(dir, `${existingKey}.json`), JSON.stringify(existing) + "\n");
    expect(() => saveRequest(dir, reportFields())).toThrow("MAX_SAFE_INTEGER");
  });
});

describe("saveRequest size limit", () => {
  test("saves when under the limit", () => {
    const dir = tempDir();
    const saved = saveRequest(dir, reportFields({ body: "x".repeat(100) }));
    expect(saved.number).toBe(1);
    const files = readdirSync(dir).filter(
      (f) => f.endsWith(".json") && !f.endsWith(".answer.json") && f !== "task.json"
    );
    expect(files.length).toBe(1);
  });

  test("throws with correct byte count when over the limit", () => {
    const dir = tempDir();
    const largeBody = "x".repeat(SAVED_REQUEST_SIZE_LIMIT);
    try {
      saveRequest(dir, reportFields({ body: largeBody }));
      expect(true).toBe(false);
    } catch (error) {
      expect(error).toBeInstanceOf(Error);
      const msg = (error as Error).message;
      expect(msg).toContain("byte limit");
      const reportedSize = parseInt(msg.match(/(\d+) bytes/)![1]!, 10);
      const fields = reportFields({ body: largeBody });
      const number = 1;
      const content = JSON.stringify({ v: 1, ...fields, number }) + "\n";
      const expectedSize = Buffer.byteLength(content, "utf8");
      expect(reportedSize).toBe(expectedSize);
    }
  });

  test("size includes the number field", () => {
    const dir = tempDir();
    const existingKey = crypto.randomUUID();
    const existing = { v: 1, ...reportFields({ key: existingKey }), number: 999 };
    writeFileSync(join(dir, `${existingKey}.json`), JSON.stringify(existing) + "\n");
    const fields = reportFields();
    const testSaved = { v: 1, ...fields, number: 1000 };
    const testContent = JSON.stringify(testSaved) + "\n";
    const testSize = Buffer.byteLength(testContent, "utf8");

    const overhead = testSize - Buffer.byteLength(fields.body, "utf8");
    const targetBody = "x".repeat(SAVED_REQUEST_SIZE_LIMIT - overhead + 1);
    const overFields = reportFields({ body: targetBody });
    try {
      saveRequest(dir, overFields);
      expect(true).toBe(false);
    } catch (error) {
      const msg = (error as Error).message;
      const reportedSize = parseInt(msg.match(/(\d+) bytes/)![1]!, 10);
      const actualContent = JSON.stringify({ v: 1, ...overFields, number: 1000 }) + "\n";
      const actualSize = Buffer.byteLength(actualContent, "utf8");
      expect(reportedSize).toBe(actualSize);
    }
  });

  test("no file is written when size exceeds limit", () => {
    const dir = tempDir();
    const largeBody = "x".repeat(SAVED_REQUEST_SIZE_LIMIT);
    const before = readdirSync(dir);
    try {
      saveRequest(dir, reportFields({ body: largeBody }));
    } catch {}
    const after = readdirSync(dir);
    expect(after.length).toBe(before.length);
  });
});

describe("saveRequest consecutive numbers", () => {
  test("two consecutive saves persist numbers 1 and 2", () => {
    const dir = tempDir();
    const a = saveRequest(dir, reportFields());
    const b = saveRequest(dir, reportFields());
    expect(a.number).toBe(1);
    expect(b.number).toBe(2);

    const files = readdirSync(dir)
      .filter((f) => f.endsWith(".json") && !f.endsWith(".answer.json") && f !== "task.json")
      .map((f) => readSavedRequest(join(dir, f)));
    expect(files.length).toBe(2);
    for (const f of files) {
      expect(f.kind).toBe("report");
      expect(typeof f.number).toBe("number");
    }
  });
});

describe("saveRequest number not in body", () => {
  test("saved file has number but body does not", () => {
    const dir = tempDir();
    const bodyObj = { summary: "done" };
    const body = JSON.stringify(bodyObj);
    const saved = saveRequest(dir, reportFields({ body }));
    expect(saved.number).toBe(1);
    expect(saved.body).toBe(body);
    const parsedBody = JSON.parse(saved.body);
    expect("number" in parsedBody).toBe(false);
    const fileContent = readFileSync(join(dir, `${saved.key}.json`), "utf8");
    const onDisk = JSON.parse(fileContent);
    expect(onDisk.number).toBe(1);
  });
});
