#!/usr/bin/env bun
// Writes dispatch/reference/limits.md from the operating limits envoy-dispatch prints.
import { inline, writePage } from "./lib/markdown.ts";
import { readTable } from "./lib/reference.ts";

const fields = ["package", "name", "value", "bounds"] as const;
type Limit = Record<(typeof fields)[number], string>;

const limits = readTable("envoy-dispatch", ["operating-limits"], "limits", fields) as Limit[];
const byPackage = new Map<string, Limit[]>();
for (const row of limits) {
  const rows = byPackage.get(row.package);
  if (rows === undefined) {
    byPackage.set(row.package, [row]);
  } else {
    rows.push(row);
  }
}

writePage({
  path: "dispatch/reference/limits.md",
  title: "Operating limits",
  description: "Dispatch's operating limits, their values, and what each one bounds.",
  sources: [...byPackage.keys()].sort().map((pkg) => `packages/envoy/${pkg}/operating_limits.go`),
  body: () => {
    const lines: string[] = [];
    for (const [pkg, rows] of byPackage) {
      lines.push(`## \`${pkg}\``, "", "| Name | Value | What it bounds |", "| --- | --- | --- |");
      for (const row of rows) {
        lines.push(`| ${inline(`\`${row.name}\``, true)} | ${inline(`\`${row.value}\``, true)} | ${inline(row.bounds, true)} |`);
      }
      lines.push("");
    }
    return lines.join("\n");
  },
});
