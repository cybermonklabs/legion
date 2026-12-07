import { agentRow, listedSession, setLiveSessions } from "./agents";
import { boxesApart } from "./layout";
import { expect, type Locator, type Page } from "./test";
import { centerOf, type Point } from "./touch";

interface WorkspaceAgent {
  id: string;
  name: string;
}

export async function seedWorkspaceAgents(count: number): Promise<WorkspaceAgent[]> {
  const agents = Array.from({ length: count }, (_, index) => ({
    id: `01a0e502-4848-7473-acc5-${String(index + 1).padStart(12, "0")}`,
    name: `Workspace ${index + 1}`,
  }));
  await setLiveSessions(agents.map(({ id, name }) => listedSession(id, name)));
  return agents;
}

export function liveAddress(left: WorkspaceAgent, right?: WorkspaceAgent): string {
  return `/agents/${left.id}/live${right === undefined ? "" : `?beside=${right.id}`}`;
}

export function openColumn(page: Page): Locator {
  return page.getByRole("complementary", { exact: true, name: "Open agents" });
}

export function openRows(container: Locator): Locator {
  return container
    .getByRole("list", { exact: true, name: "Open agents" })
    .getByTestId("open-agent-row");
}

export function openRow(container: Locator, agent: WorkspaceAgent): Locator {
  return openRows(container).and(container.locator(`[data-open-agent="${agent.id}"]`));
}

export async function expectOrder(container: Locator, agents: readonly WorkspaceAgent[]) {
  if (agents.length === 0) {
    await expect(container.getByRole("list", { exact: true, name: "Open agents" })).toBeVisible();
  }
  await expect
    .poll(() =>
      openRows(container).evaluateAll((rows) =>
        rows.map((row) => row.getAttribute("data-open-agent"))
      )
    )
    .toEqual(agents.map(({ id }) => id));
}

export function agentLink(container: Locator, agent: WorkspaceAgent): Locator {
  return container.getByRole("link", { exact: true, name: agent.name });
}

export function openAtSide(container: Locator, agent: WorkspaceAgent): Locator {
  return openRow(container, agent).getByRole("button", {
    exact: true,
    name: `Open ${agent.name} to the side`,
  });
}

export function rowHandle(container: Locator, agent: WorkspaceAgent): Locator {
  return openRow(container, agent).getByRole("button", {
    exact: true,
    name: `Drag to reorder ${agent.name}`,
  });
}

export function pane(page: Page, side: "left" | "right"): Locator {
  return page.getByRole("region", {
    exact: true,
    name: side === "left" ? "Left pane" : "Right pane",
  });
}

export async function expectPane(view: Locator, agent: WorkspaceAgent) {
  await expect(view).toHaveAttribute("data-session-id", agent.id);
  const header = view.getByTestId("agent-view-header");
  await expect(header.getByText(agent.name, { exact: true })).toBeVisible();
}

export function composer(view: Locator): Locator {
  return view.getByTestId("agent-composer").locator("textarea");
}

export function navigation(page: Page): Locator {
  return page.getByRole("navigation", { exact: true, name: "Navigation" });
}

export async function visitAgents(page: Page) {
  await navigation(page)
    .getByRole("link", { name: /^Agents(?: |$)/ })
    .click();
  await expect(page).toHaveURL(/\/agents$/);
}

export async function openFromAgents(page: Page, agent: WorkspaceAgent) {
  const row = agentRow(page, agent.id);
  await expect(row).toBeVisible();
  await row
    .getByRole("link", { exact: true, name: `Open live conversation with ${agent.name}` })
    .click();
}

export function paneDivider(page: Page): Locator {
  return page.getByRole("separator", { exact: true, name: "Resize agent panes" });
}

/** Presses the pointer on `from`'s centre and moves it to `to`, where the drag holds until the
 *  caller calls the release this answers, so a row can read what the page draws while a drag
 *  hovers. A move that fails releases the pointer before it throws. */
export async function holdDrag(page: Page, from: Locator, to: Point): Promise<() => Promise<void>> {
  await from.scrollIntoViewIfNeeded();
  const start = await centerOf(from);
  await page.mouse.move(start.x, start.y);
  await page.mouse.down();
  try {
    await page.mouse.move(to.x, to.y, { steps: 12 });
  } catch (error) {
    await page.mouse.up();
    throw error;
  }
  return () => page.mouse.up();
}

export async function dragPointer(page: Page, from: Locator, to: Point) {
  const release = await holdDrag(page, from, to);
  await release();
}

export async function expectPaneWidths(page: Page, leftWidth: number, rightWidth: number) {
  await expect
    .poll(async () => {
      const [left, right] = await Promise.all([
        pane(page, "left").boundingBox(),
        pane(page, "right").boundingBox(),
      ]);
      if (left === null || right === null) return null;
      return {
        apart: boxesApart(left, right) && left.x < right.x,
        fits: left.width >= 390 && right.width >= 390,
        left: left.width,
        right: right.width,
      };
    })
    .toEqual({ apart: true, fits: true, left: leftWidth, right: rightWidth });
}
