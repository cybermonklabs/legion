import { afterAll, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { Selection } from "../../../../shared/contract";
import { pullsExperimentEmpty } from "../../../../shared/page-markers";
import { registerDom } from "../../../test/dom";
import { readAddress } from "../../address";

const { render } = await registerDom("http://activity.test/pulls?experiment=exp-alpha&hours=168");
// React DOM checks for a document when it loads, so the surfaces load after the registration.
const surface = (await import("./index")).default;
const experimentPage = (await import("../experiment/index")).default;
// The DOM registration installs its own globals, so the stub goes in after it.
const reads: string[] = [];
const realFetch = globalThis.fetch;
globalThis.fetch = (async (input: RequestInfo | URL) => {
  reads.push(String(input));
  return new Response("{}", { status: 500 });
}) as typeof fetch;
afterAll(() => {
  globalThis.fetch = realFetch;
});

const selection: Selection = {
  scope: { kind: "experiments", ids: ["exp-alpha"] },
  window: { hours: 168 },
};

// Fails if the page says that no record links a pull request to an experiment, which Experiment
// contradicts by listing the merges of the experiment's repositories, or if it does not send the
// reader to the Experiment page, by that page's own path and label, on the same selection.
test("an experiment selection sends the reader to Experiment's merged pull requests", () => {
  const { container } = render(
    <QueryClientProvider client={new QueryClient()}>
      <surface.Component
        selection={selection}
        queryParameters={new URLSearchParams()}
        setQueryParameters={() => undefined}
        setSelection={() => undefined}
        onWindowRead={() => undefined}
        ask={() => undefined}
      />
    </QueryClientProvider>
  );
  const [name, value] = Object.entries(pullsExperimentEmpty)[0] ?? expect.unreachable();
  expect(Boolean(container.querySelector(`[${name}="${value}"]`))).toBe(true);
  const link = [...container.querySelectorAll("a")].find(
    (anchor) => new URL(anchor.href, location.origin).pathname === experimentPage.path
  );
  expect(link?.parentElement?.textContent?.trim()).toBe(
    "Experiment lists the pull requests merged in the repositories of the selected experiments."
  );
  const href = new URL(link?.getAttribute("href") ?? expect.unreachable(), "http://activity.test");
  expect(href.pathname).toBe(experimentPage.path);
  const address = readAddress(href.pathname, href.search, experimentPage.queryParameters);
  expect(address.selection).toEqual(selection);
  expect(reads).toEqual([]);
});
