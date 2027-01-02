import { spyOn } from "bun:test";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type RenderResult, render } from "@testing-library/react";
import type { ReactNode } from "react";
import { createPath, type Navigator, Router } from "react-router-dom";
import { api } from "../../../api/client";
import { KeymapProvider } from "../../../components/KeymapProvider";
import { KEY } from "../../decision-card/decision-fixture";
import { MarginProvider } from "../../margin/margin-context";
import { ReferenceNamesProvider } from "../../refs/reference-names";
import { decisionsRead } from "../issue-read-fixtures";
import { FollowingReaderActsProvider } from "../reader-acts";
import { timelineRead } from "../timeline/timeline-fixture";

const NO_NAVIGATION: Navigator = {
  createHref: (to) => (typeof to === "string" ? to : createPath(to)),
  go: () => {},
  push: () => {},
  replace: () => {},
};

export function AppProviders({
  children,
  client,
}: {
  readonly children: ReactNode;
  readonly client: QueryClient;
}): ReactNode {
  return (
    <QueryClientProvider client={client}>
      <KeymapProvider>
        <MarginProvider>
          <FollowingReaderActsProvider>
            <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
          </FollowingReaderActsProvider>
        </MarginProvider>
      </KeymapProvider>
    </QueryClientProvider>
  );
}

export function renderAtBrowserEntry(
  address: string,
  children: ReactNode
): RenderResult & { readonly follow: (to: string) => void } {
  const draw = (at: string): ReactNode => (
    <Router location={at} navigator={NO_NAVIGATION}>
      {children}
    </Router>
  );
  const view = render(draw(address));
  return { ...view, follow: (to) => view.rerender(draw(to)) };
}

export function stubReads({ results = true } = {}): { mockRestore(): void }[] {
  return [
    spyOn(api, "getIssueCoverage").mockResolvedValue({
      gaps: [],
      has_plan: false,
      issue: KEY,
      requirements: [],
      spec_artifact_id: "",
    }),
    spyOn(api, "getIssueDecisions").mockResolvedValue(decisionsRead([])),
    ...(results
      ? [
          spyOn(api, "getIssueResults").mockResolvedValue({
            checks: [],
            issue: KEY,
            verification_artifact_id: "",
          }),
        ]
      : []),
    spyOn(api, "getIssueReferences").mockResolvedValue({ members: [], truncated: false }),
    spyOn(api, "listIssueAsks").mockResolvedValue([]),
    spyOn(api, "listComments").mockResolvedValue([]),
    spyOn(api, "listIssueMessages").mockResolvedValue([]),
    spyOn(api, "getArtifactBlocks").mockResolvedValue([]),
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" }),
    spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] }),
    spyOn(api, "listSteps").mockResolvedValue({ issue: KEY, tasks: [] }),
    spyOn(api, "getIssueTimeline").mockResolvedValue(timelineRead()),
    spyOn(api, "getIssueMilestones").mockResolvedValue([]),
  ];
}
