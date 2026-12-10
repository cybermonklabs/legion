// Timing constants the app and the tab-work measure (`e2e/tab-work/window.ts`) both read. This
// module depends on no other module, so a reader of these constants takes in nothing else.

/** The event feed's leading window for a burst (`api/event-feed.ts`): a cold-start replay or a
 *  flurry of events on one issue is handed to the refresh scheduler (`api/query-refresh.ts`) as
 *  one batch, 100ms after the first event of the burst - later events join the pending batch but
 *  do not extend the window. */
export const BATCH_WINDOW_MS = 100;

/** A live socket (`api/live-socket.ts`) that has carried no frame for this long, three of the
 *  server's 15 s heartbeats (`StreamHeartbeat`), is replaced. Any frame counts, `heartbeat`
 *  included: a browser never shows the page the socket's own pings. */
export const LIVE_SOCKET_SILENT_MS = 45_000;

/** The shortest gap between the starts of two fetches of one query that the refresh scheduler
 *  (`api/query-refresh.ts`) starts. */
export const MIN_REFETCH_INTERVAL_MS = 1_000;
