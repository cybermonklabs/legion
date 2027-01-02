import { expect } from "bun:test";
import type { Issue, IssueDetails, IssueSummary } from "@legion/contracts";
import type { QueryKey } from "@tanstack/react-query";
import { act, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import { DispatchQueryClient } from "../api/query-client";
import { afterFrameAndTasks } from "./frames";
import { panelOf } from "./list-picks";

export const issue: Issue = {
  advances: [],
  advances_revision: 0,
  assignee: "alice",
  blocked_by: [],
  needs: [],
  claim: null,
  closed_at: null,
  components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
  created_at: "2026-09-09T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  decisions_artifact_id: "",
  due_date: null,
  external_links: [],
  key: "CORE-1",
  labels: [],
  last_seq: 1,
  number: 1,
  parent: null,
  plan_artifact_id: "",
  primary_artifact_id: "artifact-1",
  priority: 1,
  priority_from: null,
  resolved_priority: null,
  project: "CORE",
  rank: "U",
  repo: null,
  resolved_repo: null,
  route: null,
  status: "todo",
  title: "Review the spec",
  updated_at: "2026-09-09T00:00:00Z",
  verification_artifact_id: "",
};

export const details: IssueDetails = {
  holder_state: null,
  last_seen: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
  takeable_at: null,
  ...issue,
  artifacts: [],
  children: [],
  design_gates: [],
  open_asks: [],
  progress: { tasks: null, children: null },
  referenced_by_count: null,
};

export const issueSummary: IssueSummary = {
  ...issue,
  open_asks: 0,
  progress: details.progress,
  route_holder: details.route_holder,
  route_status: details.route_status,
  route_status_reason: details.route_status_reason,
};

export function signedInHolding(
  ...cached: readonly (readonly [QueryKey, unknown])[]
): DispatchQueryClient {
  const client = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  for (const [queryKey, data] of cached) client.setQueryData(queryKey, data);
  return client;
}

export function bodies(patchIssue: { mock: { calls: unknown[][] } }): unknown[] {
  return patchIssue.mock.calls.map((call) => call[1]);
}

export function shownBy(element: Element): string {
  const words = element.cloneNode(true) as Element;
  for (const hidden of words.querySelectorAll('[aria-hidden="true"]')) hidden.remove();
  return words.textContent ?? "";
}

export function repoSuggestions(panel: HTMLElement): string[] {
  return within(panel)
    .getAllByRole("option")
    .map((option) => shownBy(option))
    .filter((label) => label !== "Inherit");
}

export async function pickIn(
  user: UserEvent,
  trigger: () => HTMLElement,
  name: string
): Promise<void> {
  if (trigger().getAttribute("aria-expanded") !== "true") await user.click(trigger());
  await user.click(await within(panelOf(trigger())).findByRole("option", { name }));
}

type PickWay = "with the mouse" | "with the arrows and Enter" | "with a letter on the closed list";

export const PICK_WAYS: PickWay[] = [
  "with the mouse",
  "with the arrows and Enter",
  "with a letter on the closed list",
];

export async function pickBy(
  way: PickWay,
  user: UserEvent,
  trigger: HTMLElement,
  name: string
): Promise<void> {
  if (way === "with the mouse") {
    await pickIn(user, () => trigger, name);
    return;
  }
  act(() => trigger.focus());
  await afterFrameAndTasks();
  if (way === "with a letter on the closed list") {
    await user.keyboard(name.charAt(0).toLowerCase());
    return;
  }
  await user.keyboard("{Enter}");
  await waitFor(() => expect(trigger).toHaveAttribute("aria-expanded", "true"));
  await afterFrameAndTasks();
  await user.keyboard("{ArrowDown}{Enter}");
}

export async function openChoices(user: UserEvent, trigger: HTMLElement): Promise<HTMLElement> {
  if (trigger.getAttribute("aria-expanded") !== "true") await user.click(trigger);
  await waitFor(() => expect(trigger).toHaveAttribute("aria-expanded", "true"));
  return panelOf(trigger);
}

export async function pickRepo(
  user: UserEvent,
  trigger: () => HTMLElement,
  repo: string
): Promise<void> {
  if (trigger().getAttribute("aria-expanded") !== "true") await user.click(trigger());
  const panel = within(panelOf(trigger()));
  const row = panel.queryByRole("option", { name: repo === "" ? "Inherit" : repo });
  if (row !== null) {
    await user.click(row);
    return;
  }
  await user.click(panel.getByRole("combobox"));
  await user.paste(repo);
  await user.click(panel.getByRole("option", { name: `Use "${repo}"` }));
}
