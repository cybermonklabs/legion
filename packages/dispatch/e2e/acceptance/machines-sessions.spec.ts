import { randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";
import { expect, type Locator, type Page, test } from "@playwright/test";

type Session = { id: string; title: string };
type Fixture = {
  machine: string;
  running: [Session, Session, Session];
  suspended: Session;
  unlabeled: Session;
};
type Agent = {
  session_id: string;
  title: string;
  host: string;
  machine_label?: string;
  state: string;
  suspended_since?: string;
};

function readFixture(): Fixture {
  const path = process.env.DISPATCH_MACHINES_FIXTURE;
  if (!path) throw new Error("Set DISPATCH_MACHINES_FIXTURE to the five-session fixture file");
  const fixture = JSON.parse(readFileSync(path, "utf8")) as Fixture;
  if (!fixture.machine?.endsWith("-devpods") || fixture.running?.length !== 3) {
    throw new Error("The fixture must name an owner-devpods machine and three running sessions");
  }
  const sessions = [...fixture.running, fixture.suspended, fixture.unlabeled];
  if (
    sessions.some((session) => !session || !/^[\w.-]+$/.test(session.id) || !session.title) ||
    new Set(sessions.map(({ id }) => id)).size !== sessions.length
  ) {
    throw new Error("The fixture must name five distinct sessions with titles");
  }
  return fixture;
}

async function readAgents(page: Page): Promise<Agent[]> {
  const response = await page.request.get("/api/v1/agents", { maxRedirects: 0 });
  expect(response.status(), "Read the registry with a signed-in person on this Dispatch").toBe(200);
  const agents = (await response.json()) as Agent[];
  expect(Array.isArray(agents), "The registry must return a session list").toBe(true);
  return agents;
}

function sessionRow(page: Page, id: string): Locator {
  return page
    .getByTestId("machine-outside-session")
    .and(page.locator(`[data-agent="${id}"]`));
}

async function openMachine(page: Page, machine: string): Promise<void> {
  await page.goto("/machines");
  await expect(page.getByRole("heading", { name: "Machines", exact: true })).toBeVisible();
  const row = page.getByTestId("machine-row").filter({
    has: page.getByText(machine, { exact: true }),
  });
  await row.getByRole("link").click();
  await expect(page.getByTestId("machine-page")).toHaveAttribute("data-machine", machine);
  await expect(page.getByRole("heading", { name: machine, exact: true })).toBeVisible();
}

async function checkRow(page: Page, session: Session, suspended: boolean): Promise<Locator> {
  const row = sessionRow(page, session.id);
  const link = row.getByRole("link", { name: session.title, exact: true });
  await expect(link).toBeVisible();
  await expect(link).toHaveAttribute("href", `/agents/${encodeURIComponent(session.id)}/live`);
  const state = row.getByTestId("machine-outside-session-state");
  if (suspended) {
    await expect(state).toHaveAttribute("data-state", "suspended");
    await expect(state).toContainText("Suspended since");
  } else {
    await expect(state).toHaveAttribute("data-state", /^(active|idle|needs-you|quiet)$/);
    await expect(row.getByTestId("agent-unresponsive")).toHaveCount(0);
  }
  return link;
}

test("Machines groups actor sessions by their person's label and wakes a suspended session", async ({
  page,
}) => {
  const fixture = readFixture();
  const rows = await readAgents(page);
  const selected = [fixture.unlabeled, ...fixture.running, fixture.suspended];
  const observed = selected.map(({ id, title }) => {
    const hits = rows.filter((row) => row.session_id === id);
    expect(hits, `Registry must know ${id} exactly once`).toHaveLength(1);
    expect(hits[0].title).toBe(title);
    return hits[0];
  });
  const [control, ...labelled] = observed;

  // Run the control first, before sending anything. The control must exist on its own host.
  expect(control.machine_label ?? "").toBe("");
  expect(control.host).toBeTruthy();
  expect(control.host).not.toBe(fixture.machine);
  expect(control.state).toBe("live");
  await openMachine(page, control.host);
  await checkRow(page, fixture.unlabeled, false);
  for (const session of [...fixture.running, fixture.suspended]) {
    await expect(sessionRow(page, session.id)).toHaveCount(0);
  }

  expect(labelled.map(({ machine_label }) => machine_label)).toEqual(Array(4).fill(fixture.machine));
  expect(labelled.map(({ state }) => state)).toEqual(["live", "live", "live", "suspended"]);
  await openMachine(page, fixture.machine);
  for (const session of fixture.running) await checkRow(page, session, false);
  const suspendedLink = await checkRow(page, fixture.suspended, true);
  await expect(sessionRow(page, fixture.unlabeled.id)).toHaveCount(0);

  await suspendedLink.click();
  const path = `/api/v1/agents/${encodeURIComponent(fixture.suspended.id)}/messages`;
  const nonce = randomUUID();
  const composer = page.getByTestId("agent-composer");
  await composer
    .locator("textarea")
    .fill(`Reply with only the word machines, then one space, then this identifier: ${nonce}`);
  const [sent] = await Promise.all([
    page.waitForResponse(
      (response) => new URL(response.url()).pathname === path && response.request().method() === "POST"
    ),
    composer.getByRole("button", { name: "Send" }).click(),
  ]);
  expect(sent.ok(), `Sending to ${fixture.suspended.id} returned ${sent.status()}`).toBe(true);
  await expect
    .poll(async () => {
      const rows = await readAgents(page);
      return rows.find(({ session_id }) => session_id === fixture.suspended.id)?.state;
    }, { timeout: 90_000 })
    .toBe("live");
  const reply = page
    .getByTestId("agent-thread")
    .getByTestId("agent-message-assistant")
    .getByText(`machines ${nonce}`, { exact: true });
  await expect(reply).toBeVisible({ timeout: 90_000 });
});
