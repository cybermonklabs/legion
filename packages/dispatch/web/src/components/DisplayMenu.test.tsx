import { expect, spyOn, test } from "bun:test";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";

import { pressAsInputMethod } from "../__tests__/input-method-keys";
import { CONTROL, controlIn } from "./control-names";
import { DisplayMenu, type DisplayMenuSection } from "./DisplayMenu";

const SORT: DisplayMenuSection = {
  id: "sort",
  label: "Sort by",
  onChange: () => undefined,
  options: [
    { label: "Newest first", value: "newest" },
    { label: "Urgency", value: "urgency" },
  ],
  value: "urgency",
};

const SHOW: DisplayMenuSection = {
  id: "show",
  label: "Show",
  onChange: () => undefined,
  options: [
    { label: "Inbox", value: "inbox" },
    { label: "Dismissed", value: "dismissed" },
  ],
  value: "inbox",
};

function Host({
  optionClassName,
  sections,
  triggerClassName,
}: {
  optionClassName?: string;
  sections: readonly DisplayMenuSection[];
  triggerClassName?: string;
}) {
  const [open, setOpen] = useState(false);
  return (
    <DisplayMenu
      label="View"
      onOpenChange={setOpen}
      open={open}
      optionClassName={optionClassName}
      sections={sections}
      triggerClassName={triggerClassName}
    />
  );
}

test("the panel is drawn only while the menu is open, under the trigger's own control name", async () => {
  const user = userEvent.setup();
  const view = render(<Host sections={[SORT]} />);
  try {
    const trigger = screen.getByRole("button", { name: "View" });
    expect(trigger).toHaveAttribute("data-control", "display-menu");
    // One name per control: the display menu is found by its own, not by the button it is built
    // from, so a row looking for a page's display menu cannot land on a column filter.
    expect(controlIn(document, CONTROL.panelTrigger)).toBeNull();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();

    await user.click(trigger);
    expect(screen.getByRole("dialog", { name: "View" })).toBeTruthy();
    expect(screen.getByRole("group", { name: "Sort by" })).toBeTruthy();

    await user.click(trigger);
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

// The trigger's look, the height of a choice's row and a section's heading are the host's to
// give: a trigger with a look of its own carries that class alone, in place of the trigger's own;
// a page that draws its list lines at heights of its own gives each row its height in place of
// the menu's 44 px (`min-h-11`); and a section with no heading - a lone choice that stands for
// every other - draws no `legend`, where a section with one draws it.
test("a host's trigger class and row height take the place of the menu's own, and only a section with a heading draws a legend", async () => {
  const user = userEvent.setup();
  const ALL: DisplayMenuSection = {
    id: "all",
    onChange: () => undefined,
    options: [{ label: "All", value: "all" }],
    value: "all",
  };
  const hosts = [
    { height: "min-h-11", host: <Host sections={[SORT, ALL]} />, look: undefined },
    {
      height: "h-8",
      host: <Host optionClassName="h-8" sections={[SORT, ALL]} triggerClassName="page-trigger" />,
      look: "page-trigger",
    },
  ];
  for (const { height, host, look } of hosts) {
    const view = render(host);
    try {
      const trigger = screen.getByRole("button", { name: "View" });
      if (look !== undefined) expect(trigger.className, "the host's trigger class").toBe(look);
      await user.click(trigger);
      const menu = screen.getByRole("dialog", { name: "View" });
      expect(
        [...menu.querySelectorAll("fieldset")].map(
          (section) => section.querySelector("legend")?.textContent ?? null
        ),
        "the sections' headings"
      ).toEqual(["Sort by", null]);
      for (const radio of within(menu).getAllByRole("radio")) {
        const row = radio.closest("label")?.className.split(/\s+/) ?? [];
        expect(
          row.filter((token) => /^(?:min-)?h-/.test(token)),
          `the height of ${radio.getAttribute("value")}'s row`
        ).toEqual([height]);
      }
    } finally {
      view.unmount();
    }
  }
});

test("in the bar's look the menu is quiet, and given an icon it draws it alone, its label still the name of the trigger and of the panel", () => {
  const view = render(
    <DisplayMenu
      appearance={{ kind: "bar", look: {} }}
      label="Group by"
      onOpenChange={() => undefined}
      open={false}
      sections={[SORT]}
    />
  );
  try {
    const quiet = screen.getByRole("button", { name: "Group by" });
    expect(quiet).toHaveTextContent("Group by");
    expect(quiet).toHaveClass("bg-transparent");
    expect(quiet).not.toHaveClass("border");
    view.rerender(
      <DisplayMenu
        appearance={{ kind: "bar", look: { icon: <svg aria-hidden="true" /> } }}
        label="Group by"
        onOpenChange={() => undefined}
        open
        sections={[SORT]}
      />
    );
    const trigger = screen.getByRole("button", { name: "Group by" });
    expect(trigger.textContent).toBe("");
    expect(trigger.querySelector("svg")).not.toBeNull();
    expect(screen.getByRole("dialog", { name: "Group by" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("a menu outside any bar keeps PanelTrigger's own look", () => {
  const view = render(<Host sections={[SORT]} />);
  try {
    const trigger = screen.getByRole("button", { name: "View" });
    expect(trigger).toHaveClass("border");
    expect(trigger).not.toHaveClass("bg-transparent");
  } finally {
    view.unmount();
  }
});

test("each section is a group of radios whose checked one is the section's value", async () => {
  const user = userEvent.setup();
  const view = render(<Host sections={[SORT, SHOW]} />);
  try {
    await user.click(screen.getByRole("button", { name: "View" }));

    const sort = within(screen.getByRole("group", { name: "Sort by" }));
    expect(sort.getByRole("radio", { name: "Urgency" })).toBeChecked();
    expect(sort.getByRole("radio", { name: "Newest first" })).not.toBeChecked();

    const show = within(screen.getByRole("group", { name: "Show" }));
    expect(show.getByRole("radio", { name: "Inbox" })).toBeChecked();
    expect(show.getByRole("radio", { name: "Dismissed" })).not.toBeChecked();

    // Two sections, two picks: choosing in one leaves the other's radio alone.
    expect(sort.getAllByRole("radio").length).toBe(2);
    expect(show.getAllByRole("radio").length).toBe(2);
  } finally {
    view.unmount();
  }
});

test("choosing an option calls that section's onChange with the option's value", async () => {
  const user = userEvent.setup();
  const sorts: string[] = [];
  const shows: string[] = [];
  const view = render(
    <Host
      sections={[
        { ...SORT, onChange: (value) => sorts.push(value) },
        { ...SHOW, onChange: (value) => shows.push(value) },
      ]}
    />
  );
  try {
    await user.click(screen.getByRole("button", { name: "View" }));
    await user.click(screen.getByRole("radio", { name: "Newest first" }));
    expect(sorts).toEqual(["newest"]);
    expect(shows).toEqual([]);

    // A choice leaves the panel open: a reader setting the order usually sets the next thing too.
    expect(screen.getByRole("dialog", { name: "View" })).toBeTruthy();
    await user.click(screen.getByRole("radio", { name: "Dismissed" }));
    expect(shows).toEqual(["dismissed"]);
    expect(sorts).toEqual(["newest"]);
  } finally {
    view.unmount();
  }
});

// A host that keeps the taken value, as a page keeps the view it is on.
function ChoosingHost({
  onChange,
  onChosenPress,
}: {
  onChange: (value: string) => void;
  onChosenPress?: (value: string) => void;
}) {
  const [open, setOpen] = useState(false);
  const [sort, setSort] = useState(SORT.value);
  return (
    <DisplayMenu
      closeOnChoice
      label="View"
      onOpenChange={setOpen}
      open={open}
      sections={[
        {
          ...SORT,
          onChange: (value) => {
            onChange(value);
            setSort(value);
          },
          onChosenPress,
          value: sort,
        },
      ]}
    />
  );
}

// A menu of one pick whose choices are places (`closeOnChoice`) opens with the focus on the
// choice that is taken, and a choice ends it: a press on another choice, or on the taken one,
// closes it with the focus back on the trigger.
test("a menu a choice ends opens on the taken choice, and a choice or a press of the taken one closes it with the focus on the trigger", async () => {
  const user = userEvent.setup();
  const sorts: string[] = [];
  const view = render(<ChoosingHost onChange={(value) => sorts.push(value)} />);
  try {
    const trigger = screen.getByRole("button", { name: "View" });
    await user.click(trigger);
    expect(
      screen.getByRole("radio", { name: "Urgency" }),
      "it opened off the taken choice"
    ).toHaveFocus();

    await user.click(screen.getByRole("radio", { name: "Newest first" }));
    expect(sorts).toEqual(["newest"]);
    expect(screen.queryByRole("dialog"), "a choice left the menu open").not.toBeInTheDocument();
    expect(trigger, "a choice left the focus off the trigger").toHaveFocus();

    await user.keyboard("{Enter}");
    const taken = screen.getByRole("radio", { name: "Newest first" });
    expect(taken, "it opened off the taken choice").toHaveFocus();
    await user.keyboard(" ");
    expect(sorts, "a press of the taken choice changed the value").toEqual(["newest"]);
    expect(
      screen.queryByRole("dialog"),
      "a press of the taken choice left the menu open"
    ).not.toBeInTheDocument();
    expect(trigger, "a press of the taken choice left the focus off the trigger").toHaveFocus();

    await user.keyboard("{Enter}");
    await user.keyboard("{ArrowUp}");
    expect(sorts, "Up did not choose another option").toEqual(["newest", "urgency"]);
    expect(screen.queryByRole("dialog"), "Up left the menu open").not.toBeInTheDocument();
    expect(trigger, "Up left the focus off the trigger").toHaveFocus();
  } finally {
    view.unmount();
  }
});

// What a host gives the trigger and the panel: a test id and hover words on the trigger, the words
// naming neither the trigger nor the menu; in a menu a choice ends, the place a choice hands the
// focus to after the menu closes (`focusAfterChoice`), while Escape still gives it back to the
// trigger; and the row around the trigger, which the menu stands clear of (`placeClearOf`).
test("a host's test id, hover words, place after a choice and row to stand clear of reach the trigger and the menu", async () => {
  const user = userEvent.setup();
  function Placed() {
    const [open, setOpen] = useState(false);
    const [sort, setSort] = useState(SORT.value);
    return (
      <div data-testid="row">
        <DisplayMenu
          closeOnChoice
          data-testid="sort-menu"
          focusAfterChoice={() => document.getElementById("after")?.focus()}
          label="View"
          onOpenChange={setOpen}
          open={open}
          placeClearOf={() => document.querySelector('[data-testid="row"]')}
          sections={[{ ...SORT, onChange: setSort, value: sort }]}
          triggerHint="How the list is ordered."
        />
        <input aria-label="After" id="after" />
      </div>
    );
  }
  const view = render(<Placed />);
  const trigger = screen.getByTestId("sort-menu");
  const row = screen.getByTestId("row");
  const rect = (top: number, bottom: number): DOMRect => ({
    bottom,
    height: bottom - top,
    left: 20,
    right: 120,
    toJSON: () => ({}),
    top,
    width: 100,
    x: 20,
    y: top,
  });
  // The trigger is 28 px tall in a row of 50, which ends 12 px under it.
  const boxes = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return this === trigger ? rect(100, 128) : this === row ? rect(90, 140) : rect(0, 0);
  });
  try {
    expect(screen.getByRole("button", { name: "View" }), "the hover words named the trigger").toBe(
      trigger
    );
    expect(trigger).toHaveAttribute("title", "How the list is ordered.");

    await user.click(trigger);
    expect(screen.getByRole("dialog", { name: "View" }).style.top, "the menu covered the row").toBe(
      "144px"
    );
    await user.keyboard("{Escape}");
    expect(trigger, "Escape left the focus off the trigger").toHaveFocus();

    await user.click(trigger);
    await user.click(screen.getByRole("radio", { name: "Newest first" }));
    expect(screen.queryByRole("dialog"), "a choice left the menu open").not.toBeInTheDocument();
    expect(
      screen.getByRole("textbox", { name: "After" }),
      "a choice left the focus off the host's place"
    ).toHaveFocus();
  } finally {
    boxes.mockRestore();
    view.unmount();
  }
});

// Where a choice ends the menu, Enter on a choice is a press on it, as on a menu button's item:
// on the taken one it presses that one, on another it chooses it, and either closes the menu
// with the focus back on the trigger. In any other menu Enter on a radio does nothing, so the
// Inbox's View menu keeps its keys.
test("in a menu a choice ends, Enter presses the focused choice and closes the menu on the trigger, and in any other menu it does nothing", async () => {
  const user = userEvent.setup();
  const sorts: string[] = [];
  const presses: string[] = [];
  const view = render(
    <ChoosingHost
      onChange={(value) => sorts.push(value)}
      onChosenPress={(value) => presses.push(value)}
    />
  );
  try {
    const trigger = screen.getByRole("button", { name: "View" });
    await user.click(trigger);
    await user.keyboard("{Enter}");
    expect(presses, "Enter on the taken choice did not press it").toEqual(["urgency"]);
    expect(sorts, "Enter on the taken choice changed the value").toEqual([]);
    expect(
      screen.queryByRole("dialog"),
      "Enter on the taken choice left the menu open"
    ).not.toBeInTheDocument();
    expect(trigger, "Enter on the taken choice left the focus off the trigger").toHaveFocus();

    await user.keyboard("{Enter}");
    act(() => screen.getByRole("radio", { name: "Newest first" }).focus());
    await user.keyboard("{Enter}");
    expect(sorts, "Enter on another choice did not choose it").toEqual(["newest"]);
    expect(presses).toEqual(["urgency"]);
    expect(
      screen.queryByRole("dialog"),
      "Enter on another choice left the menu open"
    ).not.toBeInTheDocument();
    expect(trigger, "Enter on another choice left the focus off the trigger").toHaveFocus();
  } finally {
    view.unmount();
  }

  const changed: string[] = [];
  const pressed: string[] = [];
  const plain = render(
    <Host
      sections={[
        {
          ...SORT,
          onChange: (value) => changed.push(value),
          onChosenPress: (value) => pressed.push(value),
        },
      ]}
    />
  );
  try {
    await user.click(screen.getByRole("button", { name: "View" }));
    for (const name of ["Urgency", "Newest first"]) {
      act(() => screen.getByRole("radio", { name }).focus());
      await user.keyboard("{Enter}");
    }
    expect(changed, "Enter chose in a menu a choice does not end").toEqual([]);
    expect(pressed, "Enter pressed in a menu a choice does not end").toEqual([]);
    expect(screen.getByRole("dialog", { name: "View" })).toBeTruthy();
  } finally {
    plain.unmount();
  }
});

// Where a choice ends the menu, Space on the taken choice is a press on it, as Enter is. A checked
// radio takes Space as no change, and Chromium and WebKit send no click for it, so the key itself
// presses the choice, here as it goes down with no click after it. It prevents the key's default,
// so letting it go sends no click where Firefox would send one: none on the choice, which would
// press it again, and none on the trigger the focus is back on, which would open the menu again.
// Space on another choice is the browser's own check, which chooses it.
test("in a menu a choice ends, Space on the taken choice presses it once and closes the menu on the trigger, and on another choice chooses it", async () => {
  const user = userEvent.setup();
  const sorts: string[] = [];
  const presses: string[] = [];
  const view = render(
    <ChoosingHost
      onChange={(value) => sorts.push(value)}
      onChosenPress={(value) => presses.push(value)}
    />
  );
  try {
    const trigger = screen.getByRole("button", { name: "View" });
    await user.click(trigger);
    expect(screen.getByRole("radio", { name: "Urgency" })).toHaveFocus();
    await user.keyboard("[Space>]");
    expect(presses, "Space on the taken choice did not press it").toEqual(["urgency"]);
    expect(
      screen.queryByRole("dialog"),
      "Space on the taken choice left the menu open"
    ).not.toBeInTheDocument();
    expect(trigger, "Space on the taken choice left the focus off the trigger").toHaveFocus();
    await user.keyboard("[/Space]");
    expect(
      screen.queryByRole("dialog"),
      "letting Space go opened the menu again"
    ).not.toBeInTheDocument();
    expect(sorts, "Space on the taken choice changed the value").toEqual([]);

    await user.keyboard("{Enter}");
    act(() => screen.getByRole("radio", { name: "Newest first" }).focus());
    await user.keyboard(" ");
    expect(sorts, "Space on another choice did not choose it").toEqual(["newest"]);
    expect(presses).toEqual(["urgency"]);
    expect(
      screen.queryByRole("dialog"),
      "Space on another choice left the menu open"
    ).not.toBeInTheDocument();
    expect(trigger, "Space on another choice left the focus off the trigger").toHaveFocus();
  } finally {
    view.unmount();
  }
});

// An input method's Enter confirms what it composes and its Space turns it into words, marked
// `isComposing`, or sent unmarked with keyCode 229 after the composition's end, as Safari sends
// it (WebKit bug 165004): on the taken choice of a menu a choice ends, each is the method's and
// presses nothing, and the plain key after it presses the choice and closes the menu.
test("in a menu a choice ends, an input method's Enter or Space on the taken choice presses nothing, and the plain key after it presses it", async () => {
  const user = userEvent.setup();
  const presses: string[] = [];
  const view = render(
    <ChoosingHost onChange={() => undefined} onChosenPress={(value) => presses.push(value)} />
  );
  try {
    const trigger = screen.getByRole("button", { name: "View" });
    for (const key of ["Enter", " "]) {
      const name = key === " " ? "Space" : key;
      const before = [...presses];
      await user.click(trigger);
      const taken = screen.getByRole("radio", { name: "Urgency" });
      expect(taken).toHaveFocus();
      expect(
        pressAsInputMethod(taken, key, {
          beforePlain: () => {
            expect(presses, `an input method's ${name} pressed the taken choice`).toEqual(before);
            expect(
              screen.queryByRole("dialog", { name: "View" }),
              `an input method's ${name} closed the menu`
            ).not.toBeNull();
          },
        })
      ).toEqual({ composing: true, plain: false, safari: true });
      expect(presses, `the plain ${name} did not press the taken choice`).toEqual([
        ...before,
        "urgency",
      ]);
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      expect(trigger, `the plain ${name} left the focus off the trigger`).toHaveFocus();
    }
  } finally {
    view.unmount();
  }
});

// A press on the choice that is taken changes nothing, so `onChange` hears nothing of it; a
// section that wants to hear it says so (`onChosenPress`). The panel stays open, as on any choice.
test("a press on the taken choice tells the section's onChosenPress and not its onChange", async () => {
  const user = userEvent.setup();
  const changed: string[] = [];
  const pressed: string[] = [];
  const view = render(
    <Host
      sections={[
        {
          ...SORT,
          onChange: (value) => changed.push(value),
          onChosenPress: (value) => pressed.push(value),
        },
      ]}
    />
  );
  try {
    await user.click(screen.getByRole("button", { name: "View" }));
    await user.click(screen.getByRole("radio", { name: "Urgency" }));
    expect(pressed).toEqual(["urgency"]);
    expect(changed).toEqual([]);

    await user.click(screen.getByRole("radio", { name: "Newest first" }));
    expect(changed).toEqual(["newest"]);
    expect(pressed, "a press on another choice was told as a press on the taken one").toEqual([
      "urgency",
    ]);
    expect(screen.getByRole("dialog", { name: "View" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

// What a choice draws after its words - a count with its noun and a coloured flag - is read with
// the words as the radio's name, words first.
test("a choice's detail is drawn after its words, and its radio is named by both", async () => {
  const user = userEvent.setup();
  const view = render(
    <Host
      sections={[
        {
          ...SORT,
          options: [
            {
              detail: (
                <span data-testid="detail">
                  3 · <span className="text-red-700">1 failing</span>
                </span>
              ),
              label: "Verification",
              value: "verification",
            },
            { label: "Plan", value: "plan" },
          ],
          value: "plan",
        },
      ]}
    />
  );
  try {
    await user.click(screen.getByRole("button", { name: "View" }));
    const radio = screen.getByRole("radio", { name: "Verification 3 · 1 failing" });
    expect(radio.closest("label")?.textContent).toBe("Verification 3 · 1 failing");
    expect(screen.getByRole("radio", { name: "Plan" })).toBeChecked();
  } finally {
    view.unmount();
  }
});
