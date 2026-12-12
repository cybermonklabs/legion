/**
 * The requests of the tab-work measure's log: each request a measured tab sends, as a `request`
 * entry, and its end, as a `finished` entry with the response size Playwright reports
 * (`request.sizes()`). The row records the rest of what a tab does, its sockets, its frames and its
 * crash, itself (`e2e/tab-work.e2e.ts`).
 *
 * A request is recorded only while the run has not stopped and its tab has not gone silent: one a
 * tab starts in the teardown after a stop is no work the measure counts. An end is recorded under
 * the same rule. The size answers after the end, and it is metadata of a request already recorded,
 * not new work: once an end is recorded, its size is written into the log whenever it answers, a
 * stop between the end and the answer included. A failed request's size is read the same way, as
 * its failure says nothing of its bytes. A size that cannot be read is written as null, and a
 * request whose end the log never holds has no size either, so its bytes are UNKNOWN, never 0
 * (`accountSpan`), and the report names each such read (`judgeBytes`).
 */

import type { Page, Request } from "@playwright/test";

import type { TabWorkPage } from "./pages";
import { requestKind, SOCKET_PREFIX } from "./reads";
import type { TabLogEntry } from "./window";

/** What the recorder reads of the run, and the log it writes into. */
interface RecorderOptions {
  readonly log: TabLogEntry[];
  /** The app's origin, by which a silent tab's writes are told from its other requests. */
  readonly origin: string;
  /** Whether the run has stopped. */
  readonly stopped: () => boolean;
  /** Whether the measure lost the tab `page` to silence, after which it records nothing of it. */
  readonly silent: (page: TabWorkPage) => boolean;
  /** Where in the log each write that a silent tab sent fell (`tabWroteSince`). */
  readonly silentWrites: number[];
}

/** The requests of the measured tabs, as `requestRecorder` records them. */
export interface RequestRecorder {
  /** Records each request `page` sends from now on, and its end, as the tab `name`'s. */
  record(page: Page, name: TabWorkPage): void;
  /** Each recorded request still in flight, but a socket's, by the tab that sent it: a settle
   *  waits on these, and a tab the measure forgets leaves them. */
  readonly inFlight: Map<Request, TabWorkPage>;
  /** When a recorded request last started or ended, in milliseconds since the epoch. */
  lastActivity(): number;
  /** Resolves once the size of each recorded end is in the log, an end recorded while it waits
   *  included. A size that does not answer holds it, so its caller bounds the wait. */
  sizes(): Promise<void>;
}

/** A recorder that writes into `options.log`. */
export function requestRecorder(options: RecorderOptions): RequestRecorder {
  const { log, origin } = options;
  const inFlight = new Map<Request, TabWorkPage>();
  const pending = new Set<Promise<void>>();
  let lastActivity = Date.now();
  let nextRequest = 0;
  const record = (page: Page, name: TabWorkPage) => {
    const ids = new WeakMap<Request, number>();
    page.on("request", (request) => {
      if (options.stopped()) return;
      // A tab that went silent is counted no more, but a write of its own still makes the reader's
      // events: it is kept apart, so a window does not read that event as a second one.
      if (options.silent(name)) {
        if (
          request.method() !== "GET" &&
          requestKind(new URL(request.url()), origin) === "dispatch"
        )
          options.silentWrites.push(log.length);
        return;
      }
      const requestId = nextRequest;
      nextRequest += 1;
      ids.set(request, requestId);
      lastActivity = Date.now();
      if (!new URL(request.url()).pathname.startsWith(SOCKET_PREFIX)) inFlight.set(request, name);
      log.push({
        entry: "request",
        method: request.method(),
        page: name,
        requestHeaders: request.headers(),
        requestId,
        seq: log.length,
        url: request.url(),
      });
    });
    const finished = (failed: boolean) => (request: Request) => {
      const requestId = ids.get(request);
      // An end after the stop is the teardown's, and a silent tab's is no work the measure counts:
      // its request keeps no size, so its bytes are UNKNOWN.
      if (options.stopped() || options.silent(name) || requestId === undefined) return;
      lastActivity = Date.now();
      inFlight.delete(request);
      const done = (async () => {
        let responseBytes: number | null;
        try {
          responseBytes = (await request.sizes()).responseBodySize;
        } catch {
          responseBytes = null;
        }
        log.push({
          entry: "finished",
          failed,
          page: name,
          requestId,
          responseBytes,
          seq: log.length,
        });
      })();
      pending.add(done);
      void done.then(() => pending.delete(done));
    };
    page.on("requestfinished", finished(false));
    page.on("requestfailed", finished(true));
  };
  return {
    inFlight,
    lastActivity: () => lastActivity,
    record,
    sizes: async () => {
      while (pending.size > 0) await Promise.all(pending);
    },
  };
}
