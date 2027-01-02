import type { Unknown } from "@legion/contracts/dispatch-api-v2";

const HOUR_MS = 3_600_000;

const REASON_WORDS: Readonly<Record<string, string>> = {
  before_span_data: "before the event store's complete records",
  cost_invalid: "the cost records are not valid",
  experiment_hidden: "not shown to you",
  functions_unmeasured: "the grader judged no function",
  grade_run_ambiguous: "more than one grader record",
  grades_unavailable: "the grader record could not be read",
  membership_not_proved: "membership not proved",
  no_count: "the reading has no count",
  no_grade_run: "no grader record for this experiment",
  no_grader_data: "no grader data",
  no_reading: "no grader reading in this window",
  no_session_parent: "not split into named sessions and subagents",
  no_start: "no reading before the window",
  not_configured: "no event store",
  not_covered: "no session of this experiment in this window",
  not_granted: "the event store does not let Dispatch read this",
  not_read: "merges not known yet",
  not_recorded: "not recorded",
  private_project: "no agent data for a private project",
  read_short: "records not read to the end of the window",
  source_behind: "the event store is behind",
  store_refused: "the event store refused the read",
  unpriced_call: "a model call has no price",
};

export function reasonWords(unknown: Pick<Unknown, "detail" | "reason">): string {
  return REASON_WORDS[unknown.reason] ?? unknown.detail;
}

export function reasonTitle(unknown: Pick<Unknown, "detail" | "reason">): string {
  return unknown.detail === "" ? unknown.reason : unknown.detail;
}

const WHOLE = new Intl.NumberFormat("en-US", { maximumFractionDigits: 0 });
const ONE_PLACE = new Intl.NumberFormat("en-US", {
  maximumFractionDigits: 1,
  minimumFractionDigits: 1,
});
const CENTS = new Intl.NumberFormat("en-US", {
  maximumFractionDigits: 2,
  minimumFractionDigits: 2,
});

export function countWords(count: number): string {
  return WHOLE.format(count);
}

export function hoursOf(ms: number): number {
  return ms / HOUR_MS;
}

export function hourWords(ms: number): string {
  const hours = hoursOf(ms);
  if (hours === 0) return "0";
  if (hours < 0.05) return "<0.1";
  if (hours < 9.95) return ONE_PLACE.format(hours);
  return WHOLE.format(hours);
}

export function dollarWords(usd: number): string {
  if (usd === 0) return "$0";
  if (usd < 0.005) return "<$0.01";
  return usd < 100 ? `$${CENTS.format(usd)}` : `$${WHOLE.format(usd)}`;
}

export function shareWords(part: number, whole: number): string {
  if (whole <= 0) return "—";
  const share = (part / whole) * 100;
  if (share > 0 && share < 0.5) return "<1%";
  return `${WHOLE.format(share)}%`;
}

export function signedWords(change: number): string {
  if (change > 0) return `+${WHOLE.format(change)}`;
  if (change < 0) return `−${WHOLE.format(-change)}`;
  return "no change";
}

export function spanWords(fromMs: number, toMs: number): string {
  const ms = Math.max(0, toMs - fromMs);
  if (ms >= 48 * HOUR_MS) return `${WHOLE.format(ms / (24 * HOUR_MS))} d`;
  return `${hourWords(ms)} h`;
}
