/** @stack real a sign-in started through the dev OIDC issuer on Dispatch A must complete on
 *  Dispatch B, so the sign-in in flight must travel with the browser between two server
 *  processes */
import { baseUrl } from "./api";
import {
  type DispatchProcess,
  pinnedTo,
  processPinCookie,
  responseAttributionHeader,
} from "./harness-processes";
import { oidcSignIn } from "./harness-signin";
import { startProcess, stopProcess } from "./process-control";
import type { ProxiedRequest } from "./round-robin-proxy";
import { expect, test } from "./test";

const next = "/settings";

test.use({ signedIn: false });

test.beforeEach(async () => {
  const reset = await fetch(new URL("/_proxy/reset", baseUrl), { method: "POST" });
  expect(reset.status, "the round-robin proxy's log reset").toBe(204);
});

test("a sign-in started on Dispatch A completes on Dispatch B", async ({ browser }) => {
  const { hostname } = new URL(baseUrl);
  const context = await browser.newContext();
  await context.addCookies([
    { domain: hostname, name: processPinCookie, path: "/auth/start", value: "a" },
    { domain: hostname, name: processPinCookie, path: "/auth/callback", value: "b" },
  ]);
  const page = await context.newPage();
  const callback = page.waitForResponse(
    (response) => new URL(response.url()).pathname === "/auth/callback"
  );

  await page.goto(`/auth/start?next=${encodeURIComponent(next)}`);

  const answered = await callback;
  const why = answered.status() === 302 ? "" : ` ${await answered.text()}`;
  expect(answered.status(), `/auth/callback answered ${answered.status()}${why}`).toBe(302);
  await expect(page).toHaveURL(new URL(next, baseUrl).href);
  await expect(page.getByRole("heading", { level: 1, name: "Settings" })).toBeVisible();

  const served = (await (
    await fetch(new URL("/_proxy/requests", baseUrl))
  ).json()) as ProxiedRequest[];
  const [start, callbackServed] = ["/auth/start", "/auth/callback"].map((path) =>
    served
      .filter((request) => new URL(request.path, baseUrl).pathname === path)
      .map((request) => request.upstream)
  );
  expect(start, "the processes that answered /auth/start").toEqual(["a"]);
  expect(callbackServed, "the processes that answered /auth/callback").toEqual(["b"]);

  const whoami = async (target?: DispatchProcess) => {
    const response = await context.request.get("/auth/whoami", {
      headers: target === undefined ? {} : pinnedTo(target),
    });
    return { body: await response.json(), status: response.status() };
  };
  const canonical = new URL(baseUrl);
  const signedIn = {
    body: {
      event_head: expect.stringMatching(/^\d+$/),
      kind: "user",
      login: oidcSignIn.person,
      origins: [canonical.origin, `${canonical.protocol}//localhost:${canonical.port}`],
      principal_key: expect.stringMatching(/^[0-9a-f]{64}$/),
    },
    status: 200,
  };
  const answers = [await whoami(), await whoami("a"), await whoami("b")];
  expect(answers[0], "GET /auth/whoami").toEqual(signedIn);
  expect(answers[1], "GET /auth/whoami pinned to Dispatch A").toEqual(signedIn);
  expect(answers[2], "GET /auth/whoami pinned to Dispatch B").toEqual(signedIn);
  expect(
    new Set(answers.map(({ body }) => body.principal_key)).size,
    "the principal key both processes answer"
  ).toBe(1);
  const previous = process.env.PERSONAL_DONE_PREVIOUS_COMMIT;
  if (process.env.DISPATCH_E2E_PERSONAL_DONE === "1") {
    expect(previous).toMatch(/^[0-9a-f]{40}$/);
    const health = async (process: DispatchProcess) => {
      const response = await context.request.get("/healthz", { headers: pinnedTo(process) });
      expect(response.status()).toBe(200);
      const attribution = JSON.parse(response.headers()[responseAttributionHeader.toLowerCase()] ?? "null");
      expect(attribution).toMatchObject({ process });
      const { commit } = await response.json();
      return { attribution, commit };
    };
    const [a, b] = await Promise.all([health("a"), health("b")]);
    expect(b.commit, "the binary serving Dispatch B has the pinned release commit").toBe(previous);
    expect(a.commit, "Dispatch A did not also serve the previous executable").not.toBe(previous);
    for (const [target, build] of [["a", a], ["b", b]] as const) {
      await stopProcess(target);
      await startProcess(target);
      const replacement = await health(target);
      expect(replacement.commit, `Dispatch ${target} retained its executable`).toBe(build.commit);
      expect(await whoami(target), `the browser's sign-in survives the restart of Dispatch ${target}`)
        .toEqual(signedIn);
    }
  }

  await context.close();
});
