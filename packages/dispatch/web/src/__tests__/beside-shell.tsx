import { expect } from "bun:test";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type RenderResult, render, screen, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { KeymapProvider } from "../features/shell/KeymapProvider";
import { PendingWritesIndicator } from "../features/writes/PendingWritesIndicator";

/** `node` drawn as a page draws it: under the router (at `initialEntries`, else `/`), `client` and
 *  the page's key registry, through which Escape reaches an open dialog (`KeymapProvider`,
 *  `useDialog`). With `shell`, the shell's Pending changes (`PendingWritesIndicator`) is drawn
 *  beside it, and `leave` takes `node` away, as leaving its page does, with the shell still
 *  drawn. */
export function renderBesideShell(
  node: ReactNode,
  client: QueryClient,
  {
    initialEntries,
    shell = false,
  }: { readonly initialEntries?: readonly string[]; readonly shell?: boolean } = {}
): { readonly leave: () => void; readonly view: RenderResult } {
  const entries = initialEntries === undefined ? undefined : [...initialEntries];
  const page = (drawn: boolean) => (
    <MemoryRouter initialEntries={entries}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          {drawn ? node : null}
          {shell ? <PendingWritesIndicator /> : null}
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(page(true));
  return { leave: () => view.rerender(page(false)), view };
}

/** That the shell's Pending changes keeps the write `line` names - a refused or stopped write's
 *  `Not saved: …` - with Retry and Discard. Answers the region, for a row that reads more of it. */
export function expectKeptInPendingChanges(line: string): HTMLElement {
  const pending = screen.getByRole("region", { name: "Pending changes" });
  expect(pending, "Pending changes keeps no such write").toHaveTextContent(line);
  expect(within(pending).getByRole("button", { name: "Retry" })).toBeEnabled();
  expect(within(pending).getByRole("button", { name: "Discard" })).toBeEnabled();
  return pending;
}
