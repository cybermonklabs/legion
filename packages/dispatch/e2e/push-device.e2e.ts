/** @stack real Dispatch manages the browser device's enrollment and permission. */
import { createECDH } from "node:crypto";
import { mkdir, mkdtemp, readdir, readFile, rm, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { basename, join } from "node:path";
import { type BrowserContext, expect, type Page, type Route, type Worker } from "@playwright/test";
import { devSignInPath } from "./api";
import type { FakePushSubscription } from "./fake-push";
import { tabTo } from "./focus";
import { webDistOf } from "./harness-processes";
import { afterPress, captureControl, expectRetainedFocus, holdRequests } from "./held-press";
import {
  alice,
  controlledPage,
  newSubscription,
  registered,
  settings,
  signIn,
  signInAt,
  stubSubscribe,
  subscriptionCount,
  waitForRegistration,
} from "./push-browser-fixture";
import { type PushRig, pushTest } from "./push-rig";
import { navigateInApp } from "./sends";
import { failBuildScript } from "./shell";

declare global {
  interface Window {
    __dispatchPushPermissionRequests?: number;
    __dispatchPushSettingsLeft?: boolean;
  }
}

pushTest.use({ channel: "chromium" });

pushTest.skip(Boolean(process.env.PLAYWRIGHT_BASE_URL), "this row starts its own keyed server");

for (const owner of [alice, "bob"]) {
  pushTest(
    `page start restores a dropped subscription only for its owner (${owner})`,
    async ({ browser, rig }) => {
      const context = await signInAt(browser, rig.origin);
      try {
        await context.grantPermissions(["notifications"], { origin: rig.origin });
        const replacement = await newSubscription(rig.push);
        await stubSubscribe(context, replacement);
        const prepare = await context.newPage();
        await prepare.goto(`${rig.origin}/push-label.js`);
        await prepare.evaluate(async (login) => {
          const script = "/push-label.js";
          await import(script);
          const storage = Reflect.get(globalThis, "dispatchPushLabel");
          await storage.write({ login, label: "Known test device" });
        }, owner);
        await prepare.close();

        const page = await context.newPage();
        await page.goto(`${rig.origin}${settings}`);
        const toggle = page.getByRole("checkbox", { name: "Notify me on this device" });
        if (owner === alice) {
          await expect(toggle).toBeChecked();
          expect(
            await rig.sql("select endpoint from push_subscriptions where login = 'alice'")
          ).toBe(replacement.endpoint);
        } else {
          await expect(toggle).toBeEnabled();
          await expect(toggle).not.toBeChecked();
          expect(await subscriptionCount(rig)).toBe("0");
          expect(
            await page.evaluate(() => localStorage.getItem("dispatch-test-push-endpoint"))
          ).toBeNull();
        }
      } finally {
        await context.close();
      }
    }
  );
}

for (const stage of ["on page start", "on opt-in"]) {
  // SLOW(>=2s): Replaces a stored endpoint through the real subscription routes.
  pushTest(
    `a subscription made with an old application key is replaced ${stage}`,
    async ({ browser, rig }) => {
      const context = await signInAt(browser, rig.origin);
      try {
        await context.grantPermissions(["notifications"], { origin: rig.origin });
        const previous = await newSubscription(rig.push);
        const replacement = await newSubscription(rig.push);
        await stubSubscribe(context, replacement, previous);
        const stored = await context.request.post(`${rig.origin}/api/v2/me/push-subscriptions`, {
          data: { ...previous, device_label: "Old device" },
          headers: { Origin: rig.origin },
        });
        expect(stored.status(), await stored.text()).toBe(200);
        const remembered = {
          origin: rig.origin,
          endpoint: previous.endpoint,
          key: createECDH("prime256v1").generateKeys().toString("base64url"),
        };
        const setOldKey = ({ origin, endpoint, key }: typeof remembered) => {
          if (location.origin === origin) {
            localStorage.setItem("dispatch-test-push-endpoint", endpoint);
            localStorage.setItem("dispatch-test-push-key", key);
          }
        };
        if (stage === "on page start") {
          await context.addInitScript(setOldKey, remembered);
          const prepare = await context.newPage();
          await prepare.goto(`${rig.origin}/push-label.js`);
          await prepare.evaluate(async () => {
            const script = "/push-label.js";
            await import(script);
            const scope: typeof globalThis & {
              dispatchPushLabel?: {
                write(record: { login: string; label: string }): Promise<void>;
              };
            } = globalThis;
            if (!scope.dispatchPushLabel) throw new Error("The device storage script did not load");
            await scope.dispatchPushLabel.write({ login: "alice", label: "Old device" });
          });
          await prepare.close();
        }
        const page = await context.newPage();
        await page.goto(`${rig.origin}${settings}`);
        const toggle = page.getByRole("checkbox", { name: "Notify me on this device" });
        if (stage === "on opt-in") {
          await expect(toggle).toBeEnabled();
          await expect(toggle).not.toBeChecked();
          await page.evaluate(setOldKey, remembered);
          await toggle.click();
        }
        await expect(toggle).toBeChecked();
        expect(await rig.sql("select endpoint from push_subscriptions")).toBe(replacement.endpoint);
        expect(await page.evaluate(() => localStorage.getItem("dispatch-test-push-key"))).toBe(
          rig.applicationServerKey
        );
      } finally {
        await context.close();
      }
    }
  );
}

// SLOW(>=2s): Two people sign in to the same browser.
pushTest(
  "acceptance: a second person must opt in on a shared browser",
  async ({ browser, rig }) => {
    const context = await signInAt(browser, rig.origin);
    try {
      await context.grantPermissions(["notifications"], { origin: rig.origin });
      await stubSubscribe(context, await newSubscription(rig.push));
      const page = await context.newPage();
      await page.goto(`${rig.origin}${settings}`);
      const toggle = page.getByRole("checkbox", { name: "Notify me on this device" });
      await toggle.click();
      await expect(toggle).toBeChecked();
      expect(await rig.sql("select login from push_subscriptions")).toBe("alice");

      await page.getByRole("button", { name: "Sign out" }).click();
      await expect(page.getByRole("link", { name: "Sign in with Google" })).toBeVisible();
      expect(await subscriptionCount(rig)).toBe("0");
      const response = await context.request.get(new URL(devSignInPath("bob"), rig.origin).href, {
        maxRedirects: 0,
      });
      expect(response.status(), await response.text()).toBe(302);
      await page.goto(`${rig.origin}${settings}`);
      await expect(toggle).toBeEnabled();
      const subscriptions = await rig.sql(
        "select coalesce(string_agg(login, ','), '') from push_subscriptions"
      );
      expect.soft(subscriptions).toBe("");
      await expect(toggle).not.toBeChecked();
      expect(
        await page.evaluate(
          async () =>
            (await (await navigator.serviceWorker.ready).pushManager.getSubscription())?.endpoint ??
            null
        )
      ).toBeNull();
      expect(await recordedEnrollment(page)).toBeNull();
      await toggle.click();
      await expect(toggle).toBeChecked();
      expect(await rig.sql("select login from push_subscriptions")).toBe("bob");
    } finally {
      await context.close();
    }
  }
);

// SLOW(>=2s): A session changes without running this browser's sign-out cleanup.
pushTest(
  "a different login deactivates the previous person's browser endpoint",
  async ({ browser, rig }) => {
    const context = await signInAt(browser, rig.origin);
    try {
      await context.grantPermissions(["notifications"], { origin: rig.origin });
      const original = await newSubscription(rig.push);
      await stubSubscribe(context, original);
      let page = await context.newPage();
      await page.goto(`${rig.origin}${settings}`);
      const toggle = () => page.getByRole("checkbox", { name: "Notify me on this device" });
      await toggle().click();
      await expect(toggle()).toBeChecked();
      const replaced = await newSubscription(rig.push);
      const worker = await registered(page);
      const response = await context.request.get(new URL(devSignInPath("bob"), rig.origin).href, {
        maxRedirects: 0,
      });
      expect(response.status(), await response.text()).toBe(302);
      await renewInWorker(worker, replaced);
      expect(await rig.sql("select login || '|' || endpoint from push_subscriptions")).toBe(
        `alice|${original.endpoint}`
      );
      await page.close();
      page = await context.newPage();
      await page.goto(`${rig.origin}${settings}`);
      await expect(toggle()).toBeEnabled();
      await expect(toggle()).not.toBeChecked();
      expect(
        await page.evaluate(async () => {
          const registration = await navigator.serviceWorker.ready;
          return (await registration.pushManager.getSubscription())?.endpoint ?? null;
        })
      ).toBeNull();
      expect(await recordedEnrollment(page)).toBeNull();
      expect(await rig.sql("select login || '|' || endpoint from push_subscriptions")).toBe(
        `alice|${original.endpoint}`
      );
      await signIn(context, rig.origin);
      await page.reload();
      await expect(toggle()).toBeEnabled();
      await expect(toggle()).not.toBeChecked();
    } finally {
      await context.close();
    }
  }
);

pushTest("sign-out revokes the session when push cleanup is refused", async ({ browser, rig }) => {
  const context = await signInAt(browser, rig.origin);
  try {
    await context.grantPermissions(["notifications"], { origin: rig.origin });
    await stubSubscribe(context, await newSubscription(rig.push));
    const page = await context.newPage();
    await page.goto(`${rig.origin}${settings}`);
    const toggle = page.getByRole("checkbox", { name: "Notify me on this device" });
    await toggle.click();
    await expect(toggle).toBeChecked();
    const generation = await rig.sql("select generation from user_sessions where login = 'alice'");
    await page.route("**/api/v2/me/push-subscriptions/*", async (route) => {
      expect(route.request().method()).toBe("DELETE");
      await route.fulfill({ status: 503, json: { code: "UNAVAILABLE", error: "Try again later" } });
    });

    await page.getByRole("button", { name: "Sign out" }).click();
    await expect(page.getByRole("link", { name: "Sign in with Google" })).toBeVisible();
    expect(await rig.sql("select generation from user_sessions where login = 'alice'")).toBe(
      String(Number(generation) + 1)
    );
    expect(
      await page.evaluate(() => localStorage.getItem("dispatch-test-push-endpoint"))
    ).toBeNull();
    expect(await recordedEnrollment(page)).toBeNull();
  } finally {
    await context.close();
  }
});

pushTest(
  "sign-out revokes the session while another tab holds the push lock",
  async ({ browser, rig }) => {
    const context = await signInAt(browser, rig.origin);
    try {
      await context.grantPermissions(["notifications"], { origin: rig.origin });
      await stubSubscribe(context, await newSubscription(rig.push));
      const page = await context.newPage();
      await page.goto(`${rig.origin}${settings}`);
      const toggle = page.getByRole("checkbox", { name: "Notify me on this device" });
      await toggle.click();
      await expect(toggle).toBeChecked();
      const generation = await rig.sql(
        "select generation from user_sessions where login = 'alice'"
      );

      const other = await context.newPage();
      await other.goto(`${rig.origin}/sw.js`);
      await other.evaluate(() => {
        const held = Promise.withResolvers<void>();
        const release = Promise.withResolvers<void>();
        Reflect.set(globalThis, "releasePushLock", release.resolve);
        void navigator.locks.request("dispatch-push", () => {
          held.resolve();
          return release.promise;
        });
        return held.promise;
      });
      try {
        await page.getByRole("button", { name: "Sign out" }).click();
        await expect(page.getByRole("link", { name: "Sign in with Google" })).toBeVisible({
          timeout: 10_000,
        });
        expect(await rig.sql("select generation from user_sessions where login = 'alice'")).toBe(
          String(Number(generation) + 1)
        );
      } finally {
        await other.evaluate(() => Reflect.get(globalThis, "releasePushLock")());
      }
      await expect.poll(() => recordedEnrollment(page)).toBeNull();
      expect(await rig.sql("select generation from user_sessions where login = 'alice'")).toBe(
        String(Number(generation) + 1)
      );
    } finally {
      await context.close();
    }
  }
);

pushTest(
  "sign-out revokes the session while the push code is still downloading",
  async ({ browser, rig }) => {
    const context = await signInAt(browser, rig.origin);
    const held = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    try {
      const page = await context.newPage();
      await page.route("**/assets/browser-push-*.js", async (route) => {
        held.resolve();
        await release.promise;
        await route.continue();
      });
      await page.goto(rig.origin, { waitUntil: "commit" });
      await held.promise;
      const generation = await rig.sql(
        "select generation from user_sessions where login = 'alice'"
      );
      await page.getByRole("button", { name: "Sign out" }).click();
      await expect(page.getByRole("link", { name: "Sign in with Google" })).toBeVisible({
        timeout: 10_000,
      });
      expect(await rig.sql("select generation from user_sessions where login = 'alice'")).toBe(
        String(Number(generation) + 1)
      );
    } finally {
      release.resolve();
      await context.close();
    }
  }
);

pushTest(
  "a failed optional push download does not replace the signed-in app",
  async ({ browser, rig }) => {
    const context = await signInAt(browser, rig.origin);
    try {
      const page = await context.newPage();
      await page.addInitScript(() => {
        const now = Date.now();
        sessionStorage.setItem("dispatch.chunk-reloads", JSON.stringify([now, now, now]));
        window.addEventListener("vite:preloadError", () => {
          document.documentElement.dataset.pushDownloadFailed = "true";
        });
      });
      await page.route("**/assets/PushBrowser-*.js", (route) => route.abort());
      await page.goto(rig.origin, { waitUntil: "commit" });
      await expect(page.locator("html")).toHaveAttribute("data-push-download-failed", "true");
      await page.getByRole("button", { name: "Sign out" }).click();
      await expect(page.getByRole("link", { name: "Sign in with Google" })).toBeVisible();
    } finally {
      await context.close();
    }
  }
);

pushTest(
  "opt-out clears enrollment before unsubscribe and stays off on reload",
  async ({ browser, rig }) => {
    const context = await signInAt(browser, rig.origin);
    try {
      await context.grantPermissions(["notifications"], { origin: rig.origin });
      const subscription = await newSubscription(rig.push);
      await stubSubscribe(context, subscription);
      const page = await context.newPage();
      await page.goto(`${rig.origin}${settings}`);
      const toggle = page.getByRole("checkbox", { name: "Notify me on this device" });
      await toggle.click();
      await expect(toggle).toBeChecked();
      await page.evaluate(() => {
        const storage = Reflect.get(globalThis, "dispatchPushLabel");
        const write = storage.write;
        storage.write = async () => {
          throw new Error("The enrollment store is unavailable");
        };
        Reflect.set(globalThis, "restorePushStorage", () => {
          storage.write = write;
        });
      });
      await toggle.click();
      await expect(page.getByText("The enrollment store is unavailable")).toBeVisible();
      expect(await page.evaluate(() => localStorage.getItem("dispatch-test-push-endpoint"))).toBe(
        subscription.endpoint
      );
      await expect(toggle).toBeChecked();
      await page.evaluate(() => Reflect.get(globalThis, "restorePushStorage")());
      await toggle.click();
      await expect(toggle).not.toBeChecked();
      expect(await subscriptionCount(rig)).toBe("0");
      await page.reload();
      await expect(toggle).toBeEnabled();
      await expect(toggle).not.toBeChecked();
      expect(await subscriptionCount(rig)).toBe("0");
    } finally {
      await context.close();
    }
  }
);

interface OptOutGate {
  readonly clearing: Promise<void>;
  release(): void;
}

pushTest("background renewal cannot escape an opt-out in progress", async ({ browser, rig }) => {
  const context = await signInAt(browser, rig.origin);
  try {
    await context.grantPermissions(["notifications"], { origin: rig.origin });
    await stubSubscribe(context, await newSubscription(rig.push));
    const page = await context.newPage();
    await page.goto(`${rig.origin}${settings}`);
    const toggle = page.getByRole("checkbox", { name: "Notify me on this device" });
    await toggle.click();
    await expect(toggle).toBeChecked();
    const worker = await registered(page);
    const replacement = await newSubscription(rig.push);
    const gateKey = "dispatchOptOutGate";
    await page.evaluate((gateKey) => {
      const { dispatchPushLabel: storage } = globalThis as typeof globalThis & {
        dispatchPushLabel: { write(enrollment: unknown): Promise<void> };
      };
      const started = Promise.withResolvers<void>();
      const resume = Promise.withResolvers<void>();
      const write = storage.write.bind(storage);
      storage.write = async (enrollment) => {
        if (enrollment === null) {
          started.resolve();
          await resume.promise;
        }
        return write(enrollment);
      };
      const gate: OptOutGate = { clearing: started.promise, release: () => resume.resolve() };
      Reflect.set(globalThis, gateKey, gate);
    }, gateKey);
    await toggle.click();
    await page.evaluate((key) => (Reflect.get(globalThis, key) as OptOutGate).clearing, gateKey);
    let renewed = false;
    const renewal = renewInWorker(worker, replacement).then(() => {
      renewed = true;
    });
    try {
      await expect
        .poll(
          async () =>
            renewed ||
            (await page.evaluate(async () =>
              (await navigator.locks.query()).pending?.some((lock) => lock.name === "dispatch-push")
            ))
        )
        .toBe(true);
    } finally {
      await page.evaluate((key) => (Reflect.get(globalThis, key) as OptOutGate).release(), gateKey);
    }
    await renewal;
    await expect(toggle).not.toBeChecked();
    expect(await subscriptionCount(rig)).toBe("0");
  } finally {
    await context.close();
  }
});

async function recordedEnrollment(page: Page): Promise<unknown> {
  return page.evaluate(async () => {
    const script = "/push-label.js";
    await import(script);
    const scope: typeof globalThis & { dispatchPushLabel?: { read(): Promise<unknown> } } =
      globalThis;
    if (!scope.dispatchPushLabel) throw new Error("The device storage script did not load");
    return scope.dispatchPushLabel.read();
  });
}

async function renewInWorker(worker: Worker, replacement: FakePushSubscription): Promise<void> {
  await worker.evaluate(async (subscription) => {
    const event = new Event("pushsubscriptionchange");
    const waits: Promise<unknown>[] = [];
    Object.assign(event, {
      newSubscription: { toJSON: () => subscription },
      waitUntil: (work: Promise<unknown>) => waits.push(work),
    });
    self.dispatchEvent(event);
    if (waits.length !== 1) throw new Error("Expected the worker to handle subscription renewal");
    await Promise.all(waits);
  }, replacement);
}

// SLOW(>=2s): Waits for the Settings page to read its server key and settle the refused press.
pushTest(
  "permission refused leaves the device off and stores nothing",
  async ({ browser, rig }) => {
    const context = await signInAt(browser, rig.origin);
    try {
      await context.addInitScript(() => {
        Notification.requestPermission = () => {
          const answer = Promise.withResolvers<NotificationPermission>();
          window.addEventListener("test-refuse-notifications", () => answer.resolve("denied"), {
            once: true,
          });
          sessionStorage.setItem("test-push-permission-requested", "yes");
          return answer.promise;
        };
      });
      const page = await context.newPage();
      await page.goto(`${rig.origin}${settings}`);
      const toggle = page.getByRole("checkbox", { name: "Notify me on this device" });
      await expect(toggle).toBeEnabled();
      await toggle.click();
      await expect
        .poll(() => page.evaluate(() => sessionStorage.getItem("test-push-permission-requested")))
        .toBe("yes");
      const locks = await page.evaluate(() => navigator.locks.query());
      expect(locks.held?.map(({ name }) => name)).not.toContain("dispatch-push");
      await page.evaluate(() => window.dispatchEvent(new Event("test-refuse-notifications")));
      await expect(page.getByText(/notification permission was refused/i)).toBeVisible();
      await expect(toggle).not.toBeChecked();
      expect(await subscriptionCount(rig)).toBe("0");
    } finally {
      await context.close();
    }
  }
);

// SLOW(>=2s): Waits for the first opt-in refusal and for the subsequent rollout's off response.
pushTest(
  "a server refusal leaves the checkbox off and a disabled server hides it",
  async ({ browser, rig }) => {
    const context = await signInAt(browser, rig.origin);
    try {
      await context.grantPermissions(["notifications"], { origin: rig.origin });
      await stubSubscribe(context, await newSubscription(rig.push));
      const page = await context.newPage();
      let off = false;
      await page.route("**/api/v2/me/push-subscriptions", (route) =>
        route.fulfill({
          status: off ? 404 : 400,
          json: off
            ? { code: "PUSH_OFF", error: "Push is off" }
            : { code: "PUSH_ENDPOINT_REFUSED", error: "This push endpoint is not allowed" },
        })
      );
      await page.goto(`${rig.origin}${settings}`);
      const toggle = page.getByRole("checkbox", { name: "Notify me on this device" });
      await toggle.click();
      await expect(page.getByText("This push endpoint is not allowed")).toBeVisible();
      await expect(toggle).not.toBeChecked();
      expect(await subscriptionCount(rig)).toBe("0");
      off = true;
      await toggle.click();
      await expect(page.getByRole("heading", { name: "Phone notifications" })).toHaveCount(0);
    } finally {
      await context.close();
    }
  }
);

async function recordPushPermissionRequests(context: BrowserContext): Promise<void> {
  await context.addInitScript(() => {
    const ask = Notification.requestPermission.bind(Notification);
    Notification.requestPermission = () => {
      window.__dispatchPushPermissionRequests = (window.__dispatchPushPermissionRequests ?? 0) + 1;
      return ask();
    };
  });
}

async function prepareSubscribeRefusal(context: BrowserContext, rig: PushRig) {
  await context.grantPermissions(["notifications"], { origin: rig.origin });
  await recordPushPermissionRequests(context);
  await stubSubscribe(context, await newSubscription(rig.push));
  const page = await context.newPage();
  const url = /\/api\/v2\/me\/push-subscriptions$/;
  const gate = Promise.withResolvers<void>();
  const held = Promise.withResolvers<number>();
  const answers: Promise<void>[] = [];
  let posts = 0;
  const handler = (route: Route) => {
    if (route.request().method() !== "POST") return route.fallback();
    posts += 1;
    held.resolve(performance.now());
    const answer = gate.promise.then(() =>
      route.fulfill({
        status: 404,
        json: { code: "PUSH_OFF", error: "Push is off on this server." },
      })
    );
    answers.push(answer);
    return answer;
  };
  await page.route(url, handler);
  return {
    page,
    held: held.promise,
    posts: () => posts,
    permissionRequests: () => page.evaluate(() => window.__dispatchPushPermissionRequests ?? 0),
    refuse: () => gate.resolve(),
    release: async () => {
      gate.resolve();
      await page.unroute(url, handler);
      await Promise.all(answers);
    },
  };
}

// SLOW(>=2s): Loads real Settings, holds its subscribe POST through a native label press, then observes refusal focus.
pushTest(
  "Notify me on this device keeps its press through a held label click and hands focus on when push is off",
  async ({ browser, rig }, info) => {
    const context = await signInAt(browser, rig.origin);
    try {
      const refusal = await prepareSubscribeRefusal(context, rig);
      const { page } = refusal;
      try {
        await page.goto(`${rig.origin}${settings}`);
        const toggle = page.getByRole("checkbox", {
          name: "Notify me on this device",
          exact: true,
        });
        const save = page.getByRole("button", { name: "Save Legion daemon", exact: true });
        await expect(toggle).toBeEnabled();
        await expect(toggle).not.toBeChecked();
        await expect(save).toBeVisible();
        await expect(save).toBeEnabled();
        await expect(save).not.toHaveAttribute("aria-disabled", "true");
        await save.scrollIntoViewIfNeeded();
        const survivor = await captureControl(save, "Save Legion daemon");
        await tabTo(page, toggle, "Notify me on this device", 40, "Shift+Tab");
        const box = await captureControl(toggle, "Notify me on this device");
        await page.keyboard.press("Space");
        await expect.poll(refusal.posts, { message: "Space sends one subscribe POST" }).toBe(1);
        const heldAt = await refusal.held;
        await afterPress(page);
        await expectRetainedFocus(box, "Notify me on this device while its subscribe runs");
        await expect(toggle).toHaveAttribute("aria-disabled", "true");
        await expect(toggle).toHaveAccessibleDescription("Turning on…");
        expect(await box.evaluate((node) => node.matches(":disabled"))).toBe(false);
        await expect(toggle).not.toBeChecked();
        expect(await refusal.permissionRequests(), "Space makes one permission request").toBe(1);

        const label = page.locator("label").filter({ has: toggle });
        await expect(label).toHaveCount(1);
        expect(
          await label.evaluate(
            (node, control) => node instanceof HTMLLabelElement && node.control === control,
            box
          ),
          "the native label belongs to the captured checkbox"
        ).toBe(true);
        const hit = await label.evaluate((node, control) => {
          const text = [...node.childNodes].find(
            (child) =>
              child.nodeType === Node.TEXT_NODE &&
              child.textContent?.trim() === "Notify me on this device"
          );
          if (!text) throw new Error("The native label has no notification text node");
          const range = document.createRange();
          range.selectNodeContents(text);
          const rect = [...range.getClientRects()].find(
            (drawn) => drawn.width > 0 && drawn.height > 0
          );
          if (!rect) throw new Error("The native label text has no drawn rectangle");
          const x = rect.x + rect.width / 2;
          const y = rect.y + rect.height / 2;
          const target = document.elementFromPoint(x, y);
          return { x, y, onLabel: target === node, onCheckbox: target === control };
        }, box);
        expect(hit.onLabel, "the pointer hits the native label's text").toBe(true);
        expect(hit.onCheckbox, "the pointer does not hit the checkbox").toBe(false);
        await page.mouse.click(hit.x, hit.y);
        await afterPress(page);
        expect(
          await toggle.evaluate((node, control) => node === control, box),
          "the label press retains the captured checkbox"
        ).toBe(true);
        await expectRetainedFocus(box, "Notify me on this device after its held label press");
        await expect(toggle).toHaveAttribute("aria-disabled", "true");
        await expect(toggle).toHaveAccessibleDescription("Turning on…");
        expect(await box.evaluate((node) => node.matches(":disabled"))).toBe(false);
        await expect(toggle).not.toBeChecked();
        expect(
          await refusal.permissionRequests(),
          "the held label press makes no new permission request"
        ).toBe(1);
        expect(refusal.posts(), "the held label press sends no second subscribe POST").toBe(1);
        await expect(save).toBeInViewport();
        const answered = page.waitForResponse(
          (response) =>
            response.request().method() === "POST" &&
            new URL(response.url()).pathname === "/api/v2/me/push-subscriptions"
        );
        const heldMs = performance.now() - heldAt;
        refusal.refuse();
        const response = await answered;
        const responseMs = performance.now() - heldAt;
        const body: unknown = await response.json();
        await info.attach("push-off-refusal", {
          body: JSON.stringify({
            heldMs,
            responseMs,
            status: response.status(),
            body,
          }),
          contentType: "application/json",
        });
        expect(heldMs, "the POST is refused before its 15,000 ms deadline").toBeLessThan(15_000);
        expect(responseMs, "the browser receives PUSH_OFF before its write deadline").toBeLessThan(
          15_000
        );
        expect(response.status()).toBe(404);
        expect(body).toEqual({ code: "PUSH_OFF", error: "Push is off on this server." });
        await expect(toggle).toHaveCount(0);
        expect(
          await box.evaluate((node) => node.isConnected),
          "the pressed checkbox detaches"
        ).toBe(false);
        await expect(page.getByRole("heading", { name: "Phone notifications" })).toHaveCount(0);
        await afterPress(page);
        await expect(save).toBeVisible();
        await expect(save).toBeInViewport();
        await expect(save).toBeEnabled();
        await expect(save).not.toHaveAttribute("aria-disabled", "true");
        expect(await save.evaluate((node, control) => node === control, survivor)).toBe(true);
        await expect
          .poll(
            () => survivor.evaluate((node) => node.isConnected && node === document.activeElement),
            { message: "PUSH_OFF hands focus to the captured Save Legion daemon control" }
          )
          .toBe(true);
        expect(await refusal.permissionRequests(), "only one permission request was made").toBe(1);
        expect(refusal.posts(), "only one subscribe POST was sent").toBe(1);
        expect(await subscriptionCount(rig)).toBe("0");
      } finally {
        await refusal.release();
      }
    } finally {
      await context.close();
    }
  }
);

// SLOW(>=2s): Loads real Settings and observes the held subscribe refusal and focus hand-off.
pushTest(
  "Notify me on this device hands focus on when its subscribe is refused as off",
  async ({ browser, rig }, info) => {
    const context = await signInAt(browser, rig.origin);
    try {
      const refusal = await prepareSubscribeRefusal(context, rig);
      const { page } = refusal;
      try {
        await page.goto(`${rig.origin}${settings}`);
        const toggle = page.getByRole("checkbox", {
          name: "Notify me on this device",
          exact: true,
        });
        const save = page.getByRole("button", { name: "Save Legion daemon", exact: true });
        await expect(toggle).toBeEnabled();
        await expect(toggle).not.toBeChecked();
        await expect(save).toBeVisible();
        await expect(save).toBeEnabled();
        await expect(save).not.toHaveAttribute("aria-disabled", "true");
        await save.scrollIntoViewIfNeeded();
        const survivor = await captureControl(save, "Save Legion daemon");
        await tabTo(page, toggle, "Notify me on this device", 40, "Shift+Tab");
        const box = await captureControl(toggle, "Notify me on this device");
        await page.keyboard.press("Space");
        await expect.poll(refusal.posts, { message: "Space sends one subscribe POST" }).toBe(1);
        const heldAt = await refusal.held;
        await afterPress(page);
        await expectRetainedFocus(box, "Notify me on this device while its subscribe runs");
        await expect(toggle).toHaveAttribute("aria-disabled", "true");
        await expect(toggle).toHaveAccessibleDescription("Turning on…");
        expect(await box.evaluate((node) => node.matches(":disabled"))).toBe(false);
        await expect(toggle).not.toBeChecked();
        expect(await refusal.permissionRequests(), "Space makes one permission request").toBe(1);
        expect(refusal.posts(), "Space sends no second subscribe POST").toBe(1);
        await expect(save).toBeInViewport();
        const answered = page.waitForResponse(
          (response) =>
            response.request().method() === "POST" &&
            new URL(response.url()).pathname === "/api/v2/me/push-subscriptions"
        );
        const heldMs = performance.now() - heldAt;
        refusal.refuse();
        const response = await answered;
        const responseMs = performance.now() - heldAt;
        const body: unknown = await response.json();
        await info.attach("push-off-refusal", {
          body: JSON.stringify({
            heldMs,
            responseMs,
            status: response.status(),
            body,
          }),
          contentType: "application/json",
        });
        expect(heldMs, "the POST is refused before its 15,000 ms deadline").toBeLessThan(15_000);
        expect(responseMs, "the browser receives PUSH_OFF before its write deadline").toBeLessThan(
          15_000
        );
        expect(response.status()).toBe(404);
        expect(body).toEqual({ code: "PUSH_OFF", error: "Push is off on this server." });
        await expect(toggle).toHaveCount(0);
        expect(
          await box.evaluate((node) => node.isConnected),
          "the pressed checkbox detaches"
        ).toBe(false);
        await expect(page.getByRole("heading", { name: "Phone notifications" })).toHaveCount(0);
        await afterPress(page);
        await expect(save).toBeVisible();
        await expect(save).toBeInViewport();
        await expect(save).toBeEnabled();
        await expect(save).not.toHaveAttribute("aria-disabled", "true");
        expect(await save.evaluate((node, control) => node === control, survivor)).toBe(true);
        await expect
          .poll(
            () => survivor.evaluate((node) => node.isConnected && node === document.activeElement),
            { message: "PUSH_OFF hands focus to the captured Save Legion daemon control" }
          )
          .toBe(true);
        expect(await refusal.permissionRequests(), "only one permission request was made").toBe(1);
        expect(refusal.posts(), "only one subscribe POST was sent").toBe(1);
        expect(await subscriptionCount(rig)).toBe("0");
      } finally {
        await refusal.release();
      }
    } finally {
      await context.close();
    }
  }
);

// SLOW(>=2s): Holds the subscribe request while Settings is left and opened again, and walks the keyboard to the box twice.
pushTest(
  "Notify me on this device, pressed by Space while its subscribe request is held, keeps the focus, says Turning on… and stays held when Settings is opened again",
  async ({ browser, rig }) => {
    const context = await signInAt(browser, rig.origin);
    try {
      await context.grantPermissions(["notifications"], { origin: rig.origin });
      await recordPushPermissionRequests(context);
      await stubSubscribe(context, await newSubscription(rig.push));
      const page = await context.newPage();
      const permissionRequests = () =>
        page.evaluate(() => window.__dispatchPushPermissionRequests ?? 0);
      await page.goto(`${rig.origin}${settings}`);
      const toggle = page.getByRole("checkbox", { name: "Notify me on this device" });
      await expect(toggle).toBeEnabled();
      const held = await holdRequests(page, "POST", /\/api\/v2\/me\/push-subscriptions$/);
      try {
        await tabTo(page, toggle, "the box", 40, "Shift+Tab");
        const box = await captureControl(toggle, "Notify me on this device");
        await page.keyboard.press("Space");
        await expect.poll(held.count, { message: "Space sends one subscribe request" }).toBe(1);
        expect(await permissionRequests(), "Space makes one permission request").toBe(1);
        await afterPress(page);
        await expectRetainedFocus(box, "Notify me on this device while its change runs");
        await expect(toggle).toHaveAttribute("aria-disabled", "true");
        await expect(toggle).toHaveAccessibleDescription("Turning on…");
        await page.keyboard.press("Space");
        await afterPress(page);
        expect(await permissionRequests(), "a second Space makes no new permission request").toBe(
          1
        );
        await expectRetainedFocus(box, "Notify me on this device after its second Space");

        await page.evaluate(() => {
          window.__dispatchPushSettingsLeft = true;
        });
        await navigateInApp(page, "/");
        await expect(toggle).toHaveCount(0);
        await page.goBack();
        await expect(toggle).toHaveAttribute("aria-disabled", "true");
        expect(
          await page.evaluate(() => window.__dispatchPushSettingsLeft),
          "Settings is opened again in the same document"
        ).toBe(true);
        await expect(toggle).toHaveAccessibleDescription("Turning on…");
        await tabTo(page, toggle, "the box opened again", 40);
        await page.keyboard.press("Space");
        await afterPress(page);
        expect(
          await permissionRequests(),
          "Space on the box opened again makes no new permission request"
        ).toBe(1);
      } finally {
        await held.release();
      }
      await expect(toggle).toBeChecked();
      await expect(toggle).not.toHaveAttribute("aria-disabled");
      expect(await subscriptionCount(rig)).toBe("1");
    } finally {
      await context.close();
    }
  }
);

pushTest.describe("behind a cookie gate", () => {
  pushTest.use({ requireSessionCookie: true });

  // SLOW(>=2s): The browser registers, updates, and replaces its endpoint against the protected origin.
  pushTest(
    "the background worker registers, updates and renews with the session cookie",
    async ({ browser, rig }) => {
      const gate = rig.cookieGate;
      if (!gate) throw new Error("The protected row has no cookie gate");
      const anonymous = await fetch(`${rig.origin}/sw.js`, { redirect: "manual" });
      expect(anonymous.status).toBe(302);
      expect(gate.workerLoads).toEqual([false]);
      const context = await signInAt(browser, rig.origin);
      try {
        await context.grantPermissions(["notifications"], { origin: rig.origin });
        await stubSubscribe(context, await newSubscription(rig.push));
        const page = await context.newPage();
        await page.goto(`${rig.origin}${settings}`);
        const toggle = page.getByRole("checkbox", { name: "Notify me on this device" });
        await toggle.click();
        await expect(toggle).toBeChecked();
        await waitForRegistration(page);
        expect(gate.workerLoads.slice(1)).toContain(true);
        const registrations = gate.workerLoads.length;
        await page.evaluate(async () => {
          const registration = await navigator.serviceWorker.ready;
          await registration.update();
        });
        expect(gate.workerLoads.length).toBeGreaterThan(registrations);
        expect(gate.workerLoads.slice(1).every(Boolean)).toBe(true);
        const name = await rig.sql("select device_label from push_subscriptions");
        expect(name).not.toBe("");

        const replacement = await newSubscription(rig.push);
        const worker = await registered(page);
        await renewInWorker(worker, replacement);
        expect(
          await rig.sql(
            `select device_label from push_subscriptions where endpoint = '${replacement.endpoint}'`
          )
        ).toBe(name);
        await page.evaluate((subscription) => {
          const existing = PushManager.prototype.getSubscription;
          PushManager.prototype.getSubscription = async function () {
            const original = await existing.call(this);
            if (!original) return null;
            return {
              expirationTime: original.expirationTime,
              options: original.options,
              getKey: (name) => original.getKey(name),
              toJSON: () => subscription,
              unsubscribe: () => original.unsubscribe(),
              endpoint: subscription.endpoint,
            };
          };
        }, replacement);
        expect(await subscriptionCount(rig)).toBe("2");
        await toggle.click();
        await expect(toggle).not.toBeChecked();
        await expect.poll(() => subscriptionCount(rig)).toBe("0");
      } finally {
        await context.close();
      }
    }
  );

  // SLOW(>=2s): Restarts the real server with a second web build before exercising chunk recovery.
  pushTest(
    "a controlling worker serves no requests and leaves deployment recovery alone",
    async ({ browser, rig }) => {
      const dest = await mkdtemp(join(tmpdir(), "dispatch-next-web-build-"));
      const context = await signInAt(browser, rig.origin);
      try {
        await context.grantPermissions(["notifications"], { origin: rig.origin });
        await stubSubscribe(context, await newSubscription(rig.push));
        const page = await context.newPage();
        await page.goto(`${rig.origin}${settings}`);
        const toggle = page.getByRole("checkbox", { name: "Notify me on this device" });
        await toggle.click();
        await expect(toggle).toBeChecked();
        await controlledPage(page);
        const responses: { path: string; fromWorker: boolean }[] = [];
        page.on("response", (response) => {
          responses.push({
            path: new URL(response.url()).pathname,
            fromWorker: response.fromServiceWorker(),
          });
        });
        const source = webDistOf("a");
        const index = await readFile(join(source, "index.html"), "utf8");
        const entry = /\/assets\/index-[\w-]+\.js/u.exec(index)?.[0];
        if (!entry) throw new Error("The running build names no entry chunk");
        const nextEntry = "/assets/index-push-next.js";
        await writeFile(join(dest, "index.html"), index.replaceAll(entry, nextEntry));
        await mkdir(join(dest, "assets"));
        for (const asset of await readdir(join(source, "assets"))) {
          await symlink(
            join(source, "assets", asset),
            join(dest, "assets", asset === basename(entry) ? basename(nextEntry) : asset)
          );
        }
        await symlink(join(source, "sw.js"), join(dest, "sw.js"));
        await symlink(join(source, "push-label.js"), join(dest, "push-label.js"));
        await rig.restart(dest);
        await page.clock.setFixedTime(Date.now() + 61_000);
        await page.evaluate(() => window.dispatchEvent(new Event("focus")));
        await expect(
          page.getByRole("status", { name: "A new version is available" })
        ).toBeVisible();
        expect(responses.some((row) => row.path === "/api/v1/dashboard/builds")).toBe(true);
        expect(responses.filter((row) => row.fromWorker)).toEqual([]);
        const reload = page.waitForEvent("load");
        await failBuildScript(page);
        await reload;
        await expect(page.getByRole("heading", { name: "Settings", exact: true })).toBeVisible();
        expect(responses.some((row) => row.path === nextEntry)).toBe(true);
        expect(responses.some((row) => row.path === settings)).toBe(true);
        expect(responses.filter((row) => row.fromWorker)).toEqual([]);
      } finally {
        await context.close();
        await rm(dest, { force: true, recursive: true });
      }
    }
  );
});
