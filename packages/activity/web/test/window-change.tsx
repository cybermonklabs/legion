import { afterAll } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import type { render as renderPage } from "@testing-library/react";
import type { Selection } from "../../shared/contract";
import { activityQueryClient } from "../src/query-client";
import type { SurfaceDescriptor } from "../src/surface";

/**
 * A page for the window-change tests: the page's own component in the app's own query client, and
 * a stubbed `fetch` that lists the reads the page sends and answers each with `answer`. A read that
 * the `hold` test matches waits until `release`. Install it after `registerDom`, which installs its
 * own globals.
 */
export function windowPage(
  render: typeof renderPage,
  surface: SurfaceDescriptor,
  answer: (url: URL) => Response | Promise<Response>
) {
  const sent: URL[] = [];
  const answered: URL[] = [];
  let holding: ((url: URL) => boolean) | undefined;
  const held: (() => void)[] = [];
  const realFetch = globalThis.fetch;
  globalThis.fetch = (async (input: RequestInfo | URL) => {
    const url = new URL(String(input), "http://activity.test");
    sent.push(url);
    if (holding?.(url)) {
      const { promise, resolve } = Promise.withResolvers<void>();
      held.push(resolve);
      await promise;
    }
    const response = await answer(url);
    answered.push(url);
    return response;
  }) as typeof fetch;
  afterAll(() => {
    globalThis.fetch = realFetch;
  });

  return {
    /** The reads the page sent, and those answered, in order. */
    sent,
    answered,
    /** Holds the answer of each read that `test` matches until `release`. */
    hold(test: (url: URL) => boolean) {
      holding = test;
    },
    release() {
      holding = undefined;
      for (const done of held.splice(0)) done();
    },
    /**
     * Draws the page for `selection` in a new query client. `change` draws the same page for
     * another selection, as the shell does when the address changes.
     */
    open(selection: Selection) {
      const client = activityQueryClient();
      const tree = (current: Selection) => (
        <QueryClientProvider client={client}>
          <surface.Component
            selection={current}
            queryParameters={new URLSearchParams()}
            setQueryParameters={() => undefined}
            setSelection={() => undefined}
            onWindowRead={() => undefined}
            ask={() => undefined}
          />
        </QueryClientProvider>
      );
      const view = render(tree(selection));
      return {
        container: view.container,
        change: (next: Selection) => view.rerender(tree(next)),
      };
    },
  };
}

/** The reads among `urls` for `path` whose `name` parameter is `value`. */
export function readsOf(urls: readonly URL[], path: string, name: string, value: string) {
  return urls.filter((url) => url.pathname === path && url.searchParams.get(name) === value);
}

/** Waits `ms`: long enough for a read the page should not send to show up. */
export function pause(ms: number) {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, ms);
  return promise;
}
