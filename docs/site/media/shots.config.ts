// The Dispatch screenshots `shots.ts` takes against the docs harness, from the seeded example
// workspace. The set writes `docs/site/public/media/dispatch/<id>.png`, which a page embeds as
// `![<alt>](/legion/media/dispatch/<id>.png)`. A section's own set lives in
// `<section>/shots.config.ts` (the Legion section's: `legion/shots.config.ts`).
import type { Locator, Page } from "@playwright/test";

import { openDisplayMenu } from "../../../packages/dispatch/e2e/filters";
import { openFilterFields, showPhoneOptions } from "../../../packages/dispatch/e2e/inbox-filter";
import { type DispatchWorkspace, dispatchApi, expect, seedDispatchWorkspace } from "./harness";
import type { Shot, ShotSet } from "./shot-runner";

/** The widths the pages that fill the room beside navigation are shot at besides the desktop's
 *  1440 px: a 1024 px window, and a phone. */
const NARROWER = [
  { suffix: "1024", size: { height: 900, width: 1024 }, viewport: "desktop" },
  { suffix: "phone", viewport: "phone" },
] as const;

/** The machine login `agent-secrets machine login` opened, waiting on alice
 *  (`packages/dispatch/e2e/machine-login.e2e.ts`'s `pendingLogin`). */
async function seedPendingMachineLogin(): Promise<void> {
  // Imported late, as `harness.ts` imports every e2e module: it reads the harness's ports when
  // first evaluated, which hold only once the harness has started.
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
  await expect(page.getByLabel("KPI targets")).toBeVisible();
}

async function pipelineReady(page: Page): Promise<void> {
  await expect(page.locator('[data-metric="staging_e2e"]')).toContainText("55m");
  await expect(page.locator('[data-failing-job="build / unit"]')).toBeVisible();
}

async function deliverySetupReady(page: Page): Promise<void> {
  await expect(page.getByRole("heading", { name: "Set up the delivery timeline" })).toBeVisible();
}

const DELIVERY_ROUTE =
  "/delivery?mode=list&from=2026-08-30T00%3A00%3A00Z&to=2026-09-27T20%3A00%3A00Z";
const PIPELINE_ROUTE = "/pipeline?at=2026-10-02T12%3A00%3A00Z";

/** Each page that fills the room beside navigation, at 1024 px and on a phone. */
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
    { alt: "The Pipeline page", id: "pipeline-page", ready: pipelineReady, route: PIPELINE_ROUTE },
  ].map((shot) => ({
    ...shot,
    alt: `${shot.alt}, ${at.viewport === "phone" ? "on a phone" : "in a 1024 px window"}.`,
    id: `${shot.id}-${at.suffix}`,
    theme: "light" as const,
    viewport: at.viewport,
    ...("size" in at ? { size: at.size } : {}),
  }))
);

/** Delivery's setup form, at each width, once delivery's settings are gone: it draws only before
 *  they are written. These run last, since every Delivery and Pipeline shot reads the settings. */
const deliverySetupShots: readonly Shot<DispatchWorkspace>[] = [
  { suffix: "1440", viewport: "desktop" } as const,
  ...NARROWER,
].map((at, index) => ({
  alt: `The Delivery page's setup form, before delivery is set up, ${at.viewport === "phone" ? "on a phone" : `in a ${at.suffix} px window`}.`,
  id: `delivery-setup-${at.suffix}`,
  ...(index === 0
    ? {
        prepare: async () => {
          // Imported late, as `harness.ts` imports every e2e module: it reads DATABASE_URL.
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

/** The Inbox drawer, open over the project's issues: the Inbox that keeps each question's card in
 *  its own row at every width, under the same priority bands. */
async function inboxDrawerReady(page: Page): Promise<Locator> {
  await expect(page.getByRole("button", { name: "Board" })).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press("i");
  const drawer = page.getByRole("dialog", { name: "Inbox" });
  await expect(drawer.getByRole("article", { name: "Urgency: Blocking" })).toBeVisible();
  await expect(drawer.getByRole("button", { name: /^P1 \(1\)/ })).toBeVisible();
  return drawer;
}

/** The row of the spec's ask block, which the Inbox shots are of. */
function signInRow(page: Page | Locator): Locator {
  return page.locator("[data-inbox-row]").filter({ hasText: "Which sign-in path?" });
}

/** The spec is live in the editor with its ask block hosted and the margin filled. */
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

/** The three widths a surface of INFRA-6758's foundation (#10136) is shot at: the desktop's
 *  1440 px, a 1024 px window and a phone. An empty suffix is the desktop's own shot. */
const FOUNDATION_WIDTHS = [{ suffix: "", viewport: "desktop" }, ...NARROWER] as const;

/** The reference comment's words: three issues of the seed, each named by its reference. */
const referenceComment = (seeded: DispatchWorkspace) =>
  `Waiting on dispatch://${seeded.issues.child}, dispatch://${seeded.issues.folds} and dispatch://${seeded.issues.rotate}.`;

/** A comment on the workflow issue that names three issues by reference, so its conversation draws
 *  each reference's rings icon. Written once, before the first of the reference shots. */
async function seedReferenceComment(seeded: DispatchWorkspace): Promise<void> {
  const { createComment } = await dispatchApi();
  await createComment(seeded.issues.workflow, { body: referenceComment(seeded) });
}

/** A Blocking question on the child issue, answered, so the child's conversation draws the
 *  answered record with its urgency notch, which only a High or Blocking record draws. Written
 *  once, before the first of the notch shots, on an issue no other shot reads. */
async function seedBlockingRecord(seeded: DispatchWorkspace): Promise<void> {
  const { answerAsk, createAsk } = await dispatchApi();
  const ask = await createAsk(seeded.issues.child, {
    options: [{ label: "Ship" }, { label: "Hold" }],
    question: "Ship the child's fix before the freeze?",
    urgency: "blocking",
  });
  await answerAsk(ask.id, { expected_edited_at: null, selected: ["Ship"] });
}

/** The Issues list's Status column filter, which opens the compact popover. */
function statusFilter(page: Page): Locator {
  return page.getByRole("button", { name: /^Filter Status(?:: \d+ picked)?$/ });
}

async function issuesTableReady(page: Page): Promise<void> {
  await expect(page.getByRole("table", { name: "Project issues table" })).toBeVisible();
}

/** The foundation's surfaces at each of the three widths: the Issues list (its status pills,
 *  status bar and control bar), its Status filter open as the compact popover, today's issue page
 *  with Details open (the status pill and the priority "+"), a comment's references, and, in a
 *  1024 px window and on a phone, the Board's column headings and rails and the Inbox's rows
 *  (priority and urgency), which the set's own `board` and `inbox` shots read at 1440 px. */
const foundationShots: readonly Shot<DispatchWorkspace>[] = FOUNDATION_WIDTHS.flatMap((at) => {
  const desktop = at.suffix === "";
  const where = desktop
    ? "at 1440 px"
    : at.viewport === "phone"
      ? "on a phone"
      : "in a 1024 px window";
  const id = (name: string) => (desktop ? name : `${name}-${at.suffix}`);
  const shots: Omit<Shot<DispatchWorkspace>, "theme" | "viewport">[] = [
    {
      alt: `A project's Issues list ${where}: each row's status pill with its rings icon, the status bar and the control bar.`,
      id: id("issues-list"),
      ready: issuesTableReady,
      route: "/projects/CORE/issues",
    },
    {
      alt: `The Issues list's Status filter open as the compact popover ${where}.`,
      id: id("status-filter"),
      ready: issuesTableReady,
      route: "/projects/CORE/issues",
      steps: async (page) => {
        await statusFilter(page).click();
        await expect(page.getByRole("option", { name: /^Todo/ })).toBeVisible();
      },
    },
    {
      alt: `An issue's page ${where}, with Details open: the status pill's rings icon and the priority line.`,
      id: id("issue-details"),
      ready: async (page) => {
        await expect(page.getByRole("button", { exact: true, name: "Details" })).toBeVisible();
      },
      route: (seeded) => `/issues/${seeded.issues.workflow}`,
      steps: async (page) => {
        const opener = page.getByRole("button", { exact: true, name: "Details" });
        if ((await opener.getAttribute("aria-expanded")) !== "true") await opener.click();
        await expect(page.getByTestId("issue-details")).toBeVisible();
      },
    },
    {
      alt: `A comment ${where} that names three issues, each reference drawn with its status's rings icon.`,
      id: id("references"),
      ...(desktop ? { prepare: seedReferenceComment } : {}),
      ready: async (page) => {
        const reference = page
          .getByRole("list", { name: "Conversation turns" })
          .locator("a[data-dispatch-ref]")
          .last();
        await expect(reference).toBeVisible();
        await reference.scrollIntoViewIfNeeded();
      },
      route: (seeded) => `/issues/${seeded.issues.workflow}/conversation`,
    },
    {
      alt: `An answered Blocking question ${where}: the record's urgency notch says "Blocking" in sentence case.`,
      // The child issue has nothing to review, and its margin says so.
      allowEmpty: ["Margin review empty state"],
      id: id("urgency-notch"),
      ...(desktop ? { prepare: seedBlockingRecord } : {}),
      ready: async (page) => {
        const notch = page.locator("[data-ask-record] [data-ask-urgency-notch]").first();
        await expect(notch).toBeVisible();
        await notch.scrollIntoViewIfNeeded();
      },
      route: (seeded) => `/issues/${seeded.issues.child}/conversation`,
    },
    {
      alt: `The new issue page ${where}, with Details open on an issue that advances no priority: "Add a priority" in its add row.`,
      id: id("add-priority"),
      ready: async (page) => {
        await expect(page.getByRole("list", { name: "Conversation turns" })).toBeVisible();
      },
      route: (seeded) => `/issues/${seeded.issues.child}/conversation`,
      steps: async (page, seeded) => {
        // Imported late, as the set's other e2e modules are: `harness.ts` loads this file before
        // the harness it starts has set what those modules read when first evaluated.
        const { withIssuePage } = await import("@legion/dispatch-e2e/issue-page-option");
        await withIssuePage(page.context(), "alice");
        await page.reload();
        await expect(page.getByTestId("issue-column")).toBeVisible();
        await page.keyboard.press("Shift+M");
        const add = page
          .getByTestId("desktop-margin-shell")
          .getByRole("button", { name: `Add a priority to ${seeded.issues.child}` });
        await expect(add).toBeVisible();
        await add.scrollIntoViewIfNeeded();
      },
    },
  ];
  if (!desktop) {
    shots.push(
      {
        alt: `A project's Board ${where}: each column heading's status pill and the folded rails.`,
        id: id("board"),
        ready: async (page) => {
          await expect(page.getByRole("button", { name: "Board" })).toBeVisible();
        },
        route: "/projects/CORE/issues",
        steps: async (page) => {
          await page.getByRole("button", { name: "Board" }).click();
          await expect(page.getByRole("region", { name: "Project board" })).toBeVisible();
          await expect(page.getByRole("region", { name: "Done (collapsed)" })).toBeVisible();
        },
      },
      {
        alt: `The Inbox ${where}: two-line rows grouped by priority, with urgency shown in each row.`,
        id: id("inbox"),
        ready: async (page) => {
          await expect(
            page.locator("[data-inbox-phone-row], [data-inbox-compact-row]").first()
          ).toBeVisible();
          if (at.suffix !== "1024") return;
          const scroller = page.getByTestId("inbox-pane-scroller");
          await expect(scroller.locator("[data-document-drawn]")).toBeAttached();
          await page.evaluate(async () => {
            await document.fonts.ready;
          });
          const heading = scroller.getByRole("heading", { exact: true, name: "Requirements" });
          await expect(heading).toBeVisible();
          // The editor's initial render can precede the selected ask's section landing.
          await expect
            .poll(
              async () => {
                const [section, pane] = await Promise.all([
                  heading.boundingBox(),
                  scroller.boundingBox(),
                ]);
                if (!section || !pane) return false;
                const offset = section.y - pane.y;
                return offset >= 0 && offset <= 8;
              },
              { message: "the selected ask's Requirements section has landed at the pane top" }
            )
            .toBe(true);
        },
        route: "/",
      }
    );
  }
  return shots.map((shot) => ({
    ...shot,
    theme: "light" as const,
    viewport: at.viewport,
    ...("size" in at ? { size: at.size } : {}),
  }));
});

const inboxPanelShots: readonly Shot<DispatchWorkspace>[] = FOUNDATION_WIDTHS.flatMap((at) =>
  (["Filter", "View"] as const).map((panel) => ({
    alt: `The Inbox's ${panel} panel ${at.viewport === "phone" ? "on a phone" : `at ${at.suffix || "1440"} px`}.`,
    id: `inbox-${panel.toLowerCase()}-${at.suffix || "1440"}`,
    ready: async (page) => {
      await expect(page.locator("[data-inbox-row]").first()).toBeVisible();
    },
    route: "/",
    steps: async (page) => {
      if (panel === "Filter") {
        const filter = await openFilterFields(page);
        await expect(filter.getByRole("button", { name: "Filter by priority" })).toBeVisible();
      } else {
        await showPhoneOptions(page);
        const view = await openDisplayMenu(page);
        await expect(view.getByRole("button", { name: "Sort by", exact: true })).toBeVisible();
      }
    },
    theme: "light" as const,
    viewport: at.viewport,
    ...("size" in at ? { size: { height: 768, width: at.size.width } } : {}),
  }))
);

const dispatch: ShotSet<DispatchWorkspace> = {
  set: "dispatch",
  seed: seedDispatchWorkspace,
  shots: [
    ...inboxPanelShots,
    {
      id: "inbox",
      alt: "The Dispatch Inbox in two columns: compact questions and threads on the left, grouped by priority, and the selected question open in its document on the right.",
      route: "/",
      viewport: "desktop",
      theme: "light",
      ready: inboxPaneReady,
      steps: async (page) => {
        await expect(signInRow(page).locator("[data-inbox-compact-row]")).toBeVisible();
        // The age is the one part of a short row that is neither the owner link nor a control,
        // so the click reaches the row itself (`e2e/inbox-pane.ts`'s `selectRow`).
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
      // The drawer keeps each question's card in its own row at every width; the Inbox page draws
      // a question's card in its reading column or view instead. This shot is of the drawer's.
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
        // Every group is open when the page loads, so the whole seed is listed: the three
        // sessions with Dispatch activity under `Active`, the one it has never heard from under
        // `Idle`, and the one unseen for twenty minutes under `Quiet`
        // (packages/dispatch/web/src/features/agents/agent-groups.ts). The list is windowed and a
        // closed group's rows leave the page, so what is counted here is the rows drawn.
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
      id: "delivery-measures",
      alt: "The Delivery page's measures panel: six target cards over a strip of headline numbers.",
      route: "/delivery?mode=list&from=2026-08-30T00%3A00%3A00Z&to=2026-09-27T20%3A00%3A00Z",
      viewport: "desktop",
      theme: "light",
      ready: async (page) => {
        const kpis = page.getByLabel("KPI targets");
        await expect(kpis).toBeVisible();
        await expect(kpis.locator('[data-kpi="Deploys a day"]')).toContainText("5 deploys");
      },
      element: (page) => page.getByLabel("KPI targets").locator(".."),
    },
    {
      id: "pipeline",
      alt: "The Pipeline page: six timing cards over the slowest-jobs and failing-jobs tables.",
      // The e2e seed's pinned day (e2e/delivery-seed.ts PIPELINE_AT), so the fixture's runs are
      // the seven days shown.
      route: "/pipeline?at=2026-10-02T12%3A00%3A00Z",
      viewport: "desktop",
      theme: "light",
      ready: async (page) => {
        await expect(page.locator('[data-metric="staging_e2e"]')).toContainText("55m");
        await expect(page.locator('[data-failing-job="build / unit"]')).toBeVisible();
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
    ...foundationShots,
    ...narrowerShots,
    ...deliverySetupShots,
  ],
};

export default dispatch;
