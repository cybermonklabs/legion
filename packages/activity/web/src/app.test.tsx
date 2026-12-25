import { afterEach, expect, mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { registerDom } from "../test/dom";
import type { SurfaceDescriptor, SurfaceProps } from "./surface";

const { fireEvent, render, waitFor, within } = await registerDom(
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
  "/probe?experiment=exp-1&from=2025-01-01T00:00:00.000Z&to=2025-01-02T00:00:00.000Z";
const experimentNote = "Ask reads issue scopes. Select issues or a project to ask a question.";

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

// Fails if the header button opens Ask on an experiment selection, or does not say why it cannot.
test("on an experiment selection, the header Ask button says why it does not open", () => {
  history.replaceState(null, "", experimentAddress);
  const page = renderShell();
  const button = page.getByRole("button", { name: "Ask" });
  fireEvent.click(button);
  expect(page.queryAllByRole("dialog")).toHaveLength(0);
  expect(button.getAttribute("aria-disabled")).toBe("true");
  const reasons = (button.getAttribute("aria-describedby") ?? "")
    .split(" ")
    .map((id) => document.getElementById(id)?.textContent);
  expect(reasons).toContain(experimentNote);
});

// Fails if Ctrl+K opens Ask on an experiment selection, or keeps the key from the browser.
test("on an experiment selection, Ctrl+K does nothing", () => {
  history.replaceState(null, "", experimentAddress);
  const page = renderShell();
  expect(fireEvent.keyDown(document.body, { key: "k", ctrlKey: true })).toBe(true);
  expect(page.queryAllByRole("dialog")).toHaveLength(0);
});
