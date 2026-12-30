import { afterEach, expect, test } from "bun:test";

import { installCountingStorage } from "./__tests__/counting-storage";
import {
  hintPageScripts,
  PAGE_SCRIPTS_ID,
  type PageScripts,
  pageScriptsElement,
  rememberSignedIn,
  routeIdAt,
  SIGNED_IN_KEY,
} from "./page-scripts";
import { ROUTES } from "./route-data";
import { routeAt } from "./route-table";

const cleanups: (() => void)[] = [];

const asked: { url: string; credentials: RequestCredentials | undefined }[] = [];

afterEach(() => {
  for (const cleanup of cleanups.splice(0)) cleanup();
  document.getElementById(PAGE_SCRIPTS_ID)?.remove();
  asked.splice(0);
});

function askedFor(answer: () => Promise<Response> = () => Promise.resolve(new Response("x"))) {
  const own = globalThis.fetch;
  globalThis.fetch = ((input: RequestInfo | URL, init?: RequestInit) => {
    asked.push({ credentials: init?.credentials, url: String(input) });
    return answer();
  }) as typeof fetch;
  cleanups.push(() => {
    globalThis.fetch = own;
  });
}

const SERVED: PageScripts = {
  files: ["/assets/IssuePage-a.js", "/assets/shared-b.js", "/assets/inbox-c.js"],
  routes: { inbox: [2, 1], issue: [0, 1] },
};

function serve(element: string): void {
  document.head.insertAdjacentHTML("beforeend", element);
}

function signedIn(stored: Record<string, string> = { [SIGNED_IN_KEY]: "1" }): void {
  cleanups.push(installCountingStorage(stored).restore);
}

function hints(): string[] {
  return asked.map(({ url }) => url);
}

const at = (file: string) => new URL(file, window.location.origin).href;

function addressesOf(path: string): string[] {
  const filled = path.replace(/:[\w-]+/g, "CORE-1");
  if (!filled.endsWith("*")) return [filled, `${filled}/`, filled.toUpperCase()];
  const base = filled.replace(/\/?\*$/, "");
  return [base === "" ? "/" : base, `${base}/conversation`, `${base}/a/b`];
}

test("the hints pick the route the router draws at each address", () => {
  const addresses = [
    ...ROUTES.flatMap((route) => route.paths.flatMap(addressesOf)),
    "/issues/CORE%2D1",
    "/issues/%E0%A4%A",
    "/agents/workspace/",
    "/credentials/machine",
    "/credentials/elsewhere",
    "/projects/CORE/documents/spec/extra",
    "/no/such/page",
  ];
  expect(addresses.length).toBeGreaterThan(60);
  for (const address of addresses) {
    expect({ address, hinted: routeIdAt(address) }).toEqual({
      address,
      hinted: routeAt(address)?.id,
    });
  }
});

test("a signed-in browser asks for the scripts the page lists for the opened route, with its own cookies", () => {
  signedIn();
  askedFor();
  serve(pageScriptsElement(SERVED));
  hintPageScripts("/issues/CORE-1/conversation");
  expect(asked).toEqual([
    { credentials: "same-origin", url: at("/assets/IssuePage-a.js") },
    { credentials: "same-origin", url: at("/assets/shared-b.js") },
  ]);
});

test("a hint that fails is dropped without an error the page sees", async () => {
  signedIn();
  askedFor(() => Promise.reject(new TypeError("Failed to fetch")));
  serve(pageScriptsElement(SERVED));
  const unhandled: unknown[] = [];
  const note = (event: PromiseRejectionEvent) => unhandled.push(event.reason);
  window.addEventListener("unhandledrejection", note);
  try {
    hintPageScripts("/issues/CORE-1");
    await new Promise((resolve) => setTimeout(resolve, 20));
  } finally {
    window.removeEventListener("unhandledrejection", note);
  }
  expect(hints()).toHaveLength(2);
  expect(unhandled).toEqual([]);
});

test("no hints go out for a route the page lists no scripts for", () => {
  signedIn();
  askedFor();
  serve(pageScriptsElement(SERVED));
  hintPageScripts("/credentials/machine");
  hintPageScripts("/settings");
  hintPageScripts("/no/such/page");
  expect(hints()).toEqual([]);
});

test("a browser that is not known to be signed in gets no hints", () => {
  askedFor();
  serve(pageScriptsElement(SERVED));
  signedIn({});
  hintPageScripts("/issues/CORE-1");
  expect(hints()).toEqual([]);
  cleanups.pop()?.();
  signedIn({ [SIGNED_IN_KEY]: "0" });
  hintPageScripts("/issues/CORE-1");
  expect(hints()).toEqual([]);
  cleanups.pop()?.();
  const own = Object.getOwnPropertyDescriptor(window, "localStorage");
  Object.defineProperty(window, "localStorage", {
    configurable: true,
    get: () => {
      throw new Error("storage refused");
    },
  });
  try {
    hintPageScripts("/issues/CORE-1");
  } finally {
    if (own !== undefined) Object.defineProperty(window, "localStorage", own);
  }
  expect(hints()).toEqual([]);
});

test("a page without a usable script list gets no hints", () => {
  signedIn();
  askedFor();
  hintPageScripts("/issues/CORE-1");
  for (const broken of [
    `<script id="${PAGE_SCRIPTS_ID}" type="application/json">{"files":</script>`,
    `<script id="${PAGE_SCRIPTS_ID}" type="application/json">{"files":["/elsewhere/x.js"],"routes":{"issue":[0]}}</script>`,
    `<script id="${PAGE_SCRIPTS_ID}" type="application/json">{"files":["/assets/x.js"],"routes":{"issue":[3]}}</script>`,
  ]) {
    serve(broken);
    hintPageScripts("/issues/CORE-1");
    document.getElementById(PAGE_SCRIPTS_ID)?.remove();
  }
  expect(hints()).toEqual([]);
});

test("the page's script list cannot close its own element", () => {
  const element = pageScriptsElement({ files: ["/assets/</script>.js"], routes: { issue: [0] } });
  expect(element.match(/<\/script>/g)).toHaveLength(1);
  signedIn();
  askedFor();
  serve(element);
  hintPageScripts("/issues/CORE-1");
  expect(hints()).toEqual([at("/assets/</script>.js")]);
});

test("the signed-in mark is written once when the person is known, and removed when signed out", () => {
  const storage = installCountingStorage();
  cleanups.push(storage.restore);
  rememberSignedIn(true);
  rememberSignedIn(true);
  expect(storage.writes).toEqual([[SIGNED_IN_KEY, "1"]]);
  expect(window.localStorage.getItem(SIGNED_IN_KEY)).toBe("1");
  rememberSignedIn(false);
  expect(window.localStorage.getItem(SIGNED_IN_KEY)).toBeNull();
});
