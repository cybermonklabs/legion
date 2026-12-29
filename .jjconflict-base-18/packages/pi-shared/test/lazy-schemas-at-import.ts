#!/usr/bin/env bun
/**
 * lazy-schemas-at-import.ts — imports one plugin entry in an OS process of its own and prints the
 * name of each lazy schema the import built (`@legion/contracts/lazy-schema`), for the import rows
 * of pi-envoy's `extensions/lazy-schemas-at-start.test.ts` and of pi-legion's
 * `extensions/legion.test.ts`. A `bun test` process has imported every module long before such a
 * row runs, and Bun evaluates a module once per process, so only a process of its own shows what
 * a plugin's load builds.
 *
 * Run it as `bun --preload <dir>/host-stub.ts lazy-schemas-at-import.ts <entry>`, through
 * `builtByImporting` (`test/lazy-schema-checks.ts`), which starts it with `runReportingProcess`
 * (`test/report-process.ts`): the preload (`test/host-stub.ts`, beside this script) supplies the
 * host modules both entries import. It prints `REPORT_MARKER` and the names as one JSON line.
 */
import { lazySchemasBuilt } from "@legion/contracts/lazy-schema";

/** What the process prints before its report, which is one JSON line. */
export const REPORT_MARKER = "lazy-schemas-at-import ";

if (import.meta.main) {
  const [entry] = process.argv.slice(2);
  if (entry === undefined) throw new Error("lazy-schemas-at-import.ts needs the entry it imports");
  // The entry is the caller's, named at run time.
  await import(entry);
  process.stdout.write(`${REPORT_MARKER}${JSON.stringify(lazySchemasBuilt())}\n`);
}
