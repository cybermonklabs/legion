import { expect, test } from "bun:test";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";

import { pressAsInputMethod } from "../__tests__/input-method-keys";
import { capitalClasses } from "../__tests__/sentence-case";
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

test("a section's heading shows its words as written, not in capitals", async () => {
  const user = userEvent.setup();
  const view = render(<Host sections={[SORT, SHOW]} />);
  try {
    await user.click(screen.getByRole("button", { name: "View" }));
    const legends = [...screen.getByRole("dialog", { name: "View" }).querySelectorAll("legend")];
    expect(legends.map((legend) => legend.textContent)).toEqual(["Sort by", "Show"]);
    for (const legend of legends) {
      expect(capitalClasses(legend), `${legend.textContent}'s capitals`).toEqual([]);
    }
  } finally {
    view.unmount();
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

    expect(screen.getByRole("dialog", { name: "View" })).toBeTruthy();
    await user.click(screen.getByRole("radio", { name: "Dismissed" }));
    expect(shows).toEqual(["dismissed"]);
    expect(sorts).toEqual(["newest"]);
  } finally {
    view.unmount();
  }
});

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
