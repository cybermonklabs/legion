import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { pressAsInputMethod } from "../../__tests__/input-method-keys";
import { installResizeObserver } from "../../__tests__/scroll-box";
import type { IssueDetails, Version } from "../../api/types";
import { pageInkBorder } from "../../theme/classes";
import { pageInkText } from "../../theme/shell-classes";
import { DESKTOP_WIDTH, PHONE_WIDTH, stubViewport } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath, parseIssuePath } from "../refs/page-routes";
import { KeymapProvider } from "../shell/KeymapProvider";
import { useDialog } from "../shell/useDialog";
import { artifact, issueDetails } from "./decisions-filter/decisions-fixtures";
import { IssuePresets, OUTLINE_CONTROL, WORDS_BOX, WORDS_FILTER_ATTRIBUTE } from "./IssuePresets";
import { FILTER_ROW_ATTRIBUTE } from "./identity-block";
import { presetPath } from "./issue-address";
import { DETAILS_ATTRIBUTE, MarginSlotProvider } from "./margin-slot";
import {
  CONTROL_LABELS,
  FILTER_SIGNAL_WORDS,
  PRESET_NAMES,
  PRESET_ORDER,
  type Preset,
} from "./page-words";
import { type Filter, isFilter, type PresetSignal } from "./presets";
import { IN_MORE, ROW_CONTROL_ATTRIBUTE, ROW_MORE_ATTRIBUTE } from "./row-fit";
import { ShortcutHelpOpener } from "./shortcut-help-opener";
import { ProvidersSlot } from "./slots/providers";
import { AppProviders, stubReads } from "./slots/stage-fixtures";
import { ViewRowSlot } from "./slots/view-row";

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

/** The one control's menu while it is open: the shared display menu's panel, a `dialog` named as
 *  the row is; null while it is closed. */
function viewMenu(): HTMLElement | null {
  return screen.queryByRole("dialog", { name: CONTROL_LABELS.presets });
}

function menuItem(preset: Preset): HTMLElement {
  return screen.getByRole("radio", { name: new RegExp(`^${PRESET_NAMES[preset]}\\b`) });
}

/** The row of the menu's radio named `name`: its label, which draws the view's name and its
 *  signal. */
function menuChoice(name: RegExp | string): Element {
  const radio = screen.getByRole("radio", { name });
  return radio.closest("label") ?? radio;
}

/** More's item of `preset`'s view: a `menuitem`, current where it is the view on, named by its
 *  view's word and then its count. */
function moreItem(preset: Preset): HTMLElement {
  return screen.getByRole("menuitem", { name: new RegExp(`^${PRESET_NAMES[preset]}\\b`) });
}

// Below 1280 px the row is one control that opens the shared display menu of the seven. The
// control keeps a menu button's keys to open it (the tester's reading of part V at 390 px), and
// Enter in the menu presses the view it is on, as on a menu button's item; the views in it are a
// radio group, in which an arrow chooses.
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

    // Down in the open menu chooses the view after the one on and Up the view before it, as a
    // radio group does; each choice closes the menu and gives the focus back to the control. The
    // views are read in `PRESET_ORDER`, so the walk holds whichever views stand beside Spec.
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

    // Enter on the view that is on presses it, which keeps it on: the menu closes, the address
    // stays where it was, and the focus goes back to the control.
    await user.keyboard("{ArrowDown}");
    const before = screen.getByRole("status", { name: "address" }).textContent;
    await user.keyboard("{Enter}");
    expect(viewMenu(), "Enter on the view that is on left the menu open").toBeNull();
    expect(
      screen.getByRole("status", { name: "address" }).textContent,
      "Enter on the view that is on changed the address"
    ).toBe(before);
    expect(document.activeElement, "a chosen view left the focus off the control").toBe(chooser);

    // Tab closes the menu with the focus on the control, and the next Tab moves on from the
    // control, not through the seven.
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

  // Enter on Conversation, the view that is on, presses it again: from an address of the issue
  // that is no view's, it goes to Conversation's own.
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
    expect(viewMenu(), "the press did not open the menu").not.toBeNull();
    expect(document.activeElement, "the menu opened with the focus off the view that is on").toBe(
      menuItem("spec")
    );
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

/** A dialog over the row that `useDialog` holds open, opened by a press on its own control
 *  outside the menu, as the Outline control opens the Outline sheet. It names itself no
 *  `aria-modal`, so only `useDialog`'s registry says that it is open. */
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

// Escape closes the innermost layer. A dialog the reader opens while the menu is open is opened
// by a press outside the menu, which closes the menu first, as a press outside every shared
// panel does. The dialog then takes Escape wherever the focus is: on the dialog itself in its
// first frame, or on the page after a press on the dialog's text. In the second case the key's
// target is outside the dialog, and only whether a dialog is open tells the page's layers to
// leave the key to it. That is `useDialog`'s registry's answer (`dialogOpen()`, decision 318),
// the one that decides which dialog the key closes and that Details' drawer asks too, so a
// dialog's markup does not change it. The menu, opened again, closes on the next Escape.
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

    // The dialog holds the focus itself until its control takes it a frame after it opens; with
    // that frame held, the Escape lands on the dialog.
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

    // Once its frame has given the focus to its control, a press on the dialog's text puts the
    // focus on the page, and the Escape's target is no part of the dialog.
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

// The menu closes on a press or Tab, so it stays open while the focus moves to a field outside it
// with no press, which the case does by script. A reader typing Chinese, Japanese or Korean there
// drops a candidate with Escape: that Escape is the input method's,
// marked `isComposing`, or sent unmarked with keyCode 229 after the composition's end, as Safari
// sends it (WebKit bug 165004), and the menu stays open. A plain Escape there is the field's own
// key, as beside every shared panel, which takes Escape only from inside it or from its control:
// the menu stays open, and a plain Escape in the menu closes it.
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

// The same below 1280 px, where the one control and each choice of its menu are named by their
// signal beside their name: with no signals, each is named by its name alone. The case draws it
// at 390 px (`PHONE_WIDTH`), where the row is the one control. The menu is drawn in the
// document's body, outside the row's container, so the case reads the whole body.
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
      view.baseElement.querySelector("[data-preset-count]"),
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

// Before the counts arrive no control reserves empty room for a signal, and once they arrive each
// filter control draws its count alone with no reserved width; Dashboard, Conversation, Threads
// (with no count) and Documents draw neither a signal nor its label. From 1280 px the count
// describes its toggle, so no toggle's name changes as it arrives; below 1280 px the one control
// and each item of its menu are named by the count beside their name (WCAG 2.5.3), so each is
// named by its view's name alone before it and by that name then its count after it. The case
// draws the row of eight at 1440 px (`DESKTOP_WIDTH`) and the one control and its menu at 390 px
// (`PHONE_WIDTH`).
test.each([DESKTOP_WIDTH, PHONE_WIDTH])(
  "before the counts arrive no control holds a signal room, once they do each filter draws its count alone with no reserved width, Dashboard, Conversation, Threads and Documents draw none, and no name changes but by the count (width %i)",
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
      for (const [what, , control] of controls((preset) => PRESET_NAMES[preset])) {
        expect(
          signalRoom(control),
          `${what} holds a room for a signal before the counts arrive`
        ).toBeNull();
        if (row) {
          expect(
            control.querySelector("label"),
            `${what} draws an empty signal label before the counts arrive`
          ).toBeNull();
        }
      }

      view.rerender(drawn(SIGNALS));
      // From 1280 px each toggle is named by its view's name alone after the counts as before them;
      // below 1280 px each control is named by its view's name first, then its count.
      for (const [what, preset, control] of controls((preset) =>
        row
          ? PRESET_NAMES[preset]
          : isFilter(preset)
            ? `${PRESET_NAMES[preset]} ${SIGNALS[preset].count}`
            : PRESET_NAMES[preset]
      )) {
        const room = signalRoom(control);
        if (!isFilter(preset)) {
          expect(room, `${what} holds a signal once the counts arrive`).toBeNull();
          if (row) {
            expect(
              control.querySelector("label"),
              `${what} draws an empty signal label once the counts arrive`
            ).toBeNull();
          }
          continue;
        }
        expect(room, `${what} draws no signal once the counts arrive`).not.toBeNull();
        expect(room?.className, `${what}'s signal reserves width`).not.toMatch(/(^| )min-w-\[/);
        expect(room?.hidden, `${what}'s signal is hidden from assistive technology`).toBeNull();
        expect(room?.words, `${what}'s signal draws more than its count`).toBe(
          String(SIGNALS[preset].count)
        );
        expect(
          control.querySelector(`[data-preset-count="${preset}"]`)?.textContent,
          `${what}'s signal does not draw its count once the counts arrive`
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
        view.baseElement.querySelector('[data-preset-count="spec"]')?.textContent,
        "Spec did not draw its count"
      ).toBe(String(SIGNALS.spec.count));
      expect(
        view.baseElement.querySelector('[data-preset-count="conversation"]'),
        "Conversation drew a count"
      ).toBeNull();
      expect(missingReferences(view.baseElement), "a control names a missing element").toEqual([]);
    } finally {
      view.unmount();
      restoreMatchMedia();
    }
  }
);

/** The issue the page's own view row is drawn for below: its spec, and a document of no role,
 *  which Documents' list opens. */
const NOTES = artifact("artifact-notes", "notes-md");
const ROW_ISSUE: IssueDetails = {
  ...issueDetails(),
  artifacts: [artifact("artifact-spec", "spec", true), NOTES],
};

/** Documents' list's own address, and the notes' own, which a row of the list opens. */
const DOCUMENTS = presetPath("CORE-1", "documents");
const NOTES_ADDRESS = buildIssuePath({ key: "CORE-1", kind: "artifact", slug: NOTES.slug });

/** The page's own view row for `issue` at the address the router holds, under the page's
 *  providers, as the page's root draws it, and where the router is: the address and the
 *  location's state. */
function PageRow({ issue }: { issue: IssueDetails }): ReactNode {
  const { pathname, search, state } = useLocation();
  const route = parseIssuePath(pathname, search);
  if (route === undefined) throw new Error(`${pathname} names no route`);
  return (
    <ProvidersSlot issue={issue} route={route}>
      <ViewRowSlot issue={issue} route={route} />
      <output aria-label="where" data-state={JSON.stringify(state ?? null)}>
        {`${pathname}${search}`}
      </output>
    </ProvidersSlot>
  );
}

/** The page's list of keys as the shell opens it for the row's Keys (`ShortcutHelpOpener`): a
 *  dialog named Keys, drawn once it is opened. */
function KeysList({ children }: { children: ReactNode }): ReactNode {
  const [shown, setShown] = useState(false);
  return (
    <ShortcutHelpOpener.Provider value={() => setShown(true)}>
      {children}
      {shown ? <div aria-label={CONTROL_LABELS.keys} role="dialog" /> : null}
    </ShortcutHelpOpener.Provider>
  );
}

/** The page's view row at `address`, with `state` in its location where one is given, at
 *  `width` px, 1440 unless given, for `issue`, `ROW_ISSUE` unless given, its reads answered;
 *  `done` takes it down and puts the width and the reads back. `address` is the first location
 *  of the page's history, as a cold load draws it, unless `before` names one the router held
 *  before it, which makes it a later location, as a follow inside the page does. With `keys` the
 *  row draws Keys, which opens `KeysList`. With `dialog` a modal dialog over the row opens from
 *  its own control (`DialogOverTheRow`). */
function drawPageRow(
  address: string,
  {
    before,
    dialog = false,
    issue = ROW_ISSUE,
    keys = false,
    state,
    width = DESKTOP_WIDTH,
  }: {
    before?: string;
    dialog?: boolean;
    issue?: IssueDetails;
    keys?: boolean;
    state?: unknown;
    width?: number;
  } = {}
): { container: HTMLElement; done: () => void } {
  const restoreMatchMedia = stubViewport(width);
  const reads = stubReads();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const here = { pathname: address, state };
  const view = render(
    <MemoryRouter
      initialEntries={before === undefined ? [here] : [before, here]}
      initialIndex={before === undefined ? 0 : 1}
    >
      <AppProviders client={client}>
        {keys ? (
          <KeysList>
            <PageRow issue={issue} />
          </KeysList>
        ) : (
          <PageRow issue={issue} />
        )}
        {dialog ? <DialogOverTheRow /> : null}
      </AppProviders>
    </MemoryRouter>
  );
  return {
    container: view.container,
    done: () => {
      view.unmount();
      restoreMatchMedia();
      for (const read of reads) read.mockRestore();
    },
  };
}

/** Where the page's row is, as `PageRow` draws it. */
function where(): HTMLElement {
  return screen.getByRole("status", { name: "where" });
}

/** The row of controls' toggle of `preset`, from 1280 px, named by its name alone. */
function toggle(preset: Preset): HTMLElement {
  return screen.getByRole("button", { name: PRESET_NAMES[preset] });
}

// Part N's R4: Documents is a control of the row in root R2's order - after Threads and before
// Graph of the controls `main` holds, which today is after Threads - and where the row is one
// control, at 1024 px and below, an entry of its menu.
test("Documents is a control after Threads, and an entry of the one control", async () => {
  const user = userEvent.setup();
  for (const width of [DESKTOP_WIDTH, 1024]) {
    const restoreMatchMedia = stubViewport(width);
    const view = render(
      <MemoryRouter initialEntries={[presetPath("CORE-1", "conversation")]}>
        <IssuePresets active="conversation" issueKey="CORE-1" signals={SIGNALS} />
        <Address />
      </MemoryRouter>
    );
    try {
      if (width === DESKTOP_WIDTH) {
        const names = within(screen.getByRole("toolbar"))
          .getAllByRole("button")
          .map((button) => button.textContent);
        expect(names.indexOf(PRESET_NAMES.documents), "Documents is not after Threads").toBe(
          names.indexOf(PRESET_NAMES.threads) + 1
        );
        expect(toggle("documents")).toHaveAttribute("aria-pressed", "false");
        await user.click(toggle("documents"));
      } else {
        await user.click(screen.getByRole("button", { name: PRESET_NAMES.conversation }));
        // The menu's choices are radios, each the row of a label (`DisplayMenu`).
        const documents = menuItem("documents");
        expect(documents).not.toBeChecked();
        expect(
          menuItem("threads").closest("label")?.nextElementSibling,
          "Documents is not after Threads"
        ).toBe(documents.closest("label"));
        await user.click(documents);
      }
      expect(screen.getByRole("status", { name: "address" }).textContent, `${width} px`).toBe(
        DOCUMENTS
      );
    } finally {
      view.unmount();
      restoreMatchMedia();
    }
  }
});

// Part N's R4 and ST-7: a press on Documents from any other control opens its list at its own
// address and turns that control off, and hands the list the address it was pressed at, which
// the list's Escape goes back to (the location's `outline`).
test("pressing Documents opens its list and turns every other control off", async () => {
  const user = userEvent.setup();
  for (const from of PRESET_ORDER.filter((preset) => preset !== "documents")) {
    const row = drawPageRow(presetPath("CORE-1", from));
    try {
      expect(toggle(from)).toHaveAttribute("aria-pressed", "true");
      await user.click(toggle("documents"));
      await waitFor(() => expect(where().textContent).toBe(DOCUMENTS));
      expect(toggle("documents"), `from ${PRESET_NAMES[from]}`).toHaveAttribute(
        "aria-pressed",
        "true"
      );
      for (const other of PRESET_ORDER.filter((preset) => preset !== "documents")) {
        expect(toggle(other), `${PRESET_NAMES[other]} stayed on`).toHaveAttribute(
          "aria-pressed",
          "false"
        );
      }
      expect(JSON.parse(where().dataset.state ?? "null")).toEqual({
        outline: presetPath("CORE-1", from),
      });
    } finally {
      row.done();
    }
  }
});

// Part N's R4 (spec version 112): Documents is on while its list is drawn and while a document
// is drawn in place of the outline that no chip opened: one the list opened (the location's
// `outline` is the list's address), and one any other address opened (an `outline` that names
// a view), each the list's to go back through.
test("Documents stays active while a document is drawn that its list or another address opened", async () => {
  const fromList = drawPageRow(NOTES_ADDRESS, { state: { outline: DOCUMENTS } });
  try {
    await screen.findByRole("button", { name: CONTROL_LABELS.version });
    expect(toggle("documents")).toHaveAttribute("aria-pressed", "true");
    expect(toggle("conversation")).toHaveAttribute("aria-pressed", "false");
  } finally {
    fromList.done();
  }
  const fromView = drawPageRow(NOTES_ADDRESS, { state: { outline: presetPath("CORE-1", "spec") } });
  try {
    await screen.findByRole("button", { name: CONTROL_LABELS.version });
    expect(toggle("documents"), "a document a view opened").toHaveAttribute("aria-pressed", "true");
    expect(toggle("conversation")).toHaveAttribute("aria-pressed", "false");
  } finally {
    fromView.done();
  }
});

// Part N's R4 and R2: a cold load of a document's own address - a link from outside, a reload -
// hands the location no `outline`, and draws the document in place of the list, so Documents
// is the control that is on there and the row draws no Filter, from 1280 px and in the one
// control below it.
test("a cold load of a document's address makes Documents active and draws no Filter", async () => {
  for (const width of [DESKTOP_WIDTH, 1000]) {
    const cold = drawPageRow(NOTES_ADDRESS, { width });
    try {
      await screen.findByRole("button", { name: CONTROL_LABELS.version });
      if (width === DESKTOP_WIDTH) {
        expect(toggle("documents")).toHaveAttribute("aria-pressed", "true");
        expect(toggle("conversation")).toHaveAttribute("aria-pressed", "false");
      } else {
        // The one control is named after the control that is on.
        expect(screen.getByRole("button", { name: PRESET_NAMES.documents })).toBeInTheDocument();
      }
      expect(
        cold.container.querySelector(`[${WORDS_FILTER_ATTRIBUTE}]`),
        `a cold load draws a Filter at ${width} px`
      ).toBeNull();
    } finally {
      cold.done();
    }
  }
});

// Part N's R4 (spec version 112): a follow inside the page that hands over no `outline` and is
// no chip's - a link in Details or the history - opens the document at a later location than the
// page's first, which is Documents' all the same: Documents is on there, and the row draws no
// Filter. A chip's document keeps the control that was on (`escape-order.test.tsx`).
test("a document a follow inside the page opened with no outline makes Documents active and draws no Filter", async () => {
  const followed = drawPageRow(NOTES_ADDRESS, { before: presetPath("CORE-1", "spec") });
  try {
    await screen.findByRole("button", { name: CONTROL_LABELS.version });
    expect(toggle("documents")).toHaveAttribute("aria-pressed", "true");
    expect(toggle("conversation")).toHaveAttribute("aria-pressed", "false");
    expect(
      followed.container.querySelector(`[${WORDS_FILTER_ATTRIBUTE}]`),
      "a document a follow inside the page opened draws a Filter"
    ).toBeNull();
  } finally {
    followed.done();
  }
});

// Part N's R4 and ST-7: a press on Documents while it is on - on its list, or on a document
// opened from it - returns to Conversation, as a press on the view that is on turns it off.
test("pressing Documents while it is active returns to Conversation", async () => {
  const user = userEvent.setup();
  for (const [address, state] of [
    [DOCUMENTS, undefined],
    [NOTES_ADDRESS, { outline: DOCUMENTS }],
  ] as const) {
    const row = drawPageRow(address, { state });
    try {
      expect(toggle("documents"), address).toHaveAttribute("aria-pressed", "true");
      await user.click(toggle("documents"));
      await waitFor(() => expect(where().textContent).toBe(presetPath("CORE-1", "conversation")));
      expect(toggle("conversation"), address).toHaveAttribute("aria-pressed", "true");
      expect(toggle("documents"), address).toHaveAttribute("aria-pressed", "false");
    } finally {
      row.done();
    }
  }
});

// The row is one tab stop that the arrows, Home and End move along, Documents among the rest,
// from Dashboard, the row's first control (Dashboard's spec), to Documents, its last.
test("the arrows move along the row across Documents", async () => {
  const user = userEvent.setup();
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const view = render(
    <MemoryRouter initialEntries={[presetPath("CORE-1", "decisions")]}>
      <IssuePresets active="decisions" issueKey="CORE-1" signals={SIGNALS} />
    </MemoryRouter>
  );
  try {
    // The focus sets the row's tab stop, an update of the row's state.
    act(() => toggle("decisions").focus());
    for (const [key, to] of [
      ["{ArrowRight}", "threads"],
      ["{ArrowRight}", "documents"],
      ["{ArrowRight}", "dashboard"],
      ["{ArrowLeft}", "documents"],
      ["{ArrowLeft}", "threads"],
      ["{Home}", "dashboard"],
      ["{End}", "documents"],
    ] as const) {
      await user.keyboard(key);
      expect(document.activeElement, `${key} did not move to ${PRESET_NAMES[to]}`).toBe(toggle(to));
    }
    expect(
      within(screen.getByRole("toolbar"))
        .getAllByRole("button")
        .filter((button) => button.tabIndex === 0),
      "the row is not one tab stop, on Documents"
    ).toEqual([toggle("documents")]);
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

// Part N's R4 and ST-1: a control that draws no outline draws no filter by words - neither its
// Filter in the row nor the box, nor an Outline sheet to hold them - on its own address and, for
// Documents, on a document opened from its list. `main` holds all three controls, which the list
// below takes from the row's order: every control but Conversation and the four filters.
test("Dashboard, Threads and Documents draw no Filter", async () => {
  const outlineless = PRESET_ORDER.filter(
    (preset) => preset !== "conversation" && !isFilter(preset)
  );
  for (const width of [DESKTOP_WIDTH, 1000]) {
    // Conversation draws it, in the row or behind its Outline control, so what is read below is
    // there to find.
    const conversation = drawPageRow(presetPath("CORE-1", "conversation"), { width });
    try {
      expect(
        conversation.container.querySelector(`[${WORDS_FILTER_ATTRIBUTE}], ${OUTLINE_CONTROL}`),
        `Conversation draws no Filter at ${width} px`
      ).not.toBeNull();
    } finally {
      conversation.done();
    }
    for (const [address, state] of [
      ...outlineless.map((preset) => [presetPath("CORE-1", preset), undefined] as const),
      [NOTES_ADDRESS, { outline: DOCUMENTS }] as const,
    ]) {
      const row = drawPageRow(address, { state, width });
      try {
        await waitFor(() => expect(where().textContent).toBe(address));
        expect(
          row.container.querySelector(`[${WORDS_FILTER_ATTRIBUTE}]`),
          `${address} draws a Filter at ${width} px`
        ).toBeNull();
        expect(
          row.container.querySelector(OUTLINE_CONTROL),
          `${address} draws an Outline sheet at ${width} px`
        ).toBeNull();
      } finally {
        row.done();
      }
    }
  }
});

// Part N's R4: Documents counts nothing. Once the tree's reads are in, the filters draw their
// counts, and Documents' control draws none and is described by none, from 1280 px and in the one
// control's menu, which names it alone.
test("Documents draws no count", async () => {
  const user = userEvent.setup();
  const wide = drawPageRow(DOCUMENTS);
  try {
    await waitFor(() =>
      expect(wide.container.querySelector('[data-preset-count="spec"]')).not.toBeNull()
    );
    expect(wide.container.querySelector('[data-preset-count="documents"]')).toBeNull();
    expect(toggle("documents")).not.toHaveAttribute("aria-describedby");
  } finally {
    wide.done();
  }
  const narrow = drawPageRow(DOCUMENTS, { width: 1000 });
  try {
    await user.click(screen.getByRole("button", { name: PRESET_NAMES.documents }));
    // The menu names each filter by its name and its count once the counts are read. It is drawn
    // in the document's body, outside the row's container (`DisplayMenu`).
    await within(screen.getByRole("dialog", { name: CONTROL_LABELS.presets })).findByRole("radio", {
      name: /^Spec \d/,
    });
    expect(document.body.querySelector('[data-preset-count="documents"]')).toBeNull();
    expect(
      screen.getByRole("radio", { name: PRESET_NAMES.documents, checked: true })
    ).toBeInTheDocument();
    expect(screen.getByRole("button", { name: PRESET_NAMES.documents })).toBeInTheDocument();
  } finally {
    narrow.done();
  }
});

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

/** Spec's own address, whose version control reads the spec's versions. */
const SPEC = presetPath("CORE-1", "spec");

/** A version of the issue's spec, as the issue's own read lists it, named `summary`. */
function specVersion(number: number, summary: string): Version {
  return { authors: [], created_at: "2026-11-05T00:00:00Z", named: true, number, summary };
}

/** The issue with two versions of its spec, which Spec's version control lists. */
const VERSIONED_ISSUE: IssueDetails = {
  ...ROW_ISSUE,
  artifacts: [
    {
      ...artifact("artifact-spec", "spec", true),
      versions: [specVersion(1, "Initial spec"), specVersion(2, "Second draft")],
    },
    NOTES,
  ],
};

/** The name of the version picker's trigger: its list's, "Version", then the row it shows
 *  (`MultiSelect`), which the row's small control, named "Version" alone, is not. */
const VERSION_PICKER = new RegExp(`^${CONTROL_LABELS.version} \\S`, "u");

/** The name of the version picker's open list. */
const VERSION_LIST = `${CONTROL_LABELS.version} options`;

/** The row's small control that opens the version panel, named "Version" alone. */
function versionControl(): HTMLElement {
  return screen.getByRole("button", { name: CONTROL_LABELS.version });
}

/** The version panel: the element its small control names (`aria-controls`). */
function versionPanel(): HTMLElement {
  const panel = document.getElementById(versionControl().getAttribute("aria-controls") ?? "");
  if (panel === null) throw new Error("the version control names no panel");
  return panel;
}

/** The version picker's trigger, in the version panel. */
function versionPicker(): HTMLElement {
  return within(versionPanel()).getByRole("button", { name: VERSION_PICKER });
}

/** Fails unless the version panel is `open`, saying `when`: its small control says whether it
 *  is, and the panel is drawn only while it is. */
function expectVersionPanel(open: boolean, when: string): void {
  expect(versionControl(), when).toHaveAttribute("aria-expanded", String(open));
  if (open) expect(versionPanel(), when).toBeVisible();
  else expect(versionPanel(), when).not.toBeVisible();
}

/** Opens the version panel from its small control and then its picker from its trigger, as a
 *  reader does, and hands back the picker's list, which `MultiSelect` portals to the body,
 *  outside the panel. */
async function openVersionPicker(user: UserEvent): Promise<HTMLElement> {
  await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.version }));
  await user.click(versionPicker());
  return await screen.findByRole("listbox", { name: VERSION_LIST });
}

// Part N's R3: from 1024 px up the version control stands in a panel the row's small control
// opens, and its picker is `main`'s one list (`MultiSelect`), which portals its rows to the body,
// outside that panel. A press there is a press in the panel all the same, as `AnchoredPanel`
// counts a press in a list opened inside a panel as one in that panel: a pick leaves the panel
// open, with the focus on the picker's trigger, where the list hands it, and not on a trigger in
// a shut panel, where it is lost. The case draws Spec's row at 1440 px (`DESKTOP_WIDTH`).
test("a pick in the version panel's picker keeps the panel open with the focus on the picker", async () => {
  const user = userEvent.setup();
  const row = drawPageRow(SPEC, { issue: VERSIONED_ISSUE });
  try {
    const list = await openVersionPicker(user);
    await user.click(within(list).getByRole("option", { name: /^Version 2 — Second draft/u }));
    await waitFor(() => expect(where().textContent).toBe(`${SPEC}?v=2`));
    expectVersionPanel(true, "after the pick");
    expect(versionPicker()).toHaveFocus();
  } finally {
    row.done();
  }
});

/** The issue with two versions of the notes, which the notes' version control lists. */
const VERSIONED_NOTES_ISSUE: IssueDetails = {
  ...ROW_ISSUE,
  artifacts: [
    artifact("artifact-spec", "spec", true),
    { ...NOTES, versions: [specVersion(1, "First notes"), specVersion(2, "Second notes")] },
  ],
};

// Part N's R2, R3 and R4: a version picked in a document a cold load opened opens it at that
// version and keeps its way back, Documents' list, which the location it writes names as its
// `outline`: Documents stays the control that is on, and the row draws no Filter.
test("a version picked after a cold load of a document's address keeps Documents active", async () => {
  const user = userEvent.setup();
  const row = drawPageRow(NOTES_ADDRESS, { issue: VERSIONED_NOTES_ISSUE });
  try {
    expect(toggle("documents")).toHaveAttribute("aria-pressed", "true");
    const list = await openVersionPicker(user);
    await user.click(within(list).getByRole("option", { name: /^Version 1 — First notes/u }));
    await waitFor(() => expect(where().textContent).toBe(`${NOTES_ADDRESS}?v=1`));
    expect(JSON.parse(where().dataset.state ?? "null")).toEqual({ outline: DOCUMENTS });
    expect(toggle("documents"), "the version picked turned Documents off").toHaveAttribute(
      "aria-pressed",
      "true"
    );
    expect(toggle("conversation")).toHaveAttribute("aria-pressed", "false");
    expect(
      row.container.querySelector(`[${WORDS_FILTER_ATTRIBUTE}]`),
      "the version picked drew a Filter"
    ).toBeNull();
  } finally {
    row.done();
  }
});

// Part N's R3: the picker's text box is in its portalled list too, so a press in it and the
// words typed there narrow the list and leave the version panel open.
test("typing in the picker's text box keeps the version panel open", async () => {
  const user = userEvent.setup();
  const row = drawPageRow(SPEC, { issue: VERSIONED_ISSUE });
  try {
    const list = await openVersionPicker(user);
    expect(within(list).getAllByRole("option")).toHaveLength(3);
    await user.click(screen.getByRole("combobox", { name: CONTROL_LABELS.search_versions }));
    await user.keyboard("second");
    expect(
      within(list)
        .getAllByRole("option")
        .map((option) => option.textContent)
    ).toEqual([expect.stringMatching(/^Version 2 — Second draft/u)]);
    expectVersionPanel(true, "after typing in the picker's text box");
  } finally {
    row.done();
  }
});

// Part N's R3, by `useNestedPanels`' rule: Escape in a list opened inside a panel closes that
// list alone and puts the reader back on its trigger in the panel. The next Escape is the
// panel's, and closes it.
test("Escape in the picker's list closes the list alone", async () => {
  const user = userEvent.setup();
  const row = drawPageRow(SPEC, { issue: VERSIONED_ISSUE });
  try {
    await openVersionPicker(user);
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("listbox", { name: VERSION_LIST })).toBeNull();
    expectVersionPanel(true, "after the first Escape");
    expect(versionPicker()).toHaveFocus();
    await user.keyboard("{Escape}");
    expectVersionPanel(false, "after the second Escape");
    expect(where().textContent, "the second Escape turned Spec off").toBe(SPEC);
  } finally {
    row.done();
  }
});

// A press outside the version panel and outside its picker's list closes both.
test("a press outside the version panel and its picker's list closes both", async () => {
  const user = userEvent.setup();
  const row = drawPageRow(SPEC, { issue: VERSIONED_ISSUE });
  try {
    await openVersionPicker(user);
    await user.click(where());
    expect(screen.queryByRole("listbox", { name: VERSION_LIST })).toBeNull();
    expectVersionPanel(false, "after a press outside both");
  } finally {
    row.done();
  }
});

// Part N's R3: Escape with the focus in the version panel closes it, and the focus goes back to
// the panel's own control, as the row's menu gives it back to its chooser: the picker's trigger
// it was on is hidden with the shut panel, where the focus would be lost.
test("Escape in the version panel puts the focus back on its control", async () => {
  const user = userEvent.setup();
  const row = drawPageRow(SPEC, { issue: VERSIONED_ISSUE });
  try {
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.version }));
    versionPicker().focus();
    expect(screen.queryByRole("listbox", { name: VERSION_LIST })).toBeNull();
    await user.keyboard("{Escape}");
    expectVersionPanel(false, "after Escape");
    expect(versionControl()).toHaveFocus();
  } finally {
    row.done();
  }
});

// An Escape that ends an input method's composition in the version picker's search box belongs to
// the input method, not to the picker's list or the version panel: both stay open, and plain
// Escape after it closes the list first and then the panel.
test("an input method's Escape in the version picker's search box leaves the panel open", async () => {
  const user = userEvent.setup();
  const row = drawPageRow(SPEC, { issue: VERSIONED_ISSUE });
  try {
    await openVersionPicker(user);
    const search = screen.getByRole("combobox", { name: CONTROL_LABELS.search_versions });
    await user.click(search);
    expect(
      pressAsInputMethod(search, "Escape", {
        beforePlain: () => {
          expect(
            screen.queryByRole("listbox", { name: VERSION_LIST }),
            "an input method's Escape closed the picker's list"
          ).not.toBeNull();
          expectVersionPanel(true, "after an input method's Escape in the picker's search box");
        },
      })
    ).toEqual({ composing: true, plain: false, safari: true });
    expect(
      screen.queryByRole("listbox", { name: VERSION_LIST }),
      "the plain Escape left the picker's list open"
    ).toBeNull();
    expectVersionPanel(true, "after the plain Escape closed the picker's list");
    await user.keyboard("{Escape}");
    expectVersionPanel(false, "after the second plain Escape");
  } finally {
    row.done();
  }
});

// With a modal dialog open over the version panel, Escape closes the dialog alone even after a
// press on the dialog's text moves focus to the page body; the next Escape closes the panel.
test("Escape with a modal dialog open over the version panel closes the dialog and leaves the panel open", async () => {
  const user = userEvent.setup();
  const row = drawPageRow(SPEC, { dialog: true, issue: VERSIONED_ISSUE });
  try {
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.version }));
    expectVersionPanel(true, "after opening the version panel");
    const dialog = () => screen.queryByRole("dialog", { name: "Over the row" });

    // The dialog's own control opens it by the keyboard, which presses nothing outside the panel,
    // so the panel stays open under it (`DialogOverTheRow`).
    act(() => screen.getByRole("button", { name: "Open over the row" }).focus());
    await user.keyboard("{Enter}");
    expect(dialog(), "Enter on its control drew no dialog").not.toBeNull();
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
    expectVersionPanel(true, "that Escape closed the version panel under the dialog");

    await user.keyboard("{Escape}");
    expectVersionPanel(false, "the next Escape left the version panel open");
  } finally {
    row.done();
  }
});

/** The widths a browser draws the view row's controls at from 1280 px, by the name each carries
 *  for the fit (`ROW_CONTROL_ATTRIBUTE`): each toggle 100 px, the version control 80, Filter 60
 *  and its box 160 while it is open, Keys 50, and More 60. The unit DOM answers no gap, so the
 *  fit reads none between them. */
const ROW_WIDTHS: Readonly<Record<string, number>> = { filter: 60, keys: 50, version: 80 };
const TOGGLE_WIDTH = 100;
const BOX_WIDTH = 160;
const MORE_WIDTH = 60;

/** Has `getBoundingClientRect` answer the view row `room` px across, its controls and More at
 *  `ROW_WIDTHS`' widths, each read at its call, and every other element with the empty box the
 *  DOM gives it, as `IssueHeader.test.tsx`'s `layOutLabels` lays out the header's labels, which
 *  the unit DOM does not. Details' drawer, where one is drawn, stands `details` px wide at the
 *  row's right end, the window's whole height, while it is shown, and is 0 by 0 while it is
 *  `hidden`, as a browser lays it out (`margin/Margin.tsx`). Stubbed on Element, the prototype
 *  that owns the method. Answers the restore. */
function layOutRow(room: number, details = 0): () => void {
  const boxes = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this.matches(`aside[${DETAILS_ATTRIBUTE}]`)) {
      return this instanceof HTMLElement && this.hidden
        ? new DOMRect()
        : new DOMRect(room - details, 0, details, 900);
    }
    if (this.matches(`[${FILTER_ROW_ATTRIBUTE}]`)) return new DOMRect(0, 0, room, 35);
    if (this.matches(`[${ROW_MORE_ATTRIBUTE}]`)) return new DOMRect(0, 0, MORE_WIDTH, 35);
    const name = this.getAttribute(ROW_CONTROL_ATTRIBUTE);
    if (name === null) return new DOMRect();
    const open = name === "filter" && this.querySelector("input") !== null;
    return new DOMRect(0, 0, open ? BOX_WIDTH : (ROW_WIDTHS[name] ?? TOGGLE_WIDTH), 35);
  });
  return () => boxes.mockRestore();
}

/** Where the view row draws its controls from 1280 px, by the name each carries for the fit: the
 *  controls on the row and those in More, each in the row's order, and More itself. */
interface RowPlaces {
  readonly inMore: readonly string[];
  readonly more: "drawn" | "mounted, not drawn" | "missing";
  readonly onRow: readonly string[];
}

/** `RowPlaces` of the row `container` draws. The unit DOM applies no class, so a control in More,
 *  which `IN_MORE`'s classes hide in a browser, and More where nothing is in it, are read by those
 *  classes. */
function rowPlaces(container: HTMLElement): RowPlaces {
  const hidden = (element: Element) =>
    IN_MORE.split(" ").every((name) => element.classList.contains(name));
  const named = (element: Element) => element.getAttribute(ROW_CONTROL_ATTRIBUTE) ?? "";
  const controls = [...container.querySelectorAll(`[${ROW_CONTROL_ATTRIBUTE}]`)];
  const more = container.querySelector(`[${ROW_MORE_ATTRIBUTE}]`);
  return {
    inMore: controls.filter(hidden).map(named),
    more: more === null ? "missing" : hidden(more) ? "mounted, not drawn" : "drawn",
    onRow: controls.filter((control) => !hidden(control)).map(named),
  };
}

/** More, the view row's menu button at its end from 1280 px. */
function moreControl(): HTMLElement {
  return screen.getByRole("button", { name: CONTROL_LABELS.more });
}

/** Details' drawer as the shell draws it on the new page (`margin/Margin.tsx`): an `aside` drawn
 *  over the page at the window's right edge, `hidden` while it is shut, under the drawer the shell
 *  holds open or shut (`margin-slot.tsx`), around `children`. */
function DetailsOver({ children, open }: { children: ReactNode; open: boolean }): ReactNode {
  return (
    <MarginSlotProvider drawer={{ open, setOpen: () => undefined, setPage: () => undefined }}>
      {children}
      <aside aria-label="Details" hidden={!open} {...{ [DETAILS_ATTRIBUTE]: "" }} />
    </MarginSlotProvider>
  );
}

// Part N's R4: "a press lands on the control under it". Details is drawn over the page at its
// right edge, not beside it, so the row is as wide with it open as shut: while it is open the
// row's room ends where Details begins, the controls that would stand under it move into More,
// and the row keeps its end clear, so More stands left of the drawer. Shut, they come back. The
// row is laid out 900 px across, where the eight toggles fit beside More and the version control
// and Filter do not; Details, 200 px wide, leaves it 700 px.
test("with Details open over the row's end, the controls under it move into More, and come back as it shuts", () => {
  const sizes = installResizeObserver();
  const restoreLayout = layOutRow(900, 200);
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const drawn = (open: boolean): ReactNode => (
    <MemoryRouter initialEntries={[presetPath("CORE-1", "spec")]}>
      <DetailsOver open={open}>
        <IssuePresets
          active="spec"
          filter=""
          issueKey="CORE-1"
          onFilterChange={() => undefined}
          signals={SIGNALS}
          toolbar={<span>the version control</span>}
        />
      </DetailsOver>
    </MemoryRouter>
  );
  const view = render(drawn(false));
  const row = () => view.container.querySelector<HTMLElement>(`[${FILTER_ROW_ATTRIBUTE}]`);
  const drawer = () => {
    const aside = view.container.querySelector(`aside[${DETAILS_ATTRIBUTE}]`);
    if (aside === null) throw new Error("Details' drawer is not drawn");
    return aside;
  };
  try {
    // A browser calls the row's observer back for the drawer each time it opens or shuts: the
    // unit DOM's stub calls back the observers of the drawer alone, by hand, so the row is read
    // only where it observes the drawer.
    sizes.resize(drawer());
    const shut: RowPlaces = {
      inMore: ["version", "filter"],
      more: "drawn",
      onRow: [...PRESET_ORDER],
    };
    expect(rowPlaces(view.container), "with Details shut").toEqual(shut);
    view.rerender(drawn(true));
    sizes.resize(drawer());
    expect(rowPlaces(view.container), "with Details open over the row's end").toEqual({
      inMore: ["threads", "documents", "version", "filter"],
      more: "drawn",
      onRow: PRESET_ORDER.slice(0, -2),
    });
    expect(row()?.style.paddingRight, "the row draws its end under Details").toBe("200px");
    view.rerender(drawn(false));
    sizes.resize(drawer());
    expect(rowPlaces(view.container), "with Details shut again").toEqual(shut);
    expect(row()?.style.paddingRight, "the row keeps an end clear with Details shut").toBe("");
  } finally {
    view.unmount();
    restoreMatchMedia();
    restoreLayout();
    sizes.restore();
  }
});

// Part N's R4 under root R2's rule: from 1280 px the controls that do not fit move into More, and
// each opens from More's menu as it does from the row - the version control its picker. Its item
// keeps the control on the row while its panel is open, so the panel opens from a drawn control,
// with the focus on it; when the panel shuts with the focus in it and the control goes back into
// More, the focus goes to More, since a control in More takes none. The row is laid out 900 px
// across (`layOutRow`), where the eight toggles fit beside More and the version control does not.
test("the version control in More's menu opens its picker", async () => {
  const user = userEvent.setup();
  const sizes = installResizeObserver();
  const restoreLayout = layOutRow(900);
  const row = drawPageRow(SPEC, { issue: VERSIONED_ISSUE });
  try {
    await screen.findByRole("button", { name: CONTROL_LABELS.version });
    sizes.resize();
    expect(rowPlaces(row.container)).toEqual({
      inMore: ["version", "filter"],
      more: "drawn",
      onRow: [...PRESET_ORDER],
    });
    await user.click(moreControl());
    await user.click(screen.getByRole("menuitem", { name: CONTROL_LABELS.version }));
    expect(screen.queryByRole("menu"), "Version left More's menu open").toBeNull();
    expect(
      rowPlaces(row.container).onRow,
      "the version control is not on the row while its panel is open"
    ).toContain("version");
    expectVersionPanel(true, "after Version in More's menu");
    expect(versionControl(), "Version left the focus off the version control").toHaveFocus();
    await user.click(versionPicker());
    expect(await screen.findByRole("listbox", { name: VERSION_LIST })).toBeInTheDocument();

    // The first Escape shuts the picker's list, the second the panel, with the focus in it.
    await user.keyboard("{Escape}");
    await user.keyboard("{Escape}");
    expectVersionPanel(false, "after the second Escape");
    expect(rowPlaces(row.container).inMore).toEqual(["version", "filter"]);
    expect(moreControl(), "the shut panel's control went into More with the focus").toHaveFocus();
  } finally {
    row.done();
    restoreLayout();
    sizes.restore();
  }
});

// Part N's R4: "Filter" in More's menu opens the words box with the caret in it, and the open box
// stands at the row's end before More: at 160 px it takes the room of Threads and Documents too,
// which go into More with the version control.
test("Filter in More's menu opens the words box with the caret in it, at the row's end before More", async () => {
  const user = userEvent.setup();
  const sizes = installResizeObserver();
  const restoreLayout = layOutRow(900);
  const row = drawPageRow(SPEC, { issue: VERSIONED_ISSUE });
  try {
    await screen.findByRole("button", { name: CONTROL_LABELS.version });
    sizes.resize();
    expect(rowPlaces(row.container).inMore).toEqual(["version", "filter"]);
    await user.click(moreControl());
    await user.click(screen.getByRole("menuitem", { name: CONTROL_LABELS.filter }));
    const box = row.container.querySelector(WORDS_BOX);
    expect(box, "Filter in More's menu drew no words box").not.toBeNull();
    expect(document.activeElement, "the words box does not hold the caret").toBe(box);
    // The open box widens Filter's control, which a browser calls the row's observer back for.
    sizes.resize();
    expect(rowPlaces(row.container)).toEqual({
      inMore: ["threads", "documents", "version"],
      more: "drawn",
      onRow: [...PRESET_ORDER.slice(0, -2), "filter"],
    });
  } finally {
    row.done();
    restoreLayout();
    sizes.restore();
  }
});

// `t f` (`useIssueKeymap.ts`) finds the words control by its mark and presses it, and a control in
// More stays mounted, so the chord opens the box from there too: pinned at the row's end before
// More, with the caret in it.
test("t f opens the words box from More, at the row's end before More, with the caret in it", async () => {
  const user = userEvent.setup();
  const sizes = installResizeObserver();
  const restoreLayout = layOutRow(900);
  const row = drawPageRow(SPEC, { issue: VERSIONED_ISSUE });
  try {
    await screen.findByRole("button", { name: CONTROL_LABELS.version });
    sizes.resize();
    expect(rowPlaces(row.container).inMore).toEqual(["version", "filter"]);
    await user.keyboard("tf");
    await waitFor(() =>
      expect(document.activeElement, "t f left the caret out of the words box").toBe(
        row.container.querySelector(WORDS_BOX)
      )
    );
    // The open box widens Filter's control, which a browser calls the row's observer back for.
    sizes.resize();
    expect(rowPlaces(row.container)).toEqual({
      inMore: ["threads", "documents", "version"],
      more: "drawn",
      onRow: [...PRESET_ORDER.slice(0, -2), "filter"],
    });
  } finally {
    row.done();
    restoreLayout();
    sizes.restore();
  }
});

// Part N's R4: Keys in More's menu opens the list of keys, as Keys does on the row, and a view's
// control there turns its view on at its address, as its toggle does: Documents, with the address
// it was pressed at for its list's way back (the location's `outline`). At 700 px six toggles fit
// beside More.
test("Keys and a view's control in More's menu open as they do from the row", async () => {
  const user = userEvent.setup();
  const sizes = installResizeObserver();
  const restoreLayout = layOutRow(700);
  const row = drawPageRow(SPEC, { issue: VERSIONED_ISSUE, keys: true });
  try {
    await screen.findByRole("button", { name: CONTROL_LABELS.version });
    sizes.resize();
    expect(rowPlaces(row.container).inMore).toEqual([
      "threads",
      "documents",
      "version",
      "filter",
      "keys",
    ]);
    await user.click(moreControl());
    await user.click(screen.getByRole("menuitem", { name: CONTROL_LABELS.keys }));
    expect(
      screen.queryByRole("dialog", { name: CONTROL_LABELS.keys }),
      "Keys in More's menu opened no list of keys"
    ).not.toBeNull();

    await user.click(moreControl());
    await user.click(moreItem("documents"));
    await waitFor(() => expect(where().textContent).toBe(DOCUMENTS));
    expect(JSON.parse(where().dataset.state ?? "null")).toEqual({ outline: SPEC });
    expect(toggle("documents"), "Documents in More's menu left Documents off").toHaveAttribute(
      "aria-pressed",
      "true"
    );
  } finally {
    row.done();
    restoreLayout();
    sizes.restore();
  }
});

// More is a WAI-ARIA menu button with its own keys (root R11): Enter, Space, Down and Up open its
// menu with the focus on its first item, and Escape shuts it and gives the focus back to More. At
// 700 px Threads and Documents are in More.
test("More's Enter, Space, Down and Up open its menu on its first item, and Escape shuts it and gives the focus back to More", async () => {
  const user = userEvent.setup();
  const sizes = installResizeObserver();
  const restoreLayout = layOutRow(700);
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const view = render(
    <MemoryRouter initialEntries={[presetPath("CORE-1", "spec")]}>
      <IssuePresets active="spec" issueKey="CORE-1" signals={SIGNALS} />
    </MemoryRouter>
  );
  try {
    sizes.resize();
    const more = moreControl();
    for (const key of ["{Enter}", " ", "{ArrowDown}", "{ArrowUp}"]) {
      more.focus();
      await user.keyboard(key);
      expect(screen.queryByRole("menu"), `${key} did not open More's menu`).not.toBeNull();
      expect(document.activeElement, `${key} left the focus off More's first item`).toBe(
        moreItem("threads")
      );
      await user.keyboard("{Escape}");
      expect(screen.queryByRole("menu"), "Escape did not shut More's menu").toBeNull();
      expect(document.activeElement, "Escape left the focus off More").toBe(more);
    }
  } finally {
    view.unmount();
    restoreMatchMedia();
    restoreLayout();
    sizes.restore();
  }
});

// More's menu holds its controls in the row's order, and its keys walk them: Up and Down one at a
// time, wrapping, and Home and End to its ends. At 600 px Decisions, Threads and Documents are in
// More.
test("the arrow keys, Home and End walk More's menu in the row's order, wrapping", async () => {
  const user = userEvent.setup();
  const sizes = installResizeObserver();
  const restoreLayout = layOutRow(600);
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const view = render(
    <MemoryRouter initialEntries={[presetPath("CORE-1", "spec")]}>
      <IssuePresets active="spec" issueKey="CORE-1" signals={SIGNALS} />
    </MemoryRouter>
  );
  try {
    sizes.resize();
    moreControl().focus();
    await user.keyboard("{Enter}");
    expect(
      within(screen.getByRole("menu")).getAllByRole("menuitem"),
      "More's menu is not in the row's order"
    ).toEqual([moreItem("decisions"), moreItem("threads"), moreItem("documents")]);
    for (const [key, to] of [
      ["{ArrowDown}", "threads"],
      ["{ArrowDown}", "documents"],
      ["{ArrowDown}", "decisions"],
      ["{ArrowUp}", "documents"],
      ["{Home}", "decisions"],
      ["{End}", "documents"],
      ["{ArrowUp}", "threads"],
    ] as const) {
      await user.keyboard(key);
      expect(document.activeElement, `${key} did not move to ${PRESET_NAMES[to]}`).toBe(
        moreItem(to)
      );
    }
  } finally {
    view.unmount();
    restoreMatchMedia();
    restoreLayout();
    sizes.restore();
  }
});

// The active control can be in More: then More is drawn as the active control is - ink, semibold
// and the rule under it - and its item is current. The toolbar's one tab stop is then the row's
// first toggle, and its arrow keys walk only the toggles drawn on the row. At 700 px Threads and
// Documents are in More, and Documents is on.
test("the active view in More draws More as the active control and its item current, and the toolbar walks the toggles drawn", async () => {
  const user = userEvent.setup();
  const sizes = installResizeObserver();
  const restoreLayout = layOutRow(700);
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const view = render(
    <MemoryRouter initialEntries={[DOCUMENTS]}>
      <IssuePresets active="documents" issueKey="CORE-1" signals={SIGNALS} />
    </MemoryRouter>
  );
  try {
    sizes.resize();
    expect(moreControl(), "More is not drawn as the active control").toHaveClass(
      `font-semibold ${pageInkText} ${pageInkBorder}`
    );
    await user.click(moreControl());
    expect(moreItem("documents"), "More's menu does not mark the view that is on").toHaveAttribute(
      "aria-current",
      "page"
    );
    await user.keyboard("{Escape}");

    expect(
      within(screen.getByRole("toolbar"))
        .getAllByRole("button")
        .filter((button) => button.tabIndex === 0),
      "the toolbar's tab stop is not its first toggle"
    ).toEqual([toggle("dashboard")]);
    // Escape left the focus on More, and Shift+Tab goes back from it to the toolbar's tab stop.
    await user.tab({ shift: true });
    expect(document.activeElement, "Shift+Tab from More did not reach the first toggle").toBe(
      toggle("dashboard")
    );
    for (const [key, to] of [
      ["{End}", "decisions"],
      ["{ArrowRight}", "dashboard"],
      ["{ArrowLeft}", "decisions"],
    ] as const) {
      await user.keyboard(key);
      expect(document.activeElement, `${key} did not move to ${PRESET_NAMES[to]}`).toBe(toggle(to));
    }
  } finally {
    view.unmount();
    restoreMatchMedia();
    restoreLayout();
    sizes.restore();
  }
});

// Where nothing is laid out (the unit DOM, with no `ResizeObserver` notification and every width
// 0), every control fits: each is drawn on the row and no More is drawn. More stays mounted where
// nothing is in it, drawn to take no room, so its width is known before a control moves into it.
test("with nothing laid out every control is drawn on the row and no More is drawn", async () => {
  const row = drawPageRow(SPEC, { issue: VERSIONED_ISSUE, keys: true });
  try {
    await screen.findByRole("button", { name: CONTROL_LABELS.version });
    expect(rowPlaces(row.container)).toEqual({
      inMore: [],
      more: "mounted, not drawn",
      onRow: [...PRESET_ORDER, "version", "filter", "keys"],
    });
  } finally {
    row.done();
  }
});
// Each view's control on the row, each item of More's menu, the one control below 1024 px and
// each entry of its menu draw their name and at most one count, with no signal words and no
// reserved width.
test("each view's control, each item of More's menu, the one control below 1024 px and each entry of its menu draws its name and its count and no words", async () => {
  const user = userEvent.setup();
  const fullSignals: Readonly<Record<Filter, PresetSignal>> = {
    decisions: { count: 6, flag: { count: 3, word: "to_review" } },
    plan: { count: 5, unit: "steps" },
    spec: { count: 21 },
    verification: { count: 4, flag: { count: 1, word: "failing" } },
  };
  const threadsSignal: PresetSignal = { count: 2, unit: "new_replies" };
  const expectedCount = (preset: Preset): string | undefined =>
    isFilter(preset)
      ? String(fullSignals[preset].count)
      : preset === "threads"
        ? String(threadsSignal.count)
        : undefined;
  const signalWords = Object.values(FILTER_SIGNAL_WORDS);

  // On the row from 1280 px up.
  const restoreDesktop = stubViewport(DESKTOP_WIDTH);
  const desktop = render(
    <MemoryRouter initialEntries={[presetPath("CORE-1", "verification")]}>
      <IssuePresets
        active="verification"
        issueKey="CORE-1"
        signals={fullSignals}
        threads={threadsSignal}
      />
    </MemoryRouter>
  );
  try {
    const toolbar = screen.getByRole("toolbar");
    for (const word of signalWords) {
      expect(toolbar.textContent, `the toolbar drew "${word}"`).not.toContain(word);
    }
    expect(toolbar.querySelector("[data-preset-flag]"), "a toggle drew a flag").toBeNull();
    for (const preset of PRESET_ORDER) {
      const count = expectedCount(preset);
      const button = toggle(preset);
      const control = button.parentElement ?? button;
      expect(
        button,
        `${PRESET_NAMES[preset]}'s accessible description`
      ).toHaveAccessibleDescription(count ?? "");
      const room = signalRoom(control);
      if (count === undefined) {
        expect(room, `${PRESET_NAMES[preset]} drew a signal`).toBeNull();
        expect(
          control.querySelector("label"),
          `${PRESET_NAMES[preset]} drew an empty label`
        ).toBeNull();
      } else {
        expect(room?.words, `${PRESET_NAMES[preset]} drew words beside its count`).toBe(count);
        expect(room?.className, `${PRESET_NAMES[preset]} reserved width`).not.toMatch(
          /(^| )min-w-\[/
        );
      }
    }
  } finally {
    desktop.unmount();
    restoreDesktop();
  }

  // In More's menu when Verification, Plan, Decisions, Threads and Documents move into More.
  const sizes = installResizeObserver();
  const restoreMoreLayout = layOutRow(400);
  const restoreMoreViewport = stubViewport(DESKTOP_WIDTH);
  const withMore = render(
    <MemoryRouter initialEntries={[presetPath("CORE-1", "decisions")]}>
      <IssuePresets
        active="decisions"
        issueKey="CORE-1"
        signals={fullSignals}
        threads={threadsSignal}
      />
    </MemoryRouter>
  );
  try {
    sizes.resize();
    await user.click(moreControl());
    const menu = screen.getByRole("menu");
    for (const word of signalWords) {
      expect(menu.textContent, `More's menu drew "${word}"`).not.toContain(word);
    }
    expect(menu.querySelector("[data-preset-flag]"), "More's menu drew a flag").toBeNull();
    for (const preset of ["verification", "plan", "decisions", "threads", "documents"] as const) {
      const count = expectedCount(preset);
      const item = within(menu).getByRole("menuitem", {
        name: count === undefined ? PRESET_NAMES[preset] : `${PRESET_NAMES[preset]} ${count}`,
      });
      const room = signalRoom(item);
      if (count === undefined) {
        expect(room, `More's ${PRESET_NAMES[preset]} drew a signal`).toBeNull();
      } else {
        expect(room?.words, `More's ${PRESET_NAMES[preset]} drew words beside its count`).toBe(
          count
        );
        expect(room?.className, `More's ${PRESET_NAMES[preset]} reserved width`).not.toMatch(
          /(^| )min-w-\[/
        );
      }
    }
  } finally {
    withMore.unmount();
    restoreMoreViewport();
    restoreMoreLayout();
    sizes.restore();
  }

  // The one control below 1024 px (its own button for each view with words, and each entry of its
  // menu).
  const restorePhone = stubViewport(PHONE_WIDTH);
  try {
    for (const active of ["verification", "plan", "decisions", "threads", "dashboard"] as const) {
      const view = render(
        <MemoryRouter initialEntries={[presetPath("CORE-1", active)]}>
          <IssuePresets
            active={active}
            issueKey="CORE-1"
            signals={fullSignals}
            threads={threadsSignal}
          />
        </MemoryRouter>
      );
      try {
        const activeCount = expectedCount(active);
        const chooser = screen.getByRole("button", {
          name:
            activeCount === undefined
              ? PRESET_NAMES[active]
              : `${PRESET_NAMES[active]} ${activeCount}`,
        });
        for (const word of signalWords) {
          expect(
            chooser.textContent,
            `the one control on ${PRESET_NAMES[active]} drew "${word}"`
          ).not.toContain(word);
        }
        expect(
          chooser.querySelector("[data-preset-flag]"),
          `the one control on ${PRESET_NAMES[active]} drew a flag`
        ).toBeNull();
        const activeRoom = signalRoom(chooser);
        if (activeCount === undefined) {
          expect(activeRoom, `the one control on ${PRESET_NAMES[active]} drew a signal`).toBeNull();
        } else {
          expect(
            activeRoom?.words,
            `the one control on ${PRESET_NAMES[active]} drew words beside its count`
          ).toBe(activeCount);
          expect(
            activeRoom?.className,
            `the one control on ${PRESET_NAMES[active]} reserved width`
          ).not.toMatch(/(^| )min-w-\[/);
        }
        if (active !== "verification") continue;
        await user.click(chooser);
        // The shared display menu's panel, drawn in the document's body (`DisplayMenu`).
        const menu = screen.getByRole("dialog", { name: CONTROL_LABELS.presets });
        for (const word of signalWords) {
          expect(menu.textContent, `the one control's menu drew "${word}"`).not.toContain(word);
        }
        expect(
          menu.querySelector("[data-preset-flag]"),
          "the one control's menu drew a flag"
        ).toBeNull();
        for (const preset of PRESET_ORDER) {
          const count = expectedCount(preset);
          // The choice's row, its label, which draws its words and its signal.
          const item = menuChoice(
            count === undefined ? PRESET_NAMES[preset] : `${PRESET_NAMES[preset]} ${count}`
          );
          const room = signalRoom(item);
          if (count === undefined) {
            expect(room, `the menu's ${PRESET_NAMES[preset]} drew a signal`).toBeNull();
          } else {
            expect(
              room?.words,
              `the menu's ${PRESET_NAMES[preset]} drew words beside its count`
            ).toBe(count);
            expect(
              room?.className,
              `the menu's ${PRESET_NAMES[preset]} reserved width`
            ).not.toMatch(/(^| )min-w-\[/);
          }
        }
      } finally {
        view.unmount();
      }
    }
  } finally {
    restorePhone();
  }
});
