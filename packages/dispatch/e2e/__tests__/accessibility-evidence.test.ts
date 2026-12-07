import { expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { gunzipSync, gzipSync } from "node:zlib";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { JSONReport, JSONReportSpec, JSONReportTestResult } from "@playwright/test/reporter";

import {
  type AccessibilityEvidence,
  readEvidence,
  readFocusEvidence,
} from "../tools/accessibility-evidence";
import { rowLimit, runBounded } from "./bounded-subprocess";

// The real captures of the fixture README are the inputs. Mutations below plant faults in those
// captures, not reports or browser outcomes made by hand. The fixture README records each
// browser command and how each capture was cut.
type Report = Pick<JSONReport, "suites">;
type Attachment = JSONReportTestResult["attachments"][number];
interface Axe {
  toolOptions: { runOnly: { type: string; values: string[] }; rules?: Record<string, unknown> };
  violations: { impact?: string | null; nodes: { impact?: string | null }[] }[];
}
const fixtures = fileURLToPath(new URL("./fixtures/accessibility-evidence/", import.meta.url));
const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const directory = temporaryDirectories("accessibility-evidence-");

function captured(name: string): Report {
  // These are repository-owned fixtures, whose shape was recorded by the real Playwright run.
  const report: Report = JSON.parse(readFileSync(join(fixtures, name), "utf8"));
  return report;
}

function specs(report: Report): JSONReportSpec[] {
  const walk = (suite: JSONReport["suites"][number]): JSONReportSpec[] => [
    ...suite.specs,
    ...(suite.suites ?? []).flatMap(walk),
  ];
  return report.suites.flatMap(walk);
}

function final(spec: JSONReportSpec): JSONReportTestResult {
  const result = spec.tests[0]?.results.at(-1);
  if (!result) throw new Error(`capture has no final attempt: ${spec.title}`);
  return result;
}

function stdout(result: JSONReportTestResult): string {
  return result.stdout
    .map((entry) => ("text" in entry ? entry.text : Buffer.from(entry.buffer, "base64").toString()))
    .join("");
}

function axeAttachment(spec: JSONReportSpec): Attachment {
  const attachment = final(spec).attachments.find((entry) => entry.name.startsWith("axe "));
  if (!attachment) throw new Error(`capture has no axe attachment: ${spec.title}`);
  return attachment;
}

function varyAxe(attachment: Attachment, vary: (axe: Axe) => void): void {
  const bytes = Buffer.from(attachment.body ?? "", "base64");
  const decoded = attachment.contentType === "application/gzip" ? gunzipSync(bytes) : bytes;
  // A decoded, repository-owned axe fixture; the reader validates the mutated bytes itself.
  const axe: Axe = JSON.parse(decoded.toString());
  vary(axe);
  const serialized = Buffer.from(JSON.stringify(axe));
  attachment.body = (
    attachment.contentType === "application/gzip" ? gzipSync(serialized) : serialized
  ).toString("base64");
}

function head(report = captured("head-report.json"), list = captured("head-list.json")) {
  return readEvidence({ report, list });
}

test("capture 2 in base mode measures 30 settled pages and independently summed impacts and cost", () => {
  const report = captured("base-accessibility-report.json");
  const measured = readEvidence({ base: true, report, list: "not a head list", focusReport: null });
  const totals = { critical: 0, serious: 0, moderate: 0, minor: 0 };
  let milliseconds = 0;
  for (const spec of specs(report)) {
    for (const attempt of spec.tests.flatMap((test) => test.results)) {
      if (attempt.status !== "skipped") milliseconds += attempt.duration;
    }
    for (const line of stdout(final(spec))
      .split("\n")
      .filter((line) => line.startsWith("A11Y "))) {
      expect(line).not.toContain("state=");
      expect(line).not.toContain("accepted=");
      for (const impact of ["critical", "serious", "moderate", "minor"] as const) {
        const match = new RegExp(`${impact}=(\\d+)`).exec(line);
        if (!match) throw new Error(`missing ${impact} in base capture`);
        totals[impact] += Number(match[1]);
      }
    }
  }
  expect(measured.errors).toEqual([]);
  expect(measured.routeStateCount).toBe(30);
  expect(measured.printed).toEqual(totals);
  expect(measured.recomputed).toEqual(totals);
  expect(measured.rowSeconds["accessibility.e2e.ts"]).toBeCloseTo(milliseconds / 1000, 10);
});

test("capture 2 in head mode fails specifically on missing wcag22aa, not its old titles or lines", () => {
  const report = captured("base-accessibility-report.json");
  const measured = readEvidence({ report, list: report });
  expect(measured.routeStateCount).toBe(30);
  expect(measured.status).toBe("INVALID");
  expect(measured.errors).toHaveLength(60);
  const missing = "REQUIRED_AXE_TAGS missing [wcag22aa]";
  expect(measured.errors.every((error) => error.includes(missing))).toBe(true);
});

test("capture 3 matches all four listed rows, gzip payloads, node counts and focus states", () => {
  const measured = head();
  expect(measured.errors).toEqual([]);
  expect(measured.status).toBe("KNOWN");
  expect(measured.routeStates).toEqual(["answers", "answers/shortcuts-open"]);
  expect(measured.scans).toHaveLength(4);
  expect(measured.printed).toEqual({ critical: 0, serious: 6, moderate: 0, minor: 0 });
  expect(measured.recomputed).toEqual(measured.printed);
  expect(measured.focus).toHaveLength(2);
  expect(measured.rowSeconds["accessibility.e2e.ts"]).toBeCloseTo((10252 + 8525) / 1000, 10);
  expect(measured.rowSeconds["focus-not-obscured.e2e.ts"]).toBeCloseTo((7632 + 9387) / 1000, 10);
});

test("the same real head payloads also work as legacy plain JSON attachments", () => {
  const report = captured("head-report.json");
  for (const spec of specs(report).filter((spec) => spec.file === "accessibility.e2e.ts")) {
    for (const attachment of final(spec).attachments.filter((entry) =>
      entry.name.startsWith("axe ")
    )) {
      attachment.body = gunzipSync(Buffer.from(attachment.body ?? "", "base64")).toString("base64");
      attachment.contentType = "application/json";
      attachment.name = attachment.name.replace(/\.gz$/, "");
    }
  }
  expect(head(report).errors).toEqual([]);
});

test.each(["missing", "duplicate", "swapped"] as const)(
  "%s A11Y evidence identifies its row",
  (fault) => {
    const report = captured("head-report.json");
    const rows = specs(report).filter((spec) => spec.file === "accessibility.e2e.ts");
    const result = final(rows[0]);
    if (fault === "missing") {
      result.stdout = result.stdout.filter(
        (entry) => !("text" in entry && entry.text.includes("scheme=dark"))
      );
    } else if (fault === "duplicate") {
      result.stdout.push(structuredClone(result.stdout[0]));
    } else {
      const other = final(rows[1]);
      [result.stdout, other.stdout] = [other.stdout, result.stdout];
    }
    const errors = head(report).errors.join("\n");
    expect(errors).toContain("chromium answers");
    expect(errors).toContain(
      fault === "swapped" ? "swapped A11Y identity" : "expected one A11Y line"
    );
    if (fault === "missing") expect(errors).toContain("answers dark");
  }
);

test.each(["missing", "duplicate", "swapped"] as const)(
  "%s axe payload identifies its row",
  (fault) => {
    const report = captured("head-report.json");
    const rows = specs(report).filter((spec) => spec.file === "accessibility.e2e.ts");
    const result = final(rows[0]);
    if (fault === "missing") {
      result.attachments = result.attachments.filter((entry) => !entry.name.includes(" dark.json"));
    } else if (fault === "duplicate") {
      result.attachments.push(structuredClone(axeAttachment(rows[0])));
    } else {
      const other = final(rows[1]);
      [result.attachments, other.attachments] = [other.attachments, result.attachments];
    }
    const errors = head(report).errors.join("\n");
    expect(errors).toContain("chromium answers");
    expect(errors).toContain(
      fault === "swapped" ? "swapped axe identity" : "expected one axe payload"
    );
  }
);

test.each(["fourth tag", "extra tag", "duplicate tag", "runOnly type", "rules override"])(
  "head mode's axe contract refuses %s",
  (fault) => {
    const report = captured("head-report.json");
    varyAxe(axeAttachment(specs(report)[0]), (axe) => {
      if (fault === "fourth tag")
        axe.toolOptions.runOnly.values = axe.toolOptions.runOnly.values.filter(
          (tag) => tag !== "wcag21aa"
        );
      if (fault === "extra tag") axe.toolOptions.runOnly.values.push("best-practice");
      if (fault === "duplicate tag") axe.toolOptions.runOnly.values.push("wcag2a");
      if (fault === "runOnly type") axe.toolOptions.runOnly.type = "rule";
      if (fault === "rules override") axe.toolOptions.rules = {};
    });
    const errors = head(report).errors.join("\n");
    expect(errors).toContain("chromium answers light");
    if (fault === "fourth tag") expect(errors).toContain("missing [wcag21aa]");
    else
      expect(errors).toContain(
        fault === "runOnly type"
          ? "runOnly.type"
          : fault === "rules override"
            ? "rules override"
            : "REQUIRED_AXE_TAGS"
      );
  }
);

test.each(["gzip", "JSON", "base64"])(
  "corrupt %s payload is not an empty successful scan",
  (fault) => {
    const report = captured("head-report.json");
    const attachment = axeAttachment(specs(report)[0]);
    attachment.body =
      fault === "base64"
        ? "not base64!"
        : (fault === "gzip" ? Buffer.from("not gzip") : gzipSync("{bad JSON")).toString("base64");
    const errors = head(report).errors.join("\n");
    expect(errors).toContain("chromium answers light");
    expect(errors).toContain(`malformed ${fault === "JSON" ? "axe JSON" : fault}`);
  }
);

test.each(["critical", "serious", "moderate", "minor"] as const)(
  "%s totals count actual nodes and identify a printed mismatch",
  (impact) => {
    const report = captured("head-report.json");
    const row = specs(report)[0];
    // Capture 1 has one target-size rule with two real nodes. Node impact takes precedence;
    // the second node deliberately falls back to the rule's impact.
    const violation: Axe = JSON.parse(
      readFileSync(join(fixtures, "axe-issue-artifact-light.json"), "utf8")
    );
    violation.violations[0].impact = impact;
    violation.violations[0].nodes[0].impact = impact;
    violation.violations[0].nodes[1].impact = null;
    varyAxe(axeAttachment(row), (axe) => {
      axe.violations = violation.violations;
    });
    const measured = head(report);
    expect(measured.recomputed[impact]).toBe((impact === "serious" ? 6 : 0) + 2);
    expect(measured.errors).toContain(`chromium answers light: ${impact} printed=0 recomputed=2`);
  }
);

test("list/report and scan/focus state equality are checked independently", () => {
  const report = captured("head-report.json");
  const list = captured("head-list.json");
  report.suites[1].specs.splice(1, 1);
  list.suites[1].specs.splice(1, 1);
  expect(head(report, list).errors).toContain(
    "scan/focus route states chromium answers/shortcuts-open: missing report row"
  );
  list.suites[0].specs.splice(1, 1);
  expect(head(report, list).errors).toContain(
    "scan list/report chromium answers/shortcuts-open: unexpected report row"
  );
});

test("duplicate listed rows and an omitted report row fail with their identities", () => {
  const report = captured("head-report.json");
  const list = captured("head-list.json");
  list.suites[0].specs.push(structuredClone(list.suites[0].specs[0]));
  report.suites[0].specs.splice(1, 1);
  const errors = head(report, list).errors.join("\n");
  expect(errors).toContain("chromium answers: duplicate accessibility.e2e.ts row");
  expect(errors).toContain("scan list/report chromium answers/shortcuts-open: missing report row");
});

test("capture 4 includes both actual retry durations but only the final attempt's evidence", () => {
  const report = captured("retry-report.json");
  const attempts = specs(report)[0].tests[0].results;
  expect(attempts.map((attempt) => attempt.status)).toEqual(["failed", "passed"]);
  expect(attempts.map((attempt) => attempt.duration)).toEqual([240, 9193]);
  const measured = readEvidence({ report, list: captured("retry-list.json") });
  expect(measured.errors).toEqual([]);
  expect(measured.scans).toHaveLength(2);
  expect(measured.rowSeconds["accessibility.e2e.ts"]).toBe((240 + 9193) / 1000);
});

test("a retry with earlier complete evidence is not double-counted or borrowed by its final attempt", () => {
  const report = captured("retry-report.json");
  const attempts = specs(report)[0].tests[0].results;
  attempts[0].stdout = structuredClone(attempts[1].stdout);
  attempts[0].attachments = structuredClone(attempts[1].attachments);
  const measured = readEvidence({ report, list: captured("retry-list.json") });
  expect(measured.errors).toEqual([]);
  expect(measured.scans).toHaveLength(2);
  attempts[1].stdout = attempts[1].stdout.filter(
    (entry) => !("text" in entry && entry.text.includes("scheme=dark"))
  );
  expect(readEvidence({ report, list: captured("retry-list.json") }).errors.join("\n")).toContain(
    "answers dark: expected one A11Y line, found 0"
  );
  attempts[1].status = "skipped";
  expect(
    readEvidence({ report, list: captured("retry-list.json") }).rowSeconds["accessibility.e2e.ts"]
  ).toBe(240 / 1000);
});

test("capture 5 counts its real cover, then detects removal or duplication of that actual line", () => {
  const report = captured("cover-report.json");
  const list = captured("cover-list.json");
  const measured = readFocusEvidence(report, list);
  expect(measured.errors).toEqual([]);
  expect(measured.rows).toHaveLength(1);
  expect(measured.rows[0].covered).toBeGreaterThanOrEqual(1);
  expect(measured.rows[0].coverLines).toBe(measured.rows[0].covered);
  const result = final(specs(report)[0]);
  const index = result.stdout.findIndex(
    (entry) => "text" in entry && entry.text.startsWith("FOCUS-COVERED ")
  );
  expect(index).toBeGreaterThanOrEqual(0);
  const [line] = result.stdout.splice(index, 1);
  expect(readFocusEvidence(report, list).errors).toContain(
    "chromium inbox: FOCUS covered=1, FOCUS-COVERED lines=0"
  );
  result.stdout.push(line, structuredClone(line));
  expect(readFocusEvidence(report, list).errors).toContain(
    "chromium inbox: FOCUS covered=1, FOCUS-COVERED lines=2"
  );
});

test("focus summary identities and uniqueness are held to their own report row", () => {
  const report = captured("cover-report.json");
  const list = captured("cover-list.json");
  const result = final(specs(report)[0]);
  const summary = result.stdout.find((entry) => "text" in entry && entry.text.startsWith("FOCUS "));
  if (!summary || !("text" in summary)) throw new Error("missing real FOCUS summary");
  summary.text = summary.text.replace("state=settled", "state=another-state");
  expect(readFocusEvidence(report, list).errors.join("\n")).toContain(
    "chromium inbox: corrupt or swapped FOCUS identity"
  );
  result.stdout.push(structuredClone(summary));
  expect(readFocusEvidence(report, list).errors.join("\n")).toContain(
    "chromium inbox: expected one FOCUS line, found 2"
  );
});

test("a focus summary's drop count is read where its line carries one, and null on an older line", () => {
  const report = captured("cover-report.json");
  const list = captured("cover-list.json");
  expect(readFocusEvidence(report, list).rows.map((row) => row.dropped)).toEqual([null]);
  const result = final(specs(report)[0]);
  const summary = result.stdout.find((entry) => "text" in entry && entry.text.startsWith("FOCUS "));
  if (!summary || !("text" in summary)) throw new Error("missing real FOCUS summary");
  summary.text = summary.text.replace("unseen=0", "unseen=0 dropped=2");
  const measured = readFocusEvidence(report, list);
  expect(measured.errors).toEqual([]);
  expect(measured.rows.map((row) => row.dropped)).toEqual([2]);
  summary.text = summary.text.replace("dropped=2", "dropped=two");
  expect(readFocusEvidence(report, list).errors.join("\n")).toContain(
    "chromium inbox: corrupt or swapped FOCUS identity"
  );
});

test("an empty report is UNKNOWN, but an empty exclusion array is a known zero", () => {
  expect(head({ suites: [] }).status).toBe("UNKNOWN");
  const report = captured("head-report.json");
  for (const spec of specs(report).filter((spec) => spec.file === "accessibility.e2e.ts"))
    final(spec).stdout = [];
  expect(head(report).status).toBe("UNKNOWN");
  const measured = readEvidence({
    report: captured("head-report.json"),
    list: captured("head-list.json"),
    exclusions: [],
  });
  expect(measured.exclusions).toBe(0);
  expect(measured.status).toBe("KNOWN");
});

test("focus with no summary is UNKNOWN and separate full reports do not double-count cost", () => {
  const report = captured("head-report.json");
  const list = captured("head-list.json");
  const separate = readEvidence({ report, list, focusReport: report, focusList: list });
  expect(separate.errors).toEqual([]);
  expect(separate.rowSeconds).toEqual(head().rowSeconds);
  for (const spec of specs(report).filter((spec) => spec.file === "focus-not-obscured.e2e.ts")) {
    final(spec).stdout = [];
  }
  const missing = head(report, list);
  expect(missing.status).toBe("UNKNOWN");
  expect(missing.errors.join("\n")).toContain("chromium answers: UNKNOWN no FOCUS lines");
});

async function cli(args: string[]) {
  return runBounded({
    argv: [process.execPath, "e2e/tools/accessibility-evidence.ts", ...args],
    bound: "short",
    cwd: dispatchPackage,
    env: {
      HOME: process.env.HOME ?? "",
      PATH: process.env.PATH ?? "",
      TMPDIR: process.env.TMPDIR ?? "",
    },
    from: import.meta.url,
  });
}

test(
  "the CLI publishes base and combined head measurements and exits 1 for an empty report",
  async () => {
    const base = await cli([
      "--base",
      "--report",
      join(fixtures, "base-accessibility-report.json"),
    ]);
    expect(base.code).toBe(0);
    const baseReading: AccessibilityEvidence = JSON.parse(base.stdout);
    expect(baseReading.routeStateCount).toBe(30);
    const measured = await cli([
      "--list",
      join(fixtures, "head-list.json"),
      "--report",
      join(fixtures, "head-report.json"),
    ]);
    expect(measured.code).toBe(0);
    const headReading: AccessibilityEvidence = JSON.parse(measured.stdout);
    expect(headReading.routeStateCount).toBe(2);
    expect(headReading.focus).toHaveLength(2);
    const empty = join(directory(), "empty.json");
    writeFileSync(empty, JSON.stringify({ suites: [] }));
    const failed = await cli(["--list", join(fixtures, "head-list.json"), "--report", empty]);
    expect(failed.code).toBe(1);
    expect(JSON.parse(failed.stdout).status).toBe("UNKNOWN");
  },
  rowLimit("short", "short", "short")
);

test(
  "the CLI reads separate focus inputs and refuses malformed gzip with the row identity",
  async () => {
    const root = directory();
    const report = captured("head-report.json");
    const list = captured("head-list.json");
    const scanReport = join(root, "scan-report.json");
    const scanList = join(root, "scan-list.json");
    const focusReport = join(root, "focus-report.json");
    const focusList = join(root, "focus-list.json");
    writeFileSync(scanReport, JSON.stringify({ suites: report.suites.slice(0, 1) }));
    writeFileSync(scanList, JSON.stringify({ suites: list.suites.slice(0, 1) }));
    writeFileSync(focusReport, JSON.stringify({ suites: report.suites.slice(1) }));
    writeFileSync(focusList, JSON.stringify({ suites: list.suites.slice(1) }));
    const args = [
      "--list",
      scanList,
      "--report",
      scanReport,
      "--focus-list",
      focusList,
      "--focus-report",
      focusReport,
    ];
    const separate = await cli(args);
    expect(separate.code).toBe(0);
    const reading: AccessibilityEvidence = JSON.parse(separate.stdout);
    expect(reading.rowSeconds).toEqual(head().rowSeconds);
    axeAttachment(specs(report)[0]).body = Buffer.from("not gzip").toString("base64");
    writeFileSync(scanReport, JSON.stringify({ suites: report.suites.slice(0, 1) }));
    const failed = await cli(args);
    expect(failed.code).toBe(1);
    const invalid: AccessibilityEvidence = JSON.parse(failed.stdout);
    expect(invalid.errors.join("\n")).toContain("chromium answers light");
    expect(invalid.errors.join("\n")).toContain("malformed gzip");
  },
  rowLimit("short", "short")
);

test("rowSeconds keeps every spec file in a multi-spec lane report, not only scan and focus", () => {
  const report = captured("base-accessibility-report.json");
  const moved = specs(report)[0];
  moved.file = "foot-sweep.e2e.ts";
  const expected =
    moved.tests
      .flatMap((entry) => entry.results)
      .filter((attempt) => attempt.status !== "skipped")
      .reduce((sum, attempt) => sum + attempt.duration, 0) / 1000;
  const measured = readEvidence({ base: true, report });
  expect(measured.errors).toEqual([]);
  expect(measured.routeStateCount).toBe(29);
  expect(measured.rowSeconds["foot-sweep.e2e.ts"]).toBeCloseTo(expected, 10);
  expect(measured.rowSeconds["accessibility.e2e.ts"]).toBeGreaterThan(0);
});
