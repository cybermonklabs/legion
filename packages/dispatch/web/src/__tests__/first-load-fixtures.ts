/**
 * The real server's answers to the reads of the issue page's first load, each under its options of
 * dispatch://INFRA-6679 and without them, read from where they live rather than copied into a
 * test: `packages/envoy/internal/dispatch/api/testdata/first_load/<route>.<option>.json` (the
 * default answers are `<route>.json`). `first_load_options_test.go` writes the option answers from
 * the real handlers over one seeded issue, `FLD-1`, and holds the default answers to the ones
 * recorded at the base, so a web test that reads one of these reads what Dispatch answers, never a
 * shape written by hand.
 *
 * The same cross-package read as `pmdoc-fixtures.ts`' of the markdown fixture table.
 */

import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

/** One recorded read: the request as the recorder sent it, and Dispatch's answer. */
export interface FirstLoadRecord<Body> {
  /** The method and the path with its query, as sent: `GET /api/v1/issues/FLD-1?artifacts=brief`. */
  readonly request: string;
  readonly status: number;
  readonly body: Body;
}

/** The issue every record reads. */
export const FIRST_LOAD_ISSUE = "FLD-1";

const FIRST_LOAD_DIRECTORY = new URL(
  "../../../../envoy/internal/dispatch/api/testdata/first_load/",
  import.meta.url
);

/**
 * The record `name` (`issue.artifacts-brief`, `results.standing.check-words-none`), its body read
 * as `Body`, the generated type of the answer the request's option declares. The file is the
 * handler's own output, so the type is what the route's document says that answer is.
 */
export function firstLoadRecord<Body>(name: string): FirstLoadRecord<Body> {
  const path = fileURLToPath(new URL(`${name}.json`, FIRST_LOAD_DIRECTORY));
  return JSON.parse(readFileSync(path, "utf8")) as FirstLoadRecord<Body>;
}
