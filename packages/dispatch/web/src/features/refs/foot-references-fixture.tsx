import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { type MarginDrawer, MarginSlotProvider } from "../issue-page/margin-slot";
import { ReferencesSlot } from "../issue-page/slots/references";
import { issue } from "../margin/margin-fixture";
import { IssueFootReferences } from "./IssueReferencedBy";
import { DETAILS, type Form, HEADER, ISSUE, newClient } from "./referenced-by-list-fixture";

const KEY = ISSUE.id;

export const PAGES = [
  ["the new page", DETAILS],
  ["today's page", HEADER],
] as const;

const CLOSED_DRAWER: MarginDrawer = {
  closedByReader: () => false,
  open: false,
  setOpen: () => {},
  setPage: () => {},
};

function Foot({ form, threads }: { form: Form; threads: boolean }): ReactNode {
  return form.page ? (
    <ReferencesSlot
      issue={{ ...issue, key: KEY }}
      route={{ key: KEY, kind: threads ? "threads" : "issue" }}
    />
  ) : (
    <IssueFootReferences issueKey={KEY} shown={!threads} />
  );
}

export function renderFoot(form: Form, client: QueryClient = newClient(), beside?: ReactNode) {
  const tree = (threads: boolean) => (
    <MemoryRouter initialEntries={[`/issues/${KEY}`]}>
      <QueryClientProvider client={client}>
        {beside}
        <MarginSlotProvider drawer={form.page ? CLOSED_DRAWER : undefined}>
          <Foot form={form} threads={threads} />
        </MarginSlotProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(false));
  return {
    client,
    onThreads: (threads: boolean) => view.rerender(tree(threads)),
    unmount: () => {
      view.unmount();
      client.clear();
    },
  };
}

export const foot = () => within(screen.getByTestId("issue-foot-references"));

export const footControl = () => foot().getByRole("button", { name: /^Referenced by/u });

export const footList = () => foot().queryByRole("region", { name: "Referenced by" });
