import { mkdirSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

import { signIn } from "@legion/dispatch-e2e/users";
import { expect, test } from "@playwright/test";

import { startMachineLogin, startSecretRequest, waitForOutput } from "./agent";
import { broker, dispatch, machineLoginPath, operator, printed, rigState } from "./flow";

const assets = join(dirname(fileURLToPath(import.meta.url)), "../../public/media/broker");

test("the pages a person approves broker requests on", async ({ browser }) => {
  test.setTimeout(300_000);
  const rig = rigState();
  mkdirSync(assets, { recursive: true });
  const context = await browser.newContext({
    baseURL: rig.dispatchUrl,
    deviceScaleFactor: 2,
    viewport: { height: 800, width: 1280 },
  });
  await signIn(context, operator);
  const page = await context.newPage();

  const login = await startMachineLogin(rig.agentExec);
  await page.goto(machineLoginPath);
  await dispatch.codeField(page).fill(login.code);
  await dispatch.lookUp(page).click();
  await expect(dispatch.machineLoginRecord(page)).toBeVisible();
  await page.screenshot({ path: join(assets, "machine-login.png") });
  await dispatch.approve(page).click();
  await expect(dispatch.machineLoginApproved(page)).toBeVisible();
  expect((await login.done).code).toBe(0);

  const request = await startSecretRequest(rig.agentExec);
  await page.goto(request.approveUrl);
  await expect(broker.signedIn(page)).toBeVisible();
  await page.goto("/");
  const row = dispatch.inboxRequest(page);
  await expect(row).toHaveAttribute("href", request.approveUrl);
  await page.screenshot({ path: join(assets, "inbox-credential-request.png") });
  const [brokerTab] = await Promise.all([context.waitForEvent("page"), row.click()]);
  await expect(brokerTab).toHaveURL(request.approveUrl);
  await expect(broker.requestReason(brokerTab)).toBeVisible();
  await expect(brokerTab.locator(`#record-${request.recordId}`)).toBeVisible();
  await brokerTab.screenshot({ path: join(assets, "credential-request.png") });
  await broker.approve(brokerTab).click();
  await expect(broker.requestGranted(brokerTab)).toBeVisible();
  await waitForOutput(request, printed.keyReached, "the command's output");
  await brokerTab.screenshot({ path: join(assets, "credential-request-approved.png") });

  await page.goto("/settings");
  const grants = dispatch.liveGrants(page);
  await expect(grants.getByText("DEMO_API_KEY")).toBeVisible();
  await grants.screenshot({ path: join(assets, "live-grants.png") });

  request.end();
  const ran = await request.done;
  expect(ran.code, ran.stderr).toBe(0);
  await context.close();
});
