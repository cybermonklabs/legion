import { describe, expect, test } from "bun:test";

import { runCensus } from "../../../scripts/data-census/kinds";
import { formatReport, parseCliArgs } from "../../../scripts/data-census/main";
import { createVirtualTree } from "./virtual-tree";

describe("data census CLI arguments and formatting", () => {
  test("parseCliArgs requires --group wire|reads and rejects unknown flags or groups with exit 2", () => {
    expect(parseCliArgs(["--group", "wire"])).toEqual({
      ok: true,
      options: { against: undefined, baseline: false, group: "wire", json: false },
    });
    expect(parseCliArgs(["--group=reads", "--baseline", "--against", "main", "--json"])).toEqual({
      ok: true,
      options: { against: "main", baseline: true, group: "reads", json: true },
    });

    const missing = parseCliArgs([]);
    expect(missing.ok).toBe(false);
    const badGroup = parseCliArgs(["--group", "other"]);
    expect(badGroup.ok).toBe(false);
    const badFlag = parseCliArgs(["--group", "wire", "--bogus"]);
    expect(badFlag.ok).toBe(false);
    const missingAgainst = parseCliArgs(["--group", "wire", "--against"]);
    expect(missingAgainst.ok).toBe(false);
  });

  test("formatReport prints file count, hits with file/line/symbol, count lines, inventory, and exits 1 when a breach is above 0", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `
          export function bad(x: unknown, url: string) {
            const a = x as string;
            const b = fetch(url);
            return [a, b];
          }
        `,
      },
    });
    const census = runCensus(tree, "wire");
    const report = formatReport(census, { baseline: false, json: false });

    expect(report.exitCode).toBe(1);
    const text = report.lines.join("\n");
    expect(text).toContain("files read: 1");
    expect(text).toContain("assertion-of-any-or-unknown");
    expect(text).toContain("web/src/main.tsx:3");
    expect(text).toContain("x as string");
    expect(text).toContain("count assertion-of-any-or-unknown 1");
    expect(text).toContain("count zod-import 0");
    expect(text).toContain("fetch-url-not-read");
    expect(text).toContain("web/src/main.tsx:4");
  });

  test("formatReport exits 0 when only inventory hits (timer-read) are above 0 and no breach kind is above 0", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `
          import { api } from "./api/client";
          export const q = { queryFn: () => api.listAgents(), refetchInterval: 15_000 };
        `,
        "web/src/api/client.ts": `
          class DispatchApiClient {
            private read(path: string) { return Promise.resolve(path); }
            listAgents() { return this.read("/api/v1/agents"); }
          }
          export const api = new DispatchApiClient();
        `,
      },
    });
    // Wait: main.tsx imports api from client.ts, which IS an api-singleton-import breach.
    // Put timer-read without api-singleton-import by calling setInterval with queryClient.fetchQuery:
    const cleanTree = createVirtualTree({
      files: {
        "web/src/main.tsx": `
          export function poll(queryClient: { fetchQuery: () => void }) {
            return setInterval(() => queryClient.fetchQuery(), 15_000);
          }
        `,
      },
    });
    const census = runCensus(cleanTree, "reads");
    const report = formatReport(census, { baseline: false, json: false });
    expect(census.counts["timer-read"]).toBe(1);
    expect(report.exitCode).toBe(0);
    expect(report.lines.join("\n")).toContain("count timer-read 1");
    expect(tree.productionFiles.length).toBe(2);
  });

  test("formatReport prints UNKNOWN and exits 2 when no files were read or an import is unresolved", () => {
    const emptyTree = createVirtualTree({ files: {} });
    const emptyReport = formatReport(runCensus(emptyTree, "wire"), {
      baseline: false,
      json: false,
    });
    expect(emptyReport.exitCode).toBe(2);
    expect(emptyReport.lines.join("\n")).toContain("UNKNOWN");

    const brokenTree = createVirtualTree({
      files: {
        "web/src/main.tsx": `import { x } from "./missing"; export const y = x;`,
      },
    });
    const brokenReport = formatReport(runCensus(brokenTree, "wire"), {
      baseline: false,
      json: false,
    });
    expect(brokenReport.exitCode).toBe(2);
    expect(brokenReport.lines.join("\n")).toContain("UNKNOWN");
  });
});
