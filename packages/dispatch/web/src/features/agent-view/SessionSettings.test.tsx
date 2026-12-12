import { afterEach, beforeAll, expect, jest, type Mock, mock, test } from "bun:test";
import type { AgentStreamSettingsReported } from "@legion/contracts";
import { onFakeClock, realClock, tick } from "@legion/design/testing/fake-clock";
import { userOnFakeClock } from "@legion/design/testing/user";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import type { ComponentProps } from "react";
import { renderWithQueries } from "../../__tests__/query-provider";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import type { SessionSettingsView } from "./conversation";
import { SessionSettings, SessionSwitchLines } from "./SessionSettings";
import type { SwitchRequest } from "./use-session-switch";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** What the page passes the row: the pickers' props, and the words of the switch status the
 *  lines under the row show, which quote no reply here. */
type Props = ComponentProps<typeof SessionSettings> & { status: string | undefined };

afterEach(async () => {
  await act(async () => {
    cleanup();
  });
});

/** The models a session lists, in its own order: two providers interleaved, and a custom
 *  provider's id holding an `@` and a trailing `:<level>`, which a pick must hand on unchanged. */
const MODELS = ["anthropic/model-a", "openai/model-c", "anthropic/model-b", "custom/model@v2:high"];

/** The view the page passes for a session whose settings frame reports model-a at thinking `auto`
 *  and that runs `/model` and `/effort` from Dispatch (INFRA-195), unless `settings` and `view`
 *  say otherwise. */
function reportedView(
  settings: Partial<Omit<AgentStreamSettingsReported, "kind" | "reported" | "seq" | "v">> = {},
  view: Partial<
    Pick<
      Extract<SessionSettingsView, { reported: true }>,
      "modelPicker" | "notice" | "thinkingPicker"
    >
  > = {}
): SessionSettingsView {
  return {
    modelPicker: true,
    notice: undefined,
    reported: true,
    settings: {
      kind: "settings",
      model: "anthropic/model-a",
      models: MODELS,
      reported: true,
      seq: 1,
      thinking: { level: "auto", levels: ["auto", "low", "high"] },
      v: 1,
      ...settings,
    },
    thinkingPicker: true,
    ...view,
  };
}

/** What a test does to the rendered header: what the pickers handed on, and new props, as the
 *  page passes them when a switch starts or ends or the session reports a new value. */
interface Header {
  onPick: Mock<(request: SwitchRequest) => void>;
  update: (props: Partial<Omit<Props, "onPick">>) => void;
}

/** The row's settings as the page renders them - the pickers, and the switch's lines under the
 *  row (`SessionSwitchLines`) - for a session reporting `reportedView()` with no switch
 *  pending, unless `props` say otherwise. */
function renderSettings(props: Partial<Omit<Props, "onPick">> = {}): Header {
  const onPick = mock((_request: SwitchRequest) => {});
  let current: Props = {
    onPick,
    pending: false,
    status: undefined,
    view: reportedView(),
    ...props,
  };
  const draw = ({ status, ...settings }: Props) => (
    <>
      <SessionSettings {...settings} />
      <SessionSwitchLines
        notice={settings.view.notice}
        status={status === undefined ? undefined : { words: status }}
      />
    </>
  );
  const { rerender } = render(draw(current));
  return {
    onPick,
    update: (next) => {
      current = { ...current, ...next };
      rerender(draw(current));
    },
  };
}

function picker(name: "Model" | "Thinking level"): HTMLButtonElement {
  return screen.getByRole("combobox", { name }) as HTMLButtonElement;
}

/** A held trigger keeps its native button enabled, so focus and its keyboard candidate survive. */
function held(select: HTMLButtonElement): boolean {
  return select.getAttribute("aria-disabled") === "true";
}

/** The library's visible, focused choice in this trigger's popup, or its reported closed face. */
function shownChoice(select: HTMLButtonElement): string {
  const popupId = select.getAttribute("aria-controls");
  const popup = popupId === null ? null : document.getElementById(popupId);
  if (popup === null) return select.textContent ?? "";
  const option = popup.querySelector<HTMLElement>('[role="option"][data-highlighted]');
  expect(option).not.toBeNull();
  expect(option).toHaveFocus();
  return option?.textContent ?? "";
}

/** Open at the report, then move the library's highlight with real arrows, never a pick. */
async function stepWithKey(
  user: UserEvent,
  select: HTMLButtonElement,
  value: string
): Promise<void> {
  if (select.getAttribute("aria-expanded") !== "true") {
    act(() => select.focus());
    await tick(0);
    await user.keyboard("{ArrowDown}");
    await tick(0);
    await waitFor(() => expect(shownChoice(select)).toBe(select.textContent));
  }
  const popup = await screen.findByRole("listbox", {
    name: select.getAttribute("aria-label") ?? "",
  });
  await waitFor(() => expect(select).toHaveAttribute("aria-controls", popup.id));
  expect(popup).not.toBeNull();
  const options = within(popup).getAllByRole("option");
  const from = options.findIndex((option) => option.hasAttribute("data-highlighted"));
  const to = options.findIndex((option) => option.textContent === value);
  expect(from).toBeGreaterThanOrEqual(0);
  expect(to).toBeGreaterThanOrEqual(0);
  const steps = to - from;
  if (steps !== 0) {
    await user.keyboard((steps > 0 ? "{ArrowDown}" : "{ArrowUp}").repeat(Math.abs(steps)));
    await tick(0);
  }
  expect(shownChoice(select)).toBe(value);
}

async function pickWithPointer(
  user: UserEvent,
  select: HTMLButtonElement,
  value: string
): Promise<void> {
  await user.click(select);
  await tick(0);
  const popup = await screen.findByRole("listbox", {
    name: select.getAttribute("aria-label") ?? "",
  });
  await waitFor(() => expect(select).toHaveAttribute("aria-controls", popup.id));
  expect(popup).not.toBeNull();
  await user.click(within(popup).getByRole("option", { name: value }));
  await tick(0);
  await waitFor(() => expect(select).toHaveAttribute("aria-expanded", "false"));
}

// The reported value stays in SelectValue while the popup offers the provider groups in order.
test("the header shows the session's reported model and thinking level, with a picker for each", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const header = renderSettings();

    const model = picker("Model");
    expect(shownChoice(model)).toBe("anthropic/model-a");
    expect(screen.getByTestId("agent-session-model").textContent).toBe("anthropic/model-a");
    await user.click(model);
    await tick(0);
    expect(
      within(await screen.findByRole("listbox", { name: "Model" }))
        .getAllByRole("group")
        .map((group) => [
          document.getElementById(group.getAttribute("aria-labelledby") ?? "")?.textContent,
          within(group)
            .getAllByRole("option")
            .map((option) => option.textContent),
        ])
    ).toEqual([
      ["anthropic", ["anthropic/model-a", "anthropic/model-b"]],
      ["openai", ["openai/model-c"]],
      ["custom", ["custom/model@v2:high"]],
    ]);
    await user.keyboard("{Escape}");
    await tick(0);
    const thinking = picker("Thinking level");
    expect(shownChoice(thinking)).toBe("auto");
    await user.click(thinking);
    await tick(0);
    expect(
      within(await screen.findByRole("listbox", { name: "Thinking level" }))
        .getAllByRole("option")
        .map((option) => option.textContent)
    ).toEqual(["auto", "low", "high"]);
    await user.keyboard("{Escape}");
    await tick(0);
    expect(screen.getByTestId("agent-session-thinking").textContent).toBe("auto");
    expect(screen.queryByTestId("agent-settings-notice")).not.toBeInTheDocument();
    expect(screen.queryByTestId("agent-switch-status")).not.toBeInTheDocument();

    // A fallback joins its provider's options; the default thinking level remains non-pickable.
    header.update({
      view: reportedView({
        model: "openai/fallback",
        thinking: { level: null, levels: ["low", "high"] },
      }),
    });
    expect(shownChoice(picker("Model"))).toBe("openai/fallback");
    expect(screen.getByTestId("agent-session-model").textContent).toBe("openai/fallback");
    await user.click(picker("Model"));
    await tick(0);
    expect(
      within(await screen.findByRole("group", { name: "openai" }))
        .getAllByRole("option")
        .map((option) => option.textContent)
    ).toEqual(["openai/model-c", "openai/fallback"]);
    await user.keyboard("{Escape}");
    await tick(0);
    expect(shownChoice(picker("Thinking level"))).toBe("model default");
    expect(screen.getByTestId("agent-session-thinking").textContent).toBe("model default");
    await user.click(picker("Thinking level"));
    await tick(0);
    expect(await screen.findByRole("option", { name: "model default" })).toHaveAttribute(
      "aria-disabled",
      "true"
    );
    await user.keyboard("{Escape}");
    await tick(0);
    expect(header.onPick).not.toHaveBeenCalled();
  }));

// A session that reports less, or cannot switch from Dispatch, says why in the header.
test("a session that cannot switch here shows what it reports, no picker, and why", () => {
  renderSettings({
    view: reportedView(
      { thinking: null },
      {
        modelPicker: false,
        notice: "This session switches its model and thinking level only at its own terminal.",
        thinkingPicker: false,
      }
    ),
  });
  expect(screen.getByTestId("agent-settings-notice").textContent).toBe(
    "This session switches its model and thinking level only at its own terminal."
  );
  expect(screen.getByTestId("agent-session-model").textContent).toBe("anthropic/model-a");
  expect(screen.getByTestId("agent-session-thinking").textContent).toBe("no adjustable thinking");
  expect(screen.queryByRole("combobox", { name: "Model" })).not.toBeInTheDocument();
  expect(screen.queryByRole("combobox", { name: "Thinking level" })).not.toBeInTheDocument();

  cleanup();
  renderSettings({
    view: {
      model: "anthropic/old-model",
      notice:
        "This session does not report its model and thinking level. Restart it on a newer pi-envoy to show and switch them here.",
      reported: false,
    },
  });
  expect(screen.getByTestId("agent-settings-notice").textContent).toBe(
    "This session does not report its model and thinking level. Restart it on a newer pi-envoy to show and switch them here."
  );
  expect(screen.getByTestId("agent-session-model").textContent).toBe("anthropic/old-model");
  expect(screen.queryByTestId("agent-session-thinking")).not.toBeInTheDocument();
  expect(screen.queryByRole("combobox", { name: "Model" })).not.toBeInTheDocument();
});

// A keyboard reader passes a model to reach the next one: the picker's arrows only move its
// choice, Enter picks once the choice reached, and leaving the picker, or the session reporting
// a new value, drops a choice not taken - the header never shows an unreported value once not
// being stepped.
test("a header picker's arrows pick nothing, Enter picks once, and leaving drops the step", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  try {
    const header = renderSettings();

    const model = picker("Model");
    await stepWithKey(user, model, "openai/model-c");
    await stepWithKey(user, model, "anthropic/model-b");
    expect(shownChoice(picker("Model"))).toBe("anthropic/model-b");
    await tick(20);
    expect(header.onPick).not.toHaveBeenCalled();
    // The shown value stays the reported one.
    expect(screen.getByTestId("agent-session-model").textContent).toBe("anthropic/model-a");

    // Leaving the picker without Enter puts it back on the reported model.
    await user.tab();
    await tick(0);
    expect(shownChoice(picker("Model"))).toBe("anthropic/model-a");
    expect(header.onPick).not.toHaveBeenCalled();

    // A new reported value drops a step taken from the old one.
    await stepWithKey(user, picker("Thinking level"), "low");
    expect(shownChoice(picker("Thinking level"))).toBe("low");
    header.update({
      view: reportedView({ thinking: { level: "high", levels: ["auto", "low", "high"] } }),
    });
    await tick(0);
    expect(shownChoice(picker("Thinking level"))).toBe("high");
    expect(header.onPick).not.toHaveBeenCalled();

    // Enter picks the stepped choice, once, the id exactly as the session listed it.
    await stepWithKey(user, picker("Model"), "custom/model@v2:high");
    await user.click(picker("Model"));
    await tick(0);
    expect(shownChoice(picker("Model"))).toBe("custom/model@v2:high");
    expect(screen.getByTestId("agent-session-model").textContent).toBe("anthropic/model-a");
    expect(header.onPick).not.toHaveBeenCalled();
    await user.keyboard("{Enter}");
    await tick(0);
    expect(header.onPick).toHaveBeenCalledWith({ kind: "model", value: "custom/model@v2:high" });
    expect(header.onPick).toHaveBeenCalledTimes(1);
    // The picker shows the reported model again until the session reports the switch.
    expect(shownChoice(picker("Model"))).toBe("anthropic/model-a");
  } finally {
    realClock();
  }
});

// A pointer's option click commits at once.
test("a header picker's pointer change picks at once", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const header = renderSettings();

    await pickWithPointer(user, picker("Thinking level"), "low");
    expect(header.onPick).toHaveBeenCalledWith({ kind: "thinking", value: "low" });
    expect(header.onPick).toHaveBeenCalledTimes(1);
    expect(shownChoice(picker("Thinking level"))).toBe("auto");
  }));

test("closed typeahead shows the library's match and waits for Enter at each picker", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    for (const { letter, name, reported, request } of [
      {
        letter: "o",
        name: "Model" as const,
        reported: "anthropic/model-a",
        request: { kind: "model" as const, value: "openai/model-c" },
      },
      {
        letter: "h",
        name: "Thinking level" as const,
        reported: "auto",
        request: { kind: "thinking" as const, value: "high" },
      },
    ]) {
      const header = renderSettings();
      const trigger = picker(name);
      act(() => trigger.focus());
      await tick(0);
      await user.keyboard(letter);
      await tick(0);
      await waitFor(() => expect(shownChoice(trigger)).toBe(request.value));
      expect(trigger.textContent).toBe(reported);
      expect(header.onPick).not.toHaveBeenCalled();
      await user.keyboard("{Enter}");
      await tick(0);
      expect(header.onPick.mock.calls).toEqual([[request]]);
      expect(trigger).toHaveFocus();
      expect(shownChoice(trigger)).toBe(reported);
      await act(async () => {
        cleanup();
      });
    }
  }));

// While a switch waits a held picker keeps focus - `aria-disabled`, never `disabled` - but no
// pick on it picks: a pointer's pick snaps back to the reported value, and Enter on a step leaves
// the step a step until the picker is left.
test("a held picker keeps focus and its keys, and no pick on it picks", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  try {
    const header = renderSettings({ pending: true });

    expect(held(picker("Model"))).toBe(true);
    expect(held(picker("Thinking level"))).toBe(true);
    expect(picker("Model").disabled).toBe(false);
    expect(picker("Thinking level").disabled).toBe(false);

    await pickWithPointer(user, picker("Model"), "openai/model-c");
    await pickWithPointer(user, picker("Thinking level"), "low");
    await tick(20);
    expect(shownChoice(picker("Model"))).toBe("anthropic/model-a");
    expect(shownChoice(picker("Thinking level"))).toBe("auto");
    await stepWithKey(user, picker("Thinking level"), "low");
    await user.click(picker("Thinking level"));
    await tick(0);
    expect(shownChoice(picker("Thinking level"))).toBe("low");
    expect(screen.getByTestId("agent-session-thinking").textContent).toBe("auto");
    expect(header.onPick).not.toHaveBeenCalled();
    await user.keyboard("{Enter}");
    await tick(20);
    expect(shownChoice(picker("Thinking level"))).toBe("low");
    expect(screen.getByTestId("agent-session-thinking").textContent).toBe("auto");
    expect(header.onPick).not.toHaveBeenCalled();
    await user.tab();
    await tick(0);
    expect(shownChoice(picker("Thinking level"))).toBe("auto");
    expect(header.onPick).not.toHaveBeenCalled();
    // Nothing the session has not reported shows.
    expect(shownChoice(picker("Model"))).toBe("anthropic/model-a");
  } finally {
    realClock();
  }
});

// A held picker keeps focus and its keys still step, so a keyboard reader can choose while a
// switch waits; Enter then picks nothing until the switch ends, and after it picks the step once.
test("a held picker's steps survive the switch, and Enter after it ends picks the step once", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  try {
    const header = renderSettings();

    await pickWithPointer(user, picker("Model"), "openai/model-c");
    expect(header.onPick).toHaveBeenCalledTimes(1);
    header.update({ pending: true, status: "Switching model to openai/model-c…" });
    expect(held(picker("Thinking level"))).toBe(true);

    await stepWithKey(user, picker("Thinking level"), "low");
    await stepWithKey(user, picker("Thinking level"), "high");
    expect(shownChoice(picker("Thinking level"))).toBe("high");
    await user.click(picker("Thinking level"));
    await tick(0);
    expect(shownChoice(picker("Thinking level"))).toBe("high");
    expect(screen.getByTestId("agent-session-thinking").textContent).toBe("auto");
    expect(header.onPick).toHaveBeenCalledTimes(1);
    await user.keyboard("{Enter}");
    await tick(20);
    expect(header.onPick).toHaveBeenCalledTimes(1);
    expect(shownChoice(picker("Thinking level"))).toBe("high");
    expect(screen.getByTestId("agent-session-thinking").textContent).toBe("auto");
    expect(screen.getByTestId("agent-switch-status").textContent).toBe(
      "Switching model to openai/model-c…"
    );

    header.update({ pending: false, status: "The session answered: Model set to openai/model-c." });
    await tick(0);
    expect(held(picker("Thinking level"))).toBe(false);
    expect(shownChoice(picker("Thinking level"))).toBe("high");
    expect(header.onPick).toHaveBeenCalledTimes(1);

    // The picker still holds focus from the step above, so Enter reaches it.
    await user.keyboard("{Enter}");
    await tick(0);
    expect(header.onPick).toHaveBeenLastCalledWith({ kind: "thinking", value: "high" });
    expect(header.onPick).toHaveBeenCalledTimes(2);
    expect(header.onPick.mock.calls).toEqual([
      [{ kind: "model", value: "openai/model-c" }],
      [{ kind: "thinking", value: "high" }],
    ]);
  } finally {
    realClock();
  }
});

// The line is a paragraph of the page, in no link or button, so the session's reply - a stored
// message - is drawn by the renderer inline, as that message: its formatting is drawn and a link
// in it is a working link (R6). Read as the projection, the line would be plain words with no
// link; drawn as the characters the message stores, it would keep the asterisks.
test("the line draws the session's reply through the renderer, with a working link", async () => {
  await warmMarkdownRenderer();
  const view = renderWithQueries(
    <SessionSwitchLines
      notice={undefined}
      status={{
        reply: {
          body: "Model set to **openai/model-c**, see [the notes](https://example.test/notes).",
          id: "r1",
          tree: undefined,
        },
        words: "The session answered: ",
      }}
    />
  );
  try {
    const status = screen.getByTestId("agent-switch-status");
    await waitFor(() =>
      expect(status.textContent).toBe(
        "The session answered: Model set to openai/model-c, see the notes."
      )
    );
    expect(status.querySelector("strong")?.textContent).toBe("openai/model-c");
    expect(status.querySelector("a")?.getAttribute("href")).toBe("https://example.test/notes");
  } finally {
    view.unmount();
  }
});

// A step taken while held survives the switch's end only where its picker's value did not move:
// a new value the session reported for that picker drops the step, and the other picker's stays.
test("a held picker's step gives way to a new value the session reports for that picker", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const header = renderSettings({ pending: true });

    await stepWithKey(user, picker("Thinking level"), "low");
    expect(shownChoice(picker("Thinking level"))).toBe("low");
    expect(screen.getByTestId("agent-session-thinking").textContent).toBe("auto");
    expect(header.onPick).not.toHaveBeenCalled();
    header.update({
      pending: false,
      view: reportedView({ thinking: { level: "high", levels: ["auto", "low", "high"] } }),
    });
    await tick(0);
    expect(shownChoice(picker("Thinking level"))).toBe("high");
    await waitFor(() => expect(picker("Thinking level")).toHaveFocus());
    await user.click(picker("Thinking level"));
    await tick(0);
    await user.keyboard("{Enter}");
    await tick(0);
    expect(header.onPick).not.toHaveBeenCalled();

    // The same thinking-only report must not discard a choice in the other picker.
    header.update({ pending: true, view: reportedView() });
    await tick(0);
    await waitFor(() => expect(picker("Thinking level")).toHaveFocus());
    await stepWithKey(user, picker("Model"), "anthropic/model-b");
    expect(shownChoice(picker("Model"))).toBe("anthropic/model-b");
    expect(screen.getByTestId("agent-session-model").textContent).toBe("anthropic/model-a");
    expect(header.onPick).not.toHaveBeenCalled();
    header.update({
      pending: false,
      view: reportedView({ thinking: { level: "high", levels: ["auto", "low", "high"] } }),
    });
    await tick(0);
    expect(shownChoice(picker("Thinking level"))).toBe("high");
    expect(shownChoice(picker("Model"))).toBe("anthropic/model-b");
    expect(header.onPick).not.toHaveBeenCalled();
    await user.click(picker("Model"));
    await tick(0);
    await user.keyboard("{Enter}");
    await tick(0);
    expect(header.onPick.mock.calls).toEqual([[{ kind: "model", value: "anthropic/model-b" }]]);
  }));
