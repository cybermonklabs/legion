import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { pressHeld } from "../../__tests__/held-press";
import { api } from "../../api/client";
import * as push from "./browser-push";
import { PhoneNotifications } from "./PhoneNotifications";

const deviceQuery = push.pushDeviceQuery;

test.each([
  { on: false, busy: "Turning on…" },
  { on: true, busy: "Turning off…" },
])(
  "Notify me on this device (on: $on), pressed from the keyboard, keeps the focus, says $busy and starts no second change while its change runs",
  async ({ on, busy }) => {
    const user = userEvent.setup();
    const answer = Promise.withResolvers<push.PushDevice>();
    const device: push.PushDevice = on
      ? {
          registration: {} as ServiceWorkerRegistration,
          subscription: {} as PushSubscription,
          on: true,
        }
      : { subscription: null, on: false };
    const stubs = [
      spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" }),
      spyOn(api, "getPushPublicKey").mockResolvedValue({ public_key: "public-key" }),
      spyOn(push, "pushUnsupportedReason").mockReturnValue(undefined),
      spyOn(push, "pushDeviceQuery").mockImplementation((login) => ({
        ...deviceQuery(login),
        queryFn: async () => device,
      })),
    ];
    const change = on
      ? spyOn(push, "disablePush").mockImplementation(() => answer.promise)
      : spyOn(push, "enablePush").mockImplementation(() => answer.promise);
    try {
      render(
        <QueryClientProvider
          client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
        >
          <PhoneNotifications />
        </QueryClientProvider>
      );
      const box = await screen.findByRole("checkbox", { name: "Notify me on this device" });
      expect(box).not.toHaveAttribute("aria-disabled");
      await user.tab();
      expect(box).toHaveFocus();
      await pressHeld(user, box, {
        name: "Notify me on this device",
        press: " ",
        sent: () => change.mock.calls.length,
      });
      expect(box).toHaveAccessibleDescription(busy);
      await act(async () => answer.resolve({ ...device, on: !on }));
      expect(box).not.toHaveAttribute("aria-disabled");
      expect(box).not.toHaveAccessibleDescription(busy);
    } finally {
      answer.resolve(device);
      cleanup();
      change.mockRestore();
      for (const stub of stubs) stub.mockRestore();
    }
  }
);
