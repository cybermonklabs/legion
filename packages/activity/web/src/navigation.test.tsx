import { expect, mock, spyOn, test } from "bun:test";
import { resolve } from "node:path";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { registerDom } from "../test/dom";
import type { SurfaceDescriptor } from "./surface";

const { render, within } = await registerDom("http://activity.test/pulls");

// The browser build finds each view through this pattern in routes.tsx; Bun has no import.meta.glob.
const pattern = "./surfaces/*/index.tsx";
const routes = await Bun.file(resolve(import.meta.dir, "routes.tsx")).text();
const views: SurfaceDescriptor[] = [];
for (const path of new Bun.Glob(pattern).scanSync({ cwd: import.meta.dir })) {
  // Each view is found on disk at run time, and its React DOM parts load after the DOM registration.
  const view: { default: SurfaceDescriptor } = await import(resolve(import.meta.dir, path));
  views.push(view.default);
}
views.sort((a, b) => a.order - b.order);
mock.module("./routes", () => ({
  surfaces: views,
  resolveSurface: (path: string) =>
    views.find((view) => view.path === path) ??
    (path === "/" ? views.find((view) => view.path === "/timeline") : undefined),
}));
// The shell loads after the page registry is replaced.
const { App } = await import("./app");

// Fails if the Pull requests view is still registered, or if the shell lists views another way.
test("the navigation lists every registered view and no Pull requests tab", () => {
  expect(routes).toContain(`"${pattern}"`);
  const fetchSpy = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(() => new Promise<Response>(() => undefined), {
      preconnect: globalThis.fetch.preconnect,
    })
  );
  try {
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <App />
      </QueryClientProvider>
    );
    const page = within(document.body);
    const [rail] = page.getAllByRole("navigation", { name: "Activity views" });
    const labels = within(rail ?? expect.unreachable())
      .getAllByRole("link")
      .map((link) => link.textContent);
    expect(labels).toEqual(views.map((view) => view.label));
    expect(labels).toContain("Timeline");
    expect(labels).not.toContain("Pull requests");
    expect(views.map((view) => view.path)).not.toContain("/pulls");
    expect(page.getByRole("heading", { name: "Page not found" })).toBeDefined();
  } finally {
    fetchSpy.mockRestore();
  }
});
