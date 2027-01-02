import { afterEach, beforeAll, expect, type Mock, mock, test } from "bun:test";
import type { AgentStreamSettingsReported } from "@legion/contracts";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ComponentProps } from "react";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { COMPOSING, KEY_CODE_229, pressInputMethodKey } from "../../__tests__/input-method-keys";
import { openChoices, pickIn } from "../../__tests__/issue-picks";
import { panelOf, rows } from "../../__tests__/list-picks";
import { renderWithQueries } from "../../__tests__/query-provider";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import type { SessionSettingsView } from "./conversation";
import { SessionSettings, SessionSwitchLines } from "./SessionSettings";
import type { SwitchRequest } from "./use-session-switch";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

type Props = ComponentProps<typeof SessionSettings> & { status: string | undefined };

afterEach(cleanup);

const MODELS = ["anthropic/model-a", "openai/model-c", "anthropic/model-b", "custom/model@v2:high"];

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

interface Header {
  onPick: Mock<(request: SwitchRequest) => void>;
  update: (props: Partial<Omit<Props, "onPick">>) => void;
}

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

function picker(name: "Model" | "Thinking level"): HTMLElement {
  return screen.getByRole("combobox", { name });
}

function held(trigger: HTMLElement): boolean {
  return trigger.getAttribute("aria-disabled") === "true";
}

function isOpen(trigger: HTMLElement): boolean {
  return trigger.getAttribute("aria-expanded") === "true";
}

function highlighted(trigger: HTMLElement): (string | null)[] {
  return [...panelOf(trigger).querySelectorAll('[role="option"][data-highlighted]')].map(
    (option) => option.textContent
  );
}

async function openWithKey(user: UserEvent, trigger: HTMLElement, from: string): Promise<void> {
  act(() => trigger.focus());
  await user.keyboard("{ArrowDown}");
  await waitFor(() => expect(highlighted(trigger)).toEqual([from]));
}

async function step(user: UserEvent, trigger: HTMLElement, to: string): Promise<void> {
  await user.keyboard("{ArrowDown}");
  await waitFor(() => expect(highlighted(trigger)).toEqual([to]));
}

test("the header shows the session's reported model and thinking level, with a picker for each", async () => {
  const user = userEvent.setup();
  const header = renderSettings();

  const model = picker("Model");
  expect(model).toHaveTextContent(/^anthropic\/model-a$/);
  expect(screen.getByTestId("agent-session-model").textContent).toBe("anthropic/model-a");
  const models = within(await openChoices(user, model));
  expect(
    models
      .getAllByRole("group")
      .map((group) => [
        document.getElementById(group.getAttribute("aria-labelledby") ?? "")?.textContent,
        rows(group),
      ])
  ).toEqual([
    ["anthropic", ["anthropic/model-a", "anthropic/model-b"]],
    ["openai", ["openai/model-c"]],
    ["custom", ["custom/model@v2:high"]],
  ]);
  await user.keyboard("{Escape}");
  const thinking = picker("Thinking level");
  expect(thinking).toHaveTextContent(/^auto$/);
  expect(rows(await openChoices(user, thinking))).toEqual(["auto", "low", "high"]);
  await user.keyboard("{Escape}");
  expect(screen.getByTestId("agent-session-thinking").textContent).toBe("auto");
  expect(screen.queryByTestId("agent-settings-notice")).not.toBeInTheDocument();
  expect(screen.queryByTestId("agent-switch-status")).not.toBeInTheDocument();

  header.update({
    view: reportedView({
      model: "openai/fallback",
      thinking: { level: null, levels: ["low", "high"] },
    }),
  });
  expect(screen.getByTestId("agent-session-model").textContent).toBe("openai/fallback");
  expect(
    rows(within(await openChoices(user, picker("Model"))).getByRole("group", { name: "openai" }))
  ).toEqual(["openai/model-c", "openai/fallback"]);
  await user.keyboard("{Escape}");
  expect(screen.getByTestId("agent-session-thinking").textContent).toBe("model default");
  expect(rows(await openChoices(user, picker("Thinking level")))).toEqual(["low", "high"]);
  expect(header.onPick).not.toHaveBeenCalled();
});

test("a default model and thinking level show what they run, and a pick still sends the value", async () => {
  const user = userEvent.setup();
  const modelLabels: unknown = { default: "default (Sonnet 5.6)", haiku: 7 };
  const header = renderSettings({
    view: reportedView({
      model: "default",
      modelLabels: modelLabels as Record<string, string>,
      models: ["default", "opus", "haiku"],
      thinking: {
        labels: { default: "default (medium)" },
        level: "default",
        levels: ["default", "low", "high"],
      },
    }),
  });

  const model = picker("Model");
  expect(model).toHaveTextContent(/^default \(Sonnet 5\.6\)$/);
  expect(rows(await openChoices(user, model))).toEqual(["default (Sonnet 5.6)", "opus", "haiku"]);
  await user.keyboard("{Escape}");
  const thinking = picker("Thinking level");
  expect(thinking).toHaveTextContent(/^default \(medium\)$/);
  expect(rows(await openChoices(user, thinking))).toEqual(["default (medium)", "low", "high"]);
  await user.keyboard("{Escape}");
  await pickIn(user, () => picker("Model"), "opus");
  await pickIn(user, () => picker("Thinking level"), "default (medium)");
  expect(header.onPick.mock.calls).toEqual([[{ kind: "model", value: "opus" }]]);

  header.update({
    view: reportedView({ model: "opus", modelLabels: { default: "default (Sonnet 5.6)" } }),
  });
  expect(picker("Model")).toHaveTextContent(/^opus$/);
  cleanup();
  renderSettings({
    view: reportedView(
      {
        model: "default",
        modelLabels: { default: "default (Opus 5.6)" },
        thinking: { labels: { default: "default (high)" }, level: "default", levels: ["default"] },
      },
      { modelPicker: false, thinkingPicker: false }
    ),
  });
  expect(screen.getByTestId("agent-session-model").textContent).toBe("default (Opus 5.6)");
  expect(screen.getByTestId("agent-session-thinking").textContent).toBe("default (high)");
});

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

test("a header picker's arrows pick nothing, Enter picks once, and leaving drops the step", async () => {
  const user = userEvent.setup();
  const header = renderSettings();

  const model = picker("Model");
  await openWithKey(user, model, "anthropic/model-a");
  await step(user, model, "anthropic/model-b");
  await step(user, model, "openai/model-c");
  expect(header.onPick).not.toHaveBeenCalled();
  expect(screen.getByTestId("agent-session-model").textContent).toBe("anthropic/model-a");

  await user.keyboard("{Escape}");
  await waitFor(() => expect(isOpen(model)).toBe(false));
  expect(model).toHaveFocus();
  expect(header.onPick).not.toHaveBeenCalled();

  await openWithKey(user, model, "anthropic/model-a");
  await step(user, model, "anthropic/model-b");
  await user.keyboard("{Enter}");
  expect(header.onPick.mock.calls).toEqual([[{ kind: "model", value: "anthropic/model-b" }]]);
  await waitFor(() => expect(isOpen(model)).toBe(false));
  expect(model).toHaveFocus();
  expect(screen.getByTestId("agent-session-model").textContent).toBe("anthropic/model-a");
});

test.each([
  { letter: "o", name: "Model", row: "openai/model-c" },
  { letter: "h", name: "Thinking level", row: "high" },
] as const)(
  "a letter that an input method takes leaves the closed $name picker closed; the same letter alone opens it",
  async ({ letter, name, row }) => {
    const header = renderSettings();
    const trigger = picker(name);
    act(() => trigger.focus());
    pressInputMethodKey(trigger, letter, COMPOSING);
    expect(isOpen(trigger), "while the event says it composes").toBe(false);
    pressInputMethodKey(trigger, letter, KEY_CODE_229);
    expect(isOpen(trigger), "with key code 229").toBe(false);

    await userEvent.setup().keyboard(letter);
    await waitFor(() => expect(highlighted(trigger)).toEqual([row]));
    expect(header.onPick).not.toHaveBeenCalled();
  }
);

test("a letter typed over a closed picker opens its list on that row, picks nothing, and Enter picks it once", async () => {
  const user = userEvent.setup();
  const header = renderSettings();

  const thinking = picker("Thinking level");
  act(() => thinking.focus());
  await user.keyboard("h");
  await waitFor(() => expect(isOpen(thinking)).toBe(true));
  await waitFor(() => expect(highlighted(thinking)).toEqual(["high"]));
  expect(
    within(panelOf(thinking)).getByRole("option", { selected: true }),
    "the list calls the typed row the session's level"
  ).toHaveTextContent(/^auto$/);
  expect(header.onPick).not.toHaveBeenCalled();
  expect(screen.getByTestId("agent-session-thinking").textContent).toBe("auto");

  await user.keyboard("{Escape}");
  await waitFor(() => expect(isOpen(thinking)).toBe(false));
  await openWithKey(user, thinking, "auto");
  await user.keyboard("{Escape}");
  await waitFor(() => expect(isOpen(thinking)).toBe(false));
  expect(header.onPick).not.toHaveBeenCalled();

  await user.keyboard("h");
  await waitFor(() => expect(highlighted(thinking)).toEqual(["high"]));
  await user.keyboard("{Enter}");
  expect(header.onPick.mock.calls).toEqual([[{ kind: "thinking", value: "high" }]]);
});

for (const pending of [false, true]) {
  test.each([
    ["Thinking level", "mi", "minimal"],
    ["Model", "openai", "openai/model-c"],
  ] as const)(
    `a word typed over the closed %s picker${pending ? ", while a switch waits," : ""} lands on its own row`,
    async (name, word, row) => {
      const user = userEvent.setup();
      const header = renderSettings({
        pending,
        view: reportedView({ thinking: { level: "low", levels: ["low", "medium", "minimal"] } }),
      });

      const trigger = picker(name);
      act(() => trigger.focus());
      await user.keyboard(word);
      await waitFor(() => expect(isOpen(trigger)).toBe(true));
      await waitFor(() => expect(highlighted(trigger)).toEqual([row]));
      expect(header.onPick).not.toHaveBeenCalled();
      await user.keyboard("{Enter}");
      expect(header.onPick).toHaveBeenCalledTimes(pending ? 0 : 1);
    }
  );
}

test("a report that drops the old value from a list leaves the list closed and the focus where it is", async () => {
  const user = userEvent.setup();
  const levels = ["low", "medium", "high"];
  const at = (level: string, offered: string[]) =>
    reportedView({ thinking: { level, levels: offered } });
  const header = renderSettings({ view: at("low", [...levels, "xhigh"]) });
  const composer = document.createElement("textarea");
  document.body.append(composer);
  try {
    const thinking = picker("Thinking level");
    await openWithKey(user, thinking, "low");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(isOpen(thinking)).toBe(false));
    header.update({ view: at("xhigh", [...levels, "xhigh"]) });
    act(() => composer.focus());

    header.update({ view: at("high", levels) });
    await afterFrameAndTasks();
    expect(isOpen(thinking)).toBe(false);
    await user.keyboard("m{Enter}");
    expect(composer).toHaveFocus();
    expect(composer.value).toBe("m\n");
    expect(thinking).toHaveTextContent(/^high$/);
    expect(header.onPick).not.toHaveBeenCalled();
  } finally {
    composer.remove();
  }
});

test("a header picker's pointer change picks at once, and the reported row picks nothing", async () => {
  const user = userEvent.setup();
  const header = renderSettings();

  await pickIn(user, () => picker("Thinking level"), "auto");
  expect(header.onPick).not.toHaveBeenCalled();
  await pickIn(user, () => picker("Thinking level"), "low");
  expect(header.onPick.mock.calls).toEqual([[{ kind: "thinking", value: "low" }]]);
  expect(screen.getByTestId("agent-session-thinking").textContent).toBe("auto");
});

test("a held picker keeps focus and its keys, and no pick on it picks", async () => {
  const user = userEvent.setup();
  const header = renderSettings({ pending: true });

  expect(held(picker("Model"))).toBe(true);
  expect(held(picker("Thinking level"))).toBe(true);
  expect(picker("Model")).toBeEnabled();
  expect(picker("Thinking level")).toBeEnabled();

  for (const [name, row] of [
    ["Model", "openai/model-c"],
    ["Thinking level", "low"],
  ] as const) {
    await pickIn(user, () => picker(name), row);
    await user.keyboard("{Escape}");
    await waitFor(() => expect(isOpen(picker(name))).toBe(false));
  }

  const thinking = picker("Thinking level");
  await openWithKey(user, thinking, "auto");
  await step(user, thinking, "low");
  await user.keyboard("{Enter}");
  expect(isOpen(thinking)).toBe(true);
  expect(highlighted(thinking)).toEqual(["low"]);
  await user.keyboard("{Escape}");
  await waitFor(() => expect(isOpen(thinking)).toBe(false));
  expect(thinking).toHaveFocus();
  await user.keyboard("h");
  expect(header.onPick).not.toHaveBeenCalled();
  expect(screen.getByTestId("agent-session-model").textContent).toBe("anthropic/model-a");
  expect(screen.getByTestId("agent-session-thinking").textContent).toBe("auto");
});

test("a held picker's steps survive the switch, and Enter after it ends picks the step once", async () => {
  const user = userEvent.setup();
  const header = renderSettings();

  await pickIn(user, () => picker("Model"), "openai/model-c");
  expect(header.onPick).toHaveBeenCalledTimes(1);
  header.update({ pending: true, status: "Switching model to openai/model-c…" });
  const thinking = picker("Thinking level");
  expect(held(thinking)).toBe(true);

  await openWithKey(user, thinking, "auto");
  await step(user, thinking, "low");
  await step(user, thinking, "high");
  await user.keyboard("{Enter}");
  expect(header.onPick).toHaveBeenCalledTimes(1);
  expect(highlighted(thinking)).toEqual(["high"]);
  expect(screen.getByTestId("agent-switch-status").textContent).toBe(
    "Switching model to openai/model-c…"
  );

  header.update({ pending: false, status: "The session answered: Model set to openai/model-c." });
  expect(held(thinking)).toBe(false);
  expect(highlighted(thinking)).toEqual(["high"]);
  expect(header.onPick).toHaveBeenCalledTimes(1);

  await user.keyboard("{Enter}");
  expect(header.onPick.mock.calls).toEqual([
    [{ kind: "model", value: "openai/model-c" }],
    [{ kind: "thinking", value: "high" }],
  ]);
});

test("the line draws the session's reply through the renderer, with a working link", async () => {
  await warmMarkdownRenderer();
  const view = renderWithQueries(
    <SessionSwitchLines
      notice={undefined}
      status={{
        reply: {
          author: { id: "session-1", kind: "session" },
          body: "Model set to **openai/model-c**, see [the notes](https://example.test/notes).",
          id: "r1",
          questionDocument: null,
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

test("an open picker's step on the value the session then reports picks nothing", async () => {
  const user = userEvent.setup();
  const header = renderSettings({ pending: true });

  const thinking = picker("Thinking level");
  await openWithKey(user, thinking, "auto");
  await step(user, thinking, "low");
  header.update({
    pending: false,
    view: reportedView({ thinking: { level: "low", levels: ["auto", "low", "high"] } }),
  });
  expect(screen.getByTestId("agent-session-thinking").textContent).toBe("low");
  await user.keyboard("{Enter}");
  await waitFor(() => expect(isOpen(thinking)).toBe(false));
  expect(header.onPick).not.toHaveBeenCalled();
});

test("an open picker's step stays on its row as the session reports another value, and Enter sends that row", async () => {
  const user = userEvent.setup();
  const header = renderSettings({ pending: true });

  const thinking = picker("Thinking level");
  await openWithKey(user, thinking, "auto");
  await step(user, thinking, "low");
  header.update({
    pending: false,
    view: reportedView({ thinking: { level: "high", levels: ["auto", "low", "high"] } }),
  });
  expect(screen.getByTestId("agent-session-thinking").textContent).toBe("high");
  await afterFrameAndTasks();
  expect(isOpen(thinking)).toBe(true);
  expect(highlighted(thinking)).toEqual(["low"]);
  expect(header.onPick).not.toHaveBeenCalled();
  await user.keyboard("{Enter}");
  await waitFor(() => expect(isOpen(thinking)).toBe(false));
  expect(header.onPick.mock.calls).toEqual([[{ kind: "thinking", value: "low" }]]);
});
