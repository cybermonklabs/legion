import type { Page } from "@playwright/test";

import {
  type BusySettleCause,
  type ListAnswer,
  type ListRead,
  type LostTab,
  listAnswerOf,
  unreadAnswer,
} from "./bounds";
import type { TabWorkPage } from "./pages";
import { readKey } from "./reads";

/** Chromium retains bodies up to these limits per page session, without allocating them up front.
 *  Overflow or any other body-read failure leaves that original response uncounted. */
const BODY_BUFFERS = {
  maxResourceBufferSize: 64 * 1024 * 1024,
  maxTotalBufferSize: 128 * 1024 * 1024,
};

type BodyBuffers = typeof BODY_BUFFERS;

interface CapturedRead {
  readonly key: string;
  answer: ListAnswer | undefined;
}

/** The list requests of one page, independent of Playwright's request IDs and byte/frame log. */
export interface ListResponseCapture {
  /** Settled answers in request order. After stop(), also includes every unanswered request,
   *  including repeated URLs and redirects, as uncounted. */
  reads(): ListRead[];
  /** Waits for body reads already started, including any started while waiting. */
  settle(): Promise<void>;
  /** Snapshots unanswered requests and body reads at this page's first loss or normal cutoff, or
   *  at the busy settle `busy` that stopped the run, which is then the cause of each answer this
   *  page, still read, had not read (`unreadAnswer`). Call before closing the page. Already
   *  counted or uncounted answers never change. */
  stop(loss?: LostTab, busy?: BusySettleCause): void;
  /** Stops capture, releases the Network buffers and settles all outstanding body reads. */
  close(): Promise<void>;
}

/** Starts a dedicated CDP Network session before the measured page navigates. `isListRead`
 *  selects the production list families, or the local HTTP fixtures of the browser regression.
 *  Only original GET responses are read: no request is replayed, routed or intercepted. */
export async function captureListResponses(
  page: Page,
  name: TabWorkPage,
  isListRead: (key: string) => boolean,
  buffers: BodyBuffers = BODY_BUFFERS
): Promise<ListResponseCapture> {
  const cdp = await page.context().newCDPSession(page);
  const reads: CapturedRead[] = [];
  const requests = new Map<string, CapturedRead>();
  const pending = new Set<Promise<void>>();
  let stopped = false;
  let closing: Promise<void> | undefined;

  cdp.on("Network.requestWillBeSent", (event) => {
    if (stopped) return;
    // CDP reuses the ID across a redirect. Its earlier hop has no final body to read; never
    // attribute the later hop's body to it, even when both hops have the same URL.
    const previous = requests.get(event.requestId);
    if (previous !== undefined) {
      if (event.redirectResponse === undefined) return;
      previous.answer = unreadAnswer(undefined);
    }
    requests.delete(event.requestId);
    if (event.request.method !== "GET") return;
    const key = readKey("GET", new URL(event.request.url));
    if (!isListRead(key)) return;
    const read: CapturedRead = { answer: undefined, key };
    reads.push(read);
    requests.set(event.requestId, read);
  });
  cdp.on("Network.loadingFailed", (event) => {
    if (stopped) return;
    const read = requests.get(event.requestId);
    if (read === undefined) return;
    read.answer = unreadAnswer(undefined);
    requests.delete(event.requestId);
  });
  cdp.on("Network.loadingFinished", (event) => {
    if (stopped) return;
    const read = requests.get(event.requestId);
    if (read === undefined) return;
    // Delete before awaiting: another event for this ID cannot start a duplicate body read.
    requests.delete(event.requestId);
    const done = (async () => {
      try {
        const body = await cdp.send("Network.getResponseBody", { requestId: event.requestId });
        if (read.answer !== undefined) return;
        read.answer = listAnswerOf(
          body.base64Encoded ? Buffer.from(body.body, "base64").toString("utf8") : body.body
        );
      } catch {
        // stop() records a crash or a busy settle only at its cutoff. A body failure seen earlier
        // stays UNKNOWN without a cause, even if this page crashes or a busy settle stops the run
        // later.
        if (read.answer === undefined) read.answer = unreadAnswer(undefined);
      }
    })();
    pending.add(done);
    void done.then(() => pending.delete(done));
  });

  const stop = (loss?: LostTab, busy?: BusySettleCause) => {
    if (stopped) return;
    stopped = true;
    for (const read of reads) {
      if (read.answer === undefined) read.answer = unreadAnswer(loss, busy);
    }
    requests.clear();
  };
  const settle = async () => {
    while (pending.size > 0) await Promise.all(pending);
  };
  const close = (): Promise<void> => {
    stop();
    closing ??= (async () => {
      // A crashed or closed target may refuse both calls. Their rejection is cleanup, not a
      // replacement for any original answer, and must not become an unhandled rejection.
      await cdp.send("Network.disable").catch(() => undefined);
      await cdp.detach().catch(() => undefined);
      await settle();
    })();
    return closing;
  };

  try {
    await cdp.send("Network.enable", buffers);
  } catch (error) {
    await close();
    throw error;
  }
  return {
    close,
    reads: () => {
      const answered: ListRead[] = [];
      for (const read of reads) {
        if (read.answer !== undefined) {
          answered.push({ ...read.answer, key: read.key, page: name });
        }
      }
      return answered;
    },
    settle,
    stop,
  };
}
