/** The day the visual review draws its pages on, and the arithmetic that keeps it the day the
 *  corpus was written on.
 *
 *  Pages of the shot set head what they list by the day it happened on, in the page's own time
 *  zone: the Activity tab's "Today" and "Yesterday" (`dayLabel`,
 *  `web/src/features/activity/activity-model.ts`), and a priority's history, which reads its
 *  today from the page's clock (`web/src/features/priorities/PriorityMargin.tsx`). Each row
 *  starts its page clock a minute after the seed finished (`seededAt`, `e2e/visual.e2e.ts`) and
 *  draws within its own test timeout. A seed that wrote its rows before midnight, read by a page
 *  whose clock stood past it, headed those rows "Yesterday": a merge-group run seeded at
 *  23:59:37Z failed `issue-activity` and `priority` on it.
 *
 *  So every row the seed writes, `seededAt`, and the date the page shows fall on one day of
 *  `VISUAL_TIME_ZONE`. `e2e/playwright.config.ts` draws both visual projects' pages in that zone,
 *  whatever zone the host or the container runs in, and `e2e/visual-seed.ts` writes the corpus
 *  again after midnight when the span from its first write to the end of the last row's page
 *  would leave one day of it (`dayCrossing`).
 *
 *  It imports nothing: the config, which the container loads, and the seed, which the host runs,
 *  both read the one zone from here. */

/** The time zone both visual projects draw their pages in, and the zone whose day the seed keeps
 *  its corpus inside. */
export const VISUAL_TIME_ZONE = "UTC";

/** How long after `seededAt` each visual row starts its page clock (`page.clock.install`,
 *  `e2e/visual.e2e.ts`); the page's clock runs on from there until the row ends, so the seed
 *  counts the corpus's day from the write's start to this lead and a row's timeout past it. */
export const PAGE_CLOCK_LEAD_MS = 60_000;

/** The most a search for the next day looks ahead of an instant. A day runs 24 hours, 25 on the
 *  day a zone puts its clocks back, so the next day starts at most that far ahead; twice a day
 *  leaves room for a zone that moved its offset by more, and a zone whose next day is further
 *  still is refused by name rather than answered wrong. */
const NEXT_DAY_SEARCH_MS = 48 * 60 * 60 * 1000;

/** The reader of the calendar day an instant falls on in `timeZone`, as `YYYY-MM-DD`. It formats
 *  through `Intl`, which holds the zone's whole history of offsets, its DST changes among them,
 *  and throws a `RangeError` on a name that is no IANA zone. */
function dayReader(timeZone: string): (instant: Date) => string {
  const format = new Intl.DateTimeFormat("en-US", {
    day: "2-digit",
    month: "2-digit",
    timeZone,
    year: "numeric",
  });
  return (instant) => {
    const parts = format.formatToParts(instant);
    const part = (type: Intl.DateTimeFormatPartTypes): string =>
      parts.find((candidate) => candidate.type === type)?.value ?? "";
    return `${part("year")}-${part("month")}-${part("day")}`;
  };
}

/** The calendar day `instant` falls on in `timeZone`, as `YYYY-MM-DD`. */
export function calendarDay(instant: Date, timeZone: string): string {
  return dayReader(timeZone)(instant);
}

/** The first instant of the day after the one `instant` falls on in `timeZone`: its midnight, or
 *  the first instant past it where a zone's clocks skip midnight itself.
 *
 *  It halves the span between the last millisecond known to fall on `instant`'s day and the first
 *  known to fall past it until the two are one millisecond apart. A zone's day only ever moves
 *  forward as time does, a DST change included, so the first millisecond past the day is where
 *  that halving ends. */
export function nextDayStart(instant: Date, timeZone: string): Date {
  const dayOf = dayReader(timeZone);
  const day = dayOf(instant);
  let onTheDay = instant.getTime();
  let pastTheDay = onTheDay + NEXT_DAY_SEARCH_MS;
  if (dayOf(new Date(pastTheDay)) === day) {
    throw new Error(
      `${instant.toISOString()} falls on ${day} in ${timeZone}, and so does the instant ` +
        `${NEXT_DAY_SEARCH_MS / 3_600_000} hours later, so the next day of that zone was not found.`
    );
  }
  while (pastTheDay - onTheDay > 1) {
    const middle = Math.floor((onTheDay + pastTheDay) / 2);
    if (dayOf(new Date(middle)) === day) onTheDay = middle;
    else pastTheDay = middle;
  }
  return new Date(pastTheDay);
}

/** Where the window from `start` to `end` leaves the day of `timeZone` that `start` falls on: the
 *  first instant of the next day, which is the day a window shorter than a day ends in. It is
 *  `undefined` when `end` falls on `start`'s day, and then so does every instant between them,
 *  since a zone's day only moves forward. */
export function dayCrossing(start: Date, end: Date, timeZone: string): Date | undefined {
  const dayOf = dayReader(timeZone);
  if (dayOf(end) === dayOf(start)) return undefined;
  return nextDayStart(start, timeZone);
}
