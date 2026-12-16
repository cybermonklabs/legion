/** The browser's online state as an input each row declares, not a property of the machine the
 *  row runs on. Every browser row of this package takes its `test` from here, directly or
 *  through e2e/test.ts or e2e/stub/stub-test.ts (`e2e/__tests__/online-import.test.ts` holds the
 *  spec files to that).
 *
 *  **Why a declaration.** A browser decides `navigator.onLine`, and fires `online` and `offline`,
 *  from the network interfaces it can see. A Bazel test in the sandbox runs in a network
 *  namespace that holds loopback alone (`.bazelrc`, `--nosandbox_default_allow_network`), and
 *  there Chromium and WebKit report themselves offline from the first page on. The app reads
 *  that state: the chunk recovery reloads only while the browser says it is online
 *  (web/index.html, `DeploymentResilience.tsx`), and the live socket waits for `online` to come
 *  back. So a row whose outcome turns on it ran online on a machine with a network and offline in
 *  the sandbox, and a row asserting "no reload" passed offline for the wrong reason.
 *
 *  **What sets it, per engine** (measured in a loopback-only namespace and on a host, probe runs
 *  49821150980 and 49840295826):
 *  - Chromium: DevTools network conditions with any nonzero condition are the only per-page switch
 *    that flips `navigator.onLine` both ways there. Playwright's own `setOffline(false)` sends
 *    the all-zero conditions, which hand the state back to the interfaces (offline), and
 *    `Network.overrideNetworkState` changes nothing. The conditions are per page: a new page
 *    starts from the interfaces again. They are also per DevTools session, and Chromium puts every
 *    session's conditions back into a page's new document, the session opened last winning: a
 *    session that holds none, as one a row opens to set its fonts or slow its CPU, hands the next
 *    document back to the interfaces, and detaching any session does that to the page at once
 *    (probe run 49852976698), as closing a tab does to the page that opened it (probe run
 *    49863110320). So this fixture holds every session of a page to the declaration: its own,
 *    opened through `context.on("page")` before a row's own page navigates, and each one a row
 *    opens (`context.newCDPSession`, which it wraps), as it opens. It sends the declaration to all
 *    of them again after any `setOffline`, to those left after one is detached, and to the
 *    context's other pages when a page closes. Conditions a row sends through a session of its own
 *    (a throttle) go to every session of the page, until all-zero ones or a declaration end them.
 *  - WebKit: it asks GLib, whose `GIO_USE_NETWORK_MONITOR=base` monitor reports the network
 *    available; the browser targets declare that variable (packages/dispatch/BUILD.bazel). Then
 *    Playwright's `setOffline` flips it both ways.
 *  - Firefox: reports itself online there already, and `setOffline` flips it both ways.
 *
 *  **The declaration.** A context starts declared online. `context.setOffline(offline)` is the
 *  declaration (this fixture wraps it), and `declareOnline` names it where a row's outcome turns
 *  on it. Offline is Playwright's own `setOffline(true)` on every engine, which also fails the
 *  page's requests, as a lost network does.
 *
 *  **The check.** Each document of a page's main frame reports `navigator.onLine` as it starts.
 *  One that is not a state the row declared between the document's navigation start
 *  (`performance.timeOrigin`) and its report is named, and the row fails after its body
 *  (`onlineAtStart`), so no row runs the other path unnoticed; a row that declares offline while
 *  its page loads, as the offline row of e2e/shell.stub.e2e.ts does, may start either way. The
 *  rows of e2e/shell.stub.e2e.ts show it firing.
 */
import {
  type Browser,
  type BrowserContext,
  test as base,
  type CDPSession,
  type Frame,
  type Page,
} from "@playwright/test";

export * from "@playwright/test";

/** The DevTools network conditions of `Network.emulateNetworkConditions`. */
type Conditions = {
  offline: boolean;
  latency: number;
  downloadThroughput: number;
  uploadThroughput: number;
};

/** DevTools network conditions that turn Chromium online and change nothing a row can see: a
 *  condition must be nonzero to hold, and 1 ms of latency left page loads, a 4 MB fetch and a 1 MB
 *  upload as fast as none (probe run 49840295826). A throughput is no such condition: at 1e12 B/s
 *  every HTTP request hung, on a host as in the sandbox, while 1e8 and 1e9 slowed a 4 MB fetch
 *  two to three times. */
const chromiumOnline: Conditions = {
  offline: false,
  latency: 1,
  downloadThroughput: -1,
  uploadThroughput: -1,
};

/** DevTools network conditions that take Chromium offline, as Playwright's `setOffline(true)`
 *  sends them to its own session. */
const chromiumOffline: Conditions = {
  offline: true,
  latency: 0,
  downloadThroughput: -1,
  uploadThroughput: -1,
};

/** What a context declares, and how it holds Chromium to it. */
type Declared = {
  online: boolean;
  /** Each declaration with the time it was made (`Date.now()`), oldest first. */
  history: { at: number; online: boolean }[];
  /** Sends the declared state to every session of one of the context's pages (Chromium; nothing
   *  elsewhere). */
  apply: (page: Page) => Promise<void>;
  /** Each page's first `apply`, which `newPage` awaits so a row's page navigates after it. */
  adopted: WeakMap<Page, Promise<void>>;
};

const declared = new WeakMap<BrowserContext, Declared>();
const adoptedBrowsers = new WeakSet<Browser>();

/** The documents of the running row that started in a state the row had not declared. */
const startedOtherwise: string[] = [];

/** How many documents have reported their start in this worker, named or not. */
let reported = 0;

/** The binding each document's start calls, and the name the check reports it under. */
const startBinding = "__dispatchE2EOnlineAtStart";

/** Takes the context's online state into this fixture: declared online until the row says
 *  otherwise, sent to every DevTools session of Chromium's pages, and checked as each document
 *  starts. Idempotent. */
export async function ownOnlineState(context: BrowserContext): Promise<void> {
  if (declared.has(context)) return;
  const chromium = context.browser()?.browserType().name() === "chromium";
  const newCDPSession = context.newCDPSession.bind(context);
  /** Every session open on each page, the fixture's own first. */
  const sessions = new WeakMap<Page, Promise<Set<CDPSession>>>();
  /** The `send` of each session a row opened, before this fixture wrapped it. */
  const sends = new WeakMap<CDPSession, CDPSession["send"]>();
  /** The conditions a row sent through a session of its own, which hold for the page until it
   *  ends them or declares a state. */
  let rowConditions = new WeakMap<Page, Conditions>();
  const opened = (page: Page) => {
    let held = sessions.get(page);
    if (held === undefined) {
      held = newCDPSession(page).then((own) => new Set([own]));
      sessions.set(page, held);
    }
    return held;
  };
  const hold = async (page: Page, session: CDPSession, held: Set<CDPSession>) => {
    const send = sends.get(session) ?? session.send.bind(session);
    try {
      await send(
        "Network.emulateNetworkConditions",
        state.online ? (rowConditions.get(page) ?? chromiumOnline) : chromiumOffline
      );
    } catch (error) {
      // A page the row has closed, or a session it has detached, takes no state; any other
      // refusal is the fixture's to report.
      if (!page.isClosed() && held.has(session)) throw error;
    }
  };
  const state: Declared = {
    online: true,
    history: [{ at: Date.now(), online: true }],
    adopted: new WeakMap(),
    apply: async (page) => {
      if (!chromium || page.isClosed()) return;
      const held = await opened(page);
      await Promise.all([...held].map((session) => hold(page, session, held)));
    },
  };
  declared.set(context, state);
  const adopt = (page: Page) => {
    let applied = state.adopted.get(page);
    if (applied === undefined) {
      applied = state.apply(page);
      state.adopted.set(page, applied);
    }
    return applied;
  };
  context.on("page", (page) => {
    adopt(page).catch((error: unknown) => {
      startedOtherwise.push(`${page.url()} took no declared online state: ${String(error)}`);
    });
    // A closed page's sessions detach, and the page that opened it goes back to the namespace's
    // interfaces at once (probe run 49863110320): the other pages take the declaration again.
    page.once("close", () => {
      Promise.all(context.pages().map((other) => state.apply(other))).catch((error: unknown) => {
        startedOtherwise.push(`the pages left after ${page.url()} closed: ${String(error)}`);
      });
    });
  });

  await context.exposeBinding(
    startBinding,
    (_source, online: unknown, href: unknown, timeOrigin: unknown) => {
      reported += 1;
      const since = typeof timeOrigin === "number" ? timeOrigin : Date.now();
      // The declaration in force as the document's navigation began, and every one made since.
      let first = 0;
      state.history.forEach(({ at }, index) => {
        if (at <= since) first = index;
      });
      const inForce = state.history.slice(first);
      if (inForce.some((declaration) => declaration.online === online)) return;
      startedOtherwise.push(
        `${String(href)} started with navigator.onLine ${String(online)} while its row declared the ` +
          `browser ${state.online ? "online" : "offline"}`
      );
    }
  );
  await context.addInitScript((binding) => {
    // The main frame's documents alone: a frame of another site is a process of its own, which
    // the page's conditions do not reach, and the app decides nothing there.
    if (location.protocol === "about:" || window !== window.top) return;
    const report = (window as unknown as Record<string, unknown>)[binding];
    if (typeof report === "function") {
      void report(navigator.onLine, location.href, performance.timeOrigin);
    }
  }, startBinding);

  const newPage = context.newPage.bind(context);
  context.newPage = async () => {
    const page = await newPage();
    await adopt(page);
    return page;
  };
  context.newCDPSession = async (target: Page | Frame) => {
    if (!chromium || !("mainFrame" in target)) return newCDPSession(target);
    const page = target;
    const held = await opened(page);
    const session = await newCDPSession(page);
    held.add(session);
    await hold(page, session, held);
    const detach = session.detach.bind(session);
    session.detach = async () => {
      held.delete(session);
      await detach();
      // Detaching a session hands the page back to the namespace's interfaces at once.
      await state.apply(page);
    };
    // A row's own conditions (an upload throttled, in keyed-writes.e2e.ts) go to every session of
    // its page: Chromium throttled by the fixture's session and not by the row's when the two held
    // different ones (proof run 49855695140). All-zero conditions end them.
    const send = session.send.bind(session);
    sends.set(session, send);
    session.send = (async (method: string, params?: Conditions) => {
      if (method !== "Network.emulateNetworkConditions" || params === undefined) {
        return send(method as never, params as never);
      }
      const ends =
        !params.offline &&
        !params.latency &&
        !(params.downloadThroughput > 0) &&
        !(params.uploadThroughput > 0);
      if (ends) rowConditions.delete(page);
      else rowConditions.set(page, params);
      await state.apply(page);
      return {};
    }) as unknown as CDPSession["send"];
    return session;
  };
  const setOffline = context.setOffline.bind(context);
  context.setOffline = async (offline: boolean) => {
    state.online = !offline;
    state.history.push({ at: Date.now(), online: !offline });
    // A declaration ends any conditions a row sent of its own.
    rowConditions = new WeakMap();
    await setOffline(offline);
    // Playwright's own `setOffline(false)` hands Chromium back to the namespace's interfaces, and
    // a session of the row's that holds the other state would put it back into the next document.
    await Promise.all(context.pages().map((page) => state.apply(page)));
  };
  await Promise.all(context.pages().map(adopt));
}

/** Declares the browser online or offline for every page of `context`: the input a row whose
 *  outcome turns on it states, rather than takes from the machine it runs on. */
export async function declareOnline(context: BrowserContext, online: boolean): Promise<void> {
  await ownOnlineState(context);
  await context.setOffline(!online);
}

/** The documents this row started in a state it had not declared, so far, and forgets them: what
 *  the rows that show the check firing read before the check itself would fail them. */
export function takeStartedOtherwise(): string[] {
  return startedOtherwise.splice(0);
}

/** How many documents have reported their start so far: a row that shows the check staying quiet
 *  waits for its documents' reports by this before it reads that none was named. */
export function startsReported(): number {
  return reported;
}

/** Puts every context the worker's browser opens under `ownOnlineState`, so a row's own
 *  `browser.newContext()` (`asUser`, e2e/users.ts) and `browser.newPage()` are covered as the
 *  `context` fixture is. */
function adoptBrowser(browser: Browser): void {
  if (adoptedBrowsers.has(browser)) return;
  adoptedBrowsers.add(browser);
  const newContext = browser.newContext.bind(browser);
  browser.newContext = async (options) => {
    const context = await newContext(options);
    await ownOnlineState(context);
    return context;
  };
  const newPage = browser.newPage.bind(browser);
  browser.newPage = async (options) => {
    const page = await newPage(options);
    await ownOnlineState(page.context());
    return page;
  };
}

export const test = base.extend<{ onlineAtStart: undefined }, { browser: Browser }>({
  browser: [
    async ({ browser }, use) => {
      adoptBrowser(browser);
      await use(browser);
    },
    { scope: "worker" },
  ],
  context: async ({ context }, use) => {
    await ownOnlineState(context);
    await use(context);
  },
  onlineAtStart: [
    // Playwright refuses a first argument that is not a destructuring pattern.
    // biome-ignore lint/correctness/noEmptyPattern: the check takes no other fixture.
    async ({}, use) => {
      startedOtherwise.length = 0;
      await use(undefined);
      const found = takeStartedOtherwise();
      if (found.length > 0) {
        throw new Error(
          `A page started in an online state its row did not declare (e2e/online.ts):\n${found.join("\n")}\n` +
            "Declare the state the row's outcome turns on with declareOnline(context, online)."
        );
      }
    },
    { auto: true },
  ],
});
