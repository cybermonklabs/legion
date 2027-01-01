import { afterEach, expect, spyOn, test } from "bun:test";
import { settled, until } from "@legion/test-fixtures/wait";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { BoundFunctions, queries } from "@testing-library/react";
import { createServer } from "vite";
import { z } from "zod";
import { receiptSchema, selectionFrom } from "../../shared/contract";
import {
  customWindowFormAttribute,
  customWindowInputs,
  customWindowOption,
  revisionHeader,
  windowControlAttribute,
  windowKey,
} from "../../shared/page-markers";
import { registerDom } from "../test/dom";
import { readActivity } from "./api";
import { createSurfaceRegistry } from "./routes";
import type { SurfaceDescriptor, SurfaceProps } from "./surface";
import { startAsk } from "./surfaces/ask/api";

const { act, fireEvent, getConfig, render, within } = await registerDom(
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
const probeRegistry = createSurfaceRegistry([probe]);
// React DOM needs the registered DOM before the shell loads.
const { App } = await import("./app");

const fetchSpy = spyOn(globalThis, "fetch");
const startAddress = `${location.pathname}${location.search}`;
afterEach(() => {
  fetchSpy.mockClear();
  history.replaceState(null, "", startAddress);
});

const experimentAddress =
  "/probe?experiment=exp-alpha&experiment=exp-beta&from=2025-01-01T00:00:00.000Z&to=2025-01-02T00:00:00.000Z";

function renderShell(registry = probeRegistry) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <App registry={registry} />
    </QueryClientProvider>
  );
  return within(document.body);
}

async function waitForClose(element: HTMLElement, what: string) {
  await getConfig().asyncWrapper(() => until(what, () => !element.isConnected));
}

async function waitForFocus(element: HTMLElement, what: string) {
  await getConfig().asyncWrapper(() => until(what, () => document.activeElement === element));
}

function headerAskButton() {
  const button = document.querySelector<HTMLButtonElement>("header button[aria-keyshortcuts]");
  if (!button) throw new Error("The shell header has no button with a keyboard shortcut.");
  return button;
}

function menuButton(page: BoundFunctions<typeof queries>) {
  const [header] = page.getAllByRole("banner");
  if (!header) throw new Error("The shell header is missing.");
  return within(header).getByRole("button");
}

async function askDialog(page: BoundFunctions<typeof queries>): Promise<HTMLElement> {
  return getConfig().asyncWrapper(() => until("the Ask dialog", () => page.queryByRole("dialog")));
}

async function closeWithEscape(dialog: HTMLElement) {
  await getConfig().asyncWrapper(() =>
    until("focus inside the dialog", () => dialog.contains(document.activeElement))
  );
  fireEvent.keyDown(document.activeElement ?? dialog, { key: "Escape" });
  await waitForClose(dialog, "Escape to close the dialog");
}

test("the window markers let a reader submit exact UTC bounds", async () => {
  history.replaceState(null, "", "?hours=24");
  renderShell();
  const select = document.querySelector<HTMLSelectElement>(`[${windowControlAttribute}]`);
  if (!select) throw new Error("The shell did not mark its window control.");
  fireEvent.change(select, { target: { value: customWindowOption } });
  const form: HTMLFormElement = await getConfig().asyncWrapper(() =>
    until("the marked custom window form", () =>
      document.querySelector<HTMLFormElement>(`form[${customWindowFormAttribute}]`)
    )
  );
  const from = form.elements.namedItem(customWindowInputs.from);
  const to = form.elements.namedItem(customWindowInputs.to);
  if (!(from instanceof HTMLInputElement) || !(to instanceof HTMLInputElement)) {
    throw new Error("The custom window form is missing a named bound.");
  }

  const before = location.search;
  fireEvent.change(from, { target: { value: "2025-02-02T10:15" } });
  fireEvent.change(to, { target: { value: "2025-02-01T03:40" } });
  fireEvent.submit(form);
  expect(within(form).queryAllByRole("alert")).toHaveLength(1);
  expect(location.search).toBe(before);

  fireEvent.change(from, { target: { value: "2025-02-01T03:35" } });
  fireEvent.submit(form);
  expect(selectionFrom(new URLSearchParams(location.search)).window).toEqual({
    from: "2025-02-01T03:35:00.000Z",
    to: "2025-02-01T03:40:00.000Z",
  });
  await waitForClose(form, "the custom window form to close");
});

function drawerSelection(dialog: HTMLElement) {
  const [scope] = within(dialog).getAllByRole("definition");
  return scope?.textContent?.match(/[\w]+(?:-[\w]+)+/g);
}

test("the header Ask button opens the drawer on the page selection", async () => {
  const page = renderShell();
  const button = headerAskButton();
  expect(button.getAttribute("aria-keyshortcuts")).toBe("Control+K Meta+K");
  expect(page.queryByRole("dialog")).toBeNull();
  fireEvent.click(button);
  const dialog = await askDialog(page);
  expect(drawerSelection(dialog)).toEqual(["DEMO-3", "DEMO-11"]);
  expect(fetchSpy).not.toHaveBeenCalled();
  await closeWithEscape(dialog);
});

test.each([
  { name: "Ctrl+K", key: { ctrlKey: true } },
  { name: "Cmd+K", key: { metaKey: true } },
])("$name opens the drawer on the page selection", async ({ key }) => {
  const page = renderShell();
  expect(fireEvent.keyDown(document.body, { key: "k", ...key })).toBe(false);
  const dialog = await askDialog(page);
  expect(drawerSelection(dialog)).toEqual(["DEMO-3", "DEMO-11"]);
  await closeWithEscape(dialog);
});

test("K without Ctrl or Cmd does not open the drawer", () => {
  const page = renderShell();
  expect(fireEvent.keyDown(document.body, { key: "k" })).toBe(true);
  expect(page.queryByRole("dialog")).toBeNull();
});

test("a page's ask call opens the drawer with the page's selection and question", async () => {
  const page = renderShell();
  fireEvent.click(within(page.getByRole("main")).getByRole("button"));
  const dialog = await askDialog(page);
  expect(drawerSelection(dialog)).toEqual(["DEMO-7"]);
  await within(dialog).findByDisplayValue("What happened on DEMO-7?");
  expect(fetchSpy).not.toHaveBeenCalled();
  await closeWithEscape(dialog);
});

test("Ctrl+K in an open drawer keeps the drawer on its request", async () => {
  const page = renderShell();
  fireEvent.click(within(page.getByRole("main")).getByRole("button"));
  const dialog = await askDialog(page);
  const composer = await within(dialog).findByDisplayValue("What happened on DEMO-7?");
  expect(fireEvent.keyDown(composer, { key: "k", ctrlKey: true })).toBe(false);
  expect(drawerSelection(dialog)).toEqual(["DEMO-7"]);
  await closeWithEscape(dialog);
});

test("closing the drawer returns focus to the header Ask button", async () => {
  const page = renderShell();
  const button = headerAskButton();
  button.focus();
  fireEvent.click(button);
  const dialog = await askDialog(page);
  await closeWithEscape(dialog);
  await waitForFocus(button, "focus to return to the header button");
});

/** Opens the navigation drawer and verifies that its Close button takes focus. */
async function openNavigation(registry = probeRegistry) {
  const page = renderShell(registry);
  const menu = menuButton(page);
  fireEvent.click(menu);
  const element: HTMLElement = await getConfig().asyncWrapper(() =>
    until("the navigation drawer", () => page.queryByRole("dialog"))
  );
  const drawer = within(element);
  const close = drawer
    .getAllByRole("button")
    .find((button) => !button.hasAttribute("aria-keyshortcuts"));
  if (!close) throw new Error("The navigation drawer has no Close button.");
  await waitForFocus(close, "focus on the navigation drawer's Close button");
  return { page, menu, close, element, drawer };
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
  await settled("the focus guard frame", frame.promise);
}

test("Menu opens the navigation drawer with the pages and Ask", async () => {
  const { menu, close, element, drawer } = await openNavigation();
  expect(menu.getAttribute("aria-expanded")).toBe("true");
  expect(drawer.getAllByRole("link", { current: "page" })).toHaveLength(1);
  expect(
    drawer.getAllByRole("button").filter((button) => button.hasAttribute("aria-keyshortcuts"))
  ).toHaveLength(1);
  fireEvent.click(close);
  await waitForClose(element, "the navigation drawer to close");
  await waitForFocus(menu, "focus to return to Menu");
});

test.each(["Escape", "an outside press", "Close"])(
  "%s closes the navigation drawer and focuses Menu",
  async (how) => {
    const { page, menu, close, element } = await openNavigation();
    const address = `${location.pathname}${location.search}`;
    if (how === "Escape") fireEvent.keyDown(close, { key: "Escape" });
    else if (how === "Close") fireEvent.click(close);
    else {
      fireEvent.pointerDown(document.body);
      fireEvent.mouseDown(document.body);
      fireEvent.click(document.body);
    }
    await waitForClose(element, `${how} to close the navigation drawer`);
    expect(page.queryAllByRole("dialog", { hidden: true })).toHaveLength(0);
    expect(menu.getAttribute("aria-expanded")).toBe("false");
    await waitForFocus(menu, `${how} to return focus to Menu`);
    expect(`${location.pathname}${location.search}`).toBe(address);
  }
);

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
  await closeWithEscape(element);
});

test("a page link in the navigation drawer closes it", async () => {
  const { element, drawer } = await openNavigation();
  fireEvent.click(drawer.getByRole("link", { current: "page" }));
  await waitForClose(element, "the page link to close the navigation drawer");
});

test.each([
  { how: "Ask in the drawer", key: undefined },
  { how: "Ctrl+K", key: { ctrlKey: true } },
  { how: "Cmd+K", key: { metaKey: true } },
])("$how hands the navigation drawer over to Ask on the page selection", async ({ key }) => {
  const { page, menu, element } = await openNavigation();
  if (key) {
    const focused = document.activeElement ?? document.body;
    expect(fireEvent.keyDown(focused, { key: "k", ...key })).toBe(false);
  } else {
    const button = element.querySelector<HTMLButtonElement>("button[aria-keyshortcuts]");
    if (!button) throw new Error("The navigation drawer has no button with a keyboard shortcut.");
    fireEvent.click(button);
  }
  await waitForClose(element, "the navigation drawer to close before handing off to Ask");
  const dialog = await askDialog(page);
  expect(menu.getAttribute("aria-expanded")).toBe("false");
  expect(drawerSelection(dialog)).toEqual(["DEMO-3", "DEMO-11"]);
  await closeWithEscape(dialog);
  await waitForFocus(menu, "focus to return from Ask to Menu");
});

test("Menu is out of reach while Ask is open", async () => {
  const page = renderShell();
  const menu = menuButton(page);
  fireEvent.click(headerAskButton());
  const dialog = await askDialog(page);
  expect(menu.closest("[inert], [aria-hidden='true']") !== null).toBe(true);
  await closeWithEscape(dialog);
});

test("widening from 1279 px to 1280 px closes the drawer and focuses the current rail link", async () => {
  const viewport = { width: window.innerWidth, height: window.innerHeight };
  setViewport(1279);
  try {
    const registry = createSurfaceRegistry([
      { ...probe, path: "/other", label: "Other fixture", order: 0 },
      probe,
    ]);
    const { page, menu, element } = await openNavigation(registry);
    const rail = page.getByRole("complementary", { hidden: true });
    const currentLink = within(rail).getByRole("link", { current: "page", hidden: true });
    setViewport(1280);
    await waitForClose(element, "widening to close the navigation drawer");
    expect(menu.getAttribute("aria-expanded")).toBe("false");
    await waitForFocus(currentLink, "focus on the current rail link");
  } finally {
    setViewport(viewport.width, viewport.height);
  }
});

test("widening on an unknown address moves focus into the visible rail", async () => {
  const viewport = { width: window.innerWidth, height: window.innerHeight };
  history.replaceState(null, "", "/unknown?hours=24");
  setViewport(1279);
  try {
    const { page, element } = await openNavigation();
    expect(within(element).queryByRole("link", { current: "page" })).toBeNull();
    setViewport(1280);
    await waitForClose(element, "widening to close the navigation drawer");
    const rail = page.getByRole("complementary");
    await getConfig().asyncWrapper(() =>
      until("focus on a visible rail link", () =>
        within(rail)
          .getAllByRole("link")
          .some((link) => link === document.activeElement)
      )
    );
  } finally {
    setViewport(viewport.width, viewport.height);
  }
});

function setViewport(width: number, height = 800) {
  const happyDOM: { setViewport(size: { width: number; height: number }): void } = Reflect.get(
    window,
    "happyDOM"
  );
  act(() => happyDOM.setViewport({ width, height }));
}

// Vite expands the import.meta.glob of browserSurfaceRegistry (routes.tsx), as the browser build
// does, and its module graph names the surface modules the glob found. Bun then imports them and
// takes their default export, as the glob's `import: "default"` does: running every surface's
// module graph through Vite's own loader took most of this row's time.
test("at 1280 px the rail links every registered surface in order", async () => {
  const vite = await createServer({
    root: `${import.meta.dir}/..`,
    configFile: false,
    optimizeDeps: { noDiscovery: true },
    server: { middlewareMode: true, watch: null, hmr: false, ws: false },
  });
  let found: string[];
  try {
    await vite.transformRequest("/src/routes.tsx");
    const routes = await vite.moduleGraph.getModuleByUrl("/src/routes.tsx");
    found = [...(routes?.importedModules ?? [])].flatMap(({ file }) => (file ? [file] : []));
  } finally {
    await vite.close();
  }
  expect(found.length).toBeGreaterThan(0);
  const registry = createSurfaceRegistry(
    await Promise.all(
      found.map(async (file) => {
        // Each file is a surface's index.tsx, whose default export is its SurfaceDescriptor.
        const surface: { default: SurfaceDescriptor } = await import(file);
        return surface.default;
      })
    )
  );
  const expected = [...registry.surfaces].sort((a, b) => a.order - b.order).map(({ path }) => path);
  expect(expected.length).toBe(found.length);

  const viewport = { width: window.innerWidth, height: window.innerHeight };
  setViewport(1280);
  try {
    history.replaceState(null, "", "/?hours=0");
    const page = renderShell(registry);
    const rail = page.getByRole("complementary");
    const navigation = within(rail).queryByRole("navigation");
    const links = navigation ? within(navigation).queryAllByRole("link") : [];
    expect(
      links.map((link) => new URL(link.getAttribute("href") ?? "", location.href).pathname)
    ).toEqual(expected);
  } finally {
    setViewport(viewport.width, viewport.height);
  }
});

test("the header Ask button opens the drawer on the experiment selection", async () => {
  history.replaceState(null, "", experimentAddress);
  const page = renderShell();
  fireEvent.click(headerAskButton());
  const dialog = await askDialog(page);
  expect(drawerSelection(dialog)).toEqual(["exp-alpha", "exp-beta"]);
  await closeWithEscape(dialog);
});

test("Ctrl+K opens the drawer on the experiment selection", async () => {
  history.replaceState(null, "", experimentAddress);
  const page = renderShell();
  expect(fireEvent.keyDown(document.body, { key: "k", ctrlKey: true })).toBe(false);
  const dialog = await askDialog(page);
  expect(drawerSelection(dialog)).toEqual(["exp-alpha", "exp-beta"]);
  await closeWithEscape(dialog);
});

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
      new AbortController().signal,
      {},
      { role: "first", attempt: 1, window: windowKey(selection.window) }
    );
  await act(async () => {
    await read();
  });
  expect(page.queryAllByRole("status")).toHaveLength(0);
  await act(async () => {
    const request = ask ? startAsk(selection, { question: "How many sessions ran?" }) : read();
    if (invalid) await expect(request).rejects.toThrow();
    else await request;
  });
  const statuses = page.queryAllByRole("status");
  expect(statuses).toHaveLength(reload ? 1 : 0);
  if (reload) {
    const reloadPage = spyOn(location, "reload").mockImplementation(() => undefined);
    try {
      const [status] = statuses;
      if (!status) throw new Error("The shell did not announce that it needs to be reloaded.");
      fireEvent.click(within(status).getByRole("button"));
      expect(reloadPage).toHaveBeenCalledTimes(1);
    } finally {
      reloadPage.mockRestore();
    }
  }
});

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
  fireEvent.click(headerAskButton());
  const dialog = await askDialog(page);
  const drawer = within(dialog);
  const composer = drawer.getByRole("textbox");
  const form = composer.closest("form");
  const submit = form?.querySelector<HTMLButtonElement>('button[type="submit"]');
  if (!form || !submit) throw new Error("The Ask dialog has no submit button.");
  const question = "How many issues are there?";
  fireEvent.change(composer, { target: { value: question } });
  fireEvent.click(submit);
  await getConfig().asyncWrapper(() =>
    until("the poll error alert", () => drawer.queryByRole("alert") !== null)
  );
  expect(submit.getAttribute("aria-busy")).toBe("true");
  const [retry, cancel] = within(form)
    .getAllByRole("button")
    .filter((button) => button !== submit);
  if (!retry || !cancel) throw new Error("Ask did not offer a retry and a cancellation.");
  fireEvent.click(retry);
  await settled("the retry request", retryStarted.promise);
  expect(fetchSpy.mock.calls[2]?.[0]).toBe(fetchSpy.mock.calls[1]?.[0]);
  expect(document.activeElement === cancel).toBe(true);
  await act(async () => {
    retryResponse.resolve(Response.json({ id, status: "cancelled", elapsedMs: 600 }, { headers }));
  });
  expect(cancel.isConnected).toBe(false);
  expect(submit.getAttribute("aria-busy")).toBeNull();
  expect(document.activeElement === submit).toBe(true);
  expect(within(form).getByDisplayValue(question) === composer).toBe(true);
  expect(drawer.queryAllByRole("alert")).toHaveLength(0);
  expect(fetchSpy).toHaveBeenCalledTimes(3);
  expect(
    page.queryAllByRole("status", { hidden: true }).every((status) => dialog.contains(status))
  ).toBe(true);
  await closeWithEscape(dialog);
});
