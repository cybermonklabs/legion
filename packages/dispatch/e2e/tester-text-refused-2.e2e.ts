import {
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  getArtifact,
  getAsk,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { afterPress, expectFocus } from "./held-press";
import { askControls, inboxPane } from "./inbox-pane";
import { expect, type Page, type Route, test } from "./test";
import { asUser } from "./users";

const session = { actor: { id: "e2e-session", kind: "session" }, as: "agent" } as const;
const REFUSED =
  /can no longer be read\. You can (?:review|approve) (?:it|the request) once it can be read again\./u;

type Which =
  | "the document shown"
  | "another document of the request"
  | "a version that the request does not name";

for (const which of [
  "the document shown",
  "another document of the request",
  "a version that the request does not name",
] as Which[]) {
  // SLOW(>=2s): seed two documents and a request, then open them in the pane with one text refused.
  test(`own refused text 2, ${which}: ${which.startsWith("a version") ? "nothing is held" : "Approve and Request changes send nothing and say why in sight before any press; a read that succeeds lets both go"}`, async ({
    browser,
  }) => {
    test.setTimeout(150_000);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({
      project: "CORE",
      spec: "The plan.",
      title: "Hang the lanterns",
    });
    const checks = await createIssueArtifact(issue.key, {
      content: "# Verification\n\nOne check.\n",
      name: "verification.md",
    });
    const spec = issue.primary_artifact_id;
    if (which.startsWith("a version"))
      await editArtifact(
        spec,
        {
          ops: [{ find: "The plan.", op: "replace", with: "The plan, changed." }],
          summary: "The plan changed",
        },
        session
      );
    const { ask } = withOpenedAsk(
      await requestApproval(spec, { include_verification: true }, session)
    );
    const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1280 } });
    try {
      const page: Page = await context.newPage();
      const id = which === "another document of the request" ? checks.artifact.id : spec;
      const only = which.startsWith("a version") ? "/versions/1" : "";
      const state = { out: true, refused: [] as string[] };
      await page.route(
        (url) =>
          url.pathname.startsWith(`/api/v1/artifacts/${id}/`) &&
          (only === ""
            ? /\/(text|versions\/\d+)$/u.test(url.pathname)
            : url.pathname.endsWith(only)),
        async (route: Route) => {
          if (!state.out || route.request().method() !== "GET") return route.fallback();
          state.refused.push(new URL(route.request().url()).pathname.replace(id, "ID"));
          return route.fulfill({
            json: { code: "FORBIDDEN", error: "not your document" },
            status: 403,
          });
        }
      );
      const sent: string[] = [];
      page.on("request", (request) => {
        const { pathname } = new URL(request.url());
        if (
          request.method() !== "GET" &&
          (pathname.includes(ask.id) || pathname.includes("/reviews"))
        )
          sent.push(`${request.method()} ${pathname}`);
      });
      await page.goto("/");
      const card = await askControls(page, ask.id);
      const pane = inboxPane(page);
      const approve = card.getByRole("button", { exact: true, name: "Approve" });
      const changes = card.getByRole("button", { exact: true, name: "Request changes" });
      await expect(approve).toBeVisible();
      if (which === "another document of the request") {
        await expect(
          approve,
          "STEP the first document is there, and Approve is free"
        ).not.toHaveAttribute("aria-disabled", "true");
        await pane.locator(`[data-approval-document-tab="${id}"]`).click();
      }
      if (which.startsWith("a version")) {
        await expect(
          approve,
          "STEP the named version is there, and Approve is free"
        ).not.toHaveAttribute("aria-disabled", "true");
        await pane.locator("[data-approval-version]").selectOption("1");
      }
      await expect
        .poll(() => state.refused.length, { message: "STEP the text is refused", timeout: 20_000 })
        .toBeGreaterThanOrEqual(1);
      await page.waitForTimeout(1500);
      console.log(
        "REFUSED",
        JSON.stringify(state.refused),
        "APPROVE",
        await approve.getAttribute("aria-disabled"),
        "CHANGES",
        await changes.getAttribute("aria-disabled")
      );
      console.log("PANE", (await pane.innerText()).replace(/\s+/gu, " ").slice(0, 700));

      if (which.startsWith("a version")) {
        await expect(approve, "STEP Approve is not held").not.toHaveAttribute(
          "aria-disabled",
          "true"
        );
        await expect(changes, "STEP Request changes is not held").not.toHaveAttribute(
          "aria-disabled",
          "true"
        );
        await expect(pane.getByText(REFUSED), "STEP no reason stands there").toHaveCount(0);
        await approve.press("Enter");
        await expect
          .poll(async () => (await getAsk(ask.id, { login: "alice" })).ask.state, {
            message: "STEP Approve goes through",
          })
          .toBe("answered");
        expect(
          (await getArtifact(spec, { login: "alice" })).approval,
          "STEP the named version is approved"
        ).toMatchObject({ state: "approved", version: 2 });
        return;
      }

      const why = card.getByText(REFUSED).filter({ visible: true });
      await expect(
        why.first(),
        "STEP the reason stands on the screen before any press"
      ).toBeInViewport();
      for (const [name, control] of [
        ["Approve", approve],
        ["Request changes", changes],
      ] as const) {
        await expect(control, `STEP ${name} is held`).toHaveAttribute("aria-disabled", "true");
        await expect(control, `STEP ${name} is not disabled natively`).not.toHaveAttribute(
          "disabled",
          ""
        );
        await control.focus();
        await page.keyboard.press("Enter");
        await afterPress(page);
        await expectFocus(control, {
          message: `STEP ${name} keeps the focus after a refused press`,
          timeout: 2000,
        });
        await control.click({ force: true });
        await page.waitForTimeout(1000);
        expect(sent, `STEP ${name} sends nothing`).toEqual([]);
        await expect(
          card.getByRole("textbox", { exact: true, name: "Reason (required)" }),
          `STEP ${name} asks for no reason`
        ).toHaveCount(0);
      }

      if (which === "another document of the request") {
        await pane.locator(`[data-approval-document-tab="${spec}"]`).click();
        await page.waitForTimeout(1500);
        console.log(
          "BACK ON THE FIRST DOCUMENT: APPROVE",
          await approve.getAttribute("aria-disabled"),
          "WHY",
          await why.allInnerTexts()
        );
        await pane.locator(`[data-approval-document-tab="${id}"]`).click();
        await page.waitForTimeout(500);
      }

      state.out = false;
      await expect(
        pane.getByRole("button", { name: /^Retry/u }).filter({ visible: true }),
        "a refusal draws no Retry"
      ).toHaveCount(0);
      await page.reload();
      await expect(approve, "STEP a read that succeeds lets Approve go").not.toHaveAttribute(
        "aria-disabled",
        "true"
      );
      await expect(
        changes,
        "STEP a read that succeeds lets Request changes go"
      ).not.toHaveAttribute("aria-disabled", "true");
      await expect(why).toHaveCount(0);
      await approve.press("Enter");
      await expect
        .poll(async () => (await getArtifact(spec, { login: "alice" })).approval?.state, {
          message: "STEP the approval is recorded",
        })
        .toBe("approved");
      expect(sent, "STEP it is sent once").toHaveLength(1);
    } finally {
      await context.close();
    }
  });
}
