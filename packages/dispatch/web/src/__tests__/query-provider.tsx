import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type RenderOptions, type RenderResult, render, renderHook } from "@testing-library/react";
import type { ReactElement, ReactNode } from "react";

export function renderWithQueries(
  ui: Parameters<typeof render>[0],
  options?: RenderOptions
): RenderResult & { client: QueryClient } {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const Given = options?.wrapper;
  const Wrapper = ({ children }: { children: ReactNode }): ReactElement => (
    <QueryClientProvider client={client}>
      {Given === undefined ? children : <Given>{children}</Given>}
    </QueryClientProvider>
  );
  return Object.assign(render(ui, { ...options, wrapper: Wrapper }), { client });
}

export function renderOnQueue<T>(useWrite: () => T) {
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  return { client, hook: renderHook(useWrite, { wrapper }) };
}
