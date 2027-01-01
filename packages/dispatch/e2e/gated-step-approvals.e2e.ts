/** @stack real gate state is the server's computation over versions; server-computed gate state;
 *  the write answers both steps server-side */
import { presetPath } from "../web/src/features/issue-page/issue-address";
import {
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  getArtifact,
  listIssueAsks,
  requestApproval,
  reviewArtifact,
  setGatedSteps,
} from "./api";
import { openDetailsDrawer } from "./issue-page-option";
import { expect, type Locator, type Page, test } from "./test";
import { assertPageFits, assertWhole } from "./unclipped";
import { asUser } from "./users";

const session = {
  actor: { kind: "session" as const, id: "e2e-session", origin: { session_title: "architect" } },
  as: "agent" as const,
};

function approvalSteps(page: Page): Locator {
  return page.getByRole("list", { name: "Approvals" });
}

function stepEntry(page: Page, step: string): Locator {
  return approvalSteps(page).locator(`[data-approval-step="${step}"]`);
}

function stateActions(page: Page): Locator {
  return page.getByTestId("issue-state-actions");
}

test("a root issue of a project gating both steps reads each step's own document: approved and changed since, and awaiting", async ({
  browser,
}) => {
  await createProject({ key: "GATESTEPS", name: "Both steps" });
  expect(await setGatedSteps("GATESTEPS", ["criteria", "spec"])).toMatchObject({
    project: "GATESTEPS",
    steps: ["criteria", "spec"],
  });
  const issue = await createIssue({
    project: "GATESTEPS",
    spec: "The plan.",
    title: "Design gate",
  });

  const verification = await createIssueArtifact(issue.key, {
    content: "# Verification\n\nOne check.\n",
    name: "verification.md",
  });
  expect(
    (await reviewArtifact(verification.artifact.id, { state: "approved" }, { login: "alice" }))
      .version
  ).toBe(1);
  await editArtifact(
    verification.artifact.id,
    { ops: [{ op: "replace", find: "One check.", with: "Two checks." }] },
    session
  );
  expect((await getArtifact(verification.artifact.id, { login: "alice" })).approval).toMatchObject({
    latest_version: 2,
    state: "stale",
    version: 1,
  });

  expect((await requestApproval(issue.primary_artifact_id, {}, session)).version).toBe(1);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);

    await expect(approvalSteps(page).locator("[data-approval-step]")).toHaveCount(2);
    expect(
      await approvalSteps(page)
        .locator("[data-approval-step]")
        .evaluateAll((entries) => entries.map((entry) => entry.getAttribute("data-approval-step")))
    ).toEqual(["criteria", "spec"]);

    const criteriaEntry = stepEntry(page, "criteria");
    await expect(criteriaEntry).toContainText("Verification");
    await expect(
      criteriaEntry.getByRole("button", { name: "Approved v1 · changed since" })
    ).toBeVisible();

    const specEntry = stepEntry(page, "spec");
    await expect(specEntry).toContainText("Spec");
    await expect(specEntry.getByRole("button", { name: "Awaiting approval" })).toBeVisible();

    await expect(specEntry.getByRole("button", { exact: true, name: "Approve" })).toBeVisible();
    await expect(
      specEntry.getByRole("button", { exact: true, name: "Request changes" })
    ).toBeVisible();
    await expect(criteriaEntry.getByRole("button", { exact: true, name: "Approve" })).toHaveCount(
      0
    );
    await expect(
      criteriaEntry.getByRole("button", { exact: true, name: "Request changes" })
    ).toHaveCount(0);
    await expect(
      stateActions(page).getByRole("button", { exact: true, name: "Approve" })
    ).toHaveCount(1);
  } finally {
    await alice.close();
  }
});

test("a gated step whose document nobody has written reads Not requested rather than nothing", async ({
  browser,
}) => {
  await createProject({ key: "GATEGAP", name: "A missing document" });
  await setGatedSteps("GATEGAP", ["criteria", "spec"]);
  const issue = await createIssue({
    project: "GATEGAP",
    spec: "The plan.",
    title: "No Verification document",
  });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    await expect(approvalSteps(page).locator("[data-approval-step]")).toHaveCount(2);

    const criteriaEntry = stepEntry(page, "criteria");
    await expect(criteriaEntry).toContainText("Verification");
    await expect(criteriaEntry).toContainText("Not requested");
    await expect(criteriaEntry.getByRole("button")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("a project whose deployment publishes no gate keeps the header's one chip for the primary document", async ({
  browser,
}) => {
  await createProject({ key: "UNGATED", name: "Ungated" });
  const issue = await createIssue({ project: "UNGATED", spec: "The plan.", title: "No gate" });
  await requestApproval(issue.primary_artifact_id, {}, session);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    const actions = stateActions(page);
    await expect(actions.getByRole("button", { name: "Awaiting approval" })).toBeVisible();
    await expect(actions.getByRole("button", { exact: true, name: "Approve" })).toBeVisible();
    await expect(
      actions.getByRole("button", { exact: true, name: "Request changes" })
    ).toBeVisible();
    await expect(page.getByTestId("issue-approval-steps")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("a child issue of a gated project keeps the header's one chip: only a root issue stands in the gate", async ({
  browser,
}) => {
  await createProject({ key: "GATECHILD", name: "A gated tree" });
  await setGatedSteps("GATECHILD", ["criteria", "spec"]);
  const root = await createIssue({
    project: "GATECHILD",
    spec: "The root plan.",
    title: "The root",
  });
  const child = await createIssue({
    parent: root.key,
    project: "GATECHILD",
    spec: "The child plan.",
    title: "The child",
  });
  await requestApproval(child.primary_artifact_id, {}, session);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();

    await page.goto(`/issues/${root.key}`);
    await expect(approvalSteps(page).locator("[data-approval-step]")).toHaveCount(2);

    await page.goto(`/issues/${child.key}`);
    const actions = stateActions(page);
    await expect(actions.getByRole("button", { name: "Awaiting approval" })).toBeVisible();
    await expect(actions.getByRole("button", { exact: true, name: "Approve" })).toBeVisible();
    await expect(
      actions.getByRole("button", { exact: true, name: "Request changes" })
    ).toBeVisible();
    await expect(page.getByTestId("issue-approval-steps")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("one request over two documents reads the same on both steps, and one Request changes answers it once for both", async ({
  browser,
}) => {
  await createProject({ key: "GATEBOTH", name: "Two documents" });
  await setGatedSteps("GATEBOTH", ["criteria", "spec"]);
  const issue = await createIssue({
    project: "GATEBOTH",
    spec: "The plan.",
    title: "Both documents at once",
  });
  const verification = await createIssueArtifact(issue.key, {
    content: "# Verification\n\nOne check.\n",
    name: "verification.md",
  });
  const opened = await requestApproval(
    issue.primary_artifact_id,
    { include_verification: true },
    session
  );
  if (opened.ask === null) throw new Error("the approval request opened no ask");
  expect(opened.ask.question).toBe("Approve spec.md (version 1) and verification.md (version 1)?");

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);

    const awaiting = "Awaiting approval of spec.md v1 and verification.md v1";
    await expect(stepEntry(page, "criteria").getByRole("button", { name: awaiting })).toBeVisible();
    await expect(stepEntry(page, "spec").getByRole("button", { name: awaiting })).toBeVisible();

    await stepEntry(page, "spec")
      .getByRole("button", { exact: true, name: "Request changes" })
      .click();
    const dialog = page.getByRole("dialog", { name: "Request changes" });
    await dialog.getByLabel("Reason").fill("Name the rollback path.");
    await dialog.getByRole("button", { exact: true, name: "Request changes" }).click();

    await expect(
      stepEntry(page, "spec").getByRole("button", { name: "Changes requested" })
    ).toBeVisible();
    await expect(
      stepEntry(page, "criteria").getByRole("button", { name: "Changes requested" })
    ).toBeVisible();
    for (const id of [issue.primary_artifact_id, verification.artifact.id]) {
      await expect
        .poll(async () => (await getArtifact(id, { login: "alice" })).approval?.state)
        .toBe("changes_requested");
    }

    const asks = await listIssueAsks(issue.key, { login: "alice" });
    expect(asks.map((ask) => [ask.id, ask.kind, ask.state])).toEqual([
      [opened.ask.id, "approval", "answered"],
    ]);
  } finally {
    await alice.close();
  }
});

test("Approve on the spec step of today's issue header approves the spec on the server", async ({
  browser,
}) => {
  await createProject({ key: "GATEAPPR", name: "Approve a step" });
  await setGatedSteps("GATEAPPR", ["criteria", "spec"]);
  const issue = await createIssue({
    project: "GATEAPPR",
    spec: "The plan.",
    title: "Approve the spec step",
  });
  expect((await requestApproval(issue.primary_artifact_id, {}, session)).version).toBe(1);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    const spec = stepEntry(page, "spec");
    await expect(spec.getByRole("button", { name: "Awaiting approval" })).toBeVisible();

    await spec.getByRole("button", { exact: true, name: "Approve" }).click();

    await expect
      .poll(async () => (await getArtifact(issue.primary_artifact_id, { login: "alice" })).approval)
      .toMatchObject({ state: "approved", version: 1 });
    await expect(spec.getByRole("button", { name: "Approved v1" })).toBeVisible();
    await expect(spec.getByRole("button", { exact: true, name: "Approve" })).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("a long changes-requested reason names its step and its reviewer whole, and fits every width @phone", async ({
  browser,
}) => {
  await createProject({ key: "GATEREASON", name: "A long reason" });
  await setGatedSteps("GATEREASON", ["criteria", "spec"]);
  const issue = await createIssue({
    project: "GATEREASON",
    spec: "The plan.",
    title: "The reason the gate stays shut",
  });
  const reason =
    "Name the rollback path for every region before this gate opens: the spec says the live " +
    "sync replaces the nightly export, and it does not say what a region falls back to while " +
    "the sync is down, who decides to fall back, or how the export is started again once the " +
    "sync returns.";
  await reviewArtifact(
    issue.primary_artifact_id,
    { reason, state: "changes_requested" },
    { login: "alice" }
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);

    await expect(
      stepEntry(page, "spec").getByRole("button", { name: "Changes requested" })
    ).toBeVisible();
    const line = page.locator('[data-approval-step-reason="spec"]');
    await expect(line).toHaveText(`Spec: alice requested changes on v1 · ${reason}`);

    for (const width of [null, 320, 1440]) {
      if (width !== null) {
        await page.setViewportSize({ height: 844, width });
      }
      await assertWhole(line);
      await assertPageFits(page);
    }
  } finally {
    await alice.close();
  }
});

test("a deployment that gates the Verification document, but not the spec, keeps the primary document's own approval and its controls", async ({
  browser,
}) => {
  await createProject({ key: "GATENOSPEC", name: "No spec step" });
  await setGatedSteps("GATENOSPEC", ["criteria"]);
  const issue = await createIssue({
    project: "GATENOSPEC",
    spec: "The plan.",
    title: "The spec is no step of this gate",
  });
  await requestApproval(issue.primary_artifact_id, {}, session);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    await expect(approvalSteps(page).locator("[data-approval-step]")).toHaveCount(1);

    const actions = stateActions(page);
    await expect(actions.getByRole("button", { name: "Awaiting approval" })).toBeVisible();
    await expect(actions.getByRole("button", { exact: true, name: "Approve" })).toBeVisible();
    await expect(
      actions.getByRole("button", { exact: true, name: "Request changes" })
    ).toBeVisible();
  } finally {
    await alice.close();
  }
});

test("a gate with no step for the primary document, and the longest awaiting label, fits every width @phone", async ({
  browser,
}) => {
  await createProject({ key: "GATEWIDE", name: "Chip beside steps" });
  await setGatedSteps("GATEWIDE", ["criteria"]);
  const issue = await createIssue({
    project: "GATEWIDE",
    spec: "The plan.",
    title: "The gate names no step for the primary document",
  });
  await createIssueArtifact(issue.key, {
    content: "# Verification\n\nOne check.\n",
    name: "verification.md",
  });
  await requestApproval(issue.primary_artifact_id, { include_verification: true }, session);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    const actions = stateActions(page);
    await expect(actions.getByRole("button", { exact: true, name: "Approve" })).toBeVisible();
    await expect(approvalSteps(page).locator("[data-approval-step]")).toHaveCount(1);
    for (const width of [null, 320, 1440]) {
      if (width !== null) {
        await page.setViewportSize({ height: 844, width });
      }
      await assertPageFits(page);
    }
  } finally {
    await alice.close();
  }
});

test("the longest awaiting label alone in an ungated header fits every width @phone", async ({
  browser,
}) => {
  await createProject({ key: "WIDECHIP", name: "The chip alone" });
  const issue = await createIssue({
    project: "WIDECHIP",
    spec: "The plan.",
    title: "No gate, and the longest label the chip can carry",
  });
  await createIssueArtifact(issue.key, {
    content: "# Verification\n\nOne check.\n",
    name: "verification.md",
  });
  await requestApproval(issue.primary_artifact_id, { include_verification: true }, session);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    const chip = stateActions(page).getByRole("button", {
      exact: true,
      name: "Awaiting approval of spec.md v1 and verification.md v1",
    });
    await expect(chip).toBeVisible();
    await expect(page.getByTestId("issue-approval-steps")).toHaveCount(0);

    for (const width of [null, 320, 1440]) {
      if (width !== null) {
        await page.setViewportSize({ height: 844, width });
      }
      await assertWhole(chip);
      await assertPageFits(page);
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the project's gate changed twice while the issue page is open, each change waited on
test("the issue page follows a change of its project's gate", async ({ browser }) => {
  await createProject({ key: "GATEMOVE", name: "A moving gate" });
  await setGatedSteps("GATEMOVE", ["spec"]);
  const issue = await createIssue({
    project: "GATEMOVE",
    spec: "The plan.",
    title: "A root under a moving gate",
  });
  const steps = (page: Page) =>
    approvalSteps(page)
      .locator("[data-approval-step]")
      .evaluateAll((entries) => entries.map((entry) => entry.getAttribute("data-approval-step")));

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    await expect(approvalSteps(page).locator("[data-approval-step]")).toHaveCount(1);
    expect(await steps(page)).toEqual(["spec"]);

    await setGatedSteps("GATEMOVE", ["criteria", "spec"]);
    await expect(approvalSteps(page).locator("[data-approval-step]")).toHaveCount(2);
    expect(await steps(page)).toEqual(["criteria", "spec"]);
    await expect(stepEntry(page, "criteria")).toContainText("Verification");
    await expect(stepEntry(page, "criteria")).toContainText("Not requested");

    await setGatedSteps("GATEMOVE", []);
    await expect(page.getByTestId("issue-approval-steps")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// Below 1280 px by touch the app gives each button a box of 44 px. From 1280 px a chip is 28 px and a
// text button one line of 20 px, and the press area around each is 44 px.
function detailsHeights(width: number, requests: number): number[] {
  const reviews = Array.from({ length: 2 * requests }, () => (width < 1280 ? 44 : 20));
  return [...(width < 1280 ? [44, 44] : [28, 28]), ...reviews];
}

for (const { beside, header, inDetails, key, properties, query, requests, widths } of [
  {
    beside: " and takes none from the status, the priority or the assignee",
    header: "today's header",
    inDetails: false,
    key: "GATETOUCH",
    properties: 3,
    query: "",
    requests: 1,
    widths: [1280],
  },
  {
    beside: "",
    header: "the new page's Details",
    inDetails: true,
    key: "GATETAP",
    properties: 0,
    query: "?issue_page=new",
    requests: 2,
    widths: [820, 1024, 1280],
  },
]) {
  test(`with a touch screen at ${widths.join(", ")} px each control of an approval in ${header} has 44 px of its own to press${beside}, also on several lines`, async ({
    browser,
  }) => {
    await createProject({ key, name: "Both steps by touch" });
    await setGatedSteps(key, ["criteria", "spec"]);
    const issue = await createIssue({ project: key, spec: "The plan.", title: "By touch" });
    const verification = await createIssueArtifact(issue.key, {
      content: "# Verification\n\nOne check.\n",
      name: "verification.md",
    });
    await requestApproval(issue.primary_artifact_id, { summary: "Read it." }, session);
    await requestApproval(verification.artifact.id, { summary: "Read it." }, session);

    const alice = await asUser(browser, "alice", {
      hasTouch: true,
      viewport: { height: 900, width: 1280 },
    });
    try {
      const page = await alice.newPage();
      await page.goto(`${presetPath(issue.key, "spec")}${query}`);
      const actions = inDetails
        ? page
            .locator("aside[data-details] section#issue-property-group-review")
            .getByTestId("issue-review")
        : stateActions(page);
      if (inDetails) await openDetailsDrawer(page);
      await expect(actions.getByRole("button", { name: "Awaiting approval" })).toHaveCount(2);
      await expect(actions.getByRole("button", { name: /^Request changes\b/ })).toHaveCount(
        requests
      );
      const read = (row: HTMLElement, held: string) => {
        row.style.maxWidth = held;
        row.scrollIntoView({ block: "center" });
        const nameOf = (control: Element | null | undefined) =>
          control?.getAttribute("aria-label") ?? control?.textContent ?? "nothing";
        const wrong = new Set<string>();
        const press = (control: Element, away: readonly number[], hasOwnArea = true) => {
          const face = control.getBoundingClientRect();
          for (const x of [face.left + face.width * 0.2, face.left + face.width * 0.8]) {
            for (const by of away) {
              const y = face.top + face.height / 2 + by;
              const hit = document.elementFromPoint(x, y)?.closest("button, select, a[href]");
              if (hit === control || (hit == null && !hasOwnArea)) continue;
              wrong.add(
                `${nameOf(hit)} takes a press ${by} px from the middle of ${nameOf(control)}`
              );
            }
          }
        };
        const chips = [...row.querySelectorAll('button[aria-haspopup="dialog"]')].filter((chip) =>
          chip.textContent?.startsWith("Awaiting approval")
        );
        const reviews = [...row.querySelectorAll("button")].filter((button) =>
          /^(Approve|Request changes)\b/.test(nameOf(button))
        );
        const properties = row.querySelectorAll('[role="combobox"], button[aria-labelledby]');
        for (const control of [...chips, ...reviews]) press(control, [-21, 21]);
        for (const control of properties) press(control, [-21, 21], false);
        for (const control of row.querySelectorAll("button, select, a[href]")) {
          const { height } = control.getBoundingClientRect();
          if (height > 0) press(control, [1 - height / 2, height / 2 - 1]);
        }
        const tops = (controls: readonly Element[]) =>
          controls.map((control) => control.getBoundingClientRect().top);
        return {
          chipLines: new Set(tops(chips)).size,
          coarse: matchMedia("(any-pointer: coarse)").matches,
          cut: reviews
            .filter((button) =>
              [button, ...button.querySelectorAll("*")].some(
                (part) => part.scrollWidth > part.clientWidth && part.clientWidth > 0
              )
            )
            .map(nameOf),
          heights: [...chips, ...reviews].map((control) => control.getBoundingClientRect().height),
          properties: properties.length,
          wrong: [...wrong],
        };
      };
      for (const width of widths) {
        await page.setViewportSize({ height: 900, width });
        if (inDetails) await openDetailsDrawer(page);
        for (const held of ["420px", ""]) {
          const drawn = await actions.evaluate(read, held);
          const where = `at ${width} px${held === "" ? "" : `, the row held at ${held}`}`;
          expect(drawn.coarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
          expect(
            drawn.properties,
            properties === 0
              ? `the approvals' row holds a status, a priority or an assignee ${where}`
              : `UNKNOWN: no status, priority or assignee ${where}`
          ).toBe(properties);
          if (held !== "") {
            expect(drawn.chipLines, `UNKNOWN: the approvals stand on one line ${where}`).toBe(2);
          }
          expect(drawn.heights, where).toEqual(
            inDetails ? detailsHeights(width, requests) : Array.from({ length: 4 }, () => 28)
          );
          expect(drawn.cut, `the words of a control are cut ${where}`).toEqual([]);
          expect.soft(drawn.wrong, where).toEqual([]);
        }
      }
    } finally {
      await alice.close();
    }
  });
}
