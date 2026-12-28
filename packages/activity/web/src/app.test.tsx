import { afterEach, expect, mock, spyOn, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { z } from "zod";
import { receiptSchema, selectionFrom } from "../../shared/contract";
import { registerDom } from "../test/dom";
import { readActivity } from "./api";
import type { SurfaceDescriptor, SurfaceProps } from "./surface";
import { startAsk } from "./surfaces/ask/api";

const { act, fireEvent, getConfig, render, waitFor, within } = await registerDom(
  "http://activity.test/probe?root=DEMO-3&related=DEMO-11&from=2025-01-01T00:00:00.000Z&to=2025-01-02T00:00:00.000Z"
);

function Probe({ selection, ask }: SurfaceProps) {
  return (
    <main>
      <h1>Probe</h1>
      <button
        type="button"
        onClick={() =>
          ask(
            { scope: { kind: "roots", roots: ["DEMO-7"] }, window: selection.window },
            "What happened on DEMO-7?"
          )
        }
      >
        Ask about DEMO-7
      </button>
    </main>
  );
}

const probe: SurfaceDescriptor = { path: "/probe", label: "Probe", order: 1, Component: Probe };
mock.module("./routes", () => ({
  surfaces: [probe],
  resolveSurface: (path: string) => (path === "/" || path === "/probe" ? probe : undefined),
}));
// The shell must load after the page registry is replaced, and React DOM after the DOM registration.
const { App } = await import("./app");

const fetchSpy = spyOn(globalThis, "fetch");
const startAddress = `${location.pathname}${location.search}`;
afterEach(() => {
  fetchSpy.mockClear();
  history.replaceState(null, "", startAddress);
});

const experimentAddress =
  "/probe?experiment=exp-alpha&experiment=exp-beta&from=2025-01-01T00:00:00.000Z&to=2025-01-02T00:00:00.000Z";

function renderShell() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <App />
    </QueryClientProvider>
  );
  return within(document.body);
}

function drawerSelection() {
  const drawer = within(within(document.body).getByRole("dialog", { name: "Ask Activity" }));
  return drawer.getByText("Scope").nextElementSibling?.textContent;
}

// Fails if the header button does not open the drawer on the page's selection.
test("the header Ask button opens the drawer on the page selection", async () => {
  const page = renderShell();
  const button = page.getByRole("button", { name: "Ask" });
  expect(button.getAttribute("aria-keyshortcuts")).toBe("Control+K Meta+K");
  expect(page.queryByRole("dialog")).toBeNull();
  fireEvent.click(button);
  await page.findByRole("dialog", { name: "Ask Activity" });
  expect(drawerSelection()).toBe("DEMO-3 + DEMO-11");
  expect(fetchSpy).not.toHaveBeenCalled();
});

// Fails if Ctrl+K or Cmd+K does not open the same drawer, or lets the browser act on the key.
test.each([
  { name: "Ctrl+K", key: { ctrlKey: true } },
  { name: "Cmd+K", key: { metaKey: true } },
])("$name opens the drawer on the page selection", async ({ key }) => {
  const page = renderShell();
  expect(fireEvent.keyDown(document.body, { key: "k", ...key })).toBe(false);
  await page.findByRole("dialog", { name: "Ask Activity" });
  expect(drawerSelection()).toBe("DEMO-3 + DEMO-11");
});

// Fails if a plain K press opens the drawer while the person types.
test("K without Ctrl or Cmd does not open the drawer", () => {
  const page = renderShell();
  expect(fireEvent.keyDown(document.body, { key: "k" })).toBe(true);
  expect(page.queryByRole("dialog")).toBeNull();
});

// Fails if a page's ask call does not reach the drawer with its selection and draft question.
test("a page's ask call opens the drawer with the page's selection and question", async () => {
  const page = renderShell();
  fireEvent.click(page.getByRole("button", { name: "Ask about DEMO-7" }));
  await page.findByRole("dialog", { name: "Ask Activity" });
  expect(drawerSelection()).toBe("DEMO-7");
  await page.findByDisplayValue("What happened on DEMO-7?");
  expect(fetchSpy).not.toHaveBeenCalled();
});

// Fails if Ctrl+K in an open drawer moves it from the page's request to the URL selection.
test("Ctrl+K in an open drawer keeps the drawer on its request", async () => {
  const page = renderShell();
  fireEvent.click(page.getByRole("button", { name: "Ask about DEMO-7" }));
  const composer = await page.findByDisplayValue("What happened on DEMO-7?");
  expect(fireEvent.keyDown(composer, { key: "k", ctrlKey: true })).toBe(false);
  expect(drawerSelection()).toBe("DEMO-7");
});

// Fails if the shell ignores the drawer's close request, or if focus does not return to the button.
test("closing the drawer returns focus to the header Ask button", async () => {
  const page = renderShell();
  const button = page.getByRole("button", { name: "Ask" });
  button.focus();
  fireEvent.click(button);
  const drawer = await page.findByRole("dialog", { name: "Ask Activity" });
  fireEvent.click(within(drawer).getByRole("button", { name: "Close" }));
  await waitFor(() => expect(page.queryByRole("dialog")).toBeNull());
  expect(document.activeElement).toBe(button);
});

/** Opens the navigation drawer from Menu, and waits for focus on one of the drawer's buttons. */
async function openNavigation() {
  const page = renderShell();
  const menu = page.getByRole("button", { name: "Open navigation" });
  fireEvent.click(menu);
  const element = await page.findByRole("dialog", { name: "Navigation" });
  const drawer = within(element);
  const buttons: (Element | null)[] = drawer.getAllByRole("button");
  await waitFor(() => expect(buttons).toContain(document.activeElement));
  return { page, menu, element, drawer };
}

/**
 * Presses Tab as a browser does: the key goes to the focused element, and unless a handler stops
 * it, focus moves to the next element in the page's tab order (the previous one with Shift). Then
 * it waits a frame, in which a focus guard that took focus moves it on.
 */
async function pressTab(shiftKey = false) {
  const from = document.activeElement;
  if (!(from instanceof HTMLElement)) throw new Error("No element has focus.");
  if (fireEvent.keyDown(from, { key: "Tab", shiftKey })) {
    const order = [
      ...document.querySelectorAll<HTMLElement>("a[href], button:not([disabled]), [tabindex]"),
    ].filter((element) => element.tabIndex >= 0 && !element.closest("[inert]"));
    order[order.indexOf(from) + (shiftKey ? -1 : 1)]?.focus();
  }
  const frame = Promise.withResolvers<number>();
  requestAnimationFrame(frame.resolve);
  await frame.promise;
}

// Fails if the narrow shell has no Menu, or its drawer lacks the pages or Ask, or focus does not
// start on one of the drawer's buttons (`openNavigation` waits for it).
test("Menu opens the navigation drawer with the pages and Ask", async () => {
  const { menu, drawer } = await openNavigation();
  expect(menu.getAttribute("aria-expanded")).toBe("true");
  expect(drawer.getByRole("link", { name: "Probe" }).getAttribute("aria-current")).toBe("page");
  expect(drawer.getByRole("button", { name: /^Ask a question/ })).toBeTruthy();
});

// Fails if Escape, a press outside the drawer, or the button that has focus when the drawer opens
// leaves the drawer open, opens Ask or another page, or does not give focus back to Menu.
test.each(["Escape", "a press outside the drawer", "the focused button"])(
  "%s closes the navigation drawer and focuses Menu",
  async (how) => {
    const { page, menu } = await openNavigation();
    const address = `${location.pathname}${location.search}`;
    const focused = document.activeElement ?? document.body;
    if (how === "Escape") fireEvent.keyDown(focused, { key: "Escape" });
    else if (how === "the focused button") fireEvent.click(focused);
    else {
      fireEvent.pointerDown(document.body);
      fireEvent.mouseDown(document.body);
      fireEvent.click(document.body);
    }
    await waitFor(() => expect(page.queryByRole("dialog")).toBeNull());
    expect(menu.getAttribute("aria-expanded")).toBe("false");
    expect(document.activeElement).toBe(menu);
    expect(`${location.pathname}${location.search}`).toBe(address);
  }
);

// Fails if Tab or Shift+Tab moves focus out of the open drawer to the page behind it.
test("Tab stays inside the navigation drawer", async () => {
  const { element } = await openNavigation();
  const controls = [...element.querySelectorAll<HTMLElement>("a[href], button")];
  const first = controls[0];
  const last = controls.at(-1);
  if (!first || !last || first === last) throw new Error("The drawer has fewer than two controls.");
  last.focus();
  await pressTab();
  expect(document.activeElement).toBe(first);
  await pressTab(true);
  expect(document.activeElement).toBe(last);
});

// Fails if a page link in the drawer leaves the drawer open over the page it opens.
test("a page link in the navigation drawer closes it", async () => {
  const { page, drawer } = await openNavigation();
  fireEvent.click(drawer.getByRole("link", { name: "Probe" }));
  await waitFor(() => expect(page.queryByRole("dialog", { name: "Navigation" })).toBeNull());
});

// Fails if Ask in the drawer, or Ctrl+K or Cmd+K while the drawer is open, leaves the drawer open
// under Ask, opens Ask on another selection, or lets the browser act on the key; or if focus does
// not go back to Menu, which opened the drawer, when Ask closes.
test.each([
  { how: "Ask in the drawer", key: undefined },
  { how: "Ctrl+K", key: { ctrlKey: true } },
  { how: "Cmd+K", key: { metaKey: true } },
])("$how hands the navigation drawer over to Ask on the page selection", async ({ key }) => {
  const { page, menu, drawer } = await openNavigation();
  if (key) {
    const focused = document.activeElement ?? document.body;
    expect(fireEvent.keyDown(focused, { key: "k", ...key })).toBe(false);
  } else fireEvent.click(drawer.getByRole("button", { name: /^Ask a question/ }));
  const ask = await page.findByRole("dialog", { name: "Ask Activity" });
  // Ask hides the page behind it from the accessibility tree, so the query includes hidden elements.
  expect(page.queryByRole("dialog", { name: "Navigation", hidden: true })).toBeNull();
  expect(menu.getAttribute("aria-expanded")).toBe("false");
  expect(drawerSelection()).toBe("DEMO-3 + DEMO-11");
  await waitFor(() => expect(ask.contains(document.activeElement)).toBe(true));
  fireEvent.keyDown(document.activeElement ?? ask, { key: "Escape" });
  await waitFor(() => expect(page.queryByRole("dialog")).toBeNull());
  expect(document.activeElement).toBe(menu);
});

// Fails if Menu can open the navigation drawer over an open Ask: Ask is modal, so the page behind
// it, Menu included, takes no press or focus until Ask closes.
test("Menu is out of reach while Ask is open", async () => {
  const page = renderShell();
  const menu = page.getByRole("button", { name: "Open navigation" });
  fireEvent.click(page.getByRole("button", { name: "Ask" }));
  await page.findByRole("dialog", { name: "Ask Activity" });
  expect(page.queryByRole("button", { name: "Open navigation" })).toBeNull();
  expect(menu.closest("[inert], [aria-hidden='true']")).not.toBeNull();
});

// Fails if the navigation drawer stays open, its modal holding the page, once the window is as wide
// as the rail (1280 px), which shows the navigation in place of Menu.
test("a window as wide as the rail closes the navigation drawer", async () => {
  // happy-dom's control of its window, which the DOM registration adds to the window.
  const happyDOM: { setViewport(size: { width: number; height: number }): void } = Reflect.get(
    window,
    "happyDOM"
  );
  const viewport = { width: window.innerWidth, height: window.innerHeight };
  const { page, menu } = await openNavigation();
  try {
    act(() => happyDOM.setViewport({ width: 1280, height: 800 }));
    await waitFor(() =>
      expect(page.queryByRole("dialog", { name: "Navigation", hidden: true })).toBeNull()
    );
    expect(menu.getAttribute("aria-expanded")).toBe("false");
  } finally {
    act(() => happyDOM.setViewport(viewport));
  }
});

// Fails if the header Ask button refuses the experiment selection.
test("the header Ask button opens the drawer on the experiment selection", async () => {
  history.replaceState(null, "", experimentAddress);
  const page = renderShell();
  const button = page.getByRole("button", { name: "Ask" });
  fireEvent.click(button);
  await page.findByRole("dialog", { name: "Ask Activity" });
  expect(drawerSelection()).toBe("Experiments: exp-alpha + exp-beta");
});

// Fails if Ctrl+K leaves an experiment selection without the Ask drawer.
test("Ctrl+K opens the drawer on the experiment selection", async () => {
  history.replaceState(null, "", experimentAddress);
  const page = renderShell();
  expect(fireEvent.keyDown(document.body, { key: "k", ctrlKey: true })).toBe(false);
  await page.findByRole("dialog", { name: "Ask Activity" });
  expect(drawerSelection()).toBe("Experiments: exp-alpha + exp-beta");
});

const revisionNotice = "The app was updated. Reload the page.";
const revisionHeader = "Activity-Revision";

// Fails if the shell misses a new revision or a schema rejection from a tagged Activity or Ask response.
test.each([
  { response: "a different revision", next: "build-b", invalid: false, ask: false, reload: true },
  {
    response: "a different revision on Ask start",
    next: "build-b",
    invalid: false,
    ask: true,
    reload: true,
  },
  {
    response: "an invalid tagged surface response",
    next: "build-a",
    invalid: true,
    ask: false,
    reload: true,
  },
  {
    response: "an invalid tagged Ask response",
    next: "build-a",
    invalid: true,
    ask: true,
    reload: true,
  },
  {
    response: "a valid response from the same revision",
    next: "build-a",
    invalid: false,
    ask: false,
    reload: false,
  },
  {
    response: "an invalid headerless response",
    next: null,
    invalid: true,
    ask: false,
    reload: false,
  },
])("the shell checks $response", async ({ next, invalid, ask, reload }) => {
  const page = renderShell();
  const selection = selectionFrom(new URLSearchParams(location.search));
  const snapshot = {
    receipt: {
      scope: selection.scope,
      window: { from: "2025-01-01T00:00:00.000Z", to: "2025-01-02T00:00:00.000Z" },
      label: "Demo",
      generation: "fixture",
      publishedAt: "2025-01-02T00:00:00.000Z",
      refreshError: null,
      coverage: [
        { source: "read model", host: null, through: null, state: "unknown", detail: null },
      ],
    },
  };
  fetchSpy.mockResolvedValueOnce(
    Response.json(snapshot, { headers: { [revisionHeader]: "build-a" } })
  );
  const body = invalid
    ? { unexpected: true }
    : ask
      ? { id: "0194224e-0000-7000-8000-000000000001", status: "planning", elapsedMs: 0 }
      : snapshot;
  fetchSpy.mockResolvedValueOnce(
    Response.json(body, {
      headers: next === null ? undefined : { [revisionHeader]: next },
    })
  );
  const read = () =>
    readActivity(
      "/api/probe",
      z.strictObject({ receipt: receiptSchema }),
      selection,
      new AbortController().signal
    );
  await act(async () => {
    await read();
  });
  expect(page.queryByText(revisionNotice)).toBeNull();
  await act(async () => {
    const request = ask ? startAsk(selection, { question: "How many sessions ran?" }) : read();
    if (invalid) await expect(request).rejects.toThrow(/invalid/i);
    else await request;
  });
  expect(page.queryAllByText(revisionNotice).length).toBe(reload ? 1 : 0);
  if (reload) {
    const reloadPage = spyOn(location, "reload").mockImplementation(() => undefined);
    try {
      fireEvent.click(page.getByRole("button", { name: "Reload" }));
      expect(reloadPage).toHaveBeenCalledTimes(1);
    } finally {
      reloadPage.mockRestore();
    }
  }
});

// Fails if a proxy error or an unreadable body raises a reload notice or prevents checking progress again.
test.each([
  {
    problem: "a proxy HTML 502",
    status: 502,
    body: "<html><h1>Bad Gateway</h1></html>",
    tagged: false,
  },
  { problem: "an empty 504", status: 504, body: null, tagged: false },
  { problem: "a cut-off JSON body", status: 200, body: '{"status":', tagged: false },
  { problem: "a tagged cut-off JSON body", status: 200, body: '{"status":', tagged: true },
])("Ask keeps its retry after $problem", async ({ status, body, tagged }) => {
  const id = "0194224e-0000-7000-8000-000000000001";
  const headers = { [revisionHeader]: "build-a" };
  fetchSpy.mockResolvedValueOnce(
    Response.json({ id, status: "planning", elapsedMs: 0 }, { headers })
  );
  fetchSpy.mockResolvedValueOnce(
    new Response(body, { status, headers: tagged ? headers : undefined })
  );
  const retryStarted = Promise.withResolvers<void>();
  const retryResponse = Promise.withResolvers<Response>();
  fetchSpy.mockImplementationOnce(
    Object.assign(
      () => {
        retryStarted.resolve();
        return retryResponse.promise;
      },
      { preconnect: fetch.preconnect }
    )
  );
  const page = renderShell();
  fireEvent.click(page.getByRole("button", { name: "Ask" }));
  const drawer = within(await page.findByRole("dialog", { name: "Ask Activity" }));
  fireEvent.change(drawer.getByRole("textbox"), {
    target: { value: "How many issues are there?" },
  });
  fireEvent.click(drawer.getByRole("button", { name: "Ask" }));
  const outcome = await getConfig().asyncWrapper(() =>
    until(
      "the poll error to render",
      () => page.queryByText(revisionNotice) ?? page.queryAllByText("Progress unavailable.")[0]
    )
  );
  expect(outcome.textContent).toContain("Progress unavailable.");
  expect(page.queryByText(revisionNotice)).toBeNull();
  fireEvent.click(drawer.getByRole("button", { name: "Check progress" }));
  await retryStarted.promise;
  // The cancelled status can render before React flushes the poll's effect cleanup.
  await act(async () => {
    retryResponse.resolve(Response.json({ id, status: "cancelled", elapsedMs: 600 }, { headers }));
  });
  expect(drawer.getByRole("status").textContent).toBe("Question cancelled.");
  expect(fetchSpy).toHaveBeenCalledTimes(3);
  expect(page.queryByText(revisionNotice)).toBeNull();
});
