import { expect, type Locator, type Page } from "@playwright/test";
import { setLiveSessions } from "./agents";
import { createIssue, createProject, putArchitectureSource, syncArchitectureSource } from "./api";
import {
  PIPELINE_AT,
  seedDeliveryFixture,
  seedPipelineFixture,
  seedSessionGroupsFixture,
  TIMELINE_FIXTURE_QUERY,
} from "./delivery-seed";
import type { FakeSignIn } from "./fake-broker";
import { setBrokerDeviceGrant, setMachineLogins, setSignIns } from "./fake-broker-helpers";
import { seedFakeGithub } from "./fake-github-helpers";
import { type TooltipCaseSeed, type TooltipCaseSurface, tabTo } from "./foundation-tooltip-driver";
import { usesFakeBroker } from "./harness-broker";
import { DRAW_HOST, drawnMachineSessions, openMachine } from "./machines";
import { sql } from "./psql";

const thumbprint = "NzbLsXh8uDCcd-6MNwXF4W_7noWXFZAfHkxZsRGC9Xs";
const boxSignIn: FakeSignIn = {
  approve: false,
  created_at: "2026-10-28T09:00:00Z",
  last_used_at: "2026-11-01T18:30:00Z",
  machine: "workstations@example-project.iam.gserviceaccount.com",
  person: "alice",
  signin_id: "11111111-1111-4111-8111-111111111111",
  thumbprint,
};

function tabSurface(page: Page, trigger: Locator, words: string): TooltipCaseSurface {
  return {
    trigger,
    focusTarget: trigger,
    words,
    reachByKeyboard: () => tabTo(page, trigger, words),
  };
}

async function localDate(page: Page, at: string): Promise<string> {
  return page.evaluate((instant) => new Date(instant).toLocaleString(), at);
}

async function deliveryPage(page: Page, list = false): Promise<void> {
  await seedDeliveryFixture();
  await page.goto(`/delivery?${TIMELINE_FIXTURE_QUERY}${list ? "&mode=list" : ""}`);
  await expect(page.getByTestId(list ? "delivery-pr-list" : "delivery-chart")).toBeVisible();
}

async function pipelinePage(page: Page): Promise<void> {
  await seedPipelineFixture();
  await page.goto(`/pipeline?at=${encodeURIComponent(PIPELINE_AT)}`);
  await expect(page.locator('[data-section="stage-cards"]')).toBeVisible();
}

async function componentStatus(page: Page): Promise<TooltipCaseSurface> {
  await createProject({ key: "CORE", name: "Core" });
  await seedFakeGithub({
    "legion/arch": {
      contents: "read",
      files: { "docs.md": "---\ntitle: Docs\n---\nThe handbook.\n" },
      installation_id: 101,
    },
  });
  await putArchitectureSource("CORE", { branch: "main", repo: "legion/arch" });
  expect((await syncArchitectureSource("CORE", "legion/arch")).last_error).toBeNull();
  await page.goto("/projects/CORE/architecture");
  const owner = page.locator('[data-component-row="docs"]');
  await expect(owner).toBeVisible();
  await expect(owner).toHaveAttribute("tabindex", "-1");
  return {
    trigger: owner.getByText("No tracked work", { exact: true }),
    focusTarget: owner,
    words: "no tracked work",
    reachByKeyboard: async () => {
      await expect(page.locator("body")).toBeFocused();
      await page.keyboard.press("j");
    },
  };
}

async function boxThumbprint(page: Page): Promise<TooltipCaseSurface> {
  if (!usesFakeBroker)
    throw new Error("c-tooltip machine-login thumbprint requires the fake broker");
  await setBrokerDeviceGrant(true);
  await setSignIns([boxSignIn]);
  await setMachineLogins([
    {
      code: "ABCD-1234",
      record: {
        approver: "alice",
        decided: null,
        dispatch_scopes: null,
        enrollment: null,
        expires_at: new Date(Date.now() + 60 * 60_000).toISOString(),
        identifiers: [],
        kind: "person_signin_approve",
        lifetime_seconds: null,
        machine_account: boxSignIn.machine,
        reason: "",
        record_id: "record-tooltip-box-approve",
        requested_at: "2026-09-27T00:00:00Z",
        rules_version: "",
        session: { enrollment: null, request: null },
        service: null,
        state: "pending",
        thumbprint,
      },
      signInId: boxSignIn.signin_id,
    },
  ]);
  await page.goto("/credentials/machine");
  const code = page.getByLabel("Code shown on the machine", { exact: true });
  await tabTo(page, code, "Machine code");
  await page.keyboard.type("abcd1234");
  await tabTo(page, page.getByRole("button", { name: "Look up", exact: true }), "Look up code");
  await page.keyboard.press("Enter");
  const trigger = page.getByText("key NzbLsXh8uDCc…", { exact: true });
  await expect(trigger).toBeVisible();
  await expect(
    page.getByRole("checkbox", { name: "Approve as you", exact: true })
  ).not.toBeChecked();
  return tabSurface(page, trigger, thumbprint);
}

async function signInThumbprint(page: Page): Promise<TooltipCaseSurface> {
  if (!usesFakeBroker) throw new Error("c-tooltip sign-in thumbprint requires the fake broker");
  await setSignIns([
    {
      ...boxSignIn,
      machine: "preceding@example-project.iam.gserviceaccount.com",
      signin_id: "22222222-2222-4222-8222-222222222222",
      thumbprint: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
    },
    boxSignIn,
  ]);
  await page.goto("/settings");
  const section = page.getByRole("region", { name: "Sign-ins", exact: true });
  const rows = section.locator("tbody tr");
  await expect(rows).toHaveCount(2);
  const row = rows.filter({ hasText: boxSignIn.machine });
  const trigger = row.getByText("key NzbLsXh8uDCc…", { exact: true });
  await expect(trigger).toBeVisible();
  return tabSurface(page, trigger, thumbprint);
}

const fields = {
  repository: { label: "Deploy repository", words: "acme/widgets" },
  workflow: { label: "Deploy workflow", words: ".github/workflows/deploy.yml" },
  "apply-step": { label: "Production apply step", words: "Apply production resources" },
  "staging-e2e": { label: "Staging end-to-end job", words: "staging-e2e / run" },
  "staging-deploy": { label: "Staging deploy job", words: "staging-release / apply" },
  "checks-rollup": { label: "PR checks roll-up job", words: "checks-complete" },
  "checks-workflow": { label: "PR checks workflow", words: ".github/workflows/pr-checks.yml" },
} as const;

async function settingsField(
  page: Page,
  host: "settings" | "delivery",
  field: keyof typeof fields
): Promise<TooltipCaseSurface> {
  if (host === "settings") await seedDeliveryFixture();
  await page.goto(`/${host}`);
  const { label, words } = fields[field];
  const input = page.getByRole("textbox", { name: label, exact: true });
  await expect(input).toBeVisible();
  await tabTo(page, input, `${host} ${label}`);
  await page.keyboard.press("ControlOrMeta+A");
  await page.keyboard.type(words);
  await expect(input).toHaveValue(words);
  await page.keyboard.press("Tab");
  await page.keyboard.press("Escape");
  await expect(page.getByRole("tooltip")).toHaveCount(0);
  return tabSurface(page, input, words);
}

async function measure(page: Page, overflow: boolean): Promise<TooltipCaseSurface> {
  await seedDeliveryFixture();
  await createProject({ key: "TIP", name: "Tooltip unowned P0s" });
  const keys: string[] = [];
  for (let index = 1; index <= 7; index += 1) {
    const issue = await createIssue({
      force: true,
      priority: 0,
      project: "TIP",
      title: `Unowned tooltip issue ${index}`,
    });
    keys.push(issue.key);
  }
  await page.goto(`/delivery?${TIMELINE_FIXTURE_QUERY}`);
  const card = page.locator('[data-kpi="P0 issues with no owner"]');
  const links = card.getByRole("link");
  await expect(links).toHaveText(["ACME-1", ...keys.slice(0, 5)]);
  if (!overflow) {
    const key = keys[0];
    if (key === undefined) throw new Error("c-tooltip unowned-issue fixture created no issue");
    const trigger = card.getByRole("link", { name: key, exact: true });
    return tabSurface(page, trigger, "Unowned tooltip issue 1");
  }
  return tabSurface(page, card.getByText("+2 more", { exact: true }), keys.slice(5).join(", "));
}

type PRSite = "merged" | "pr" | "title" | "parentAgent" | "leadTime";

async function prCell(page: Page, site: PRSite): Promise<TooltipCaseSurface> {
  await deliveryPage(page, true);
  const table = page.getByTestId("delivery-pr-list");
  const row = table.locator('[data-pr-row="acme/widgets#1"]');
  await expect(row).toBeVisible();
  await expect(row).toHaveAttribute("tabindex", "-1");
  await expect(table.locator(`th[data-column="${site}"]`)).toHaveCount(1);
  const index = await table
    .locator("thead th")
    .evaluateAll(
      (headers, column) =>
        headers.findIndex((header) => header.getAttribute("data-column") === column),
      site
    );
  expect(index, `${site} is a drawn column`).toBeGreaterThanOrEqual(0);
  const cell = row.locator(":scope > td").nth(index);
  const words = {
    merged: await localDate(page, "2024-06-01T01:00:00Z"),
    pr: "acme/widgets#1",
    title: "feat: a shipped widget",
    parentAgent: "No session",
    leadTime: "Merge to production",
  }[site];
  const trigger =
    site === "pr"
      ? cell.getByRole("link")
      : site === "title"
        ? cell.locator("[data-pr-open]")
        : cell.locator(":scope > span > span");
  await expect(trigger).toHaveCount(1);
  const surface = tabSurface(page, trigger, words);
  if (site !== "title") return surface;
  return {
    ...surface,
    reachByKeyboard: async () => {
      const rows = table.locator("tbody tr[data-pr-row]");
      await expect(rows).toHaveCount(2);
      const first = rows.first();
      const last = rows.last();
      await tabTo(page, first.getByRole("link"), "First PR anchor");
      await page.keyboard.press("ArrowDown");
      await expect(last).toBeFocused();
      await page.keyboard.press("ArrowUp");
      await expect(first).toBeFocused();
      await tabTo(page, first.getByRole("link"), "First PR anchor for End");
      await page.keyboard.press("End");
      await expect(last).toBeFocused();
      await tabTo(page, last.getByRole("link"), "Last PR anchor for Home");
      await page.keyboard.press("Home");
      await expect(first).toBeFocused();
      for (const key of ["o", "Enter"]) {
        await page.keyboard.press(key);
        const details = page.getByRole("dialog", { name: "Details", exact: true });
        await expect(details).toBeVisible();
        await expect(
          details.getByRole("button", { name: "Close details", exact: true })
        ).toBeFocused();
        await page.keyboard.press("Escape");
        await expect(details).toHaveCount(0);
        await tabTo(page, first.getByRole("link"), "First PR anchor after Details");
        await page.keyboard.press("ArrowUp");
        await expect(first).toBeFocused();
      }
      await tabTo(page, trigger, "PR title tooltip");
      await page.keyboard.press("Enter");
      await expect(page.getByRole("dialog", { name: "Details", exact: true })).toHaveCount(0);
    },
  };
}

const cardDetails = {
  pr_ci: "PR Checks on a pull request, from run start to its last job",
  staging_e2e: "staging-e2e / run",
  staging_apply: "staging-release / apply",
  production_apply: "widgets-release / widgets-release",
  merge_to_production: "DORA lead time, PRs by the day they merged",
  opened_to_merge: "Opened to merged, every merged PR, by the day it merged",
} as const;

async function pipelineCard(
  page: Page,
  metric: keyof typeof cardDetails
): Promise<TooltipCaseSurface> {
  await pipelinePage(page);
  const words = cardDetails[metric];
  return tabSurface(
    page,
    page.locator(`[data-metric="${metric}"]`).getByText(words, { exact: true }),
    words
  );
}

async function sessionLabel(page: Page): Promise<TooltipCaseSurface> {
  await seedSessionGroupsFixture();
  await page.goto("/delivery");
  await expect(page.getByTestId("delivery-chart")).toBeVisible();
  await tabTo(page, page.getByRole("button", { name: "Filter", exact: true }), "Delivery Filter");
  await page.keyboard.press("Enter");
  await tabTo(page, page.getByRole("button", { name: "Edit groups", exact: true }), "Edit groups");
  await page.keyboard.press("Enter");
  const dialog = page.getByRole("dialog", { name: "Session groups", exact: true });
  const close = dialog.getByRole("button", { name: "Close session groups", exact: true });
  await expect(close).toBeFocused();
  const agent = dialog.locator('[data-agent-name="e2e-planner-1"]');
  const checkbox = agent.getByRole("checkbox", { name: "Planner, first run", exact: true });
  const label = agent.locator("label");
  await expect(checkbox).not.toBeChecked();
  const id = await checkbox.getAttribute("id");
  expect(id, "the session checkbox owns its associated label").toBeTruthy();
  await expect(label).toHaveAttribute("for", id!);
  await expect(label).not.toHaveAttribute("tabindex", /.+/u);
  return {
    trigger: label.locator(":scope > span"),
    focusTarget: checkbox,
    words: "Planner, first run (e2e-planner-1)",
    reachByKeyboard: async () => {
      await tabTo(page, checkbox, "Planner checkbox, not its state mark");
      await page.keyboard.press("Space");
      await expect(checkbox).toBeChecked();
      await page.keyboard.press("Space");
      await expect(checkbox).not.toBeChecked();
      await expect(checkbox).toBeFocused();
    },
  };
}

type Source = "prs" | "runs" | "ci" | "dispatch" | "agents" | "events" | "unfetchable";
const reconcileError = "the installation lacks Actions: read on acme/widgets";

async function freshness(
  page: Page,
  host: "delivery" | "pipeline",
  source: Source
): Promise<TooltipCaseSurface> {
  const now = new Date();
  await page.clock.setFixedTime(now);
  if (host === "delivery") await seedDeliveryFixture();
  else await seedPipelineFixture();
  await seedFakeGithub({
    "acme/widgets": { contents: "read", installation_id: 690, pull_requests: "read" },
  });
  await sql(
    `UPDATE delivery_settings SET last_reconcile_at = '2024-06-01T01:00:00Z',
       last_error = '${reconcileError}' WHERE singleton`,
    `UPDATE delivery_pull_requests SET unfetchable_at = '2024-06-01T05:00:00Z',
       unfetchable_reason = 'pull request not found or gone (status 404)'
       WHERE repo = 'acme/widgets' AND number = ${host === "delivery" ? 2 : 12}`
  );
  await page.goto(
    host === "delivery"
      ? `/delivery?${TIMELINE_FIXTURE_QUERY}`
      : `/pipeline?at=${encodeURIComponent(PIPELINE_AT)}`
  );
  const region = page.getByRole("region", { name: "Source freshness", exact: true });
  await expect(region.locator("[data-source]")).toHaveCount(7);
  const checked = await localDate(page, "2024-06-01T01:00:00Z");
  const read = await localDate(page, now.toISOString());
  const words = {
    prs: `PRs: last checked ${checked} by the reconcile; failed since: ${reconcileError}`,
    runs: `Deploy runs: last checked ${checked} by the reconcile; failed since: ${reconcileError}`,
    ci: `PR CI: last checked ${checked} by the reconcile; failed since: ${reconcileError}`,
    dispatch: `Dispatch: read when the page was last answered, ${read}`,
    agents: `Agents: read when the page was last answered, ${read}`,
    events: "Events: no GitHub event processed yet",
    unfetchable:
      "A 404 or 410 from GitHub for this pull request (or its repository) -- see the drill-down for which one and why.",
  }[source];
  return tabSurface(page, region.locator(`[data-source="${source}"]`), words);
}

async function timelineHeader(
  page: Page,
  header: "deploys" | "merges" | "priority" | "no-issue"
): Promise<TooltipCaseSurface> {
  await seedDeliveryFixture();
  const split = header === "priority" || header === "no-issue";
  await page.goto(`/delivery?${TIMELINE_FIXTURE_QUERY}${split ? "&colorBy=priority&lanes=1" : ""}`);
  const chart = page.getByTestId("delivery-chart");
  await expect(chart).toBeVisible();
  const root = chart.locator("../..");
  if (header === "deploys") {
    return tabSurface(
      page,
      root.getByText("Deploys/fails", { exact: true }),
      "Successful deploys, pipeline failures, waiting-to-deploy PRs"
    );
  }
  const label = header === "merges" ? "Merges" : header === "priority" ? "P0" : "No issue";
  const trigger = root.getByText(label, { exact: true }).locator("..");
  return tabSurface(page, trigger, `${label} (${header === "merges" ? 2 : 1})`);
}

async function paneOthers(
  page: Page,
  shape: "drawn" | "fallback" | "unnamed"
): Promise<TooltipCaseSurface> {
  const sessions = drawnMachineSessions(Date.now()).map((session) => {
    const place = session.tmux_place;
    if (place === undefined || place.window_id !== "@1") return session;
    return {
      ...session,
      tmux_place: {
        ...place,
        layout: shape === "fallback" ? undefined : place.layout,
        ...(shape === "unnamed" && place.pane_id === "%2"
          ? { pane_id: "%20", pane_index: 20 }
          : {}),
      },
    };
  });
  await setLiveSessions(sessions);
  await openMachine(page, DRAW_HOST);
  const drawing = page.locator('[data-testid="window-drawing"][data-window="@1"]');
  await expect(drawing).toHaveAttribute("data-drawn", shape === "fallback" ? "list" : "layout");
  const rowId =
    shape === "drawn"
      ? "window-pane"
      : shape === "fallback"
        ? "window-pane-row"
        : "window-unnamed-pane-row";
  const pane = drawing.locator(
    `[data-testid="${rowId}"][data-pane="${shape === "unnamed" ? "%20" : "%2"}"]`
  );
  const trigger = pane.getByTestId("window-pane-others");
  await expect(pane.getByRole("link", { name: "Tester", exact: true })).toBeVisible();
  await expect(trigger.getByTestId("window-pane-other")).toHaveCount(1);
  return tabSurface(page, trigger, "Other sessions naming this pane: Stray");
}

export const tooltipSeeds: Readonly<Record<string, TooltipCaseSeed>> = {
  "architecture-component-status": componentStatus,
  "machine-login-box-thumbprint": boxThumbprint,
  "settings-signin-thumbprint": signInThumbprint,
  "settings-delivery-repository": (page) => settingsField(page, "settings", "repository"),
  "settings-delivery-workflow": (page) => settingsField(page, "settings", "workflow"),
  "settings-delivery-apply-step": (page) => settingsField(page, "settings", "apply-step"),
  "settings-delivery-staging-e2e": (page) => settingsField(page, "settings", "staging-e2e"),
  "settings-delivery-staging-deploy": (page) => settingsField(page, "settings", "staging-deploy"),
  "settings-delivery-checks-rollup": (page) => settingsField(page, "settings", "checks-rollup"),
  "settings-delivery-checks-workflow": (page) => settingsField(page, "settings", "checks-workflow"),
  "delivery-setup-repository": (page) => settingsField(page, "delivery", "repository"),
  "delivery-setup-workflow": (page) => settingsField(page, "delivery", "workflow"),
  "delivery-setup-apply-step": (page) => settingsField(page, "delivery", "apply-step"),
  "delivery-setup-staging-e2e": (page) => settingsField(page, "delivery", "staging-e2e"),
  "delivery-setup-staging-deploy": (page) => settingsField(page, "delivery", "staging-deploy"),
  "delivery-setup-checks-rollup": (page) => settingsField(page, "delivery", "checks-rollup"),
  "delivery-setup-checks-workflow": (page) => settingsField(page, "delivery", "checks-workflow"),
  "delivery-measures-issue": (page) => measure(page, false),
  "delivery-measures-overflow": (page) => measure(page, true),
  "delivery-pr-merged": (page) => prCell(page, "merged"),
  "delivery-pr-id": (page) => prCell(page, "pr"),
  "delivery-pr-title": (page) => prCell(page, "title"),
  "delivery-pr-parent-agent": (page) => prCell(page, "parentAgent"),
  "delivery-pr-lead-time": (page) => prCell(page, "leadTime"),
  "pipeline-card-pr-ci": (page) => pipelineCard(page, "pr_ci"),
  "pipeline-card-staging-e2e": (page) => pipelineCard(page, "staging_e2e"),
  "pipeline-card-staging-apply": (page) => pipelineCard(page, "staging_apply"),
  "pipeline-card-production-apply": (page) => pipelineCard(page, "production_apply"),
  "pipeline-card-merge-to-production": (page) => pipelineCard(page, "merge_to_production"),
  "pipeline-card-opened-to-merge": (page) => pipelineCard(page, "opened_to_merge"),
  "delivery-session-group-label": sessionLabel,
  "delivery-freshness-prs": (page) => freshness(page, "delivery", "prs"),
  "delivery-freshness-runs": (page) => freshness(page, "delivery", "runs"),
  "delivery-freshness-ci": (page) => freshness(page, "delivery", "ci"),
  "delivery-freshness-dispatch": (page) => freshness(page, "delivery", "dispatch"),
  "delivery-freshness-agents": (page) => freshness(page, "delivery", "agents"),
  "delivery-freshness-events": (page) => freshness(page, "delivery", "events"),
  "delivery-freshness-unfetchable": (page) => freshness(page, "delivery", "unfetchable"),
  "pipeline-freshness-prs": (page) => freshness(page, "pipeline", "prs"),
  "pipeline-freshness-runs": (page) => freshness(page, "pipeline", "runs"),
  "pipeline-freshness-ci": (page) => freshness(page, "pipeline", "ci"),
  "pipeline-freshness-dispatch": (page) => freshness(page, "pipeline", "dispatch"),
  "pipeline-freshness-agents": (page) => freshness(page, "pipeline", "agents"),
  "pipeline-freshness-events": (page) => freshness(page, "pipeline", "events"),
  "pipeline-freshness-unfetchable": (page) => freshness(page, "pipeline", "unfetchable"),
  "delivery-timeline-deploys": (page) => timelineHeader(page, "deploys"),
  "delivery-timeline-merges": (page) => timelineHeader(page, "merges"),
  "delivery-timeline-priority": (page) => timelineHeader(page, "priority"),
  "delivery-timeline-no-issue": (page) => timelineHeader(page, "no-issue"),
  "machine-pane-others-drawn": (page) => paneOthers(page, "drawn"),
  "machine-pane-others-fallback": (page) => paneOthers(page, "fallback"),
  "machine-pane-others-unnamed": (page) => paneOthers(page, "unnamed"),
};
