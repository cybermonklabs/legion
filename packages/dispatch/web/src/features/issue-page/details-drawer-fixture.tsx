import { QueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useState } from "react";
import { createPortal } from "react-dom";
import { issueCommentsKey, issueQuery } from "../../api/queries";

import { Margin } from "../margin/Margin";
import { MarginProvider } from "../margin/margin-context";
import { issue } from "../margin/margin-fixture";
import { DrawerDock } from "./DrawerDock";
import { useDrawerPage } from "./drawer-page";
import { MarginSlotProvider, useFillMarginSlot, useMarginDrawerState } from "./margin-slot";

export function detailsDrawerClient(): QueryClient {
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  queryClient.setQueryData(issueQuery(issue.key, true).queryKey, issue);
  queryClient.setQueryData(["inbox"], []);
  queryClient.setQueryData(["asks", issue.key], []);
  queryClient.setQueryData(
    ["asks", issue.key, "document", issue.primary_artifact_id, "include-open"],
    []
  );
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(["comments", issue.key], []);
  queryClient.setQueryData(issueCommentsKey(issue.key), []);
  return queryClient;
}

function NewPageDrawerPage({ dock }: { dock: HTMLElement | null }): null {
  useDrawerPage(issue, dock);
  return null;
}

export function DetailsDrawerShell({
  children,
  docked = false,
}: {
  children: ReactNode;
  docked?: boolean;
}): ReactNode {
  const drawer = useMarginDrawerState(issue.key);
  const [dock, setDock] = useState<HTMLElement | null>(null);
  return (
    <MarginProvider>
      <MarginSlotProvider drawer={drawer} drawsSlot>
        <NewPageDrawerPage dock={dock} />
        {children}
        {docked ? <DrawerDock onDock={setDock} /> : null}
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
