import { afterEach, beforeAll, expect, jest, type Mock, mock, test } from "bun:test";
import type { AgentStreamSettingsReported } from "@legion/contracts";
// biome-ignore lint/style/noRestrictedImports: the same-task pair a closed select's own key makes (`stepWithKey`), and the blur that leaves a picker
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ComponentProps } from "react";

import { realClock, tick } from "../../__tests__/fake-clock";
import { renderWithQueries } from "../../__tests__/query-provider";
import { userOnFakeClock } from "../../__tests__/user";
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

function picker(name: "Model" | "Thinking level"): HTMLSelectElement {
  return screen.getByRole("combobox", { name }) as HTMLSelectElement;
}

function held(select: HTMLSelectElement): boolean {
  return select.getAttribute("aria-disabled") === "true";
}

function stepWithKey(select: HTMLSelectElement, value: string): void {
  // pick, and its keyboard and its pick are separate interactions with a task between them.
  fireEvent.keyDown(select, { key: "ArrowDown" });
  fireEvent.change(select, { target: { value } });
}

test("the header shows the session's reported model and thinking level, with a picker for each", () => {
  const header = renderSettings();

  const model = picker("Model");
  expect(model.value).toBe("anthropic/model-a");
  expect(screen.getByTestId("agent-session-model").textContent).toBe("anthropic/model-a");
  expect(
    [...model.querySelectorAll("optgroup")].map((group) => [
      group.label,
      [...group.querySelectorAll("option")].map((option) => option.textContent),
    ])
  ).toEqual([
    ["anthropic", ["anthropic/model-a", "anthropic/model-b"]],
    ["openai", ["openai/model-c"]],
    ["custom", ["custom/model@v2:high"]],
  ]);
  const thinking = picker("Thinking level");
  expect(thinking.value).toBe("auto");
  expect([...thinking.options].map((option) => option.textContent)).toEqual([
    "auto",
    "low",
    "high",
  ]);
  expect(screen.getByTestId("agent-session-thinking").textContent).toBe("auto");
  expect(screen.queryByTestId("agent-settings-notice")).not.toBeInTheDocument();
  expect(screen.queryByTestId("agent-switch-status")).not.toBeInTheDocument();

  header.update({
    view: reportedView({
      model: "openai/fallback",
      thinking: { level: null, levels: ["low", "high"] },
    }),
  });
  expect(picker("Model").value).toBe("openai/fallback");
  expect(screen.getByTestId("agent-session-model").textContent).toBe("openai/fallback");
  expect(
    [...picker("Model").querySelectorAll('optgroup[label="openai"] option')].map(
      (option) => option.textContent
    )
  ).toEqual(["openai/model-c", "openai/fallback"]);
  expect(picker("Thinking level").value).toBe("");
  const shownLevel = screen.getByTestId("agent-session-thinking") as HTMLOptionElement;
  expect(shownLevel.textContent).toBe("model default");
  expect(shownLevel.disabled).toBe(true);
  expect(header.onPick).not.toHaveBeenCalled();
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
  jest.useFakeTimers();
  const user = userOnFakeClock();
  try {
    const header = renderSettings();

    const model = picker("Model");
    stepWithKey(model, "openai/model-c");
    stepWithKey(model, "anthropic/model-b");
    expect(picker("Model").value).toBe("anthropic/model-b");
    await tick(20);
    expect(header.onPick).not.toHaveBeenCalled();
    expect(screen.getByTestId("agent-session-model").textContent).toBe("anthropic/model-a");

    // user-event has no form for leaving a control: its `tab` would move focus somewhere else.
    fireEvent.blur(picker("Model"));
    expect(picker("Model").value).toBe("anthropic/model-a");
    expect(header.onPick).not.toHaveBeenCalled();

    stepWithKey(picker("Thinking level"), "low");
    expect(picker("Thinking level").value).toBe("low");
    header.update({
      view: reportedView({ thinking: { level: "high", levels: ["auto", "low", "high"] } }),
    });
    expect(picker("Thinking level").value).toBe("high");
    expect(header.onPick).not.toHaveBeenCalled();

    stepWithKey(picker("Model"), "custom/model@v2:high");
    await user.click(picker("Model"));
    await user.keyboard("{Enter}");
    expect(header.onPick).toHaveBeenCalledWith({ kind: "model", value: "custom/model@v2:high" });
    expect(header.onPick).toHaveBeenCalledTimes(1);
    expect(picker("Model").value).toBe("anthropic/model-a");
  } finally {
    realClock();
  }
});

test("a header picker's pointer change picks at once", async () => {
  const user = userEvent.setup();
  const header = renderSettings();

  await user.selectOptions(picker("Thinking level"), "low");
  expect(header.onPick).toHaveBeenCalledWith({ kind: "thinking", value: "low" });
  expect(header.onPick).toHaveBeenCalledTimes(1);
  expect(picker("Thinking level").value).toBe("auto");
});

test("a held picker keeps focus and its keys, and no pick on it picks", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  try {
    const header = renderSettings({ pending: true });

    expect(held(picker("Model"))).toBe(true);
    expect(held(picker("Thinking level"))).toBe(true);
    expect(picker("Model").disabled).toBe(false);
    expect(picker("Thinking level").disabled).toBe(false);

    await user.selectOptions(picker("Model"), "openai/model-c");
    await user.selectOptions(picker("Thinking level"), "low");
    await tick(20);
    expect(picker("Model").value).toBe("anthropic/model-a");
    expect(picker("Thinking level").value).toBe("auto");
    stepWithKey(picker("Thinking level"), "low");
    await user.click(picker("Thinking level"));
    await user.keyboard("{Enter}");
    await tick(20);
    expect(picker("Thinking level").value).toBe("low");
    expect(header.onPick).not.toHaveBeenCalled();
    // user-event has no form for leaving a control: its `tab` would move focus somewhere else.
    fireEvent.blur(picker("Thinking level"));
    expect(picker("Thinking level").value).toBe("auto");
    expect(header.onPick).not.toHaveBeenCalled();
    expect(picker("Model").value).toBe("anthropic/model-a");
  } finally {
    realClock();
  }
});

test("a held picker's steps survive the switch, and Enter after it ends picks the step once", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  try {
    const header = renderSettings();

    await user.selectOptions(picker("Model"), "openai/model-c");
    expect(header.onPick).toHaveBeenCalledTimes(1);
    header.update({ pending: true, status: "Switching model to openai/model-c…" });
    expect(held(picker("Thinking level"))).toBe(true);

    stepWithKey(picker("Thinking level"), "low");
    stepWithKey(picker("Thinking level"), "high");
    expect(picker("Thinking level").value).toBe("high");
    await user.click(picker("Thinking level"));
    await user.keyboard("{Enter}");
    await tick(20);
    expect(header.onPick).toHaveBeenCalledTimes(1);
    expect(picker("Thinking level").value).toBe("high");
    expect(screen.getByTestId("agent-switch-status").textContent).toBe(
      "Switching model to openai/model-c…"
    );

    header.update({ pending: false, status: "The session answered: Model set to openai/model-c." });
    expect(held(picker("Thinking level"))).toBe(false);
    expect(picker("Thinking level").value).toBe("high");
    expect(header.onPick).toHaveBeenCalledTimes(1);

    await user.keyboard("{Enter}");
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

test("a held picker's step gives way to a new value the session reports for that picker", async () => {
  const user = userEvent.setup();
  const header = renderSettings({ pending: true });

  stepWithKey(picker("Thinking level"), "low");
  stepWithKey(picker("Model"), "anthropic/model-b");
  expect(picker("Thinking level").value).toBe("low");
  expect(picker("Model").value).toBe("anthropic/model-b");

  header.update({
    pending: false,
    view: reportedView({ thinking: { level: "high", levels: ["auto", "low", "high"] } }),
  });
  expect(picker("Thinking level").value).toBe("high");
  expect(picker("Model").value).toBe("anthropic/model-b");

  await user.click(picker("Thinking level"));
  await user.keyboard("{Enter}");
  expect(header.onPick).not.toHaveBeenCalled();
  await user.click(picker("Model"));
  await user.keyboard("{Enter}");
  expect(header.onPick.mock.calls).toEqual([[{ kind: "model", value: "anthropic/model-b" }]]);
});
