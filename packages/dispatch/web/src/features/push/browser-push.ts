import { PUSH_DEVICE_LABEL_MAX_RUNES } from "@legion/contracts/dispatch-api-limits";
import { stepCharacters } from "@legion/contracts/text-cut";
import { queryOptions } from "@tanstack/react-query";

import { ApiError, api, isNoIdentity } from "../../api/client";
import { KEYED_SEND_ATTEMPT_MS } from "../writes/keyed-write";

const labelModule = "/push-label.js";
export const permissionRefused = "Notification permission was refused.";

const deviceFamily = /\b(?:iPhone|iPad|iPod)\b/u;

export function pushUnsupportedReason(): string | undefined {
  const ios =
    deviceFamily.test(navigator.userAgent) ||
    (/Macintosh/u.test(navigator.userAgent) && navigator.maxTouchPoints > 1);
  if (
    ios &&
    !window.matchMedia("(display-mode: standalone)").matches &&
    !("standalone" in navigator && navigator.standalone === true)
  ) {
    return "Add Dispatch to the Home Screen and open it there to get notifications.";
  }
  if (
    !navigator.serviceWorker ||
    !navigator.locks ||
    typeof PushManager === "undefined" ||
    typeof Notification === "undefined"
  ) {
    return "This browser does not support push notifications.";
  }
  return undefined;
}

interface UserAgentHints {
  readonly platform: string;
  getHighEntropyValues(hints: readonly string[]): Promise<{ readonly model?: string }>;
}

async function deviceLabel(): Promise<string> {
  const ua = navigator.userAgent;
  const browser = /Edg(?:e|A|iOS)?\//u.test(ua)
    ? "Edge"
    : /FxiOS\/|Firefox\//u.test(ua)
      ? "Firefox"
      : /OPR\//u.test(ua)
        ? "Opera"
        : /Chrome\/|CriOS\//u.test(ua)
          ? "Chrome"
          : /Safari\//u.test(ua)
            ? "Safari"
            : "Browser";
  const device: Navigator & { userAgentData?: UserAgentHints } = navigator;
  const hints = device.userAgentData;
  const iosModel =
    deviceFamily.exec(ua)?.[0] ??
    (/Macintosh/u.test(ua) && navigator.maxTouchPoints > 1 ? "iPad" : undefined);
  const platform = iosModel
    ? "iOS"
    : hints?.platform ||
      (/Android/u.test(ua)
        ? "Android"
        : /Macintosh/u.test(ua)
          ? "macOS"
          : /Windows/u.test(ua)
            ? "Windows"
            : /CrOS/u.test(ua)
              ? "ChromeOS"
              : /Linux/u.test(ua)
                ? "Linux"
                : "");
  const entropy = await hints?.getHighEntropyValues(["model"]).catch(() => undefined);
  const androidModel = /Android [^;)]*;\s*([^;)]+?)(?: Build\/[^;)]+)?\)/u.exec(ua)?.[1];
  const model = entropy?.model || iosModel || (androidModel === "K" ? undefined : androidModel);
  const label = [browser, platform, model].filter(Boolean).join(" · ");
  return label.slice(0, stepCharacters(label, 0, PUSH_DEVICE_LABEL_MAX_RUNES));
}

export interface PushDevice {
  readonly registration?: ServiceWorkerRegistration;
  readonly subscription: PushSubscription | null;
  readonly on: boolean;
  readonly error?: unknown;
}

const off = { subscription: null, on: false } satisfies PushDevice;

interface PushEnrollment {
  readonly login: string;
  readonly label: string;
}

async function enrollmentStorage() {
  // The classic worker and page load the same public script, outside Vite's module graph.
  await import(/* @vite-ignore */ labelModule);
  const browser: typeof globalThis & {
    dispatchPushLabel?: {
      read(): Promise<PushEnrollment | null>;
      write(enrollment: PushEnrollment | null): Promise<void>;
    };
  } = globalThis;
  if (!browser.dispatchPushLabel) throw new Error("Could not load push device storage.");
  return browser.dispatchPushLabel;
}

async function storeSubscription({ label, login }: PushEnrollment, subscription: PushSubscription) {
  const { keys } = subscription.toJSON();
  if (!keys?.p256dh || !keys.auth) throw new Error("The browser did not supply its push keys.");
  await api.postPushSubscription(
    {
      endpoint: subscription.endpoint,
      keys: { p256dh: keys.p256dh, auth: keys.auth },
      device_label: label,
    },
    { key: crypto.randomUUID(), login, deadlineMs: KEYED_SEND_ATTEMPT_MS }
  );
}

async function withPushLock<T>(work: () => Promise<T>): Promise<T> {
  return navigator.locks ? navigator.locks.request("dispatch-push", work) : work();
}

export const pushConfigQuery = () =>
  queryOptions({
    queryKey: ["push-config"],
    queryFn: () => api.getPushPublicKey(),
    retry: false,
  });

export const pushDeviceQuery = (login: string) =>
  queryOptions({
    queryKey: ["push-device", login],
    staleTime: Number.POSITIVE_INFINITY,
    retry: false,
    queryFn: async ({ client }): Promise<PushDevice> => {
      if (!navigator.serviceWorker) return off;
      let registration: ServiceWorkerRegistration | undefined;
      let subscription: PushSubscription | null = null;
      try {
        await navigator.serviceWorker.register("/sw.js", {
          scope: "/",
          // Chromium omits the session cookie on module worker script requests.
          type: "classic",
          updateViaCache: "none",
        });
        registration = await navigator.serviceWorker.ready;
        if (pushUnsupportedReason() || Notification.permission !== "granted") {
          return { ...off, registration };
        }
        const ready = registration;
        return await withPushLock(async () => {
          subscription = await ready.pushManager.getSubscription();
          if (!subscription) return { ...off, registration: ready };
          const storage = await enrollmentStorage();
          const enrollment = await storage.read();
          if (enrollment?.login !== login) {
            // Do not let a stale tab for another login unsubscribe the signed-in account.
            const identity = await api.whoAmI();
            if (identity.login === login && !identity.former) {
              await subscription.unsubscribe();
              await storage.write(null);
            }
            return { ...off, registration: ready };
          }
          const { public_key: key } = await client.fetchQuery(pushConfigQuery());
          if (key === null) return { ...off, registration: ready };
          subscription = await subscribeForKey(ready, subscription, key, enrollment, true);
          return { registration: ready, subscription, on: true };
        });
      } catch (error) {
        return { registration, subscription, on: false, error };
      }
    },
  });

export async function enablePush(
  registration: ServiceWorkerRegistration,
  publicKey: string,
  login: string
): Promise<PushDevice> {
  // Ask in the click handler, not after waiting for the cross-tab lock.
  if ((await Notification.requestPermission()) !== "granted") throw new Error(permissionRefused);
  return withPushLock(async () => {
    const existing = await registration.pushManager.getSubscription();
    const storage = await enrollmentStorage();
    const previous = existing ? await storage.read() : null;
    const enrollment = { login, label: await deviceLabel() };
    const subscription = await subscribeForKey(
      registration,
      existing,
      publicKey,
      enrollment,
      previous?.login === login
    );
    try {
      await storage.write(enrollment);
    } catch (error) {
      await removePushEndpoint(subscription.endpoint, login);
      await subscription.unsubscribe();
      throw error;
    }
    return { registration, subscription, on: true };
  });
}

async function subscribeForKey(
  registration: ServiceWorkerRegistration,
  existing: PushSubscription | null,
  publicKey: string,
  enrollment: PushEnrollment,
  sameLogin: boolean
): Promise<PushSubscription> {
  const key = Uint8Array.from(atob(publicKey.replaceAll("-", "+").replaceAll("_", "/")), (c) =>
    c.charCodeAt(0)
  );
  const currentKey = existing?.options.applicationServerKey;
  const reuse =
    sameLogin &&
    currentKey &&
    currentKey.byteLength === key.byteLength &&
    new Uint8Array(currentKey).every((byte, index) => byte === key[index])
      ? existing
      : null;
  if (existing && !reuse) {
    await existing.unsubscribe();
    await removePushEndpoint(existing.endpoint, enrollment.login);
  }
  const subscription =
    reuse ??
    (await registration.pushManager.subscribe({
      userVisibleOnly: true,
      applicationServerKey: key,
    }));
  try {
    await storeSubscription(enrollment, subscription);
  } catch (error) {
    if (!reuse) await subscription.unsubscribe().catch(() => undefined);
    throw error;
  }
  return subscription;
}

export function disablePush(
  registration: ServiceWorkerRegistration,
  subscription: PushSubscription,
  login: string
): Promise<PushDevice> {
  return withPushLock(async () => {
    // The worker may have replaced the endpoint since Settings read it.
    const current = await registration.pushManager.getSubscription();
    await current?.unsubscribe();
    await (await enrollmentStorage()).write(null);
    if (current && current.endpoint !== subscription.endpoint) {
      await removePushEndpoint(current.endpoint, login);
    }
    await removePushEndpoint(subscription.endpoint, login);
    for (const notification of await registration.getNotifications()) notification.close();
    return { ...off, registration };
  });
}

export function logoutWithPushCleanup(login: string): Promise<{ ok: true }> {
  return withPushLock(async () => {
    await removePushForLogout(login);
    // Keep the lock until the old session has ended, not just until its device is cleaned up.
    return api.logout();
  });
}

async function removePushForLogout(login: string): Promise<void> {
  const registration = await navigator.serviceWorker?.getRegistration("/");
  const subscription = await registration?.pushManager?.getSubscription();
  if (!registration || !subscription) return;
  try {
    await removePushEndpoint(subscription.endpoint, login);
  } catch (error) {
    if (!isNoIdentity(error)) throw error;
  }
  await subscription.unsubscribe();
  await (await enrollmentStorage()).write(null);
  for (const notification of (await registration.getNotifications?.()) ?? []) notification.close();
}

async function removePushEndpoint(endpoint: string, login: string): Promise<void> {
  const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(endpoint));
  const id = btoa(String.fromCharCode(...new Uint8Array(digest)))
    .replaceAll("+", "-")
    .replaceAll("/", "_")
    .replace(/=+$/u, "");
  try {
    await api.deletePushSubscription(id, { key: "", login, deadlineMs: KEYED_SEND_ATTEMPT_MS });
  } catch (error) {
    if (!(error instanceof ApiError && error.status === 404)) throw error;
  }
}
