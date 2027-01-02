import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createElement } from "react";
import type { Scope } from "../../../../shared/contract";
import { registerDom } from "../../../test/dom";

const { fireEvent, render, waitFor, within } = await registerDom("http://activity.test/");
// React DOM checks for a document when it loads, so the chooser loads after the DOM.
const { ExperimentScopeChoice } = await import("./scope-choice");

const window = { from: "2026-12-20T00:00:00.000Z", to: "2026-12-27T00:00:00.000Z" };
const collection = {
  items: [
    { label: "experiment:wren-two", experiment: "wren-two", sessions: 3, sessions_unknown: null },
  ],
  total: 1,
  total_unknown: null,
  limit: 50,
  offset: 0,
  window,
};

function show(scope: Scope) {
  const asked: URL[] = [];
  const chosen: Scope[] = [];
  const spy = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(
      async (input: string | URL | Request) => {
        asked.push(new URL(String(input), location.href));
        return Response.json(collection);
      },
      { preconnect: globalThis.fetch.preconnect }
    )
  );
  const view = render(
    createElement(
      QueryClientProvider,
      { client: new QueryClient({ defaultOptions: { queries: { retry: false } } }) },
      createElement(ExperimentScopeChoice, {
        scope,
        window,
        choose: (next) => chosen.push(next),
      })
    )
  );
  return { asked, chosen, view, [Symbol.dispose]: () => spy.mockRestore() };
}

test("a scope that names a project lists that project's experiments, and choosing one gives its label scope", async () => {
  using shown = show({ kind: "project", project: "WREN" });
  const page = within(shown.view.container);
  const button = await page.findByRole("button", { name: "experiment:wren-two" });
  expect(page.getByText("3 sessions")).not.toBeNull();
  fireEvent.click(button);
  shown.view.unmount();
  expect(shown.asked.map(({ pathname, search }) => `${pathname}${search}`)).toEqual([
    `/api/v2/projects/WREN/activity/experiments?${new URLSearchParams({ ...window, limit: "50", offset: "0" })}`,
  ]);
  expect(shown.chosen).toEqual([{ kind: "label", project: "WREN", label: "experiment:wren-two" }]);
});

test("a scope with no project asks for one, refuses what is not a project key, and then lists its experiments", async () => {
  using shown = show({ kind: "all" });
  const page = within(shown.view.container);
  const box = page.getByLabelText(/Project whose experiment labels/);
  fireEvent.change(box, { target: { value: "not a key" } });
  fireEvent.click(page.getByRole("button", { name: "List" }));
  expect(page.getByRole("alert").textContent).toBe("Give a project key, such as CORE.");
  expect(shown.asked).toEqual([]);
  fireEvent.change(box, { target: { value: "wren" } });
  fireEvent.keyDown(box, { key: "Enter" });
  await waitFor(() => expect(shown.asked).toHaveLength(1));
  shown.view.unmount();
  expect(shown.asked[0]?.pathname).toBe("/api/v2/projects/WREN/activity/experiments");
});
