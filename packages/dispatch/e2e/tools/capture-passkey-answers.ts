/** `bun e2e/tools/capture-passkey-answers.ts --out <dir>`: captures Chromium's own JSON for a
 *  discoverable passkey's creation and sign-in, with fixed options and a CDP virtual
 *  authenticator. A blank page on localhost runs both ceremonies without Dispatch code.
 *  Each file holds the page's origin, the options and PublicKeyCredential.toJSON()'s answer,
 *  so the Go verifier and the browser adapter can read the same real browser responses. */
import { mkdir } from "node:fs/promises";
import { join } from "node:path";
import { parseArgs } from "node:util";
import { chromium } from "@playwright/test";

const { values } = parseArgs({
  args: process.argv.slice(2),
  options: { out: { type: "string" } },
  strict: true,
});
if (values.out === undefined || values.out === "") {
  throw new Error("usage: bun e2e/tools/capture-passkey-answers.ts --out <dir>");
}

const creation = {
  publicKey: {
    attestation: "none",
    authenticatorSelection: { residentKey: "required", userVerification: "required" },
    challenge: "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8",
    pubKeyCredParams: [{ alg: -7, type: "public-key" }],
    rp: { id: "localhost", name: "Passkey fixture" },
    timeout: 300_000,
    user: {
      displayName: "Passkey fixture",
      id: "cGFzc2tleS1maXh0dXJlLXVzZXI",
      name: "fixture@example.com",
    },
  },
} satisfies { publicKey: PublicKeyCredentialCreationOptionsJSON };
const request = {
  publicKey: {
    challenge: "ICEiIyQlJicoKSorLC0uLzAxMjM0NTY3ODk6Ozw9Pj8",
    rpId: "localhost",
    timeout: 300_000,
    userVerification: "required",
  },
} satisfies { publicKey: PublicKeyCredentialRequestOptionsJSON };

const server = Bun.serve({
  hostname: "localhost",
  port: 0,
  fetch: () =>
    new Response("<!doctype html><title>Passkey capture</title>", {
      headers: { "Content-Type": "text/html" },
    }),
});
try {
  const browser = await chromium.launch({ headless: true });
  try {
    const page = await browser.newPage();
    const cdp = await page.context().newCDPSession(page);
    await cdp.send("WebAuthn.enable");
    await cdp.send("WebAuthn.addVirtualAuthenticator", {
      options: {
        automaticPresenceSimulation: true,
        hasResidentKey: true,
        hasUserVerification: true,
        isUserVerified: true,
        protocol: "ctap2",
        transport: "internal",
      },
    });
    await page.goto(`http://localhost:${server.port}`);
    const captured = await page.evaluate(
      async ({ creation, request }) => {
        const made = (await navigator.credentials.create({
          publicKey: PublicKeyCredential.parseCreationOptionsFromJSON(creation.publicKey),
        })) as PublicKeyCredential | null;
        if (made === null) throw new Error("Chromium made no credential");
        const create = { origin: location.origin, options: creation, answer: made.toJSON() };
        const used = (await navigator.credentials.get({
          publicKey: PublicKeyCredential.parseRequestOptionsFromJSON(request.publicKey),
        })) as PublicKeyCredential | null;
        if (used === null) throw new Error("Chromium used no credential");
        return {
          create,
          get: { origin: location.origin, options: request, answer: used.toJSON() },
        };
      },
      { creation, request }
    );
    await mkdir(values.out, { recursive: true });
    for (const [kind, fixture] of Object.entries(captured)) {
      const path = join(values.out, `chromium-passkey-${kind}.json`);
      await Bun.write(path, `${JSON.stringify(fixture, null, 2)}\n`);
      console.log(path);
    }
  } finally {
    await browser.close();
  }
} finally {
  server.stop(true);
}
