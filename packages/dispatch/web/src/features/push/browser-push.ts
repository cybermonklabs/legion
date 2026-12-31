import { PUSH_DEVICE_LABEL_MAX_RUNES } from "@legion/contracts/dispatch-api-limits";
import { stepCharacters } from "@legion/contracts/text-cut";
import { type QueryClient, queryOptions } from "@tanstack/react-query";

import { ApiError, api } from "../../api/client";
import { readWhoAmI, whoAmIQuery } from "../../api/queries";
import type { AuthenticatedUser } from "../../api/types";
import { KEYED_SEND_ATTEMPT_MS, SendStoppedError } from "../writes/keyed-write";
import { readEntry, shape } from "../writes/tab-storage";

const labelModule = "/push-label.js";
export const permissionRefused = "Notification permission was refused.";

const deviceFamily = /\b(?:iPhone|iPad|iPod)\b/u;

export function pushUnsupportedReason(): string | undefined {
  const ios = iosDeviceModel(navigator.userAgent) !== undefined;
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

function iosDeviceModel(ua: string): string | undefined {
  return (
    deviceFamily.exec(ua)?.[0] ??
    (/Macintosh/u.test(ua) && navigator.maxTouchPoints > 1 ? "iPad" : undefined)
  );
}

function browserName(ua: string): string {
  if (/Edg(?:e|A|iOS)?\//u.test(ua)) return "Edge";
  if (/FxiOS\/|Firefox\//u.test(ua)) return "Firefox";
  if (/OPR\//u.test(ua)) return "Opera";
  if (/Chrome\/|CriOS\//u.test(ua)) return "Chrome";
  if (/Safari\//u.test(ua)) return "Safari";
  return "Browser";
}

function platformName(ua: string): string {
  if (/Android/u.test(ua)) return "Android";
  if (/Macintosh/u.test(ua)) return "macOS";
  if (/Windows/u.test(ua)) return "Windows";
  if (/CrOS/u.test(ua)) return "ChromeOS";
  if (/Linux/u.test(ua)) return "Linux";
  return "";
}

async function deviceLabel(): Promise<string> {
  const ua = navigator.userAgent;
  const browser = browserName(ua);
  const device: Navigator & { userAgentData?: UserAgentHints } = navigator;
  const hints = device.userAgentData;
  const iosModel = iosDeviceModel(ua);
  const platform = iosModel ? "iOS" : hints?.platform || platformName(ua);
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

interface PushReadAccess {
  readonly keys: readonly (readonly string[])[];
  readonly refused: boolean;
  readonly at: number;
}

export async function enrollmentStorage() {
  await import(/* @vite-ignore */ labelModule);
  const browser: typeof globalThis & {
    dispatchPushLabel?: {
      read(): Promise<PushEnrollment | null>;
      write(enrollment: PushEnrollment | null): Promise<void>;
      recordReadAccess(login: string, access: PushReadAccess): Promise<void>;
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

let pushWork: Promise<unknown> = Promise.resolve();

export async function withPushLock<T>(work: () => Promise<T>): Promise<T> {
  if (navigator.locks) return navigator.locks.request("dispatch-push", work);
  const turn = pushWork.then(work);
  pushWork = turn.catch(() => undefined);
  return turn;
}

const badgeReaderKey = "dispatch.app-badge-reader";
const badgeReaderShape = shape.record({ login: shape.string, confirmedAt: shape.number });
const unconfirmedBadgeTime = 0;

async function prepareAppBadge(
  client: QueryClient,
  login: string,
  {
    removesEnrollment,
    replaces,
    writesBadge,
  }: {
    readonly removesEnrollment?: boolean;
    readonly replaces?: string;
    readonly writesBadge?: boolean;
  } = {}
): Promise<boolean> {
  if (!navigator.setAppBadge || !navigator.clearAppBadge) return true;
  const identityKey = whoAmIQuery().queryKey;
  let identity = client.getQueryState<AuthenticatedUser>(identityKey);
  if (identity?.data?.login !== login || identity.data.former) return false;

  const storage = window.localStorage;
  const saved = readEntry(storage, badgeReaderKey);
  const previous = badgeReaderShape(saved) ? saved : undefined;
  let owner = previous?.login;
  if (previous === undefined) {
    owner = replaces === login ? undefined : replaces;
    if (owner === undefined) {
      const enrollment = await enrollmentStorage()
        .then((store) => store.read())
        .catch(() => null);
      owner = enrollment?.login;
      identity = client.getQueryState<AuthenticatedUser>(identityKey);
      if (identity?.data?.login !== login || identity.data.former) return false;
    }
    if (owner === undefined && !writesBadge) return true;
  }
  const confirmedAt = identity.dataUpdatedAt;
  if (previous?.login === login && previous.confirmedAt >= confirmedAt) return true;
  if (owner !== undefined && owner !== login) {
    if (previous === undefined) {
      storage.setItem(
        badgeReaderKey,
        JSON.stringify({ login: owner, confirmedAt: unconfirmedBadgeTime })
      );
    } else if (previous.confirmedAt !== unconfirmedBadgeTime) {
      if (previous.confirmedAt > confirmedAt) return false;
      if (previous.confirmedAt === confirmedAt && previous.login !== replaces) return false;
    }
    try {
      await navigator.clearAppBadge();
    } catch (error) {
      if (removesEnrollment) return true;
      throw error;
    }
  }
  storage.setItem(badgeReaderKey, JSON.stringify({ login, confirmedAt }));
  return true;
}

export function reconcileAppBadge(
  client: QueryClient,
  login: string,
  replaces?: string
): Promise<void> {
  if (!navigator.setAppBadge || !navigator.clearAppBadge) return Promise.resolve();
  return withPushLock(async () => {
    await prepareAppBadge(client, login, { replaces });
  });
}

export function updateAppBadge(
  client: QueryClient,
  login: string,
  count: number | null,
  signal: AbortSignal
): Promise<void> {
  if (!navigator.setAppBadge || !navigator.clearAppBadge) return Promise.resolve();
  return withPushLock(async () => {
    if (
      signal.aborted ||
      !(await prepareAppBadge(client, login, { writesBadge: true })) ||
      signal.aborted
    ) {
      return;
    }
    if (count === null) await navigator.clearAppBadge();
    else await navigator.setAppBadge(count);
  });
}

async function registerPushWorker(): Promise<ServiceWorkerRegistration> {
  await navigator.serviceWorker.register("/sw.js", {
    scope: "/",
    type: "classic",
    updateViaCache: "none",
  });
  return navigator.serviceWorker.ready;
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
      if (pushUnsupportedReason() || Notification.permission !== "granted") return off;
      let registration: ServiceWorkerRegistration | undefined;
      let subscription: PushSubscription | null = null;
      const check = <T>(ofAnother: (enrollment: PushEnrollment | null) => Promise<T>) =>
        withPushLock(async (): Promise<PushDevice | T> => {
          registration = await navigator.serviceWorker.getRegistration("/");
          const enrollment = await (await enrollmentStorage()).read();
          if (!enrollment && !registration) return off;
          if (enrollment?.login !== login) return ofAnother(enrollment);
          if (!(await prepareAppBadge(client, login))) return { ...off, registration };
          const { public_key: key } = await client.fetchQuery(pushConfigQuery());
          if (key === null) return { ...off, registration };
          registration = await registerPushWorker();
          subscription = await subscribeForKey(
            registration,
            await registration.pushManager.getSubscription(),
            key,
            enrollment,
            true
          );
          return { registration, subscription, on: true };
        });
      try {
        const first = await check(async (enrollment) => ({ enrollment }));
        if (!("enrollment" in first)) return first;
        const asked = first.enrollment;
        const [identity] = await Promise.allSettled([readWhoAmI(client)]);
        return await check(async (enrollment): Promise<PushDevice> => {
          if (identity.status === "rejected") throw identity.reason;
          const unchanged =
            enrollment?.login === asked?.login && enrollment?.label === asked?.label;
          if (unchanged && identity.value?.login === login && !identity.value.former) {
            if (
              enrollment !== null &&
              !(await prepareAppBadge(client, login, {
                removesEnrollment: true,
                replaces: enrollment.login,
              }))
            ) {
              return { ...off, registration };
            }
            await (await enrollmentStorage()).write(null);
            for (const notice of (await registration?.getNotifications?.()) ?? []) notice.close();
            await (await registration?.pushManager.getSubscription())?.unsubscribe();
          }
          return { ...off, registration };
        });
      } catch (error) {
        return { registration, subscription, on: false, error };
      }
    },
  });

export async function enablePush(
  publicKey: string,
  login: string,
  client: QueryClient
): Promise<PushDevice> {
  if ((await Notification.requestPermission()) !== "granted") throw new Error(permissionRefused);
  return withPushLock(async () => {
    if (!(await prepareAppBadge(client, login))) {
      throw new SendStoppedError("Confirm your sign-in before turning on phone notifications.");
    }
    const registration = await registerPushWorker();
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
    const current = await registration.pushManager.getSubscription();
    await (await enrollmentStorage()).write(null);
    await current?.unsubscribe();
    if (current && current.endpoint !== subscription.endpoint) {
      await removePushEndpoint(current.endpoint, login);
    }
    await removePushEndpoint(subscription.endpoint, login);
    for (const notification of await registration.getNotifications()) notification.close();
    return { ...off, registration };
  });
}

export function logoutWithPushCleanup(
  login: string,
  revoke: () => Promise<{ ok: true }>
): Promise<{ ok: true }> {
  return withPushLock(async () => {
    await removePushForLogout(login).catch(() => undefined);
    return revoke();
  }).catch(revoke);
}

async function removePushForLogout(login: string): Promise<void> {
  const storage = await enrollmentStorage();
  if ((await storage.read())?.login !== login) return;
  await storage.write(null);
  const registration = await navigator.serviceWorker?.getRegistration("/").catch(() => undefined);
  const subscription = await registration?.pushManager?.getSubscription().catch(() => null);
  if (subscription) {
    await removePushEndpoint(subscription.endpoint, login).catch(() => undefined);
    await subscription.unsubscribe().catch(() => undefined);
  }
  for (const notification of (await registration?.getNotifications?.()) ?? []) notification.close();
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
