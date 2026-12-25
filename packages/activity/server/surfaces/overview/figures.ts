import { z } from "zod";
import { coverageSchema } from "../../../shared/contract";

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
  workThrough: coverageSchema,
});

export type Claims = z.infer<typeof claimsSchema>;
