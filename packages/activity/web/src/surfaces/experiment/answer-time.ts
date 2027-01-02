import { floorMillis, formatExperimentTime, utcNanos } from "../../../../shared/experiment-window";
import { receiptTime as clock } from "../../receipt";

const minuteNs = 60_000_000_000n;

/**
 * The epoch nanoseconds of a time the answer sends. Both servers and the page read a time with
 * `utcNanos` alone, since a second parser would disagree with them on some text.
 */
function nanosOf(time: string): bigint {
  const ns = utcNanos(time);
  if (typeof ns === "string") throw new Error(`The answer's time ${JSON.stringify(time)}: ${ns}`);
  return ns;
}

/** The instant of a time the answer sends, to the millisecond. */
export function answerInstant(time: string): Date {
  return new Date(Number(floorMillis(nanosOf(time))));
}

/**
 * A window bound as a person reads it: the day and minute, with the seconds and every fractional
 * digit the server sent when the bound is not a whole minute, since the window is exact to the
 * nanosecond.
 */
export function windowTime(bound: string): string {
  const ns = nanosOf(bound);
  const minute = clock.format(new Date(Number(floorMillis(ns))));
  return ns % minuteNs === 0n ? minute : `${minute}:${formatExperimentTime(ns).slice(17, -1)}`;
}
