import { expect, test } from "bun:test";
import type { MessageDelivery } from "@legion/contracts";
import {
  DELETED_POST_DELIVERY_ERROR,
  DELIVERY_DUPLICATE_WINDOW_MS,
  KEPT_FORWARD_UNCONFIRMED_CAUSE,
  RECEIPT_TIMEOUT_CAUSE,
  STORE_UNCONFIRMED_CAUSE,
} from "@legion/contracts/dispatch-api-constants";
import { NO_LIVE_SESSION } from "@legion/contracts/dispatch-api-limits";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { quietConsoleError } from "../../__tests__/act-warnings";
import { heldNotDisabled } from "../../__tests__/held-press";
import { deliveryAttempts } from "../agents/attempts";
import { messageDeliveryFields, momentOnPage } from "../agents/delivery-fixture";
import type { PostDeletion } from "../refs/post-marks";
import { retryGuidance } from "./delivery";
import type { TargetedMessageAttempt } from "./delivery-headline";
import { TargetedMessage, TargetedMessageCard } from "./TargetedMessageCard";

function attempt(overrides: Partial<TargetedMessageAttempt> = {}): TargetedMessageAttempt {
  return {
    attempt: 1,
    createdAt: new Date(Date.now() - 60_000).toISOString(),
    delivery: "steer",
    state: "failed",
    ...overrides,
  };
}

function failedDelivery(number: number, over: Partial<MessageDelivery>): MessageDelivery {
  return {
    ...messageDeliveryFields(),
    attempt: number,
    created_at: new Date(Date.now() - 60_000).toISOString(),
    delivery: "steer",
    envelope_id: null,
    error: `${NO_LIVE_SESSION} s1`,
    message_id: "message-1",
    reply_id: null,
    session_id: "planner",
    state: "failed",
    ...over,
  };
}

function card(props: {
  attempts: readonly TargetedMessageAttempt[];
  capabilities?: readonly string[];
  deleted?: PostDeletion;
  onRetry?: (delivery: "aside" | "btw" | "steer") => void;
  retrying?: boolean;
  targetName?: string;
}) {
  return (
    <QueryClientProvider client={new QueryClient()}>
      <ul>
        <TargetedMessageCard turnID="turn-1">
          <TargetedMessage
            capabilities={{ judged: props.capabilities ?? ["aside", "btw", "steer"] }}
            deleted={props.deleted ?? null}
            deliveries={props.attempts}
            onRetry={props.onRetry ?? (() => {})}
            retrying={props.retrying}
            targetName={props.targetName ?? "planner"}
          >
            <p>Ship it.</p>
          </TargetedMessage>
        </TargetedMessageCard>
      </ul>
    </QueryClientProvider>
  );
}

test("Retry re-sends an aside attempt as an aside", async () => {
  const user = userEvent.setup();
  const sent: string[] = [];
  const view = render(
    card({ attempts: [attempt({ delivery: "aside" })], onRetry: (mode) => void sent.push(mode) })
  );
  try {
    await user.click(screen.getByRole("button", { name: "Retry" }));
    expect(sent).toEqual(["aside"]);
  } finally {
    view.unmount();
  }
});

test("Retry re-sends a steer attempt as a steer, and the mode changes stay available", async () => {
  const user = userEvent.setup();
  const sent: string[] = [];
  const view = render(
    card({ attempts: [attempt({ delivery: "steer" })], onRetry: (mode) => void sent.push(mode) })
  );
  try {
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await user.click(screen.getByRole("button", { name: "Use Aside instead" }));
    await user.click(screen.getByRole("button", { name: "Use BTW instead" }));
    expect(sent).toEqual(["steer", "aside", "btw"]);
  } finally {
    view.unmount();
  }
});

const AGAIN = "The agent may see this again.";

test.each([
  ["pending", {}, ["Use Aside instead", "Use BTW instead"], null],
  ["queued", {}, ["Use Aside instead", "Use BTW instead"], null],
  ["failed", {}, ["Retry", "Use Aside instead", "Use BTW instead"], null],
  ["sent", {}, ["Send again", "Send again as Aside", "Send again as BTW"], AGAIN],
  ["sent", { delivery: "aside" }, ["Send again", "Send again as BTW", "Send again as Send"], AGAIN],
  ["sent", { delivery: "btw" }, ["Send again", "Send again as Aside", "Send again as Send"], AGAIN],
  [
    "sent",
    { withdrawnAt: "2026-10-12T01:00:06Z" },
    ["Retry", "Use Aside instead", "Use BTW instead"],
    null,
  ],
] as const)("a %s attempt with %o offers %p", (state, more, labels, description) => {
  const view = render(card({ attempts: [attempt({ delivery: "steer", state, ...more })] }));
  try {
    const buttons = screen.getAllByRole("button");
    expect(buttons.map((button) => button.textContent)).toEqual([...labels]);
    expect(buttons.map((button) => button.getAttribute("aria-description"))).toEqual(
      labels.map(() => description)
    );
  } finally {
    view.unmount();
  }
});

test.each([
  ["Send again", "aside", undefined],
  ["Retry", "steer", "2026-10-12T01:00:06Z"],
] as const)(
  "%s sends a sent %s, withdrawn at %p, in the same mode",
  async (name, delivery, withdrawnAt) => {
    const user = userEvent.setup();
    const sent: string[] = [];
    const view = render(
      card({
        attempts: [attempt({ delivery, state: "sent", withdrawnAt })],
        onRetry: (mode) => void sent.push(mode),
      })
    );
    try {
      await user.click(screen.getByRole("button", { name }));
      expect(sent).toEqual([delivery]);
    } finally {
      view.unmount();
    }
  }
);

test("a sent attempt whose own mode the recipient dropped holds that mode with its reason", () => {
  const view = render(
    card({
      attempts: [attempt({ delivery: "aside", state: "sent" })],
      capabilities: ["btw", "steer"],
    })
  );
  try {
    expect(screen.getByRole("button", { name: "Send again" })).toHaveAttribute(
      "aria-disabled",
      "true"
    );
    expect(screen.getByText("planner does not support Aside.")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Send again as BTW" })).not.toHaveAttribute(
      "aria-disabled"
    );
  } finally {
    view.unmount();
  }
});

test("Retry is refused with a visible reason when the recipient dropped the attempt's mode", async () => {
  const user = userEvent.setup();
  const reason = "planner does not support Aside.";
  const sent: string[] = [];
  const view = render(
    card({
      attempts: [attempt({ delivery: "aside" })],
      capabilities: ["btw", "steer"],
      onRetry: (mode) => void sent.push(mode),
    })
  );
  try {
    const retry = screen.getByRole<HTMLButtonElement>("button", { name: "Retry" });
    expect(heldNotDisabled(retry, "Retry")).toBe(true);
    expect(retry).toHaveAccessibleDescription(reason);
    expect(retry).toHaveAttribute("title", reason);
    expect(screen.getByText(reason)).toBeTruthy();
    await user.click(retry);
    expect(sent).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("another mode the recipient does not take is held with its reason, and the rest are free", () => {
  const view = render(
    card({ attempts: [attempt({ delivery: "steer" })], capabilities: ["btw", "steer"] })
  );
  try {
    expect(
      screen
        .getAllByRole("button")
        .map((button) => [button.textContent, button.getAttribute("aria-disabled")])
    ).toEqual([
      ["Retry", null],
      ["Use Aside instead", "true"],
      ["Use BTW instead", null],
    ]);
    expect(screen.getByText("planner does not support Aside.")).toBeTruthy();
  } finally {
    view.unmount();
  }
});

async function tabStops(user: ReturnType<typeof userEvent.setup>): Promise<(string | null)[]> {
  const stops: (string | null)[] = [];
  for (const _ of screen.getAllByRole("button")) {
    await user.tab();
    if (document.activeElement === document.body) break;
    stops.push(document.activeElement?.textContent ?? null);
  }
  return stops;
}

test.each([
  ["Retry", ["btw", "steer"], false, ["Use BTW instead", "Use Send instead"]],
  ["Use BTW instead", ["aside", "steer"], false, ["Retry", "Use Send instead"]],
  ["Use Send instead", ["aside", "btw"], false, ["Retry", "Use BTW instead"]],
  ["Use Send instead", ["aside", "btw"], true, ["Retry", "Use BTW instead"]],
  ["none", ["aside", "btw", "steer"], true, ["Retry", "Use BTW instead", "Use Send instead"]],
] as const)(
  "Tab passes the button of a mode the recipient does not take, which is refused and not disabled: %s refused, of %p, retrying %p",
  async (refused, capabilities, retrying, stops) => {
    const user = userEvent.setup();
    const view = render(
      card({ attempts: [attempt({ delivery: "aside" })], capabilities, retrying })
    );
    try {
      expect(await tabStops(user)).toEqual([...stops]);
      const shown = screen.getAllByRole<HTMLButtonElement>("button").map((button) => ({
        busy: button.getAttribute("aria-busy") === "true",
        disabled: button.matches(":disabled"),
        name: button.textContent,
        refused: button.getAttribute("aria-disabled") === "true" && button.tabIndex === -1,
      }));
      expect(shown).toEqual(
        ["Retry", "Use BTW instead", "Use Send instead"].map((name) => ({
          busy: retrying,
          disabled: false,
          name,
          refused: name === refused,
        }))
      );
    } finally {
      view.unmount();
    }
  }
);

test("a button that becomes refused keeps the focus it has, and Tab goes on from it", async () => {
  const user = userEvent.setup();
  const attempts = [attempt({ delivery: "aside" })];
  const view = render(card({ attempts }));
  try {
    const retry = screen.getByRole("button", { name: "Retry" });
    await user.tab();
    expect(retry).toHaveFocus();
    view.rerender(card({ attempts, capabilities: ["btw", "steer"] }));
    expect(retry).toHaveAttribute("aria-disabled", "true");
    expect(retry).toHaveFocus();
    await user.tab();
    expect(screen.getByRole("button", { name: "Use BTW instead" })).toHaveFocus();
    await user.tab({ shift: true });
    expect(retry).not.toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a retry that waits for its answer keeps each button, says it is busy and sends nothing more", async () => {
  const user = userEvent.setup();
  const sent: string[] = [];
  const view = render(
    card({
      attempts: [attempt({ delivery: "aside" })],
      onRetry: (mode) => void sent.push(mode),
      retrying: true,
    })
  );
  try {
    for (const name of ["Retry", "Use BTW instead", "Use Send instead"]) {
      const button = screen.getByRole<HTMLButtonElement>("button", { name });
      expect(heldNotDisabled(button, name)).toBe(true);
      expect(button).toHaveAttribute("aria-busy", "true");
      await user.click(button);
    }
    expect(sent).toEqual([]);
  } finally {
    view.unmount();
  }
});

for (const [capabilities, reason] of [
  [["aside"], "planner does not support Send."],
  [["aside", "btw"], "planner does not support Send — use BTW."],
] as const) {
  test(`a session advertising ${capabilities.join(" and ")} reads "${reason}"`, () => {
    const view = render(card({ attempts: [attempt({ delivery: "aside" })], capabilities }));
    try {
      expect(screen.getByText(reason)).toBeTruthy();
      expect(screen.getByRole("button", { name: "Use Send instead" })).toHaveAccessibleDescription(
        reason
      );
    } finally {
      view.unmount();
    }
  });
}

test.each([
  ["headline", []],
  ["attempt history", [attempt({ attempt: 2, delivery: "steer", state: "sent" })]],
] as const)(
  "the %s of a duplicate attempt says it was already sent, never delivered",
  (_, later) => {
    const duplicate = attempt({ delivery: "steer", state: "sent", duplicate: true });
    const view = render(card({ attempts: [duplicate, ...later] }));
    try {
      const words =
        "Already sent, so not sent again unless the session restarted since it was sent";
      expect(view.container.textContent).toContain(words);
      expect(view.container.textContent).not.toMatch(/deliver/iu);
    } finally {
      view.unmount();
    }
  }
);

test("a post that names a session and its role draws the first attempt at each, both under a key of its own", () => {
  const errors = quietConsoleError();
  const attempts = deliveryAttempts(
    [
      { ...failedDelivery(1, {}), target: "role:planner" },
      { ...failedDelivery(1, {}), target: "session:planner" },
      { ...failedDelivery(2, {}), target: "role:planner" },
    ],
    "planner"
  );
  const view = render(card({ attempts }));
  try {
    expect(screen.getAllByText(/^Attempt 1: /)).toHaveLength(2);
    expect(errors.mock.calls.filter((call) => String(call[0]).includes("same key"))).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("an ordinary sent attempt still reads as sent", () => {
  const view = render(card({ attempts: [attempt({ delivery: "steer", state: "sent" })] }));
  try {
    expect(screen.getByText("Sent to planner (Send)")).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("a delivery a stop withdrew says so in place of taken as a turn", () => {
  const attempts = deliveryAttempts(
    [
      {
        accepted_as: "user_turn",
        attempt: 1,
        created_at: "2026-10-12T01:00:00Z",
        delivery: "steer",
        duplicate: false,
        envelope_id: "envelope-1",
        error: null,
        session_id: "planner",
        state: "sent",
        target: "session:planner",
        withdrawn_at: "2026-10-12T01:00:06Z",
      },
    ],
    "planner",
    "planner"
  );
  const view = render(card({ attempts }));
  try {
    expect(screen.getByText("A stop withdrew this message before it ran.")).toBeInTheDocument();
    expect(screen.queryByText(/Delivered to/)).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("an accepted attempt stored as failed reads out its failure, and promises no safe retry", () => {
  const attempts = deliveryAttempts(
    [
      {
        ...messageDeliveryFields(),
        accepted_as: "user_turn",
        attempt: 1,
        created_at: "2026-10-12T01:00:00Z",
        delivery: "steer",
        envelope_id: null,
        error: "The session refused the turn",
        session_id: "planner",
        state: "failed",
      },
    ],
    "planner",
    "planner"
  );
  const view = render(card({ attempts }));
  try {
    expect(
      screen.getByText(
        "Accepted as a turn of the live conversation. The attempt failed: The session refused the turn"
      )
    ).toBeVisible();
    expect(screen.queryByText(/not yet confirmed in its conversation/)).not.toBeInTheDocument();
    expect(screen.queryByText(/won't deliver it twice/)).not.toBeInTheDocument();
    expect(screen.queryByText(/The session answered with an error/)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

const deferredForwardUnconfirmed = `The listener deferred the message, and its forward to the holder of role:legion-acme-acme-1-reviewer was not confirmed. ${KEPT_FORWARD_UNCONFIRMED_CAUSE}`;

test.each([
  ["that found no session", `${NO_LIVE_SESSION} s1`, `${NO_LIVE_SESSION} s1.`],
  ["whose receipt timed out", RECEIPT_TIMEOUT_CAUSE, RECEIPT_TIMEOUT_CAUSE],
  ["whose store was not confirmed", STORE_UNCONFIRMED_CAUSE, STORE_UNCONFIRMED_CAUSE],
  [
    "whose kept copy's forward was not confirmed",
    KEPT_FORWARD_UNCONFIRMED_CAUSE,
    KEPT_FORWARD_UNCONFIRMED_CAUSE,
  ],
  [
    "whose deferred copy's forward to the role's holder was not confirmed",
    deferredForwardUnconfirmed,
    deferredForwardUnconfirmed,
  ],
])(
  "a failed attempt %s names its cause, says what a Retry is, and offers each",
  (_name, error, cause) => {
    const view = render(card({ attempts: [attempt({ error })] }));
    try {
      expect(screen.getByText(`Failed: ${cause} ${retryGuidance}`)).toBeTruthy();
      expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
      expect(screen.getByRole("button", { name: "Use BTW instead" })).toBeTruthy();
    } finally {
      view.unmount();
    }
  }
);

test("a failed attempt older than the duplicate window offers the same Retry", () => {
  const stale = attempt({
    createdAt: new Date(Date.now() - DELIVERY_DUPLICATE_WINDOW_MS - 60_000).toISOString(),
    error: `${NO_LIVE_SESSION} s1`,
  });
  const view = render(card({ attempts: [stale] }));
  try {
    expect(screen.getByText(`Failed: ${NO_LIVE_SESSION} s1. ${retryGuidance}`)).toBeTruthy();
    expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("an attempt the session answered with an error says so and goes out again in its own mode", async () => {
  const user = userEvent.setup();
  const sent: string[] = [];
  const answered = attempt({
    answeredWithError: true,
    delivery: "btw",
    error: "side turn failed",
  });
  const view = render(card({ attempts: [answered], onRetry: (mode) => void sent.push(mode) }));
  try {
    expect(
      screen.getByText(
        `Failed: side turn failed. The session answered with an error. ${retryGuidance}`
      )
    ).toBeTruthy();
    await user.click(screen.getByRole("button", { name: "Retry" }));
    expect(sent).toEqual(["btw"]);
    expect(screen.getByRole("button", { name: "Use Send instead" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("an attempt the message's delete ended offers no Retry or mode change and says the delete ended it", () => {
  const failed = attempt({ error: "no live session s1" });
  const ended = attempt({ attempt: 2, error: DELETED_POST_DELIVERY_ERROR });
  const view = render(
    card({ attempts: [failed, ended], deleted: { at: new Date().toISOString(), by: null } })
  );
  try {
    expect(screen.getByText("Ended by the post's delete")).toBeTruthy();
    expect(screen.queryByText(`Failed: ${DELETED_POST_DELIVERY_ERROR}`)).toBeNull();
    expect(screen.getByText("Attempt 1:", { exact: false }).textContent).toBe(
      "Attempt 1: Failed: no live session s1"
    );
    expect(screen.queryByText(new RegExp(retryGuidance))).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /instead/ })).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
  const standing = render(card({ attempts: [failed] }));
  try {
    expect(screen.getByText(`Failed: no live session s1. ${retryGuidance}`)).toBeTruthy();
    expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Use BTW instead" })).toBeTruthy();
  } finally {
    standing.unmount();
  }
});

test("a failed attempt says why, when Dispatch first tried it and when it stopped", () => {
  const times = { first_tried_at: "2026-12-27T10:02:30Z", stopped_at: "2026-12-28T10:02:42Z" };
  const gaveUp = `Failed: not sent. Dispatch never tried to send it, and gave up at ${momentOnPage(times.stopped_at)}.`;
  const attempts = deliveryAttempts(
    [
      failedDelivery(1, { error: "not sent", stopped_at: times.stopped_at }),
      failedDelivery(2, {}),
      failedDelivery(3, { ...times, error: DELETED_POST_DELIVERY_ERROR }),
      failedDelivery(4, times),
    ],
    "planner",
    "session:planner"
  );
  const view = render(card({ attempts }));
  try {
    expect(screen.getByText(/^Failed: /).textContent).toBe(
      `Failed: ${NO_LIVE_SESSION} s1. First tried at ${momentOnPage(times.first_tried_at)}. Dispatch gave up after 24 hours, at ${momentOnPage(times.stopped_at)}. ${retryGuidance}`
    );
    expect(screen.getAllByText(/^Attempt \d/).map((line) => line.textContent)).toEqual([
      `Attempt 1: ${gaveUp}`,
      `Attempt 2: Failed: ${NO_LIVE_SESSION} s1`,
      "Attempt 3: Ended by the post's delete",
    ]);

    view.rerender(card({ attempts: attempts.slice(0, 1) }));
    expect(screen.getByText(/^Failed: /).textContent).toBe(gaveUp);
    expect(screen.getByRole("button", { name: "Retry" })).toBeEnabled();
  } finally {
    view.unmount();
  }
});

test("the times of a failed attempt stand in the reader's own zone", () => {
  const zone = process.env.TZ;
  process.env.TZ = "America/Los_Angeles";
  const attempts = deliveryAttempts(
    [
      failedDelivery(1, {
        first_tried_at: "2026-12-27T10:02:30Z",
        stopped_at: "2026-12-28T11:07:42Z",
      }),
    ],
    "planner",
    "session:planner"
  );
  const view = render(card({ attempts }));
  try {
    expect(screen.getByText(/^Failed: /).textContent).toMatch(
      /First tried at 12\/27\/26, 2:02\sAM\. Dispatch gave up after 25 hours, at 12\/28\/26, 3:07\sAM\./
    );
  } finally {
    view.unmount();
    if (zone === undefined) delete process.env.TZ;
    else process.env.TZ = zone;
  }
});

test("a duplicate BTW still reads as waiting on an answer", () => {
  const view = render(
    card({ attempts: [attempt({ delivery: "btw", state: "sent", duplicate: true })] })
  );
  try {
    expect(screen.getByText(/Asking planner \(BTW\)/)).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("a queued attempt deferred for a role reads as deferred for the role's next holder, with no Retry", () => {
  const role = "role:legion-infra-infra-204-planner";
  for (const [deferredBy, wait] of [
    ["listener", "The listener defers the message for its next holder, for one hour."],
    ["role_service", "The role service defers the message for its next holder, for 72 hours."],
    [undefined, "The listener defers the message for its next holder."],
  ] as const) {
    const view = render(
      card({
        attempts: [
          attempt({
            delivery: "aside",
            deferredForRole: true,
            ...(deferredBy && { deferredBy }),
            state: "queued",
          }),
        ],
        targetName: role,
      })
    );
    try {
      expect(
        screen.getByText(`Queued for ${role}. No live session is its holder. ${wait}`)
      ).toBeTruthy();
      expect(screen.queryByText(/agent is not running/)).toBeNull();
      expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
    } finally {
      view.unmount();
    }
  }
});

test("a queued attempt stored for a session reads the session wording, beside an earlier deferred one", () => {
  const view = render(
    card({
      attempts: [
        attempt({
          attempt: 1,
          deferredBy: "listener",
          deferredForRole: true,
          state: "queued",
          targetName: "role:planner",
        }),
        attempt({ attempt: 2, state: "queued" }),
      ],
    })
  );
  try {
    expect(
      screen.getByText(
        "Queued for planner. Its agent is not running. The listener delivers the message if the agent starts within 72 hours."
      )
    ).toBeTruthy();
    expect(
      screen.getByText(
        /^Attempt 1: Queued for role:planner\. No live session is its holder\. The listener defers the message for its next holder, for one hour\.$/
      )
    ).toBeTruthy();
  } finally {
    view.unmount();
  }
});
