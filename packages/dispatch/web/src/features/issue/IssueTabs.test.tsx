import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation, useNavigate } from "react-router-dom";

import { buildIssuePath } from "../refs/page-routes";
import { IssueTabs } from "./IssueTabs";

function TabsHarness() {
  const location = useLocation();
  const navigate = useNavigate();
  return (
    <>
      <IssueTabs
        activeTab="spec"
        artifactCount={0}
        issueKey="CORE-1"
        onBeforeTabChange={() => {}}
        onSelect={(kind) => navigate(buildIssuePath({ key: "CORE-1", kind }))}
      />
      <output data-testid="location">{location.pathname}</output>
    </>
  );
}

test("the tab row holds no Spec, Verification, Plan or Decisions tab, and each tab opens its own address", async () => {
  const user = userEvent.setup();
  const view = render(
    <MemoryRouter initialEntries={["/issues/CORE-1/spec"]}>
      <QueryClientProvider client={new QueryClient()}>
        <TabsHarness />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    expect(screen.getAllByRole("tab").map((tab) => tab.textContent)).toEqual([
      "Dashboard",
      "Conversation",
      "Children",
      "Artifacts",
      "Activity",
      "Collaborators",
    ]);
    expect(screen.getByRole("tab", { selected: true }).textContent).toBe("Conversation");
    await user.click(screen.getByRole("tab", { name: "Artifacts" }));
    expect(screen.getByTestId("location").textContent).toBe("/issues/CORE-1/artifacts");
    await user.click(screen.getByRole("tab", { name: "Activity" }));
    expect(screen.getByTestId("location").textContent).toBe("/issues/CORE-1/activity");
    await user.click(screen.getByRole("tab", { name: "Collaborators" }));
    expect(screen.getByTestId("location").textContent).toBe("/issues/CORE-1/collaborators");
  } finally {
    view.unmount();
  }
});

test("IssueTabs counts the issue's uploaded artifacts on the Artifacts tab", () => {
  const view = render(
    <MemoryRouter initialEntries={["/issues/CORE-1/spec"]}>
      <QueryClientProvider client={new QueryClient()}>
        <IssueTabs
          activeTab="spec"
          artifactCount={2}
          issueKey="CORE-1"
          onBeforeTabChange={() => {}}
          onSelect={() => {}}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    expect(screen.getByRole("tab", { name: "Artifacts 2" })).not.toBeNull();
  } finally {
    view.unmount();
  }
});
