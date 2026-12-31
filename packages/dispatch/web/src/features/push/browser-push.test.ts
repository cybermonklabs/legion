import { expect, mock, spyOn, test } from "bun:test";
import { IDEMPOTENCY_KEY_PATTERN } from "@legion/contracts/dispatch-api-limits";

import { api } from "../../api/client";
import { disablePush } from "./browser-push";

test("each device that is turned off is removed under a key of its own", async () => {
  mock.module("/push-label.js", () => ({}));
  const page = globalThis as { dispatchPushLabel?: unknown };
  page.dispatchPushLabel = { read: async () => null, write: async () => {} };
  const remove = spyOn(api, "deletePushSubscription").mockResolvedValue(undefined as never);
  const subscriptionAt = (endpoint: string) =>
    ({ endpoint, unsubscribe: async () => true }) as unknown as PushSubscription;
  const registration = {
    getNotifications: async () => [],
    pushManager: { getSubscription: async () => subscriptionAt("https://push.example/now") },
  } as unknown as ServiceWorkerRegistration;
  try {
    await disablePush(registration, subscriptionAt("https://push.example/before"), "alice");
    const keys = remove.mock.calls.map(([, bounds]) => bounds.key);
    expect(keys).toEqual([
      expect.stringMatching(IDEMPOTENCY_KEY_PATTERN),
      expect.stringMatching(IDEMPOTENCY_KEY_PATTERN),
    ]);
    expect(new Set(keys).size).toBe(2);
  } finally {
    remove.mockRestore();
    delete page.dispatchPushLabel;
  }
});
