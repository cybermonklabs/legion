import { beforeAll, expect, spyOn, test } from "bun:test";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { pressAsInputMethod } from "../../__tests__/input-method-keys";
import { DESKTOP_WIDTH, PHONE_WIDTH, stubViewport } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { useKeymap } from "../shell/keymap";
import { useDialog } from "../shell/useDialog";
import { IssuePresets } from "./IssuePresets";
import { presetPath } from "./issue-address";
import { CONTROL_LABELS, PRESET_NAMES, PRESET_ORDER, type Preset } from "./page-words";
import { type Filter, isFilter, type PresetSignal } from "./presets";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const SIGNALS: Readonly<Record<Filter, PresetSignal>> = {
  decisions: { count: 0 },
  plan: { count: 0 },
  spec: { count: 2 },
  verification: { count: 1 },
};

/** The address the row moved to, which a chosen view changes. */
function Address(): ReactNode {
  return <output aria-label="address">{useLocation().pathname}</output>;
}

function menuItem(preset: Preset): HTMLElement {
  return screen.getByRole("menuitemradio", { name: new RegExp(`^${PRESET_NAMES[preset]}\\b`) });
}

// Below 1280 px the row is one control that opens a menu of the five, and it announces a menu
// button, so the keys are WAI-ARIA's menu button's (the tester's reading of part V at 390 px).
test("the one control is a menu button: Enter, Space, Down and Up open it on the view that is on, the arrows, Home and End move in it, Escape gives the focus back, and Tab leaves it", async () => {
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
      expect(screen.queryByRole("menu"), `${key} did not open the menu`).not.toBeNull();
      expect(document.activeElement, `${key} left the focus off the view that is on`).toBe(
        menuItem("spec")
      );
      await user.keyboard("{Escape}");
      expect(screen.queryByRole("menu"), "Escape did not close the menu").toBeNull();
      expect(document.activeElement, "Escape left the focus off the control").toBe(chooser);
    }

    // Down and Up move one view, wrapping at each end; Home and End go to the ends. The views are
    // read in `PRESET_ORDER`, so the walk holds whichever view comes last.
    const first = PRESET_ORDER[0];
    const last = PRESET_ORDER[PRESET_ORDER.length - 1];
    const beforeLast = PRESET_ORDER[PRESET_ORDER.length - 2];
    await user.keyboard("{ArrowDown}");
    for (const [key, to] of [
      ...PRESET_ORDER.slice(PRESET_ORDER.indexOf("spec") + 1).map(
        (preset) => ["{ArrowDown}", preset] as const
      ),
      ["{ArrowDown}", first],
      ["{ArrowUp}", last],
      ["{Home}", first],
      ["{End}", last],
      ["{ArrowUp}", beforeLast],
    ] as const) {
      await user.keyboard(key);
      expect(document.activeElement, `${key} did not move to ${PRESET_NAMES[to]}`).toBe(
        menuItem(to)
      );
    }
    // Enter on a view chooses it and gives the focus back to the control.
    await user.keyboard("{Enter}");
    expect(screen.queryByRole("menu")).toBeNull();
    expect(screen.getByRole("status", { name: "address" }).textContent).toBe(
      presetPath("CORE-1", beforeLast)
    );
    expect(document.activeElement, "a chosen view left the focus off the control").toBe(chooser);

    // Tab closes the menu and moves on from the control, not through the five.
    await user.keyboard("{ArrowDown}");
    await user.keyboard("{Tab}");
    expect(screen.queryByRole("menu"), "Tab left the menu open").toBeNull();
    expect(document.activeElement, "Tab did not move on from the control").toBe(
      screen.getByRole("button", { name: "after the row" })
    );
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

// A press on a view control leaves the focus where it is (decision 93). Focus taken on
// mousedown would leave the outline, whose row then closes its body under the pointer, and on an
// address that names a node (`#b-`) the press would end elsewhere and do nothing.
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

// A press on a control's signal, the `<label>` of its button, leaves the focus where it is too
// (decision 93): a label takes no focus, so its mousedown would move the focus to the body, and
// its own activation would focus the button at the click.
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
    const count = view.container.querySelector<HTMLElement>('[data-preset-count="spec"]');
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

// Below 1280 px a press on the one control leaves the focus where it is until its menu opens
// and takes it (decision 93), so the outline keeps its row open under the pointer.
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
    expect(screen.queryByRole("menu"), "the press did not open the menu").not.toBeNull();
    expect(document.activeElement, "the menu opened with the focus off the view that is on").toBe(
      menuItem("spec")
    );
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

/** A dialog over the row that `useDialog` holds open, opened by `?` as the list of keys is. It
 *  names itself no `aria-modal`, so only `useDialog`'s registry says that it is open. */
function DialogOverTheRow(): ReactNode {
  const [open, setOpen] = useState(false);
  useKeymap("global", [
    {
      effect: "moves the reader",
      id: "over-the-row",
      keys: "?",
      label: "A dialog over the row",
      run: () => setOpen(true),
    },
  ]);
  const dialog = useDialog<HTMLDivElement>({ onClose: () => setOpen(false), open });
  return open ? (
    <div aria-label="Over the row" ref={dialog.containerRef} role="dialog">
      <p>Words of the dialog</p>
      <button type="button">in the dialog</button>
    </div>
  ) : null;
}

// Escape closes the innermost layer. A dialog open over the menu takes it wherever the focus is:
// on the dialog itself in its first frame, or on the page after a press on the dialog's text.
// In the second case the key's target is outside the dialog, and only whether a dialog is open
// tells the menu to leave the key to it. That is `useDialog`'s registry's answer (`dialogOpen()`,
// decision 318), the one that decides which dialog the key closes and that Details' drawer asks
// too, so a dialog's markup does not change it.
test("below 1280 px, Escape with a dialog open over the menu closes the dialog alone, wherever the focus is", async () => {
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
    chooser.focus();
    await user.keyboard("{Enter}");
    expect(document.activeElement, "Enter left the focus off the view that is on").toBe(
      menuItem("spec")
    );
    const dialog = () => screen.queryByRole("dialog", { name: "Over the row" });

    // The dialog holds the focus itself until its control takes it a frame after it opens; with
    // that frame held, the Escape lands on the dialog, not on the menu's item.
    const frames = spyOn(window, "requestAnimationFrame").mockImplementation(() => 0);
    try {
      await user.keyboard("?");
      expect(dialog(), "? drew no dialog").not.toBeNull();
      expect(document.activeElement, "the dialog left the focus behind it as it opened").toBe(
        dialog()
      );
      await user.keyboard("{Escape}");
    } finally {
      frames.mockRestore();
    }
    expect(dialog(), "Escape in the dialog's first frame left it open").toBeNull();
    expect(
      screen.queryByRole("menu"),
      "that Escape closed the menu under the dialog"
    ).not.toBeNull();

    // Once its frame has given the focus to its control, a press on the dialog's text puts the
    // focus on the page, and the Escape's target is no part of the dialog.
    await user.keyboard("?");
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
    expect(
      screen.queryByRole("menu"),
      "that Escape closed the menu under the dialog"
    ).not.toBeNull();

    await user.keyboard("{Escape}");
    expect(screen.queryByRole("menu"), "the next Escape left the menu open").toBeNull();
    expect(document.activeElement, "that Escape left the focus off the control").toBe(chooser);
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

// The menu closes on a press or Tab, so it stays open as a key puts the focus in a field outside
// it: `e` opens the title's editor by a click, which sends no press. A reader typing Chinese,
// Japanese or Korean there drops a candidate with Escape: that Escape is the input method's,
// marked `isComposing`, or sent unmarked with keyCode 229 after the composition's end, as Safari
// sends it (WebKit bug 165004), and the menu stays open. A plain Escape after it closes the menu.
test("below 1280 px, an input method's Escape in a field leaves the menu open, and a plain Escape closes it", async () => {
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
    expect(screen.queryByRole("menu"), "Enter did not open the menu").not.toBeNull();
    const field = screen.getByRole("textbox", { name: "Issue title" });
    act(() => field.focus());
    expect(screen.queryByRole("menu"), "the focus in the field closed the menu").not.toBeNull();

    expect(
      pressAsInputMethod(field, "Escape", {
        beforePlain: () =>
          expect(
            screen.queryByRole("menu"),
            "an input method's Escape closed the menu"
          ).not.toBeNull(),
      })
    ).toEqual({ composing: true, plain: false, safari: true });
    expect(screen.queryByRole("menu"), "the plain Escape left the menu open").toBeNull();
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

/** The ids an `aria-describedby` or `aria-labelledby` under `within` names that no element of
 *  the document carries. */
function missingReferences(within: HTMLElement): string[] {
  return [...within.querySelectorAll("[aria-describedby], [aria-labelledby]")].flatMap((element) =>
    ["aria-describedby", "aria-labelledby"]
      .flatMap((attribute) => (element.getAttribute(attribute) ?? "").split(/\s+/))
      .filter((id) => id !== "" && document.getElementById(id) === null)
  );
}

// The view row has no signals to give while the reads its counts come from are out
// (`slots/view-row.tsx`), since a count drawn then reads as the real one. The row is drawn all
// the same, each control with its name alone, and no control points at a signal that is not
// there. The case draws it at 1440 px (`DESKTOP_WIDTH`), from 1280 px up, where the row is the
// row of six.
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
      view.container.querySelector("[data-preset-count]"),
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

// The same below 1280 px, where the one control and each item of its menu are named by their
// signal beside their name: with no signals, each is named by its name alone. The case draws it
// at 390 px (`PHONE_WIDTH`), where the row is the one control.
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
        screen.getByRole("menuitemradio", { name: PRESET_NAMES[preset] }),
        `the menu drew no item for ${PRESET_NAMES[preset]}`
      ).toBeInTheDocument();
    }
    expect(
      view.container.querySelector("[data-preset-count]"),
      "the one control or its menu drew a count with no signals"
    ).toBeNull();
    expect(
      missingReferences(view.container),
      "the one control or an item of its menu points at an element that is not drawn"
    ).toEqual([]);
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

/** The room `control` holds for its signal (`data-preset-signal`): whether it is hidden from
 *  assistive technology, the words it holds, and its class, which sizes it; null where the
 *  control holds none. */
function signalRoom(
  control: Element
): { readonly className: string; readonly hidden: string | null; readonly words: string } | null {
  const room = control.querySelector("[data-preset-signal]");
  return room === null
    ? null
    : {
        className: room.className,
        hidden: room.getAttribute("aria-hidden"),
        words: room.textContent ?? "",
      };
}

// On a large issue the counts arrive seconds after the row, once every read has answered
// (`slots/view-row.tsx`), and a control that grew then moved every control after it under a press
// aimed at one of them. So each filter control holds its signal's room from its first draw: drawn
// empty and hidden from assistive technology until the signal is known, with the class that sizes
// it, which it keeps once the signal is in it. Dashboard and Conversation draw no signal and hold
// no room, and Threads, which draws its count only where it has one (`IssuePresets`'s `threads`),
// holds none either. From 1280 px the signal describes its toggle, so no toggle's name changes as
// it arrives; below 1280 px the one control and each item of its menu are named by the signal
// beside their name (WCAG 2.5.3), so each is named by its view's name alone before it and by that
// name first after it. The case draws the row of seven at 1440 px (`DESKTOP_WIDTH`) and the one
// control and its menu at 390 px (`PHONE_WIDTH`).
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
      // Each control by what it is and the view it is drawn for, found by `named`, its name: the
      // row's seven toggles, each read in the box it stands in with its signal's label, or the one
      // control, which draws the view that is on, and each item of its menu.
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
                  [
                    `the menu's ${PRESET_NAMES[preset]}`,
                    preset,
                    screen.getByRole("menuitemradio", { name: named(preset) }),
                  ] as const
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
      // From 1280 px each toggle is named by its view's name alone after the counts as before them;
      // below 1280 px each control is named by its view's name first, then its signal.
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
          control.querySelector(`[data-preset-count="${preset}"]`)?.textContent,
          `${what}'s room does not draw its count once the counts arrive`
        ).toBe(String(SIGNALS[preset].count));
      }
      expect(missingReferences(view.container), "a control names a missing element").toEqual([]);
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
          screen.getByRole("menuitemradio", { name: PRESET_NAMES.conversation, checked: true })
        ).toBeInTheDocument();
      }
      expect(
        view.container.querySelector('[data-preset-count="spec"]')?.textContent,
        "Spec did not draw its count"
      ).toBe(String(SIGNALS.spec.count));
      expect(
        view.container.querySelector('[data-preset-count="conversation"]'),
        "Conversation drew a count"
      ).toBeNull();
      expect(missingReferences(view.container), "a control names a missing element").toEqual([]);
    } finally {
      view.unmount();
      restoreMatchMedia();
    }
  }
);

// dispatch://INFRA-5702/spec#b-r-new-page (R2): Dashboard is the first control of the row, in
// both its shapes, drawn and pressed as every control is: pressing it while it is on returns to
// Conversation, at Conversation's own address, and Conversation's control opens that address
// from Dashboard's, the issue's own among them. Dashboard draws no signal: what waits on the
// reader is counted in the header.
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
      view.container.querySelector('[data-preset-count="dashboard"]'),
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
    expect(screen.getAllByRole("menuitemradio")[0]?.getAttribute("aria-checked")).toBe("true");
    expect(screen.getAllByRole("menuitemradio")[0]).toBe(menuItem("dashboard"));
    await user.click(menuItem("conversation"));
    expect(screen.getByRole("status", { name: "address" }).textContent).toBe(
      presetPath("CORE-1", "conversation")
    );
  } finally {
    phone.unmount();
    restorePhone();
  }
});

// The view row's fit (design part 5) at 280 px on Conversation, whose one control draws no
// signal: Filter takes its icon form first, then the signal gives way, which changes no size, so
// no observer reports the draw that followed, and the row stopped with the Outline control's word
// still drawn, running past the screen. The row is read again after each draw that changed what
// gave way. The widths are the design's by touch: a row of 252 px (280 px less the page's 14 px
// insets), the Outline control 96 px with its word and 36 px without, Conversation's one control
// 140 px, "Filter" 86 px and its icon 36 px; the stand-in observer reports each element once, as
// it is first watched.
test("at 280 px Conversation's row, which has no signal to give, goes on past it to the Outline control's icon", async () => {
  const restoreMatchMedia = stubViewport(280);
  const original = globalThis.ResizeObserver;
  globalThis.ResizeObserver = class {
    constructor(private readonly report: ResizeObserverCallback) {}
    disconnect(): void {}
    observe(): void {
      queueMicrotask(() => this.report([], this));
    }
    unobserve(): void {}
  };
  const widthOf = (element: Element): number => {
    if (element.matches("[data-filter-row]")) return 252;
    const part = element.matches("[data-row-yields]")
      ? element
      : element.parentElement?.matches("[data-filter-row]") === true
        ? element.querySelector("[data-row-yields]")
        : null;
    const words = part?.textContent ?? "";
    switch (part?.getAttribute("data-row-yields")) {
      case "outline":
        return words.includes(CONTROL_LABELS.outline) ? 96 : 36;
      case "signal":
        return 140;
      case "filter":
        return words.includes(CONTROL_LABELS.filter) ? 86 : 36;
      default:
        return 0;
    }
  };
  const boxes = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return new DOMRect(0, 0, widthOf(this), 36);
  });
  const view = render(
    <MemoryRouter initialEntries={[presetPath("CORE-1", "conversation")]}>
      <IssuePresets
        active="conversation"
        filter=""
        filterMenu={{ onFilterChange: () => {} }}
        issueKey="CORE-1"
        outline={(compact) => (
          <button aria-label={compact ? CONTROL_LABELS.outline : undefined} type="button">
            {compact ? null : CONTROL_LABELS.outline}
          </button>
        )}
        signals={SIGNALS}
      />
    </MemoryRouter>
  );
  try {
    await waitFor(() =>
      expect(
        view.container.querySelector('[data-row-yields="outline"]')?.textContent,
        "the Outline control kept its word in a row it runs past"
      ).toBe("")
    );
    expect(
      view.container.querySelector('[data-row-yields="filter"]')?.textContent,
      "Filter kept its words in a row they run past"
    ).not.toContain(CONTROL_LABELS.filter);
    expect(
      screen.getByRole("button", { name: CONTROL_LABELS.filter }),
      "Filter's icon form lost its name"
    ).toBeTruthy();
    expect(
      screen.getByRole("button", { name: CONTROL_LABELS.outline }),
      "the Outline control's icon form lost its name"
    ).toBeTruthy();
  } finally {
    view.unmount();
    boxes.mockRestore();
    globalThis.ResizeObserver = original;
    restoreMatchMedia();
  }
});

// The preview's third use at dae86557: Spec at 390 px with a state on drew Filter in its icon
// form, and once the state went off its words did not come back until a reload, though they fit.
// The icon form is one 36 px box with a state on and with none, so no size changed for the
// observer to report, and the row was not read again. A draw that changes what a part holds is
// read once it is laid out. The widths are the design's by touch, with no gaps: a row of 362 px,
// the Outline control 96 px, Spec's one control 146 px, "Filter · Could not read" 192 px,
// "Filter" 86 px and its icon 36 px; the stand-in observer reports each element once, as it is
// first watched.
test("at 390 px Filter takes its words back once its state goes off, though its icon kept its size", async () => {
  const restoreMatchMedia = stubViewport(390);
  const original = globalThis.ResizeObserver;
  globalThis.ResizeObserver = class {
    constructor(private readonly report: ResizeObserverCallback) {}
    disconnect(): void {}
    observe(): void {
      queueMicrotask(() => this.report([], this));
    }
    unobserve(): void {}
  };
  const widthOf = (element: Element): number => {
    if (element.matches("[data-filter-row]")) return 362;
    const part = element.matches("[data-row-yields]")
      ? element
      : element.parentElement?.matches("[data-filter-row]") === true
        ? element.querySelector("[data-row-yields]")
        : null;
    const words = part?.textContent ?? "";
    switch (part?.getAttribute("data-row-yields")) {
      case "outline":
        return 96;
      case "signal":
        return 146;
      case "filter":
        if (!words.includes(CONTROL_LABELS.filter)) return 36;
        return words.includes(CONTROL_LABELS.target_separator) ? 192 : 86;
      default:
        return 0;
    }
  };
  const boxes = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return new DOMRect(0, 0, widthOf(this), 36);
  });
  const row = (stateOn: string | undefined) => (
    <MemoryRouter initialEntries={[presetPath("CORE-1", "spec")]}>
      <IssuePresets
        active="spec"
        filter=""
        filterMenu={{
          onFilterChange: () => {},
          onStateChange: () => {},
          ...(stateOn === undefined ? {} : { stateOn }),
          states: {
            groups: [
              { heading: "Checks", states: [{ token: "could_not_read", word: "Could not read" }] },
            ],
          },
        }}
        issueKey="CORE-1"
        outline={() => <button type="button">{CONTROL_LABELS.outline}</button>}
        signals={SIGNALS}
      />
    </MemoryRouter>
  );
  const view = render(row("could_not_read"));
  const filterWords = () =>
    view.container.querySelector('[data-row-yields="filter"]')?.textContent ?? "";
  try {
    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: `${CONTROL_LABELS.filter}: Could not read` }),
        "Filter kept the state's words in a row they run past"
      ).toBeTruthy()
    );
    expect(filterWords(), "Filter's icon form drew words").toBe("");
    view.rerender(row(undefined));
    await waitFor(() =>
      expect(filterWords(), "Filter stayed an icon where its words fit").toContain(
        CONTROL_LABELS.filter
      )
    );
    expect(filterWords(), "Filter still names the state that went off").not.toContain(
      CONTROL_LABELS.target_separator
    );
  } finally {
    view.unmount();
    boxes.mockRestore();
    globalThis.ResizeObserver = original;
    restoreMatchMedia();
  }
});
