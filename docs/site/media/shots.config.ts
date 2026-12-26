import type { Locator, Page } from "@playwright/test";

import { type DispatchWorkspace, expect, seedDispatchWorkspace } from "./harness";
import type { Shot, ShotSet } from "./shot-runner";

const NARROWER = [
  { suffix: "1024", size: { height: 900, width: 1024 }, viewport: "desktop" },
  { suffix: "phone", viewport: "phone" },
] as const;

async function seedPendingMachineLogin(): Promise<void> {
  const { seedMachineLogins } = await import("@legion/dispatch-e2e/fake-broker-helpers");
  await seedMachineLogins([
    {
      code: "WXYZ-4321",
      record: {
        approver: "alice",
        decided: null,
        dispatch_scopes: null,
        enrollment: null,
        expires_at: new Date(Date.now() + 60 * 60_000).toISOString(),
        identifiers: ["worker-7.example.com"],
        kind: "launcher_credential",
        lifetime_seconds: 900,
        machine_account: null,
        reason: "",
        record_id: "record-machine-login",
        requested_at: "2026-09-27T00:00:00Z",
        rules_version: "v3",
        session: { enrollment: null, request: null },
        service: null,
        state: "pending",
        thumbprint: null,
      },
    },
  ]);
}

async function machineLoginReady(page: Page): Promise<void> {
  await expect(page.getByRole("heading", { name: "Enter machine login code" })).toBeVisible();
}

async function lookUp(page: Page, code: string): Promise<void> {
  await page.getByLabel("Code shown on the machine").fill(code);
  await page.getByRole("button", { name: "Look up" }).click();
}

async function settingsReady(page: Page): Promise<void> {
  await expect(page.getByRole("heading", { level: 1, name: "Settings" })).toBeVisible();
  await expect(page.getByRole("heading", { name: "Delivery timeline" })).toBeVisible();
}

async function deliveryReady(page: Page): Promise<void> {
  await expect(page.getByRole("heading", { name: "Delivery timeline" })).toBeVisible();
  await expect(page.locator("tbody tr[data-pr-row]").first()).toBeVisible();
}

async function deliverySetupReady(page: Page): Promise<void> {
  await expect(page.getByRole("heading", { name: "Set up the delivery timeline" })).toBeVisible();
}

const DELIVERY_ROUTE =
  "/delivery?mode=list&from=2026-08-30T00%3A00%3A00Z&to=2026-09-27T20%3A00%3A00Z";

const narrowerShots: readonly Shot<DispatchWorkspace>[] = NARROWER.flatMap((at) =>
  [
    { alt: "Settings", id: "settings", ready: settingsReady, route: "/settings" },
    {
      alt: "The machine login page",
      id: "machine-login",
      ready: machineLoginReady,
      route: "/credentials/machine",
    },
    { alt: "The Delivery page", id: "delivery", ready: deliveryReady, route: DELIVERY_ROUTE },
  ].map((shot) => ({
    ...shot,
    alt: `${shot.alt}, ${at.viewport === "phone" ? "on a phone" : "in a 1024 px window"}.`,
    id: `${shot.id}-${at.suffix}`,
    theme: "light" as const,
    viewport: at.viewport,
    ...("size" in at ? { size: at.size } : {}),
  }))
);

const deliverySetupShots: readonly Shot<DispatchWorkspace>[] = [
  { suffix: "1440", viewport: "desktop" } as const,
  ...NARROWER,
].map((at, index) => ({
  alt: `The Delivery page's setup form, before delivery is set up, ${at.viewport === "phone" ? "on a phone" : `in a ${at.suffix} px window`}.`,
  id: `delivery-setup-${at.suffix}`,
  ...(index === 0
    ? {
        prepare: async () => {
          const { sql } = await import("@legion/dispatch-e2e/psql");
          await sql("delete from delivery_settings");
        },
      }
    : {}),
  ready: deliverySetupReady,
  route: "/delivery",
  theme: "light" as const,
  viewport: at.viewport,
  ...("size" in at ? { size: at.size } : {}),
}));

async function inboxPaneReady(page: Page): Promise<void> {
  await expect(page.getByRole("heading", { name: "Inbox" })).toBeVisible();
  await expect(page.getByTestId("inbox-list")).toBeVisible();
  await expect(page.getByTestId("inbox-pane")).toBeVisible();
  await expect(page.locator('[data-inbox-selected="true"]')).toHaveCount(1);
  await expect(page.getByRole("button", { name: /^P1 \(1\)/ })).toBeVisible();
  await expect(page.getByRole("button", { name: /^Snoozed \(1\)/ })).toBeVisible();
}

async function inboxDrawerReady(page: Page): Promise<Locator> {
  await expect(page.getByRole("button", { name: "Board" })).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press("i");
  const drawer = page.getByRole("dialog", { name: "Inbox" });
  await expect(drawer.getByRole("article", { name: "Urgency: Blocking" })).toBeVisible();
  await expect(drawer.getByRole("button", { name: /^P1 \(1\)/ })).toBeVisible();
  return drawer;
}

function signInRow(page: Page | Locator): Locator {
  return page.locator("[data-inbox-row]").filter({ hasText: "Which sign-in path?" });
}

async function specReady(page: Page, seeded: DispatchWorkspace): Promise<void> {
  const editor = page.getByRole("textbox", { name: "Document editor" });
  await expect(editor).toContainText("Local testing workflow");
  await expect(page.getByRole("status", { name: "connected" })).toBeVisible();
  await expect(
    editor.locator("[data-dispatch-ask-block] article[data-testid^=ask-]")
  ).toBeVisible();
  await expect(
    page.locator(`[data-margin-item="${seeded.marginThread.commentId}"]`).filter({ visible: true })
  ).toBeVisible();
}

const spec = (seeded: DispatchWorkspace) => `/issues/${seeded.issues.workflow}/spec`;

const dispatch: ShotSet<DispatchWorkspace> = {
  set: "dispatch",
  seed: seedDispatchWorkspace,
  shots: [
    {
      id: "inbox",
      alt: "The Dispatch Inbox in two columns: the list of open questions and unread threads on the left, grouped by priority, and the selected question, an ask block, open in its own document on the right.",
      route: "/",
      viewport: "desktop",
      theme: "light",
      ready: inboxPaneReady,
      steps: async (page) => {
        await signInRow(page).locator("time").first().click();
        await expect(signInRow(page)).toHaveAttribute("data-inbox-selected", "true");
        const pane = page.getByTestId("inbox-pane");
        await expect(pane).toContainText("Local testing workflow");
        await expect(
          pane.locator("[data-dispatch-ask-block] article[data-testid^=ask-]")
        ).toBeVisible();
      },
    },
    {
      id: "ask-card",
      alt: "An ask card in the Inbox drawer: the question, its two options and Other, a box for a question back, and Ask back.",
      route: "/projects/CORE/issues",
      viewport: "desktop",
      size: { height: 900, width: 1024 },
      theme: "light",
      ready: async (page) => {
        const drawer = await inboxDrawerReady(page);
        await expect(signInRow(drawer).locator("[data-ask-answer]")).toBeVisible();
      },
      element: (page) => signInRow(page.getByRole("dialog", { name: "Inbox" })),
    },
    {
      id: "issue-spec",
      alt: "An issue's spec in the editor, with an ask block in the document and a comment thread in the margin.",
      route: spec,
      viewport: "desktop",
      theme: "light",
      ready: specReady,
    },
    {
      id: "margin-thread",
      alt: "A comment thread anchored on highlighted spec text, open in the margin beside the document with its reply.",
      route: (seeded) =>
        `/issues/${seeded.issues.workflow}/comments/${seeded.marginThread.commentId}`,
      viewport: "desktop",
      theme: "light",
      ready: specReady,
      steps: async (page) => {
        await expect(
          page.getByText("Yes: one of each, plus an ask on the Runbook document.")
        ).toBeVisible();
      },
    },
    {
      id: "board",
      alt: "A project's Board: one column per lifecycle status, with Icebox and Done folded into rails.",
      route: "/projects/CORE/issues",
      viewport: "desktop",
      theme: "light",
      ready: async (page) => {
        await expect(page.getByRole("button", { name: "Board" })).toBeVisible();
      },
      steps: async (page, seeded) => {
        await page.getByRole("button", { name: "Board" }).click();
        const board = page.getByRole("region", { name: "Project board" });
        await expect(
          board.getByRole("article").filter({ hasText: "Local testing workflow" })
        ).toBeVisible();
        await expect(page.getByRole("region", { name: "Done (collapsed)" })).toBeVisible();
        await expect(page.getByRole("region", { name: "In progress" })).toContainText(
          seeded.issues.workflow
        );
      },
    },
    {
      id: "agents",
      alt: "The Agents page: live sessions in the four groups it reads them by, one opened to show the conversation with it.",
      route: "/agents",
      viewport: "desktop",
      theme: "light",
      ready: async (page) => {
        const agents = page.getByRole("region", { name: "Agents" });
        await expect
          .poll(async () =>
            (await agents.locator("article:not([hidden]) h2").allTextContents()).sort()
          )
          .toEqual(["Archivist", "Observer", "Planner", "Reviewer", "Tester"]);
      },
      steps: async (page) => {
        const planner = page
          .getByRole("region", { name: "Agents" })
          .locator("article")
          .filter({ has: page.getByRole("heading", { level: 2, name: "Planner" }) });
        await planner.getByRole("button", { exact: true, name: "Planner" }).click();
        await expect(
          planner.getByRole("list", { name: "Conversation with Planner" })
        ).toContainText("Half-way; the seed is next.");
      },
    },
    {
      id: "broadcast",
      alt: "Broadcasting from the Agents page: two sessions ticked and a message in the composer, ready to send.",
      route: "/agents",
      viewport: "desktop",
      theme: "light",
      ready: async (page) => {
        await expect(
          page.getByRole("checkbox", { name: "Select Planner for broadcast" })
        ).toBeVisible();
      },
      steps: async (page) => {
        for (const title of ["Tester", "Planner"]) {
          await page.getByRole("checkbox", { name: `Select ${title} for broadcast` }).check();
        }
        const composer = page.getByRole("region", { name: "Broadcast" });
        await composer
          .getByRole("textbox", { name: "Broadcast message" })
          .fill("Pause and post your status on your issue.");
        await expect(composer.getByRole("button", { name: "Send to 2" })).toBeEnabled();
      },
    },
    {
      id: "broadcast-result",
      alt: "A sent broadcast: every recipient in the order it was sent, with the one reply so far.",
      route: (seeded) => `/agents/broadcasts/${seeded.broadcast.id}`,
      viewport: "desktop",
      theme: "light",
      ready: async (page) => {
        const broadcast = page.getByRole("region", { name: "Broadcast" });
        await expect(broadcast.getByText("1 of 3 answered")).toBeVisible();
        await expect(broadcast.getByText("Standing down; build is green.")).toBeVisible();
      },
    },
    {
      id: "palette",
      alt: "The command palette, opened with Ctrl+K, searching the workspace.",
      route: (seeded) => `/issues/${seeded.issues.workflow}/spec`,
      viewport: "desktop",
      theme: "light",
      ready: specReady,
      steps: async (page) => {
        await page.locator("body").focus();
        await page.keyboard.press("Control+k");
        const dialog = page.getByRole("dialog", { name: "Search" });
        await page.getByRole("combobox", { name: "Search" }).fill("runbook");
        await expect(dialog.getByRole("option", { name: /^doc / }).first()).toBeVisible();
        await expect(dialog.getByText("Searching…")).toHaveCount(0);
      },
    },
    {
      id: "shortcuts",
      alt: "The keyboard shortcuts overlay, opened with ?, over the Inbox's two columns, listing the keys for the page you are on.",
      route: "/",
      viewport: "desktop",
      theme: "light",
      ready: inboxPaneReady,
      steps: async (page) => {
        await page.locator("body").focus();
        await page.keyboard.press("?");
        const help = page.getByRole("dialog", { name: "Keyboard shortcuts" });
        await expect(help.getByRole("region", { name: "Inbox" })).toBeVisible();
      },
    },
    {
      id: "settings",
      alt: "Settings, at the full width beside navigation.",
      route: "/settings",
      viewport: "desktop",
      theme: "light",
      ready: settingsReady,
    },
    {
      id: "machine-login",
      alt: "The machine login page, where a person types the code a machine shows.",
      route: "/credentials/machine",
      viewport: "desktop",
      theme: "light",
      ready: machineLoginReady,
    },
    {
      id: "machine-login-error",
      alt: "The machine login page after a lookup of a code no machine login has.",
      route: "/credentials/machine",
      viewport: "desktop",
      prepare: seedPendingMachineLogin,
      theme: "light",
      ready: machineLoginReady,
      steps: async (page) => {
        await lookUp(page, "zzzz9999");
        await expect(page.getByText("no pending machine login has this code")).toBeVisible();
      },
    },
    {
      id: "machine-login-found",
      alt: "The machine login page with a pending machine login looked up, before Approve.",
      route: "/credentials/machine",
      viewport: "desktop",
      theme: "light",
      ready: machineLoginReady,
      steps: async (page) => {
        await lookUp(page, "wxyz4321");
        await expect(page.getByText("worker-7.example.com", { exact: true })).toBeVisible();
      },
    },
    ...narrowerShots,
    ...deliverySetupShots,
  ],
};

export default dispatch;
