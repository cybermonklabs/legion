import {
  test as base,
  type BrowserContext,
  type Frame,
  type Page,
  type Request,
  type TestInfo,
} from "@playwright/test";

export const FIRST_PAGE_ATTACHMENT = "dispatch-first-page-v1";
export const NO_FIRST_PAGE = "dispatch-no-first-page";

type Load = { kind: "load"; loadEpochMs: number; page: string };
export type FirstPageReceipt = Load | { kind: "no-page" | "reused-page" | "unobserved" };

type Navigation = {
  owner: TestInfo | undefined;
  request: Request;
  url: URL;
  inheritedReload?: boolean;
};

type Document = {
  navigation: Navigation;
  loaded: boolean;
  loadedIn?: TestInfo;
};

type PageState = {
  auxiliary?: boolean;
  popup?: boolean;
  scenarioPopup?: TestInfo;
  pending?: Navigation;
  document?: Document;
};

type Observation = { load?: Load; ambiguous?: boolean };

type Attempt = {
  pages: Map<Page, Observation>;
  reuse?: { page: Page; document: Document | undefined };
  finished?: boolean;
};

const attempts = new WeakMap<TestInfo, Attempt>();
const pages = new WeakMap<Page, PageState>();
const contexts = new WeakMap<BrowserContext, () => void>();

function activeAttempt(): TestInfo | undefined {
  try {
    return base.info();
  } catch {
    // A worker or its browser can outlive the last test.
    return undefined;
  }
}

function attemptFor(info: TestInfo): Attempt {
  let attempt = attempts.get(info);
  if (!attempt) {
    attempt = { pages: new Map() };
    attempts.set(info, attempt);
  }
  return attempt;
}

function observePage(info: TestInfo | undefined, page: Page): Observation | undefined {
  if (!info) return undefined;
  const attempt = attemptFor(info);
  if (attempt.finished) return undefined;
  let observation = attempt.pages.get(page);
  if (!observation) {
    observation = {};
    attempt.pages.set(page, observation);
  }
  return observation;
}

function stateFor(page: Page): PageState {
  let state = pages.get(page);
  if (!state) {
    state = {};
    pages.set(page, state);
  }
  return state;
}

function documentURL(address: string): URL | undefined {
  const url = URL.parse(address);
  if (!url || (url.protocol !== "http:" && url.protocol !== "https:")) return undefined;
  url.hash = "";
  url.username = "";
  url.password = "";
  return url;
}

// Same identifier grouping as the lane cost reader; only a path is published.
const ADDRESS_ID =
  /[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|\b[A-Z]{2,6}-\d+\b|\b\d+\b/gu;

function requestFrame(request: Request): Frame | undefined {
  try {
    return request.frame();
  } catch {
    // For the initial request of a popup, the frame may not have a Page yet.
    return undefined;
  }
}

function startNavigation(page: Page, navigation: Navigation) {
  const state = stateFor(page);
  if (state.auxiliary) return;
  const observation = observePage(navigation.owner, page);
  const previous = state.pending;
  if (previous && navigation.request.redirectedFrom() === previous.request) {
    navigation.inheritedReload = previous.inheritedReload;
  } else {
    if (previous && observation && !observation.load) observation.ambiguous = true;
    // The public request event cannot distinguish reload from a same-URL goto on an inherited
    // page. Neither is affirmative evidence of a first page for this attempt.
    navigation.inheritedReload =
      state.document?.loaded === true &&
      state.document.navigation.owner !== navigation.owner &&
      documentURL(page.url())?.href === navigation.url.href;
  }
  state.pending = navigation;
}

function commit(page: Page, address: string) {
  const state = stateFor(page);
  if (state.auxiliary) return;
  const url = documentURL(address);
  const pending = state.pending;
  if (!url || pending?.url.href === url.href) {
    const previous = state.document;
    if (previous && !previous.loaded) {
      const observation = observePage(previous.navigation.owner, page);
      if (observation && !observation.load) observation.ambiguous = true;
    }
    state.document = url && pending ? { navigation: pending, loaded: false } : undefined;
    state.pending = undefined;
  }
  // A same-document URL change has no matching main-document navigation request.
}

function loaded(page: Page) {
  const loadEpochMs = Date.now();
  const state = stateFor(page);
  const document = state.document;
  if (state.auxiliary || !document || document.loaded) return;
  document.loaded = true;
  document.loadedIn = activeAttempt();
  const { owner, inheritedReload, url } = document.navigation;
  // The attempt that receives the event must also own the request that started this document.
  if (inheritedReload || owner !== document.loadedIn) return;
  const observation = observePage(owner, page);
  if (observation && !observation.load && !observation.ambiguous) {
    observation.load = { kind: "load", loadEpochMs, page: url.pathname.replace(ADDRESS_ID, ":id") };
  }
}

/** Register immediately after creating a persistent or independently launched context. */
export function observeContext(context: BrowserContext): void {
  if (contexts.has(context)) return;
  const navigations = new WeakMap<Request, Navigation>();
  const early = new Set<Navigation>();
  const onPage = (page: Page) => {
    const state = stateFor(page);
    observePage(activeAttempt(), page);
    // opener() is local client state in this Playwright pin. Selection is checked when the
    // receipt is written, so the event's timestamp never waits for popup classification.
    void page.opener().then((opener) => {
      state.popup = opener !== null;
    });
    for (const navigation of early) {
      const frame = requestFrame(navigation.request);
      if (frame?.page() !== page) continue;
      early.delete(navigation);
      if (frame === page.mainFrame()) startNavigation(page, navigation);
    }
    // A newly announced popup may already have committed its initial document.
    commit(page, page.url());
  };
  const onRequest = (request: Request) => {
    if (!request.isNavigationRequest() || request.serviceWorker()) return;
    const url = documentURL(request.url());
    if (!url) return;
    const frame = requestFrame(request);
    if (frame?.parentFrame()) return;
    const from = request.redirectedFrom();
    const ancestor = from ? navigations.get(from) : undefined;
    if (ancestor) early.delete(ancestor);
    const navigation = { owner: from ? ancestor?.owner : activeAttempt(), request, url };
    navigations.set(request, navigation);
    if (frame) startNavigation(frame.page(), navigation);
    else early.add(navigation);
  };
  const onRequestFailed = (request: Request) => {
    const navigation = navigations.get(request);
    if (!navigation) return;
    early.delete(navigation);
    const page = requestFrame(request)?.page();
    if (page) {
      const state = stateFor(page);
      if (state.pending === navigation) state.pending = undefined;
    }
  };
  const onFrameNavigated = (frame: Frame) => {
    const page = frame.page();
    if (frame === page.mainFrame()) commit(page, frame.url());
  };
  const stop = () => {
    contexts.delete(context);
    early.clear();
    context.off("page", onPage);
    context.off("request", onRequest);
    context.off("requestfailed", onRequestFailed);
    context.off("framenavigated", onFrameNavigated);
    context.off("pageload", loaded);
    context.off("close", stop);
  };
  contexts.set(context, stop);
  context.on("page", onPage);
  context.on("request", onRequest);
  context.on("requestfailed", onRequestFailed);
  context.on("framenavigated", onFrameNavigated);
  context.on("pageload", loaded);
  context.once("close", stop);
  context.pages().forEach(onPage);
}

/** Exclude an auxiliary page (such as helper sign-in) before navigating it. */
export function excludeFirstPage(page: Page): void {
  const state = stateFor(page);
  if (state.pending || state.document) throw new Error("Exclude the page before navigation");
  state.auxiliary = true;
}

/** Select a popup used as the scenario page. Merely opening an incidental popup is not enough. */
export function includeFirstPagePopup(page: Page): void {
  stateFor(page).scenarioPopup = base.info();
}

/** Call only where a helper returns an existing page rather than opening it for this row. */
export function declareReusedFirstPage(page: Page): void {
  const attempt = attemptFor(base.info());
  attempt.reuse = { page, document: pages.get(page)?.document };
}

function receiptFor(info: TestInfo, attempt: Attempt): FirstPageReceipt {
  let first: Load | undefined;
  let sawPage = false;
  for (const [page, observation] of attempt.pages) {
    const state = pages.get(page);
    if (state?.auxiliary || (state?.popup && state.scenarioPopup !== info)) continue;
    sawPage = true;
    if (observation.ambiguous && !observation.load) return { kind: "unobserved" };
    const load = observation.load;
    if (load && (!first || load.loadEpochMs < first.loadEpochMs)) first = load;
  }
  if (first) return first;
  if (!sawPage) {
    const reuse = attempt.reuse;
    if (reuse) {
      const state = pages.get(reuse.page);
      const document = reuse.document;
      if (
        !state?.auxiliary &&
        document?.loaded &&
        document.navigation.owner !== info &&
        document.loadedIn !== info &&
        state?.document === document
      ) {
        return { kind: "reused-page" };
      }
    } else if (info.annotations.some(({ type }) => type === NO_FIRST_PAGE)) {
      return { kind: "no-page" };
    }
  }
  return { kind: "unobserved" };
}

export const evidenceTest = base.extend<{ firstPageEvidence: undefined }>({
  browser: [
    async ({ browser }, use) => {
      browser.on("context", observeContext);
      browser.contexts().forEach(observeContext);
      try {
        await use(browser);
      } finally {
        browser.off("context", observeContext);
        for (const context of browser.contexts()) contexts.get(context)?.();
      }
    },
    { scope: "worker" },
  ],
  firstPageEvidence: [
    // biome-ignore lint/correctness/noEmptyPattern: Playwright requires destructuring; in particular, do not depend on browser.
    async ({}, use, info) => {
      const attempt = attemptFor(info);
      try {
        await use(undefined);
      } finally {
        attempt.finished = true;
        if (info.status !== "skipped") {
          await info.attach(FIRST_PAGE_ATTACHMENT, {
            contentType: "application/json",
            body: Buffer.from(JSON.stringify(receiptFor(info, attempt))),
          });
        }
      }
    },
    { auto: true },
  ],
});
