import type { z } from "zod";
import type { experimentItemSchema } from "../../../../shared/experiment-api";
import { receiptTime as clock } from "../../receipt";
import { answerInstant } from "./answer-time";

type ExperimentSource = z.output<typeof experimentItemSchema>["sources"]["sessions"];

const sentence = (text: string) => (text.endsWith(".") ? text : `${text}.`);

/**
 * The words shown beside a number that this source feeds: that the source was never read, with
 * its reason; that the age of its data is unknown, with its reason, when its publication time is
 * null; otherwise the time its data is from and its age in whole minutes, rounded up, with any
 * reason. The age counts from the publication (`published_at`), never from the server's read, so a
 * publisher that stopped shows how old its data is (API design, "The item's answer"). The answer
 * states no age limit, so the age shows whatever it is.
 */
export function sourceAge(source: ExperimentSource, now: number, label: string): string {
  const why = source.reason === null ? "" : `: ${source.reason}`;
  if (source.observed_at === null) return sentence(`${label} not read${why}`);
  if (source.published_at === null) return sentence(`${label}, age unknown${why}`);
  const from = answerInstant(source.published_at);
  const minutes = Math.ceil(Math.max(0, now - from.getTime()) / 60_000);
  return sentence(`${label} as of ${clock.format(from)} UTC, ${minutes} min old${why}`);
}
