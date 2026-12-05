import { beforeAll, expect, spyOn, test } from "bun:test";
import { act, type RenderResult, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { pressAsInputMethod } from "../../__tests__/input-method-keys";
import { DESKTOP_WIDTH, PHONE_WIDTH, stubViewport } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { useDialog } from "../shell/useDialog";
import { IssuePresets } from "./IssuePresets";
import { presetPath } from "./issue-address";
import { CONTROL_LABELS, PRESET_NAMES, PRESET_ORDER, type Preset } from "./page-words";
import type { Filter, PresetSignal } from "./presets";
import { STAGE_VIEW_ATTRIBUTE } from "./tree-focus";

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

/** The stage the page draws its view in, by its mark (`STAGE_VIEW_ATTRIBUTE`), holding one row:
 *  the outline's, a row in the body's own mark (`data-issue-body`), at each address of
 *  `outlineAt`, and a view's at every other. Each view is drawn anew for its address, as the
 *  stage draws each, so the commit that draws another address takes its row out; the outline
 *  stays drawn from one address of `outlineAt` to another. */
function StandInStage({ outlineAt }: { outlineAt: readonly string[] }): ReactNode {
  const { pathname } = useLocation();
  const outline = outlineAt.includes(pathname);
  return (
    <div
      className="contents"
      key={outline ? "outline" : pathname}
      {...{ [STAGE_VIEW_ATTRIBUTE]: "" }}
    >
      {outline ? (
        <div data-issue-body="">
          <button type="button">a row of the outline</button>
        </div>
      ) : (
        <button type="button">a row of the view</button>
      )}
    </div>
  );
}

/** Where the focus stood as the row moved to each address: read as that address is first
 *  rendered, before the commit that draws it takes out what the stage drew. */
function FocusAsAddressDraws({ seen }: { seen: Map<string, Element | null> }): ReactNode {
  const { pathname } = useLocation();
  if (!seen.has(pathname)) seen.set(pathname, document.activeElement);
  return null;
}

/** The row at `address` with `active` on, between the page's header and its Contents pane, each
 *  with a control of its own, and over the stage (`StandInStage`). */
function drawPage(
  address: string,
  active: Preset,
  outlineAt: readonly string[],
  seen: Map<string, Element | null>
): RenderResult {
  return render(
    <MemoryRouter initialEntries={[address]}>
      <header>
        <button type="button">Approve</button>
      </header>
      <IssuePresets active={active} issueKey="CORE-1" signals={SIGNALS} />
      <aside>
        <button type="button">an entry of Contents</button>
      </aside>
      <StandInStage outlineAt={outlineAt} />
      <FocusAsAddressDraws seen={seen} />
      <Address />
    </MemoryRouter>
  );
}

/** Presses `control` by the pointer, and fails where its mousedown moved the focus off `held`
 *  (decision 93). */
async function pointerPress(user: UserEvent, control: HTMLElement, held: Element): Promise<void> {
  await user.pointer({ keys: "[MouseLeft>]", target: control });
  expect(document.activeElement, "the press's mousedown moved the focus").toBe(held);
  await user.pointer({ keys: "[/MouseLeft]", target: control });
}

// A press of a view control by the pointer leaves the focus where it is (decision 93), so where
// it stands on a row of what the stage draws, the commit that draws the view pressed took a
// focused element out, and Chromium brought style and layout up to date inside that removal
// (dispatch://INFRA-6968/comment/fd26e606-661d-4bc4-bf6f-3d099d4d8dd9). Its click takes the focus
// off that row, onto the page's body, before it moves to the view's address: from a view to
// another, and from the outline to a view, which the stage draws in the outline's place.
test.each([
  { active: "decisions", outlineAt: [], pressed: "threads", row: "a row of the view" },
  {
    active: "conversation",
    outlineAt: [presetPath("CORE-1", "conversation")],
    pressed: "spec",
    row: "a row of the outline",
  },
] as const)(
  "a pointer press of $pressed from $active takes the focus off $row, onto the page's body, before it moves to that view's address",
  async ({ active, outlineAt, pressed, row }) => {
    const user = userEvent.setup();
    const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
    const seen = new Map<string, Element | null>();
    const view = drawPage(presetPath("CORE-1", active), active, outlineAt, seen);
    try {
      const held = screen.getByRole("button", { name: row });
      held.focus();
      await pointerPress(user, screen.getByRole("button", { name: PRESET_NAMES[pressed] }), held);
      const to = presetPath("CORE-1", pressed);
      expect(screen.getByRole("status", { name: "address" }).textContent).toBe(to);
      expect(seen.get(to), "the focus was off the page's body as the press moved").toBe(
        document.body
      );
      expect(document.activeElement).toBe(document.body);
    } finally {
      view.unmount();
      restoreMatchMedia();
    }
  }
);

// A press made from the keyboard on the view control itself, Enter or Space, keeps the focus on
// that control: no row of the view the press leaves holds it.
test.each([
  ["Enter", "{Enter}"],
  ["Space", " "],
])("a press of a view control by %s keeps the focus on the control", async (_key, key) => {
  const user = userEvent.setup();
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const seen = new Map<string, Element | null>();
  const view = drawPage(presetPath("CORE-1", "decisions"), "decisions", [], seen);
  try {
    const threads = screen.getByRole("button", { name: PRESET_NAMES.threads });
    act(() => threads.focus());
    await user.keyboard(key);
    const to = presetPath("CORE-1", "threads");
    expect(screen.getByRole("status", { name: "address" }).textContent).toBe(to);
    expect(seen.get(to), "the focus was off the control as the press moved").toBe(threads);
    expect(document.activeElement).toBe(threads);
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

// A press of a view control by the pointer leaves a focus outside the view it leaves where it is:
// in the page's header, and in the Contents pane.
test.each([
  ["the header", "Approve"],
  ["the Contents pane", "an entry of Contents"],
])(
  "a pointer press of a view control with the focus in %s leaves it there",
  async (_where, name) => {
    const user = userEvent.setup();
    const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
    const seen = new Map<string, Element | null>();
    const view = drawPage(presetPath("CORE-1", "decisions"), "decisions", [], seen);
    try {
      const held = screen.getByRole("button", { name });
      held.focus();
      await pointerPress(user, screen.getByRole("button", { name: PRESET_NAMES.threads }), held);
      const to = presetPath("CORE-1", "threads");
      expect(screen.getByRole("status", { name: "address" }).textContent).toBe(to);
      expect(seen.get(to), "the focus left its place as the press moved").toBe(held);
      expect(document.activeElement).toBe(held);
    } finally {
      view.unmount();
      restoreMatchMedia();
    }
  }
);

// A press that goes to Conversation where the stage draws the outline keeps that outline, so it
// takes no row out and leaves the focus on the outline's row: the view that is on pressed at its
// address naming a node beside it, which the stage draws the outline for.
test("a pointer press that keeps the outline the stage draws leaves the focus on the outline's row", async () => {
  const user = userEvent.setup();
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const seen = new Map<string, Element | null>();
  const spec = presetPath("CORE-1", "spec");
  const conversation = presetPath("CORE-1", "conversation");
  const view = drawPage(`${spec}#b-r1`, "spec", [spec, conversation], seen);
  try {
    const row = screen.getByRole("button", { name: "a row of the outline" });
    row.focus();
    await pointerPress(user, screen.getByRole("button", { name: PRESET_NAMES.spec }), row);
    expect(screen.getByRole("status", { name: "address" }).textContent).toBe(conversation);
    expect(seen.get(conversation), "the focus left the outline's row as the press moved").toBe(row);
    expect(document.activeElement).toBe(row);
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

// Each view control draws its name and its count and nothing more (root R2, version 194): the
// words a view adds to its count stand in that view's own header, and a control holds no room or
// label for a count it has not got. Before the counts arrive every control is its name alone, as
// wide as its name; once they have each filter's control is its name and its number, and so is
// Threads' where it has a count, whatever words its view adds to it. From 1280 px the count
// describes its toggle, so no toggle's name changes as it arrives; below 1280 px the one control
// and each item of its menu are named by the count beside their name (WCAG 2.5.3), so each is
// named by its view's name alone before it and by that name first after it. The case draws the
// row of seven at 1440 px (`DESKTOP_WIDTH`) and the one control and its menu at 390 px
// (`PHONE_WIDTH`).
test.each([DESKTOP_WIDTH, PHONE_WIDTH])(
  "each view control draws its name alone until the counts arrive, then its name and its count and nothing more, with no label held for a count that is not there (width %i)",
  async (width) => {
    const user = userEvent.setup();
    const restoreMatchMedia = stubViewport(width);
    const threads: PresetSignal = { count: 3 };
    const drawn = (counted: boolean): ReactNode => (
      <MemoryRouter initialEntries={[presetPath("CORE-1", "spec")]}>
        <IssuePresets
          active="spec"
          issueKey="CORE-1"
          signals={counted ? SIGNALS : undefined}
          threads={counted ? threads : undefined}
        />
      </MemoryRouter>
    );
    const view = render(drawn(false));
    try {
      const row = width === DESKTOP_WIDTH;
      if (!row) await user.click(screen.getByRole("button", { name: PRESET_NAMES.spec }));
      // What each control draws, by the view it is drawn for: the row's seven toggles, each read
      // in the box it stands in with the label beside it, or the one control, which draws the
      // view that is on, and each item of its menu.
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
      /** The words a control draws, with no space between them: a choice of the menu draws a
       *  space between its name and its count (`DisplayMenu`'s `detail`), a toggle and the one
       *  control none. */
      const wordsOf = (control: Element): string => (control.textContent ?? "").replace(/\s/g, "");
      for (const [what, preset, control] of controls((preset) => PRESET_NAMES[preset])) {
        expect(wordsOf(control), `${what} draws more than its name before the counts arrive`).toBe(
          PRESET_NAMES[preset]
        );
      }
      // The menu is drawn in the document's body, outside the row's container, and each of its
      // choices is the shared menu's label around its radio (`DisplayMenu`): the row holds no
      // label and no count, and the menu no count.
      expect(
        view.container.querySelector("label, [data-preset-count]"),
        "a control holds a label or a count before the counts arrive"
      ).toBeNull();
      expect(
        view.baseElement.querySelector("[data-preset-count]"),
        "the menu draws a count before the counts arrive"
      ).toBeNull();

      view.rerender(drawn(true));
      const counts: Readonly<Partial<Record<Preset, number>>> = {
        decisions: SIGNALS.decisions.count,
        plan: SIGNALS.plan.count,
        spec: SIGNALS.spec.count,
        threads: threads.count,
        verification: SIGNALS.verification.count,
      };
      // From 1280 px each toggle is named by its view's name alone after the counts as before
      // them; below 1280 px each control is named by its view's name first, then its count.
      for (const [what, preset, control] of controls((preset) =>
        row ? PRESET_NAMES[preset] : new RegExp(`^${PRESET_NAMES[preset]}\\b`)
      )) {
        expect(
          wordsOf(control),
          `${what} draws other than its name and its count once the counts arrive`
        ).toBe(`${PRESET_NAMES[preset]}${counts[preset] ?? ""}`);
      }
      expect(
        view.baseElement.querySelectorAll("[data-preset-count]").length,
        "a control other than the five that have a count draws one"
      ).toBe(row ? 5 : 1 + 5);
      if (row) {
        expect(
          view.container.querySelectorAll("label").length,
          "a control with no count holds a label"
        ).toBe(5);
        expect(
          screen.getByRole("button", { name: PRESET_NAMES.spec, pressed: true }),
          "Spec's count does not describe its toggle"
        ).toHaveAccessibleDescription(String(SIGNALS.spec.count));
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

// The view row's fit (design part 5) at 280 px on Conversation, whose one control draws no
// count: Filter takes its icon form first, then the Outline control its icon, one at a time, since
// no part of the row is the view control (it is its name and its count, and gives way to
// nothing). The row is read again after each draw that changed what gave way. The widths are
// the design's by touch: a row of 252 px (280 px less the page's 14 px insets), the Outline
// control 96 px with its word and 36 px without, Conversation's one control 140 px, "Filter"
// 86 px and its icon 36 px; the stand-in observer reports each element once, as it is first
// watched.
test("at 280 px Conversation's row takes Filter's icon form, and then the Outline control's", async () => {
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
    if (element.matches('[data-testid="issue-presets"]')) return 140;
    const part = element.matches("[data-row-yields]")
      ? element
      : element.parentElement?.matches("[data-filter-row]") === true
        ? element.querySelector("[data-row-yields]")
        : null;
    const words = part?.textContent ?? "";
    switch (part?.getAttribute("data-row-yields")) {
      case "outline":
        return words.includes(CONTROL_LABELS.outline) ? 96 : 36;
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
    if (element.matches('[data-testid="issue-presets"]')) return 146;
    const part = element.matches("[data-row-yields]")
      ? element
      : element.parentElement?.matches("[data-filter-row]") === true
        ? element.querySelector("[data-row-yields]")
        : null;
    const words = part?.textContent ?? "";
    switch (part?.getAttribute("data-row-yields")) {
      case "outline":
        return 96;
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

// Until the page's reads have answered the view row draws its line and no control: the Outline
// control, the Filter control, Keys and every view control stand out of it (design part 5), so no
// control is found, pressed or moved before the counts that size it are known. The case draws it
// in both shapes, at 1440 px (`DESKTOP_WIDTH`) and 390 px (`PHONE_WIDTH`), held and then not.
test.each([DESKTOP_WIDTH, PHONE_WIDTH])(
  "a held row draws its line with no control at all, and every control once it is not held (width %i)",
  (width) => {
    const restoreMatchMedia = stubViewport(width);
    const drawn = (held: boolean): ReactNode => (
      <MemoryRouter initialEntries={[presetPath("CORE-1", "spec")]}>
        <IssuePresets
          active="spec"
          filter=""
          filterMenu={{ onFilterChange: () => {} }}
          held={held}
          issueKey="CORE-1"
          outline={() => <button type="button">{CONTROL_LABELS.outline}</button>}
          signals={SIGNALS}
        />
      </MemoryRouter>
    );
    const view = render(drawn(true));
    try {
      expect(
        view.container.querySelector("[data-filter-row]"),
        "a held row draws no line for the page to measure"
      ).not.toBeNull();
      expect(screen.queryAllByRole("button"), "a held row draws a control").toEqual([]);
      expect(view.container.textContent, "a held row draws words").toBe("");

      view.rerender(drawn(false));
      // Below 1280 px the view controls are the one control, which names the view that is on.
      for (const name of [
        CONTROL_LABELS.outline,
        ...(width === DESKTOP_WIDTH ? [PRESET_NAMES.dashboard] : []),
        PRESET_NAMES.spec,
        CONTROL_LABELS.filter,
      ]) {
        expect(
          screen.getAllByRole("button", { name: new RegExp(`^${name}\\b`) }).length,
          `a row that is not held draws no ${name} control`
        ).toBeGreaterThan(0);
      }
    } finally {
      view.unmount();
      restoreMatchMedia();
    }
  }
);
