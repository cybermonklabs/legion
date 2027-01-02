import { beforeAll, expect, spyOn, test } from "bun:test";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useEffect, useState } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { pressAsInputMethod } from "../../__tests__/input-method-keys";
import { KeymapProvider } from "../../components/KeymapProvider";
import { useDialog } from "../../hooks/useDialog";
import { pageDecisionText, pageFailedText } from "../../theme/classes";
import { DESKTOP_WIDTH, PHONE_WIDTH, stubViewport } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { IssuePresets } from "./IssuePresets";
import { presetPath } from "./issue-address";
import { CONTROL_LABELS, PRESET_NAMES, PRESET_ORDER, type Preset } from "./page-words";
import { type Filter, isFilter, type PresetSignal } from "./presets";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const SIGNALS: Readonly<Record<Filter, PresetSignal>> = {
  decisions: { count: 0 },
  plan: { count: 0 },
  spec: { count: 2 },
  verification: { count: 1 },
};

function Address(): ReactNode {
  return <output aria-label="address">{useLocation().pathname}</output>;
}

function viewMenu(): HTMLElement | null {
  return screen.queryByRole("dialog", { name: CONTROL_LABELS.presets });
}

function menuItem(preset: Preset): HTMLElement {
  return screen.getByRole("radio", { name: new RegExp(`^${PRESET_NAMES[preset]}\\b`) });
}

function menuChoice(name: RegExp | string): Element {
  const radio = screen.getByRole("radio", { name });
  return radio.closest("label") ?? radio;
}

test("the one control opens on the view that is on by Enter, Space, Down and Up, Enter in it presses that view, Down chooses the next view and Up the previous one, each with the focus back on the control, Escape gives the focus back, and Tab closes it on the control", async () => {
  const user = userEvent.setup();
  const restoreMatchMedia = stubViewport(PHONE_WIDTH);
  const view = render(
    <MemoryRouter initialEntries={[presetPath("CORE-1", "spec")]}>
      <IssuePresets active="spec" issueKey="CORE-1" signals={SIGNALS} />
      <button type="button">after the row</button>
      <Address />
    </MemoryRouter>
  );
  try {
    const chooser = screen.getByRole("button", { name: /^Spec\b/ });
    for (const key of ["{Enter}", " ", "{ArrowDown}", "{ArrowUp}"]) {
      chooser.focus();
      await user.keyboard(key);
      expect(viewMenu(), `${key} did not open the menu`).not.toBeNull();
      expect(document.activeElement, `${key} left the focus off the view that is on`).toBe(
        menuItem("spec")
      );
      await user.keyboard("{Escape}");
      expect(viewMenu(), "Escape did not close the menu").toBeNull();
      expect(document.activeElement, "Escape left the focus off the control").toBe(chooser);
    }

    const at = PRESET_ORDER.indexOf("spec");
    for (const [key, to] of [
      ["{ArrowDown}", PRESET_ORDER[at + 1]],
      ["{ArrowUp}", PRESET_ORDER[at - 1]],
    ] as const) {
      await user.keyboard("{ArrowDown}");
      await user.keyboard(key);
      expect(viewMenu(), `${key} in the menu left it open`).toBeNull();
      expect(
        screen.getByRole("status", { name: "address" }).textContent,
        `${key} in the menu did not choose ${PRESET_NAMES[to]}`
      ).toBe(presetPath("CORE-1", to));
      expect(document.activeElement, "a chosen view left the focus off the control").toBe(chooser);
    }

    await user.keyboard("{ArrowDown}");
    const before = screen.getByRole("status", { name: "address" }).textContent;
    await user.keyboard("{Enter}");
    expect(viewMenu(), "Enter on the view that is on left the menu open").toBeNull();
    expect(
      screen.getByRole("status", { name: "address" }).textContent,
      "Enter on the view that is on changed the address"
    ).toBe(before);
    expect(document.activeElement, "a chosen view left the focus off the control").toBe(chooser);

    await user.keyboard("{ArrowDown}");
    await user.keyboard("{Tab}");
    expect(viewMenu(), "Tab left the menu open").toBeNull();
    expect(document.activeElement, "Tab left the focus off the control").toBe(chooser);
    await user.keyboard("{Tab}");
    expect(document.activeElement, "Tab did not move on from the control").toBe(
      screen.getByRole("button", { name: "after the row" })
    );
  } finally {
    view.unmount();
    restoreMatchMedia();
  }

  const restoreConversation = stubViewport(PHONE_WIDTH);
  const conversation = render(
    <MemoryRouter initialEntries={["/issues/CORE-1/collaborators"]}>
      <IssuePresets active="conversation" issueKey="CORE-1" signals={SIGNALS} />
      <Address />
    </MemoryRouter>
  );
  try {
    const chooser = screen.getByRole("button", { name: PRESET_NAMES.conversation });
    chooser.focus();
    await user.keyboard("{Enter}");
    expect(document.activeElement, "Enter left the focus off the view that is on").toBe(
      menuItem("conversation")
    );
    await user.keyboard("{Enter}");
    expect(viewMenu(), "Enter on Conversation left the menu open").toBeNull();
    expect(
      screen.getByRole("status", { name: "address" }).textContent,
      "Enter on Conversation did not press it again"
    ).toBe(presetPath("CORE-1", "conversation"));
    expect(document.activeElement, "a chosen view left the focus off the control").toBe(chooser);
  } finally {
    conversation.unmount();
    restoreConversation();
  }
});

test("a press on a view control leaves the focus where it is, and moves to the view's address", async () => {
  const user = userEvent.setup();
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const view = render(
    <MemoryRouter initialEntries={["/issues/CORE-1#b-r1"]}>
      <button type="button">a row of the outline</button>
      <IssuePresets active="conversation" issueKey="CORE-1" signals={SIGNALS} />
      <Address />
    </MemoryRouter>
  );
  try {
    const row = screen.getByRole("button", { name: "a row of the outline" });
    row.focus();
    const spec = screen.getByRole("button", { name: "Spec" });
    await user.pointer({ keys: "[MouseLeft>]", target: spec });
    expect(document.activeElement, "the press's mousedown took the focus").toBe(row);
    await user.pointer({ keys: "[/MouseLeft]", target: spec });
    expect(screen.getByRole("status", { name: "address" }).textContent).toBe(
      presetPath("CORE-1", "spec")
    );
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

test("a press on a view control's count leaves the focus where it is, and moves to the view's address", async () => {
  const user = userEvent.setup();
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const view = render(
    <MemoryRouter initialEntries={["/issues/CORE-1#b-r1"]}>
      <button type="button">a row of the outline</button>
      <IssuePresets active="conversation" issueKey="CORE-1" signals={SIGNALS} />
      <Address />
    </MemoryRouter>
  );
  try {
    const row = screen.getByRole("button", { name: "a row of the outline" });
    row.focus();
    const count = view.container.querySelector<HTMLElement>('[data-signal-count="spec"]');
    if (count === null) throw new Error("Spec draws no count");
    await user.pointer({ keys: "[MouseLeft>]", target: count });
    expect(document.activeElement, "the press's mousedown on the count took the focus").toBe(row);
    await user.pointer({ keys: "[/MouseLeft]", target: count });
    expect(document.activeElement, "the press's click on the count took the focus").toBe(row);
    expect(screen.getByRole("status", { name: "address" }).textContent).toBe(
      presetPath("CORE-1", "spec")
    );
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

test("a press on a view control's word, on its count and beside them each move to the view once, and so does an Enter held down on it", async () => {
  const user = userEvent.setup();
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const visits: string[] = [];
  function Visits(): ReactNode {
    const { key, pathname } = useLocation();
    useEffect(() => {
      visits.push(`${pathname} ${key}`);
    }, [key, pathname]);
    return null;
  }
  const view = render(
    <MemoryRouter initialEntries={[presetPath("CORE-1", "conversation")]}>
      <IssuePresets active="conversation" issueKey="CORE-1" signals={SIGNALS} />
      <Visits />
    </MemoryRouter>
  );
  try {
    const spec = screen.getByRole("button", { name: "Spec" });
    const places = {
      "beside the word": spec.closest("label") ?? spec,
      "the count": view.container.querySelector('[data-signal-count="spec"]'),
      "the word": view.container.querySelector(
        `#${CSS.escape(spec.getAttribute("aria-labelledby") ?? "")}`
      ),
    };
    for (const [name, place] of Object.entries(places)) {
      if (place === null) throw new Error(`the control draws no place for ${name}`);
      visits.length = 0;
      await user.click(place);
      expect(visits, name).toHaveLength(1);
      expect(visits[0], name).toStartWith(`${presetPath("CORE-1", "spec")} `);
    }

    const presses = (init: KeyboardEventInit) =>
      spec.dispatchEvent(
        new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "Enter", ...init })
      );
    expect(presses({}), "the first Enter").toBe(true);
    expect(presses({ repeat: true }), "an Enter that repeats while the key is down").toBe(false);
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

test("a press on the one control leaves the focus where it is, then opens its menu on the view that is on", async () => {
  const user = userEvent.setup();
  const restoreMatchMedia = stubViewport(PHONE_WIDTH);
  const view = render(
    <MemoryRouter initialEntries={[presetPath("CORE-1", "spec")]}>
      <button type="button">a row of the outline</button>
      <IssuePresets active="spec" issueKey="CORE-1" signals={SIGNALS} />
    </MemoryRouter>
  );
  try {
    const row = screen.getByRole("button", { name: "a row of the outline" });
    row.focus();
    const chooser = screen.getByRole("button", { name: /^Spec\b/ });
    await user.pointer({ keys: "[MouseLeft>]", target: chooser });
    expect(document.activeElement, "the press's mousedown on the one control took the focus").toBe(
      row
    );
    await user.pointer({ keys: "[/MouseLeft]", target: chooser });
    expect(viewMenu(), "the press did not open the menu").not.toBeNull();
    expect(document.activeElement, "the menu opened with the focus off the view that is on").toBe(
      menuItem("spec")
    );
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

function DialogOverTheRow(): ReactNode {
  const [open, setOpen] = useState(false);
  const dialog = useDialog<HTMLDivElement>({ onClose: () => setOpen(false), open });
  return (
    <>
      <button onClick={() => setOpen(true)} type="button">
        Open over the row
      </button>
      {open ? (
        <div aria-label="Over the row" ref={dialog.containerRef} role="dialog">
          <p>Words of the dialog</p>
          <button type="button">in the dialog</button>
        </div>
      ) : null}
    </>
  );
}

test("below 1280 px, a dialog opened over the menu closes the menu first, and Escape then closes the dialog alone, wherever the focus is", async () => {
  const user = userEvent.setup();
  const restoreMatchMedia = stubViewport(PHONE_WIDTH);
  const view = render(
    <MemoryRouter initialEntries={[presetPath("CORE-1", "spec")]}>
      <KeymapProvider>
        <IssuePresets active="spec" issueKey="CORE-1" signals={SIGNALS} />
        <DialogOverTheRow />
      </KeymapProvider>
    </MemoryRouter>
  );
  try {
    const chooser = screen.getByRole("button", { name: /^Spec\b/ });
    const opener = screen.getByRole("button", { name: "Open over the row" });
    chooser.focus();
    await user.keyboard("{Enter}");
    expect(document.activeElement, "Enter left the focus off the view that is on").toBe(
      menuItem("spec")
    );
    const dialog = () => screen.queryByRole("dialog", { name: "Over the row" });

    const frames = spyOn(window, "requestAnimationFrame").mockImplementation(() => 0);
    try {
      await user.click(opener);
      expect(dialog(), "the press drew no dialog").not.toBeNull();
      expect(viewMenu(), "the menu stayed open under the dialog").toBeNull();
      expect(document.activeElement, "the dialog left the focus behind it as it opened").toBe(
        dialog()
      );
      await user.keyboard("{Escape}");
    } finally {
      frames.mockRestore();
    }
    expect(dialog(), "Escape in the dialog's first frame left it open").toBeNull();
    expect(viewMenu(), "that Escape opened the menu again").toBeNull();

    chooser.focus();
    await user.keyboard("{Enter}");
    expect(viewMenu(), "Enter did not open the menu again").not.toBeNull();
    await user.click(opener);
    expect(viewMenu(), "the menu stayed open under the dialog").toBeNull();
    await waitFor(() =>
      expect(document.activeElement, "the dialog's frame gave its control no focus").toBe(
        screen.getByRole("button", { name: "in the dialog" })
      )
    );
    await user.click(screen.getByText("Words of the dialog"));
    expect(document.activeElement, "a press on the dialog's text kept the focus off the page").toBe(
      document.body
    );
    await user.keyboard("{Escape}");
    expect(dialog(), "Escape with the focus on the page left the dialog open").toBeNull();
    expect(viewMenu(), "that Escape opened the menu again").toBeNull();

    chooser.focus();
    await user.keyboard("{Enter}");
    await user.keyboard("{Escape}");
    expect(viewMenu(), "the next Escape left the menu open").toBeNull();
    expect(document.activeElement, "that Escape left the focus off the control").toBe(chooser);
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

test("below 1280 px, an input method's Escape in a field leaves the menu open, as a plain Escape there does, and a plain Escape in the menu closes it", async () => {
  const user = userEvent.setup();
  const restoreMatchMedia = stubViewport(PHONE_WIDTH);
  const view = render(
    <MemoryRouter initialEntries={[presetPath("CORE-1", "spec")]}>
      <IssuePresets active="spec" issueKey="CORE-1" signals={SIGNALS} />
      <textarea aria-label="Issue title" />
    </MemoryRouter>
  );
  try {
    const chooser = screen.getByRole("button", { name: /^Spec\b/ });
    chooser.focus();
    await user.keyboard("{Enter}");
    expect(viewMenu(), "Enter did not open the menu").not.toBeNull();
    const field = screen.getByRole("textbox", { name: "Issue title" });
    act(() => field.focus());
    expect(viewMenu(), "the focus in the field closed the menu").not.toBeNull();

    expect(
      pressAsInputMethod(field, "Escape", {
        beforePlain: () =>
          expect(viewMenu(), "an input method's Escape closed the menu").not.toBeNull(),
      })
    ).toEqual({ composing: true, plain: true, safari: true });
    expect(viewMenu(), "the plain Escape in the field closed the menu").not.toBeNull();
    act(() => menuItem("spec").focus());
    await user.keyboard("{Escape}");
    expect(viewMenu(), "the plain Escape left the menu open").toBeNull();
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

function missingReferences(within: HTMLElement): string[] {
  return [...within.querySelectorAll("[aria-describedby], [aria-labelledby]")].flatMap((element) =>
    ["aria-describedby", "aria-labelledby"]
      .flatMap((attribute) => (element.getAttribute(attribute) ?? "").split(/\s+/))
      .filter((id) => id !== "" && document.getElementById(id) === null)
  );
}

test("with no signals the row of six draws every view's control with its name alone, and no description names a missing element", () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const view = render(
    <MemoryRouter initialEntries={[presetPath("CORE-1", "spec")]}>
      <IssuePresets active="spec" issueKey="CORE-1" />
    </MemoryRouter>
  );
  try {
    for (const preset of PRESET_ORDER) {
      expect(
        screen.getByRole("button", { name: PRESET_NAMES[preset], pressed: preset === "spec" }),
        `${PRESET_NAMES[preset]} drew no control`
      ).toBeInTheDocument();
    }
    expect(
      view.container.querySelector("[data-signal-count]"),
      "a control drew a count with no signals"
    ).toBeNull();
    expect(
      screen.getByRole("toolbar").textContent,
      "a control drew more than its name with no signals"
    ).toBe(PRESET_ORDER.map((preset) => PRESET_NAMES[preset]).join(""));
    expect(
      missingReferences(view.container),
      "a control points at an element that is not drawn"
    ).toEqual([]);
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

test("with no signals the one control and its menu draw every view named alone, and no name points at a missing element", async () => {
  const user = userEvent.setup();
  const restoreMatchMedia = stubViewport(PHONE_WIDTH);
  const view = render(
    <MemoryRouter initialEntries={[presetPath("CORE-1", "spec")]}>
      <IssuePresets active="spec" issueKey="CORE-1" />
    </MemoryRouter>
  );
  try {
    await user.click(screen.getByRole("button", { name: PRESET_NAMES.spec }));
    for (const preset of PRESET_ORDER) {
      expect(
        screen.getByRole("radio", { name: PRESET_NAMES[preset] }),
        `the menu drew no item for ${PRESET_NAMES[preset]}`
      ).toBeInTheDocument();
    }
    expect(
      view.baseElement.querySelector("[data-signal-count]"),
      "the one control or its menu drew a count with no signals"
    ).toBeNull();
    expect(
      missingReferences(view.baseElement),
      "the one control or an item of its menu points at an element that is not drawn"
    ).toEqual([]);
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

test("a failing check draws its flag as failed, and a decision to review draws its flag as a decision", () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const view = render(
    <MemoryRouter initialEntries={[presetPath("CORE-1", "spec")]}>
      <IssuePresets
        active="spec"
        issueKey="CORE-1"
        signals={{
          ...SIGNALS,
          decisions: { count: 3, flag: { count: 1, word: "to_review" } },
          verification: { count: 4, flag: { count: 2, word: "failing" } },
        }}
      />
    </MemoryRouter>
  );
  try {
    const flags = [...view.container.querySelectorAll("[data-signal-flag]")];
    expect(flags.map((flag) => [flag.textContent, flag.className])).toEqual([
      [" · 2 failing", pageFailedText],
      [" · 1 to review", pageDecisionText],
    ]);
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

function signalRoom(
  control: Element
): { readonly className: string; readonly hidden: string | null; readonly words: string } | null {
  const room = control.querySelector("[data-signal]");
  return room === null
    ? null
    : {
        className: room.className,
        hidden: room.getAttribute("aria-hidden"),
        words: room.textContent ?? "",
      };
}

test.each([DESKTOP_WIDTH, PHONE_WIDTH])(
  "before the counts arrive each filter control holds its signal's room, empty and hidden, in the class it keeps once they do, Dashboard, Conversation and Threads hold none, and no name changes but by the signal (width %i)",
  async (width) => {
    const user = userEvent.setup();
    const restoreMatchMedia = stubViewport(width);
    const drawn = (signals?: Readonly<Record<Filter, PresetSignal>>): ReactNode => (
      <MemoryRouter initialEntries={[presetPath("CORE-1", "spec")]}>
        <IssuePresets active="spec" issueKey="CORE-1" signals={signals} />
      </MemoryRouter>
    );
    const view = render(drawn());
    try {
      const row = width === DESKTOP_WIDTH;
      if (!row) await user.click(screen.getByRole("button", { name: PRESET_NAMES.spec }));
      const controls = (
        named: (preset: Preset) => RegExp | string
      ): (readonly [string, Preset, Element])[] =>
        row
          ? PRESET_ORDER.map((preset) => {
              const toggle = screen.getByRole("button", {
                name: named(preset),
                pressed: preset === "spec",
              });
              return [
                `the ${PRESET_NAMES[preset]} toggle`,
                preset,
                toggle.parentElement ?? toggle,
              ] as const;
            })
          : [
              ["the one control", "spec", screen.getByRole("button", { name: named("spec") })],
              ...PRESET_ORDER.map(
                (preset) =>
                  [`the menu's ${PRESET_NAMES[preset]}`, preset, menuChoice(named(preset))] as const
              ),
            ];
      const classes = new Map<string, string>();
      for (const [what, preset, control] of controls((preset) => PRESET_NAMES[preset])) {
        const room = signalRoom(control);
        if (!isFilter(preset)) {
          expect(room, `${what} holds a room for a signal before the counts arrive`).toBeNull();
          continue;
        }
        expect(
          room,
          `${what} holds no room for its signal before the counts arrive`
        ).not.toBeNull();
        expect(room?.hidden, `${what}'s empty room is not hidden from assistive technology`).toBe(
          "true"
        );
        expect(room?.words, `${what}'s room draws words before the counts arrive`).toBe("");
        expect(room?.className, `${what}'s room reserves no width`).toMatch(/(^| )min-w-\[/);
        classes.set(what, room?.className ?? "");
      }

      view.rerender(drawn(SIGNALS));
      for (const [what, preset, control] of controls((preset) =>
        row ? PRESET_NAMES[preset] : new RegExp(`^${PRESET_NAMES[preset]}\\b`)
      )) {
        const room = signalRoom(control);
        if (!isFilter(preset)) {
          expect(room, `${what} holds a room for a signal once the counts arrive`).toBeNull();
          continue;
        }
        expect(
          room?.className,
          `${what}'s room changed its class when the counts arrived, so its width may change`
        ).toBe(classes.get(what));
        expect(room?.hidden, `${what}'s signal is hidden from assistive technology`).toBeNull();
        expect(
          control.querySelector(`[data-signal-count="${preset}"]`)?.textContent,
          `${what}'s room does not draw its count once the counts arrive`
        ).toBe(String(SIGNALS[preset].count));
      }
      expect(missingReferences(view.baseElement), "a control names a missing element").toEqual([]);
    } finally {
      view.unmount();
      restoreMatchMedia();
    }
  }
);

test.each([DESKTOP_WIDTH, PHONE_WIDTH])(
  "Conversation draws no count or missing ARIA reference even when filters have counts (width %i)",
  async (width) => {
    const user = userEvent.setup();
    const restoreMatchMedia = stubViewport(width);
    const view = render(
      <MemoryRouter initialEntries={[presetPath("CORE-1", "conversation")]}>
        <IssuePresets active="conversation" issueKey="CORE-1" signals={SIGNALS} />
      </MemoryRouter>
    );
    try {
      const conversation = screen.getByRole("button", { name: PRESET_NAMES.conversation });
      if (width === PHONE_WIDTH) {
        await user.click(conversation);
        expect(
          screen.getByRole("radio", { name: PRESET_NAMES.conversation, checked: true })
        ).toBeInTheDocument();
      }
      expect(
        view.baseElement.querySelector('[data-signal-count="spec"]')?.textContent,
        "Spec did not draw its count"
      ).toBe(String(SIGNALS.spec.count));
      expect(
        view.baseElement.querySelector('[data-signal-count="conversation"]'),
        "Conversation drew a count"
      ).toBeNull();
      expect(missingReferences(view.baseElement), "a control names a missing element").toEqual([]);
    } finally {
      view.unmount();
      restoreMatchMedia();
    }
  }
);

test("Dashboard is the first control, draws no count, and a press of it while it is on returns to Conversation", async () => {
  const user = userEvent.setup();
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const view = render(
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <IssuePresets active="dashboard" issueKey="CORE-1" signals={SIGNALS} />
      <Address />
    </MemoryRouter>
  );
  try {
    const dashboard = screen.getByRole("button", { name: PRESET_NAMES.dashboard, pressed: true });
    expect(
      within(screen.getByRole("toolbar")).getAllByRole("button")[0],
      "Dashboard is not the row's first control"
    ).toBe(dashboard);
    expect(dashboard.getAttribute("aria-describedby"), "Dashboard is described by a signal").toBe(
      null
    );
    expect(
      view.container.querySelector('[data-signal-count="dashboard"]'),
      "Dashboard drew a count"
    ).toBeNull();
    await user.click(dashboard);
    expect(screen.getByRole("status", { name: "address" }).textContent).toBe(
      presetPath("CORE-1", "conversation")
    );
  } finally {
    view.unmount();
    restoreMatchMedia();
  }

  const restorePhone = stubViewport(PHONE_WIDTH);
  const phone = render(
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <IssuePresets active="dashboard" issueKey="CORE-1" signals={SIGNALS} />
      <Address />
    </MemoryRouter>
  );
  try {
    await user.click(screen.getByRole("button", { name: PRESET_NAMES.dashboard }));
    expect(screen.getAllByRole("radio")[0]).toBeChecked();
    expect(screen.getAllByRole("radio")[0]).toBe(menuItem("dashboard"));
    await user.click(menuItem("conversation"));
    expect(screen.getByRole("status", { name: "address" }).textContent).toBe(
      presetPath("CORE-1", "conversation")
    );
  } finally {
    phone.unmount();
    restorePhone();
  }
});
