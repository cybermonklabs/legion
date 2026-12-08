// Page-clock recorder and limit assertions for awaited saves whose drawn result waits on reads
// (`e2e/backlink-count-awaited.e2e.ts`).

import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { expect, type Page } from "./corpus-test";

/** The three limits of 200 ms each that hold an act whose result needs reads the page does not
 *  hold (c-page, Verification v20), by their key in `PageClockTimes.limits`, each with what it
 *  spans. */
export const READ_LIMITS = {
  drawn_after_read_ms: "from the last re-read's answer to the drawn result",
  read_sent_ms: "from the save's answer to the first re-read the page sends",
  sign_ms: "from the click to the page showing it took the act",
} as const;

/** What an act's page clock reads: its three limits (`READ_LIMITS`). The act's own time is the
 *  drawn watch's, as every act's is (`PreparedAct.drawnWhen`). */
export type PageClockKey = keyof typeof READ_LIMITS;

/** What an act's page clock read, in ms of the page's `performance.now()`. */
export interface PageClockTimes {
  /** Each value, or null where the record cannot give it. */
  readonly limits: Readonly<Record<PageClockKey, number | null>>;
  /** Why each null of `limits` is null, by its key. */
  readonly missing: Readonly<Partial<Record<PageClockKey, string>>>;
}

/** Reads an act's three limits (`READ_LIMITS`) in the page's own clock, the drawn watch's. */
export interface PageClock {
  /** Starts the page's recorder, untimed, just before the save. */
  readonly install: () => Promise<void>;
  /** Stops the recorder once the act is drawn, and answers what it read. */
  readonly read: () => Promise<PageClockTimes>;
}

/** What `requestChangesClock`'s recorder holds in the page, by the page's `performance.now()`. */
interface RequestChangesRecord {
  /** The click on the dialog's submit, by the click event's own `timeStamp`, the stamp the drawn
   *  watch takes of every act's input (`CLICK_STAMP`). */
  click: number | null;
  /** The moment no Request changes dialog is left on the page. */
  closed: number | null;
  /** The first moment the dialog shows it took the act. */
  sign: number | null;
}

interface RequestChangesClockWindow extends Window {
  __dispatchRequestChangesClock?: {
    readonly record: RequestChangesRecord;
    readonly stop: () => void;
  };
}

/** One API request among the page's resource entries, on the page's clock. */
interface ApiEntry {
  readonly end: number;
  readonly path: string;
  readonly start: number;
}

/**
 * The page clock of the new page's Request changes, whose dialog closes only once the reads its
 * review makes stale have landed (`ApprovalChip.tsx`'s `onSuccess` returns them), and which is
 * held to the three limits that span them (`READ_LIMITS`). A recorder in the page stamps, on the
 * clock of `performance.now()`: the click on the dialog's submit, by a capturing listener on
 * `document`, which runs before React's own listener on its root, at the click event's own
 * `timeStamp`, as the drawn watch stamps every act's input; the first moment the dialog shows it
 * took the act while its write is out, its Reason box read-only and its Cancel reading Close
 * (`RequestChangesDialog`); and the moment the dialog leaves the page. The API's requests are the
 * page's resource entries, on the same clock. The act's own time is the drawn watch's.
 */
export function requestChangesClock(page: Page): PageClock {
  return {
    install: () =>
      page.evaluate(
        ({ close }) => {
          const named = '[role="dialog"][aria-label="Request changes"]';
          const dialog = document.querySelector(named);
          if (dialog === null) throw new Error("no Request changes dialog is open to time");
          const record: RequestChangesRecord = { click: null, closed: null, sign: null };
          const signed = () => {
            const reason = dialog.querySelector('textarea[aria-label="Reason"]');
            return (
              reason instanceof HTMLTextAreaElement &&
              reason.readOnly &&
              [...dialog.querySelectorAll("button")].some(
                (button) => button.textContent?.trim() === close
              )
            );
          };
          const onClick = (event: MouseEvent) => {
            const button = event.target instanceof Element ? event.target.closest("button") : null;
            if (
              record.click === null &&
              button !== null &&
              dialog.contains(button) &&
              button.textContent?.trim() === "Request changes"
            ) {
              record.click = event.timeStamp;
            }
          };
          const sign = new MutationObserver(() => {
            if (record.sign === null && signed()) {
              record.sign = performance.now();
              sign.disconnect();
            }
          });
          const gone = new MutationObserver(() => {
            if (!dialog.isConnected && document.querySelector(named) === null) {
              record.closed = performance.now();
              gone.disconnect();
            }
          });
          // A page's buffer of resource entries holds 250 by default, which its load can fill,
          // and a full buffer drops the act's entries.
          performance.setResourceTimingBufferSize(100_000);
          if (signed()) {
            record.sign = performance.now();
          } else {
            sign.observe(dialog, {
              attributeFilter: ["readonly"],
              attributes: true,
              characterData: true,
              childList: true,
              subtree: true,
            });
          }
          gone.observe(document.body, { childList: true, subtree: true });
          document.addEventListener("click", onClick, { capture: true });
          (window as RequestChangesClockWindow).__dispatchRequestChangesClock = {
            record,
            stop: () => {
              document.removeEventListener("click", onClick, { capture: true });
              sign.disconnect();
              gone.disconnect();
            },
          };
        },
        { close: CONTROL_LABELS.close }
      ),
    read: async () => {
      const { api, record } = await page.evaluate(() => {
        const clock = (window as RequestChangesClockWindow).__dispatchRequestChangesClock;
        if (clock === undefined) throw new Error("the page holds no Request changes recorder");
        clock.stop();
        const resources = performance.getEntriesByType("resource") as PerformanceResourceTiming[];
        const entries: ApiEntry[] = [];
        for (const entry of resources) {
          const path = new URL(entry.name).pathname;
          if (path.startsWith("/api/")) {
            entries.push({ end: entry.responseEnd, path, start: entry.startTime });
          }
        }
        return { api: entries, record: clock.record };
      });
      return requestChangesTimes(api, record);
    },
  };
}

/** The three limits of the new page's Request changes from what its recorder read
 *  (`requestChangesClock`). The save is the first entry under `/reviews` sent after the click, the
 *  review's POST: an entry names no method, and a read of the reviews goes after the save's
 *  answer. The re-reads are the API requests sent after the save's answer: the first of them sent
 *  is the re-read the page sends, and the last answer among those sent before the dialog closed is
 *  the read the drawn result waits on. */
function requestChangesTimes(
  api: readonly ApiEntry[],
  { click, closed, sign }: RequestChangesRecord
): PageClockTimes {
  const missing: Partial<Record<PageClockKey, string>> = {};
  /** `to - from`, each end with why the record may lack it; where it lacks either, null, with
   *  the first lacking end's why under `key`. */
  const span = (
    key: PageClockKey,
    [from, noFrom]: readonly [number | null, string],
    [to, noTo]: readonly [number | null, string]
  ): number | null => {
    if (from === null || to === null) {
      missing[key] = from === null ? noFrom : noTo;
      return null;
    }
    return to - from;
  };
  const noClick = "no click on the dialog's submit was recorded";
  const noClosed = "the dialog leaving the page was not recorded";
  const save: ApiEntry | undefined =
    click === null
      ? undefined
      : api
          .filter((entry) => entry.start >= click && entry.path.endsWith("/reviews"))
          .sort((a, b) => a.start - b.start)[0];
  const noSave = click === null ? noClick : "no POST .../reviews entry was sent after the click";
  const reads = save === undefined ? [] : api.filter((entry) => entry.start >= save.end);
  const firstRead: ApiEntry | undefined = [...reads].sort((a, b) => a.start - b.start)[0];
  const lastRead: ApiEntry | undefined =
    closed === null
      ? undefined
      : reads.filter((entry) => entry.start < closed).sort((a, b) => b.end - a.end)[0];
  let noLastRead = "no API request was sent after the save's answer and before the dialog closed";
  if (save === undefined) noLastRead = noSave;
  else if (closed === null) noLastRead = noClosed;
  return {
    limits: {
      drawn_after_read_ms: span(
        "drawn_after_read_ms",
        [lastRead?.end ?? null, noLastRead],
        [closed, noClosed]
      ),
      read_sent_ms: span(
        "read_sent_ms",
        [save?.end ?? null, noSave],
        [firstRead?.start ?? null, "no API request was sent after the save's answer"]
      ),
      sign_ms: span(
        "sign_ms",
        [click, noClick],
        [sign, "the dialog never showed it took the act: Reason read-only and Cancel reading Close"]
      ),
    },
    missing,
  };
}

/** Fails, naming the run `run`, at once where its page clock lacks one of its three limits
 *  (`READ_LIMITS`): on every run of either side, since a run whose limits the clock could not
 *  read measured nothing it is held to. */
export function requireClockValues(run: string, { missing }: PageClockTimes): void {
  const lacking = Object.entries(missing);
  if (lacking.length > 0) {
    throw new Error(
      `${run}: ${lacking.map(([key, why]) => `${key} cannot be computed: ${why}`).join("; ")}`
    );
  }
}

/** Fails, naming the run `run`, at the case's end where its page clock holds one of its three
 *  limits above 200 ms (`READ_LIMITS`), so that every run is measured and printed first. */
export function expectReadLimits(run: string, { limits }: PageClockTimes): void {
  for (const [key, spans] of Object.entries(READ_LIMITS) as [keyof typeof READ_LIMITS, string][]) {
    const ms = limits[key] ?? Number.NaN;
    expect
      .soft(ms, `${run}: the limit ${key}, ${spans}, took ${ms.toFixed(1)} ms, want <= 200 ms`)
      .toBeLessThanOrEqual(200);
  }
}
