import type { Locator, Page } from "@playwright/test";

export const operator = "alice@example.com";
export const agentHost = "example-host-build";
export const reason = "Publish the docs preview for PR 42 with the demo API";

export interface RigState {
  agentExec: string;
  dispatchUrl: string;
}

export function rigState(): RigState {
  const value = (name: string): string => {
    const found = process.env[name];
    if (found === undefined || found === "") {
      throw new Error(
        `${name} is unset: run this under docs/site/media/broker/rig.sh -- <command>`
      );
    }
    return found;
  };
  return {
    agentExec: value("BROKER_RIG_AGENT_EXEC"),
    dispatchUrl: value("BROKER_RIG_DISPATCH_URL"),
  };
}

export const printed = {
  loginCode: /machine login code: ([A-Z0-9]{4}-[A-Z0-9]{4})/,
  requestWaiting: /request (\S+) to .+ is waiting for approval/,
  approvePage: /(https?:\/\/\S+\/approve\/([0-9a-f]{64}))/,
  keyReached: /DEMO_API_KEY reached this command/,
};

export const machineLoginPath = "/credentials/machine";

export const dispatch = {
  machineLoginHeading: (page: Page): Locator =>
    page.getByRole("heading", { name: "Enter machine login code" }),
  codeField: (page: Page): Locator => page.getByLabel("Code shown on the machine"),
  lookUp: (page: Page): Locator => page.getByRole("button", { name: "Look up" }),
  machineLoginRecord: (page: Page): Locator =>
    page.getByText(`Approving lets ${agentHost} start agent sessions as you.`),
  approve: (page: Page): Locator => page.getByRole("button", { name: "Approve" }),
  machineLoginApproved: (page: Page): Locator =>
    page.getByText(`Approved. ${agentHost} can start agent sessions as you.`),
  inboxRequest: (page: Page): Locator =>
    page.getByRole("link", { name: /Secret request.*DEMO_API_KEY/s }),
  settings: (page: Page): Locator => page.getByRole("link", { name: "Settings" }),
  liveGrants: (page: Page): Locator =>
    page.locator("section[aria-labelledby='credential-grants-heading']"),
};

export const broker = {
  signedIn: (page: Page): Locator =>
    page.getByRole("banner").getByText(`Signed in as ${operator}.`),
  requestReason: (page: Page): Locator => page.getByText(reason),
  approve: (page: Page): Locator => page.getByRole("button", { name: "Approve", exact: true }),
  requestGranted: (page: Page): Locator =>
    page.locator(".outcomes").getByText(`DEMO_API_KEY: granted (approved by ${operator} at`),
};
