import { expect, jest, spyOn, test } from "bun:test";
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { holdNotifications } from "../../__tests__/commits";
import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pressHeld } from "../../__tests__/held-press";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { pressLive, pressOfWrite } from "../../components/focus-place";
import { SEND_DEADLINE_MS } from "../../lib/send-deadline";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import * as push from "./browser-push";
import { PhoneNotifications } from "./PhoneNotifications";

const deviceQuery = push.pushDeviceQuery;
const NAME = "Notify me on this device";
const turns = [
  { on: false, busy: "Turning on…" },
  { on: true, busy: "Turning off…" },
];

function heldChange(on: boolean) {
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
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const draw = (around: (box: ReactNode) => ReactNode = (box) => box) =>
    render(
      <QueryClientProvider client={client}>{around(<PhoneNotifications />)}</QueryClientProvider>
    );
  return {
    answer,
    change,
    client,
    device,
    draw,
    restore: () => {
      answer.resolve(device);
      cleanup();
      change.mockRestore();
      for (const stub of stubs) stub.mockRestore();
    },
  };
}

test.each(turns)(
  "Notify me on this device (on: $on), pressed from the keyboard, keeps the focus, says $busy and starts no second change while its change runs",
  async ({ on, busy }) => {
    const user = userEvent.setup();
    const { answer, change, device, draw, restore } = heldChange(on);
    try {
      draw();
      const box = await screen.findByRole("checkbox", { name: NAME });
      expect(box).not.toHaveAttribute("aria-disabled");
      await user.tab();
      expect(box).toHaveFocus();
      await pressHeld(user, box, { name: NAME, press: " ", sent: () => change.mock.calls.length });
      expect(box).toHaveAccessibleDescription(busy);
      await act(async () => answer.resolve({ ...device, on: !on }));
      expect(box).not.toHaveAttribute("aria-disabled");
      expect(box).not.toHaveAccessibleDescription(busy);
    } finally {
      restore();
    }
  }
);

test.each(turns)(
  "Notify me on this device (on: $on) keeps saying $busy and stays held when the device's cached state changes while its change runs",
  async ({ on, busy }) => {
    const user = userEvent.setup();
    const { change, client, device, draw, restore } = heldChange(on);
    try {
      draw();
      const box = await screen.findByRole("checkbox", { name: NAME });
      await user.tab();
      await user.keyboard(" ");
      expect(change).toHaveBeenCalledTimes(1);
      expect(box).toHaveAccessibleDescription(busy);
      act(() =>
        client.setQueryData(push.pushDeviceQuery("alice").queryKey, { ...device, on: !on })
      );
      expect(box, "the words are the press's, not the cached state's").toHaveAccessibleDescription(
        busy
      );
      expect(box).toHaveAttribute("aria-disabled", "true");
      await user.keyboard(" ");
      expect(change).toHaveBeenCalledTimes(1);
    } finally {
      restore();
    }
  }
);

test.each(turns)(
  "Notify me on this device (on: $on), left and opened again while its change runs, is still held and says $busy, and Space starts no second change",
  async ({ on, busy }) => {
    const user = userEvent.setup();
    const { answer, change, device, draw, restore } = heldChange(on);
    try {
      const first = draw();
      await screen.findByRole("checkbox", { name: NAME });
      await user.tab();
      await user.keyboard(" ");
      expect(change).toHaveBeenCalledTimes(1);
      first.unmount();
      draw();
      const box = await screen.findByRole("checkbox", { name: NAME });
      expect(box, "the box drawn again is held by the change still running").toHaveAttribute(
        "aria-disabled",
        "true"
      );
      expect(box).toHaveAccessibleDescription(busy);
      await user.tab();
      expect(box).toHaveFocus();
      await user.keyboard(" ");
      expect(change).toHaveBeenCalledTimes(1);
      await act(async () => answer.resolve({ ...device, on: !on }));
      expect(box).not.toHaveAttribute("aria-disabled");
      expect(box).not.toHaveAccessibleDescription(busy);
    } finally {
      restore();
    }
  }
);

test.each([{ online: true }, { online: false }])(
  "Notify me on this device, whose change fails (online: $online), makes one call at once, says why in its status line and is free again with the focus",
  async ({ online }) => {
    const user = userEvent.setup();
    const { answer, change, draw, restore } = heldChange(false);
    const failure = new NetworkError(
      "/api/v2/me/push-subscriptions",
      new TypeError("Failed to fetch")
    );
    try {
      draw();
      const box = await screen.findByRole("checkbox", { name: NAME });
      onlineManager.setOnline(online);
      await user.tab();
      await user.keyboard(" ");
      expect(change, "the change runs at once").toHaveBeenCalledTimes(1);
      expect(box).toHaveAccessibleDescription("Turning on…");
      await act(async () => answer.reject(failure));
      await waitFor(() =>
        expect(box, "the failed change releases the box").not.toHaveAttribute("aria-disabled")
      );
      expect(box).toHaveAccessibleDescription(failure.message);
      expect(box).not.toBeChecked();
      expect(box).toHaveFocus();
      expect(change, "a failed change is not tried again").toHaveBeenCalledTimes(1);
    } finally {
      onlineManager.setOnline(true);
      restore();
    }
  }
);

test("Notify me on this device, pressed twice before React hears of the first press, starts one change", async () => {
  const user = userEvent.setup();
  const { change, draw, restore } = heldChange(false);
  try {
    draw();
    await screen.findByRole("checkbox", { name: NAME });
    await user.tab();
    const notifications = holdNotifications();
    try {
      await user.keyboard(" ");
      await user.keyboard(" ");
    } finally {
      notifications.tell();
    }
    expect(change, "the second press finds the first change running").toHaveBeenCalledTimes(1);
  } finally {
    restore();
  }
});

test("Notify me on this device, refused as off on this server after its write deadline, hands the focus to a control that stays", async () => {
  jest.useFakeTimers();
  const { answer, change, draw, restore } = heldChange(false);
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    draw((box) => (
      <main>
        <button type="button">Back</button>
        {box}
      </main>
    ));
    await tick(0);
    const user = userOnFakeClock();
    const box = screen.getByRole("checkbox", { name: NAME });
    await user.tab();
    await user.tab();
    expect(box).toHaveFocus();
    await user.keyboard(" ");
    expect(change).toHaveBeenCalledTimes(1);
    await tick(SEND_DEADLINE_MS + 10_000, 5_000);
    expect(box, "the change still runs past the write deadline").toHaveFocus();
    await act(async () =>
      answer.reject(new ApiError(404, { code: "PUSH_OFF", error: "Push is off on this server." }))
    );
    await tick(0);
    expect(screen.queryByRole("checkbox", { name: NAME })).toBeNull();
    expect(document.activeElement, "the focus goes to a control that stays").toBe(
      screen.getByRole("button", { name: "Back" })
    );
  } finally {
    stopFocusFixup();
    restore();
    realClock();
  }
});

test.each([
  ...turns.flatMap(({ on }) => [
    { on, outcome: "lands" },
    { on, outcome: "fails" },
  ]),
  { on: false, outcome: "is refused as off" },
])(
  "Notify me on this device (on: $on)'s press ends once its change $outcome",
  async ({ on, outcome }) => {
    const user = userEvent.setup();
    const { answer, change, device, draw, restore } = heldChange(on);
    const stopFocusFixup = emulateChromiumFocusFixup();
    try {
      draw((box) =>
        outcome === "is refused as off" ? (
          <main>
            <button type="button">Back</button>
            {box}
          </main>
        ) : (
          box
        )
      );
      const box = await screen.findByRole("checkbox", { name: NAME });
      if (outcome === "is refused as off") await user.tab();
      await user.tab();
      await user.keyboard(" ");
      expect(change).toHaveBeenCalledTimes(1);
      const press = pressOfWrite();
      expect(pressLive(press), "the press is live while its change runs").toBe(true);
      await act(async () =>
        outcome === "lands"
          ? answer.resolve({ ...device, on: !on })
          : answer.reject(
              outcome === "is refused as off"
                ? new ApiError(404, { code: "PUSH_OFF", error: "Push is off on this server." })
                : new Error("The change failed.")
            )
      );
      await afterFrameAndTasks();
      if (outcome === "is refused as off") {
        expect(box).not.toBeInTheDocument();
        expect(document.activeElement, "removal hands focus to Back").toBe(
          screen.getByRole("button", { name: "Back" })
        );
      }
      expect(pressLive(press), `the press ends once its change ${outcome}`).toBe(false);
    } finally {
      stopFocusFixup();
      restore();
    }
  }
);
