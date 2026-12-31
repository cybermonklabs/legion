import { QueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useState } from "react";
import { createPortal } from "react-dom";

import { Margin } from "../margin/Margin";
import { MarginProvider } from "../margin/margin-context";
import { issue } from "../margin/margin-fixture";
import { issueMarginCommentsKey } from "../margin/useMarginItems";
import { useDrawerPage } from "./drawer-page";
import {
  DETAILS_ATTRIBUTE,
  MarginSlotProvider,
  useFillMarginSlot,
  useMarginDrawer,
  useMarginDrawerState,
} from "./margin-slot";
import { PageButton } from "./PageButton";
import { CONTROL_LABELS } from "./page-words";

export function detailsDrawerClient(): QueryClient {
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  queryClient.setQueryData(["inbox"], []);
  queryClient.setQueryData(["asks", issue.key], []);
  queryClient.setQueryData(
    ["asks", issue.key, "document", issue.primary_artifact_id, "include-open"],
    []
  );
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(["comments", issue.key], []);
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), []);
  return queryClient;
}

export function DetailsDrawerToggle(): ReactNode {
  const drawer = useMarginDrawer();
  if (drawer === undefined) return null;
  return (
    <PageButton
      aria-expanded={drawer.open}
      data-dd-action-name="Issue details"
      data-testid="issue-details-control"
      {...{ [DETAILS_ATTRIBUTE]: "" }}
      onClick={() => {
        const opening = !drawer.open;
        if (opening) drawer.page?.leaveFocusOnNextOpen();
        drawer.setOpen(opening, "reader");
      }}
      onMouseDown={(event) => event.preventDefault()}
    >
      {CONTROL_LABELS.details}
    </PageButton>
  );
}

function NewPageDrawerPage(): null {
  useDrawerPage(issue);
  return null;
}

export function DetailsDrawerShell({ children }: { children: ReactNode }): ReactNode {
  const drawer = useMarginDrawerState(issue.key);
  return (
    <MarginProvider>
      <MarginSlotProvider drawer={drawer} drawsSlot>
        <NewPageDrawerPage />
        {children}
        <Margin />
      </MarginSlotProvider>
    </MarginProvider>
  );
}

export function DetailsDrawerPane({ children }: { children: ReactNode }): ReactNode {
  const [stage] = useState(() => document.createElement("div"));
  const attach = useCallback(
    (host: HTMLDivElement | null) => {
      if (host === null) return;
      host.append(stage);
      return () => {
        if (stage.parentElement === host) stage.remove();
      };
    },
    [stage]
  );
  const fill = useCallback(() => <div ref={attach} />, [attach]);
  useFillMarginSlot(fill);
  return createPortal(children, stage);
}
