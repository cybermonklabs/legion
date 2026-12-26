import { z } from "zod";
import { type Coverage, coverageSchema } from "../../../shared/contract";

/**
 * Whether a receipt names a host whose agent records are not complete through the cutoff, so the
 * lists can leave out work done there. The server's claims and the page's host list share it.
 */
export function laggingHost(coverage: Coverage): coverage is Coverage & { host: string } {
  return (
    coverage.source === "transcripts" && coverage.host !== null && coverage.state !== "complete"
  );
}

/**
 * What each Overview figure may claim, in the shared coverage shape: `complete` (the figure
 * alone), `partial` (the figure, with its gap in `detail`) or `unknown` (no figure; `detail`
 * says why). The read-through lines (`doneThrough`, `notMergedThrough`, `recordsThrough` and
 * `workThrough`) are the figures of their blocks' times.
 */
export const claimsSchema = z.strictObject({
  issues: coverageSchema,
  sessions: coverageSchema,
  hosts: coverageSchema,
  merged: coverageSchema,
  production: coverageSchema,
  finished: coverageSchema,
  doneThrough: coverageSchema,
  openPulls: coverageSchema,
  notMergedThrough: coverageSchema,
  records: coverageSchema,
  recordsThrough: coverageSchema,
  checkpoint: coverageSchema,
  counts: coverageSchema,
  series: coverageSchema,
  forecast: coverageSchema,
  shouldMove: coverageSchema,
  agentHours: coverageSchema,
  workThrough: coverageSchema,
});

export type Claims = z.infer<typeof claimsSchema>;
