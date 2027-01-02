import { Button } from "@legion/design/ui";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import { type ReactNode, useRef, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { LIST_MORE_WORDS } from "../issue-page/details-leaves";
import { FILTER_ROW_ATTRIBUTE } from "../issue-page/identity-block";
import { type MarginDrawer, MarginSlotProvider } from "../issue-page/margin-slot";
import { IssueFootReferences } from "./IssueReferencedBy";
import { DETAILS, type Form, HEADER, ISSUE, newClient } from "./referenced-by-list-fixture";
import { referencedByWindow } from "./referenced-by-pages";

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
  const views = useRef<HTMLButtonElement>(null);
  const [pages] = useState(() => ({ window: referencedByWindow(), words: LIST_MORE_WORDS }));
  return (
    <>
      <div {...{ [FILTER_ROW_ATTRIBUTE]: "" }}>
        <div role="toolbar">
          <Button aria-pressed={!threads} variant="link">
            Conversation
          </Button>
          <Button aria-pressed={threads} ref={views} variant="link">
            Threads
          </Button>
        </div>
      </div>
      <IssueFootReferences
        handTo={() => views.current}
        issueKey={KEY}
        pages={form.page ? pages : undefined}
        shown={!threads}
      />
    </>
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

export const footPart = () => screen.getByTestId("issue-foot-references");

export const foot = () => within(footPart());

export const footControl = () => foot().getByRole("button", { name: /^Referenced by/u });

export const footList = () => foot().queryByRole("region", { name: "Referenced by" });
