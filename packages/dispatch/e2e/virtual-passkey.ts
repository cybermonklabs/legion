import type { CDPSession, Page } from "./test";

export interface VirtualPasskey {
  readonly cdp: CDPSession;
  readonly authenticatorId: string;
}

export async function addVirtualPasskey(page: Page): Promise<VirtualPasskey> {
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("WebAuthn.enable");
  const { authenticatorId } = await cdp.send("WebAuthn.addVirtualAuthenticator", {
    options: {
      automaticPresenceSimulation: true,
      hasResidentKey: true,
      hasUserVerification: true,
      isUserVerified: true,
      protocol: "ctap2",
      transport: "internal",
    },
  });
  return { authenticatorId, cdp };
}
