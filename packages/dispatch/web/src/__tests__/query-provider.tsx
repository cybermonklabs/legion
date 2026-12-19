import { QueryClientProvider } from "@tanstack/react-query";
import { type RenderOptions, type RenderResult, render, renderHook } from "@testing-library/react";
import type { ReactElement, ReactNode } from "react";
import { DispatchQueryClient } from "../api/query-client";

/**
 * `render` with a query client around what it draws. Every Markdown surface reads what its text
 * cites - the issue keys it writes bare, the question map of its document, the item each id
 * prefix names (`useTextReferences`) - so a body needs a client wherever it is drawn, as it has
 * one everywhere in the app. Each render gets its own, as a fresh page does, and the wrapper is
 * the render's own, so a `rerender` keeps it. A wrapper the caller gives is kept, inside this
 * one; a client it provides there nests inside this one and wins. The render answers with the
 * client it made (`client`).
 */
export function renderWithQueries(
  ui: Parameters<typeof render>[0],
  options?: RenderOptions
): RenderResult & { client: DispatchQueryClient } {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const Given = options?.wrapper;
  const Wrapper = ({ children }: { children: ReactNode }): ReactElement => (
    <QueryClientProvider client={client}>
      {Given === undefined ? children : <Given>{children}</Given>}
    </QueryClientProvider>
  );
  return Object.assign(render(ui, { ...options, wrapper: Wrapper }), { client });
}

/** `useWrite` rendered over one app's queue, with alice signed in. */
export function renderOnQueue<T>(useWrite: () => T) {
  const client = new DispatchQueryClient({ defaultOptions: { mutations: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  return { client, hook: renderHook(useWrite, { wrapper }) };
}
