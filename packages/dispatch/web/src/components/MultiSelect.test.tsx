import { afterEach, expect, spyOn, test } from "bun:test";
// biome-ignore lint/style/noRestrictedImports: the turn of a wheel and the press that moves no focus below are events user-event has no form for.
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useEffect, useRef, useState } from "react";

import { COMPOSING, KEY_CODE_229, pressInputMethodKey } from "../__tests__/input-method-keys";
import { panelOf, pickNamed } from "../__tests__/list-picks";
import { installResizeObserver } from "../__tests__/scroll-box";
import { NoTooltips } from "../features/issue-page/NoTooltips";
import { useKeymap } from "../hooks/keymap";
import { ChoiceRows } from "./field-list";
import { causedByReader } from "./focus-place";
import { KeymapProvider } from "./KeymapProvider";
import { type ListMarks, MultiSelect } from "./MultiSelect";

afterEach(cleanup);

function Host({
  error = null,
  onCreate,
  options,
  pickedFirst = false,
}: {
  error?: string | null;
  onCreate?: (value: string) => void;
  options: string[];
  pickedFirst?: boolean;
}) {
  const [open, setOpen] = useState(false);
  const [selected, setSelected] = useState<string[]>([]);
  return (
    <>
      <MultiSelect
        emptyMessage="Nothing here."
        error={error}
        label="Labels"
        onChange={setSelected}
        onCreate={onCreate}
        onOpenChange={setOpen}
        open={open}
        options={pickedFirst ? [...new Set([...selected, ...options])] : options}
        searchLabel="Search labels"
        selected={selected}
      />
      <output data-testid="selected">{selected.join(",")}</output>
    </>
  );
}

function SingleHost({
  ariaDisabled,
  disabled,
  disabledOption,
  focusOnOpen,
  initial,
  marks,
  onCreate,
  onQueryChange,
  onTriggerFocus,
  optionLabel,
  options,
}: {
  ariaDisabled?: boolean;
  disabled?: boolean;
  disabledOption?: { label: string; value: string };
  focusOnOpen?: boolean;
  initial?: string;
  marks?: ListMarks;
  onCreate?: (value: string) => boolean;
  onQueryChange?: (query: string) => void;
  onTriggerFocus?: (from: Element | null) => void;
  optionLabel?: (value: string) => string | undefined;
  options: string[];
}) {
  const [open, setOpen] = useState(false);
  const [value, setValue] = useState(initial);
  const [handed, setHanded] = useState<string[]>([]);
  const [closings, setClosings] = useState<string[]>([]);
  return (
    <>
      <MultiSelect
        ariaDisabled={ariaDisabled}
        createLabel={(typed) => `Use "${typed}"`}
        disabled={disabled}
        disabledOption={disabledOption}
        emptyMessage="Nothing here."
        focusOnOpen={focusOnOpen}
        label="Epic"
        marks={marks}
        mode="single"
        onCreate={onCreate}
        onOpenChange={(next, closedBy) => {
          setOpen(next);
          if (!next) setClosings((before) => [...before, closedBy ?? "nothing"]);
        }}
        onPick={(picked) => {
          setValue(picked);
          setHanded((before) => [...before, picked]);
        }}
        onQueryChange={onQueryChange}
        onTriggerFocus={onTriggerFocus}
        open={open}
        optionLabel={optionLabel}
        options={options}
        searchLabel="Search epics"
        value={value}
      />
      <output data-testid="handed">{handed.join(",")}</output>
      <output data-testid="closings">{closings.join(",")}</output>
      <button onClick={() => setOpen(false)} type="button">
        Elsewhere
      </button>
    </>
  );
}

test("clicking rows toggles a multi-selection, the trigger counts it and Clear empties it", async () => {
  const user = userEvent.setup();
  const view = render(<Host options={["api", "docs", "frontend"]} />);
  try {
    const trigger = screen.getByRole("button", { name: "Labels" });
    expect(trigger).toHaveAttribute("aria-expanded", "false");
    await user.click(trigger);
    const listbox = screen.getByRole("listbox", { name: "Labels options" });
    expect(listbox).toHaveAttribute("aria-multiselectable", "true");
    expect(screen.getByRole("combobox", { name: "Search labels" })).toHaveFocus();

    await user.click(screen.getByRole("option", { name: "docs" }));
    await user.click(screen.getByRole("option", { name: "api" }));
    expect(screen.getByTestId("selected").textContent).toBe("docs,api");
    expect(screen.getByRole("option", { name: "docs" })).toHaveAttribute("aria-selected", "true");
    expect(screen.getByRole("option", { name: "frontend" })).toHaveAttribute(
      "aria-selected",
      "false"
    );
    expect(screen.getByRole("button", { name: "Labels · 2" })).toHaveAttribute(
      "aria-expanded",
      "true"
    );

    await user.click(screen.getByRole("option", { name: "docs" }));
    expect(screen.getByTestId("selected").textContent).toBe("api");

    await user.click(screen.getByRole("button", { name: "Clear labels" }));
    expect(screen.getByTestId("selected").textContent).toBe("");
    expect(screen.queryByRole("button", { name: "Clear labels" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("the search input controls the displayed options and Escape returns to its trigger", async () => {
  const user = userEvent.setup();
  const view = render(<Host options={["api", "docs"]} />);
  try {
    const trigger = screen.getByRole("button", { name: "Labels" });
    await user.click(trigger);
    const panel = panelOf(trigger);
    const list = screen.getByRole("listbox", { name: "Labels options" });
    expect(panel.contains(list)).toBe(true);
    const search = screen.getByRole("combobox", { name: "Search labels" });
    expect(search).toHaveAttribute("aria-controls", list.id);
    await user.click(search);
    await user.type(search, "docs");
    expect(screen.queryByRole("option", { name: "api" })).toBeNull();
    expect(screen.getByRole("option", { name: "docs" })).toBeVisible();
    await user.clear(search);
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("listbox")).toBeNull();
    expect(trigger).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a refused read says why on the choices' grid", async () => {
  const user = userEvent.setup();
  const view = render(<Host error="Labels could not be read." options={["api"]} />);
  try {
    await user.click(screen.getByRole("button", { name: "Labels" }));
    expect(screen.getByRole("alert").textContent).toBe("Labels could not be read.");
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("a list whose read failed says why and does not also say that nothing matches", async () => {
  const user = userEvent.setup();
  const view = render(<Host error="Labels could not be read." options={[]} />);
  try {
    await user.click(screen.getByRole("button", { name: "Labels" }));
    expect(screen.getByRole("alert").textContent).toBe("Labels could not be read.");
    expect(screen.queryByText("Nothing here.")).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("a list with no option and no failure says that nothing matches", async () => {
  const user = userEvent.setup();
  const view = render(<Host options={[]} />);
  try {
    await user.click(screen.getByRole("button", { name: "Labels" }));
    expect(screen.getByText("Nothing here.")).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("the search narrows the rows and arrows, Enter and Escape drive them from the input", async () => {
  const user = userEvent.setup();
  const view = render(<Host options={["api", "docs", "frontend"]} />);
  try {
    const trigger = screen.getByRole("button", { name: "Labels" });
    await user.click(trigger);
    const search = screen.getByRole("combobox", { name: "Search labels" });

    await user.clear(search);
    await user.click(search);
    await user.paste("DOC");
    expect(screen.getAllByRole("option").map((option) => option.textContent)).toEqual(["docs"]);
    await user.clear(search);

    expect(search).toHaveAttribute(
      "aria-activedescendant",
      screen.getByRole("option", { name: "api" }).id
    );
    await user.keyboard("{ArrowDown}");
    await user.keyboard("{ArrowDown}");
    expect(search).toHaveAttribute(
      "aria-activedescendant",
      screen.getByRole("option", { name: "frontend" }).id
    );
    await user.keyboard("{Enter}");
    expect(screen.getByTestId("selected").textContent).toBe("frontend");
    await user.keyboard("{ArrowUp}");
    await user.keyboard("{ArrowUp}");
    await user.keyboard("{ArrowUp}");
    expect(search).toHaveAttribute(
      "aria-activedescendant",
      screen.getByRole("option", { name: "frontend" }).id
    );

    await user.clear(search);
    await user.click(search);
    await user.paste("zzz");
    expect(screen.getByText("Nothing here.")).toBeTruthy();
    await user.keyboard("{Enter}");
    expect(screen.getByTestId("selected").textContent).toBe("frontend");

    await user.keyboard("{Escape}");
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    expect(trigger).toHaveAttribute("aria-expanded", "false");
    expect(trigger).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("the arrows visit case-distinct label rows and move on to the next option", async () => {
  const user = userEvent.setup();
  const view = render(<Host options={["FrontEnd", "frontend", "later"]} />);
  try {
    await user.click(screen.getByRole("button", { name: "Labels" }));
    const search = screen.getByRole("combobox", { name: "Search labels" });
    expect(search).toHaveAttribute(
      "aria-activedescendant",
      screen.getByRole("option", { name: "FrontEnd" }).id
    );
    for (const [keys, name] of [
      ["{ArrowDown}", "frontend"],
      ["{ArrowDown}", "later"],
      ["{ArrowUp}", "frontend"],
    ]) {
      await user.keyboard(keys);
      expect(search).toHaveAttribute(
        "aria-activedescendant",
        screen.getByRole("option", { name }).id
      );
    }
    await user.keyboard("{Enter}");
    expect(screen.getByTestId("selected").textContent).toBe("frontend");
  } finally {
    view.unmount();
  }
});

function clearFoot(): HTMLElement | null {
  return screen.queryByRole("button", { name: /^Clear |^No .+ picked$/ })?.parentElement ?? null;
}

function layOutFoot(foot: Element, box: Element): void {
  foot.getBoundingClientRect = () => {
    const bottom = box.getBoundingClientRect().top + box.clientTop + box.clientHeight;
    return new DOMRect(1, bottom - 61, 254, 61);
  };
}

function layOutList(
  trigger: HTMLElement,
  height: (option: Element) => number = () => 44
): HTMLElement {
  const listbox = screen.getByRole("listbox");
  const box = listbox.closest<HTMLElement>("[data-anchored-panel]");
  const search = screen.getByRole("combobox");
  const head = search.parentElement;
  if (box === null || head === null) throw new Error("the list is drawn outside its panel");
  const drawn = () => [...listbox.querySelectorAll('[role="option"]')];
  const tall = (options: readonly Element[]) =>
    options.reduce((sum, option) => sum + height(option), 0);
  const shown = 286;
  let scrolled = 0;
  Object.defineProperties(box, {
    clientHeight: { configurable: true, get: () => shown },
    clientTop: { configurable: true, get: () => 1 },
    scrollTop: {
      configurable: true,
      get: () => scrolled,
      set: (value: number) => {
        const end = 61 + tall(drawn()) + (clearFoot() === null ? 0 : 61) - shown;
        scrolled = Math.min(Math.max(value, 0), Math.max(end, 0));
      },
    },
  });
  trigger.getBoundingClientRect = () => new DOMRect(0, 52, 120, 44);
  box.getBoundingClientRect = () => new DOMRect(0, 100, 256, 288);
  head.getBoundingClientRect = () => new DOMRect(1, 101, 254, 61);
  search.getBoundingClientRect = () => new DOMRect(41, 109, 202, 44);
  const foot = clearFoot();
  if (foot !== null) layOutFoot(foot, box);
  for (const option of drawn()) {
    option.getBoundingClientRect = () => {
      const options = drawn();
      const above = tall(options.slice(0, options.indexOf(option)));
      return new DOMRect(1, 162 + above - scrolled, 254, height(option));
    };
  }
  return box;
}

function activeName(search: HTMLElement): string {
  const option = document.getElementById(search.getAttribute("aria-activedescendant") ?? "");
  return option?.textContent?.replace("✓", "") ?? "no option";
}

const PAGES = [
  ["another page", undefined],
  ["the new issue page", NoTooltips],
] as const;

const STATUSES = [
  "Triage",
  "Backlog",
  "Todo",
  "In progress",
  "Blocked",
  "Testing",
  "Needs review",
  "Retro",
];

for (const [page, wrapper] of PAGES) {
  test(`ArrowDown and ArrowUp scroll the list on ${page} the least that shows the option they mark active whole below its text box, and scroll nothing else`, async () => {
    const user = userEvent.setup();
    const view = render(<SingleHost initial="Triage" options={STATUSES} />, { wrapper });
    const scrolls = spyOn(Element.prototype, "scrollIntoView");
    try {
      const trigger = screen.getByRole("button", { name: pickNamed("Epic") });
      await user.click(trigger);
      const box = layOutList(trigger);
      const search = screen.getByRole("combobox", { name: "Search epics" });
      expect(activeName(search)).toBe("Triage");
      const walked: [string, number][] = [];
      const down = Array<string>(7).fill("ArrowDown");
      for (const key of [...down, "ArrowUp", "ArrowDown", "ArrowDown", "ArrowUp"]) {
        await user.keyboard(`{${key}}`);
        walked.push([activeName(search), box.scrollTop]);
      }
      expect(walked).toEqual([
        ["Backlog", 0],
        ["Todo", 0],
        ["In progress", 0],
        ["Blocked", 0],
        ["Testing", 39],
        ["Needs review", 83],
        ["Retro", 127],
        ["Needs review", 127],
        ["Retro", 127],
        ["Triage", 0],
        ["Retro", 127],
      ]);
      expect(scrolls).not.toHaveBeenCalled();
    } finally {
      scrolls.mockRestore();
      view.unmount();
    }
  });
}

for (const [page, wrapper] of PAGES) {
  test(`the arrows scroll a multi-select's list on ${page} the least that shows the option they mark active whole above its Clear foot`, async () => {
    const user = userEvent.setup();
    const labels = ["api", "docs", "frontend", "infra", "mobile", "ops", "qa", "web"];
    const view = render(<Host options={labels} />, { wrapper });
    const scrolls = spyOn(Element.prototype, "scrollIntoView");
    try {
      const trigger = screen.getByRole("button", { name: "Labels" });
      await user.click(trigger);
      await user.click(screen.getByRole("option", { name: "api" }));
      const box = layOutList(trigger);
      const search = screen.getByRole("combobox", { name: "Search labels" });
      expect(search).toHaveFocus();
      const walked: [string, number][] = [];
      for (const key of ["ArrowDown", "ArrowDown", "ArrowDown", "ArrowUp", "ArrowUp", "ArrowUp"]) {
        await user.keyboard(`{${key}}`);
        walked.push([activeName(search), box.scrollTop]);
      }
      expect(walked).toEqual([
        ["docs", 0],
        ["frontend", 0],
        ["infra", 12],
        ["frontend", 12],
        ["docs", 12],
        ["api", 0],
      ]);
      expect(scrolls).not.toHaveBeenCalled();
    } finally {
      scrolls.mockRestore();
      view.unmount();
    }
  });
}

function layOutListsAsOpened(
  trigger: HTMLElement,
  height?: (option: Element) => number
): {
  box: () => HTMLElement | null;
  restore: () => void;
} {
  let listbox: Element | null = null;
  let box: HTMLElement | null = null;
  const measure = Element.prototype.getBoundingClientRect;
  const spy = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const drawn = document.querySelector('[role="listbox"]');
    if (drawn !== null && drawn !== listbox) {
      listbox = drawn;
      box = layOutList(trigger, height);
      if (Object.hasOwn(this, "getBoundingClientRect")) return this.getBoundingClientRect();
    }
    if (box !== null && this.parentElement === box && this === clearFoot()) {
      layOutFoot(this, box);
      return this.getBoundingClientRect();
    }
    return measure.call(this);
  });
  return { box: () => box, restore: () => spy.mockRestore() };
}

for (const [page, wrapper] of PAGES) {
  test(`a single pick opens on ${page} with its picked option shown whole below its text box, however it opens, and scrolls nothing else`, async () => {
    const user = userEvent.setup();
    const view = render(<SingleHost initial="Testing" options={STATUSES} />, { wrapper });
    const trigger = screen.getByRole("button", { name: pickNamed("Epic") });
    const lists = layOutListsAsOpened(trigger);
    const scrolls = spyOn(Element.prototype, "scrollIntoView");
    try {
      const opened: [string, string, number | undefined][] = [];
      const shown = (way: string) =>
        opened.push([
          way,
          activeName(screen.getByRole("combobox", { name: "Search epics" })),
          lists.box()?.scrollTop,
        ]);
      const opens: Readonly<Record<string, () => Promise<void>>> = {
        "a click": () => user.click(trigger),
        ArrowDown: () => user.keyboard("{ArrowDown}"),
        Enter: () => user.keyboard("{Enter}"),
      };
      for (const [way, open] of Object.entries(opens)) {
        await open();
        shown(way);
        await user.keyboard("{Escape}");
      }
      await user.click(trigger);
      await user.keyboard("test{Enter}");
      await user.click(trigger);
      shown("a click after a search");
      expect(opened).toEqual([
        ["a click", "Testing", 39],
        ["ArrowDown", "Testing", 39],
        ["Enter", "Testing", 39],
        ["a click after a search", "Testing", 39],
      ]);
      expect(scrolls).not.toHaveBeenCalled();
    } finally {
      scrolls.mockRestore();
      lists.restore();
      view.unmount();
    }
  });
}

test("a single pick keeps the option it opened on shown whole as its options and its box change, until the reader moves on in the list", async () => {
  const user = userEvent.setup();
  const sizes = installResizeObserver();
  const before = ["Triage", "Needs review"];
  const host = (options: string[]) => <SingleHost initial="Needs review" options={options} />;
  const view = render(host(before));
  const trigger = screen.getByRole("button", { name: pickNamed("Epic") });
  const lists = layOutListsAsOpened(trigger);
  const scrolls = spyOn(Element.prototype, "scrollIntoView");
  try {
    const seen: [string, string, number | undefined][] = [];
    const shown = (moment: string) =>
      seen.push([
        moment,
        activeName(screen.getByRole("combobox", { name: "Search epics" })),
        lists.box()?.scrollTop,
      ]);
    const reopen = async (options = before) => {
      await user.keyboard("{Escape}");
      view.rerender(host(options));
      await user.click(trigger);
    };
    await user.click(trigger);
    shown("opened on two options");
    view.rerender(host(STATUSES));
    shown("the eight statuses come");
    view.rerender(host(["Draft", ...STATUSES]));
    shown("one more comes before it");

    await reopen();
    await user.keyboard("{ArrowUp}");
    view.rerender(host(STATUSES));
    shown("an arrow, then the statuses");

    await reopen();
    await user.keyboard("e{Backspace}");
    view.rerender(host(STATUSES));
    shown("a word typed, then the statuses");

    await reopen();
    view.rerender(host(STATUSES));
    shown("opened again, the statuses come");
    const box = lists.box();
    if (box === null) throw new Error("the list was never laid out");
    // A turn of the wheel, which user-event has no form for.
    fireEvent.wheel(box, { deltaY: -100 });
    box.scrollTop = 0;
    view.rerender(host(["Draft", ...STATUSES]));
    shown("the reader's scroll, then one more");

    const cut = () => {
      const panel = lists.box();
      if (panel === null) throw new Error("the list was never laid out");
      Object.defineProperty(panel, "clientHeight", { configurable: true, get: () => 264 });
      panel.getBoundingClientRect = () => new DOMRect(0, 100, 256, 266);
      sizes.resize(panel);
    };
    await reopen();
    view.rerender(host(STATUSES));
    cut();
    shown("the statuses, then the panel cut");

    await reopen(STATUSES);
    await user.keyboard("{ArrowUp}");
    cut();
    shown("the statuses, an arrow, then the panel cut");

    expect(seen).toEqual([
      ["opened on two options", "Needs review", 0],
      ["the eight statuses come", "Needs review", 83],
      ["one more comes before it", "Needs review", 127],
      ["an arrow, then the statuses", "Triage", 0],
      ["a word typed, then the statuses", "Triage", 0],
      ["opened again, the statuses come", "Needs review", 83],
      ["the reader's scroll, then one more", "Needs review", 0],
      ["the statuses, then the panel cut", "Needs review", 105],
      ["the statuses, an arrow, then the panel cut", "Testing", 83],
    ]);
    expect(scrolls).not.toHaveBeenCalled();
  } finally {
    scrolls.mockRestore();
    lists.restore();
    view.unmount();
    sizes.restore();
  }
});

test("a word typed in a single pick's text box and the word cleared each scroll its list the least that shows the option they mark active whole", async () => {
  const user = userEvent.setup();
  const view = render(<SingleHost initial="Triage" options={STATUSES} />);
  const scrolls = spyOn(Element.prototype, "scrollIntoView");
  try {
    const trigger = screen.getByRole("button", { name: pickNamed("Epic") });
    await user.click(trigger);
    const box = layOutList(trigger);
    const search = screen.getByRole("combobox", { name: "Search epics" });
    await user.keyboard("{ArrowDown}".repeat(7));
    const walked: [string, number][] = [[activeName(search), box.scrollTop]];
    for (const key of ["e", "{ArrowUp}", "{Backspace}"]) {
      await user.keyboard(key);
      walked.push([activeName(search), box.scrollTop]);
    }
    expect(walked).toEqual([
      ["Retro", 127],
      ["Triage", 0],
      ["Retro", 39],
      ["Triage", 0],
    ]);
    expect(scrolls).not.toHaveBeenCalled();
  } finally {
    scrolls.mockRestore();
    view.unmount();
  }
});

const LABELS = Array.from({ length: 20 }, (_, at) => `lab-${String(at + 1).padStart(2, "0")}`);

test("Enter in a multi-select whose host lists the picked values first scrolls the list to show the option it ticks whole at the top, and the option it unticks whole back in its place", async () => {
  const user = userEvent.setup();
  const labels = ["api", "docs", "frontend", "infra", "mobile", "ops", "qa", "web"];
  const view = render(<Host options={labels} pickedFirst />);
  const trigger = screen.getByRole("button", { name: "Labels" });
  const lists = layOutListsAsOpened(trigger);
  const scrolls = spyOn(Element.prototype, "scrollIntoView");
  try {
    await user.click(trigger);
    const search = screen.getByRole("combobox", { name: "Search labels" });
    const walked: [string, number, string | null, number | undefined][] = [];
    const note = () => {
      const active = search.getAttribute("aria-activedescendant");
      walked.push([
        activeName(search),
        screen.getAllByRole("option").findIndex((option) => option.id === active),
        screen.getByTestId("selected").textContent,
        lists.box()?.scrollTop,
      ]);
    };
    await user.keyboard("{ArrowDown}".repeat(7));
    note();
    for (let enter = 0; enter < 2; enter += 1) {
      await user.keyboard("{Enter}");
      note();
    }
    expect(walked).toEqual([
      ["web", 7, "", 127],
      ["web", 0, "web", 0],
      ["web", 7, "", 188],
    ]);
    expect(scrolls).not.toHaveBeenCalled();
  } finally {
    scrolls.mockRestore();
    lists.restore();
    view.unmount();
  }
});

test("a pointer untick of a multi-select's last picked value at the end of its list keeps the Clear foot's room, its Clear held and saying nothing is picked, and the list's scroll stays", async () => {
  const user = userEvent.setup();
  const view = render(<Host options={LABELS} />);
  const trigger = screen.getByRole("button", { name: "Labels" });
  const lists = layOutListsAsOpened(trigger);
  try {
    await user.click(trigger);
    const box = lists.box();
    if (box === null) throw new Error("the list was not laid out");
    const laidOut = () => {
      const at = box.scrollTop;
      box.scrollTop = at;
      return box.scrollTop;
    };
    const last = screen.getByRole("option", { name: "lab-20" });
    box.scrollTop = Number.MAX_SAFE_INTEGER;
    const walked = [laidOut()];
    await user.click(last);
    box.scrollTop = Number.MAX_SAFE_INTEGER;
    walked.push(laidOut());
    await user.click(last);
    walked.push(laidOut());
    expect(screen.getByTestId("selected").textContent).toBe("");
    expect(walked).toEqual([655, 716, 716]);
    const held = screen.getByRole("button", { name: "No labels picked" });
    expect(held).toHaveAttribute("aria-disabled", "true");
    expect(held).toBeEnabled();
    held.focus();
    await user.keyboard("{Enter}");
    expect(screen.getByTestId("selected").textContent).toBe("");
    expect(held).toHaveFocus();
  } finally {
    lists.restore();
    view.unmount();
  }
});

test("a multi-select closed with nothing picked and opened again draws no Clear foot", async () => {
  const user = userEvent.setup();
  const view = render(<Host options={["api", "docs", "frontend"]} />);
  try {
    const trigger = screen.getByRole("button", { name: "Labels" });
    const foot = () => clearFoot()?.textContent ?? "no foot";
    await user.click(trigger);
    const seen = [foot()];
    await user.click(screen.getByRole("option", { name: "api" }));
    seen.push(foot());
    await user.click(screen.getByRole("option", { name: "api" }));
    seen.push(foot());
    await user.keyboard("{Escape}");
    await user.click(trigger);
    seen.push(foot());
    expect(seen).toEqual(["no foot", "Clear labels", "No labels picked", "no foot"]);
  } finally {
    view.unmount();
  }
});

test("a multi-select's error is announced as it appears, and its text box names it as its description while it stands", () => {
  const refusal =
    "Not added: the address keeps at most 1,000 characters of machines, and this pick would make 1,012.";
  const list = (error: string | null) => (
    <MultiSelect
      emptyMessage="Nothing here."
      error={error}
      label="Machines"
      onChange={() => undefined}
      onOpenChange={() => undefined}
      open
      options={["alpha", "beta"]}
      searchLabel="Search machines"
      selected={[]}
    />
  );
  const view = render(list(null));
  try {
    const search = screen.getByRole("combobox", { name: "Search machines" });
    const said = () => [
      screen.queryByRole("alert")?.textContent ?? "no alert",
      document.getElementById(search.getAttribute("aria-describedby") ?? "")?.textContent ??
        "no description",
    ];
    const seen = [said()];
    view.rerender(list(refusal));
    seen.push(said());
    view.rerender(list(null));
    seen.push(said());
    expect(seen).toEqual([
      ["no alert", "no description"],
      [refusal, refusal],
      ["no alert", "no description"],
    ]);
  } finally {
    view.unmount();
  }
});

test("the search box marks refused text, not other errors, as invalid", () => {
  const list = (error: string | null, searchInvalid = false) => (
    <MultiSelect
      emptyMessage="Nothing here."
      error={error}
      label="Repositories"
      mode="single"
      onOpenChange={() => undefined}
      onPick={() => undefined}
      open
      options={["acme/widgets"]}
      searchInvalid={searchInvalid}
      searchLabel="Search repositories"
    />
  );
  const view = render(list("Could not load repositories."));
  try {
    const search = screen.getByRole("combobox", { name: "Search repositories" });
    expect(search).not.toHaveAttribute("aria-invalid");
    view.rerender(list("Write the repository as owner/name.", true));
    expect(search).toHaveAttribute("aria-invalid", "true");
    expect(search).toHaveAccessibleDescription("Write the repository as owner/name.");
    view.rerender(list(null));
    expect(search).not.toHaveAttribute("aria-invalid");
  } finally {
    view.unmount();
  }
});

test("with onCreate, a search that matches no option offers a Create row that Enter takes", async () => {
  const user = userEvent.setup();
  const created: string[] = [];
  const view = render(<Host onCreate={(value) => created.push(value)} options={["docs"]} />);
  try {
    await user.click(screen.getByRole("button", { name: "Labels" }));
    const search = screen.getByRole("combobox", { name: "Search labels" });
    await user.clear(search);
    await user.click(search);
    await user.paste("Docs");
    expect(screen.queryByRole("option", { name: /Create/ })).not.toBeInTheDocument();
    await user.clear(search);
    await user.click(search);
    await user.paste(" urgent ");
    expect(screen.getByRole("option", { name: 'Create "urgent"' })).toBeTruthy();
    await user.keyboard("{ArrowDown}");
    await user.keyboard("{Enter}");
    expect(created).toEqual(["urgent"]);
    expect((search as HTMLInputElement).value).toBe("");
  } finally {
    view.unmount();
  }
});

const numbered = (count: number) =>
  Array.from({ length: count }, (_, at) => `label-${String(at).padStart(3, "0")}`);

test("a list of 100 options draws each of them and gives none a place in a longer list", async () => {
  const user = userEvent.setup();
  render(<Host options={numbered(100)} />);
  await user.click(screen.getByRole("button", { name: "Labels" }));
  const rows = screen.getAllByRole("option");
  expect(rows).toHaveLength(100);
  expect(rows.filter((row) => row.hasAttribute("aria-setsize"))).toHaveLength(0);
});

test("a list of 101 options draws fewer, says the place of each, and Up from the first draws and marks the last", async () => {
  const user = userEvent.setup();
  render(<Host options={numbered(101)} />);
  await user.click(screen.getByRole("button", { name: "Labels" }));
  const rows = screen.getAllByRole("option");
  expect(rows.length).toBeGreaterThan(5);
  expect(rows.length).toBeLessThan(60);
  expect(rows[0]?.getAttribute("aria-posinset")).toBe("1");
  expect(rows[0]?.getAttribute("aria-setsize")).toBe("101");
  expect(screen.queryByRole("option", { name: "label-100" })).toBeNull();
  await user.keyboard("{ArrowUp}");
  const last = screen.getByRole("option", { name: "label-100" });
  expect(last.getAttribute("aria-posinset")).toBe("101");
  expect(screen.getByRole("combobox").getAttribute("aria-activedescendant")).toBe(last.id);
});

test("in a list of 101 options the row no one can pick is the first and the Create row the last of 103", async () => {
  const user = userEvent.setup();
  render(
    <SingleHost
      disabledOption={{ label: "No label", value: "" }}
      onCreate={() => true}
      options={numbered(101)}
    />
  );
  await user.click(screen.getByRole("button", { name: "Epic" }));
  await user.keyboard("label");
  const placeOf = (name: string) => {
    const row = screen.getByRole("option", { name });
    return [row.getAttribute("aria-posinset"), row.getAttribute("aria-setsize")];
  };
  expect(placeOf("No label")).toEqual(["1", "103"]);
  expect(placeOf("label-000")).toEqual(["2", "103"]);
  await user.keyboard("{ArrowUp}");
  expect(placeOf('Use "label"')).toEqual(["103", "103"]);
});

function ScrolledChoices({ values }: { values: readonly string[] | undefined }) {
  const list = useRef<HTMLDivElement>(null);
  return (
    <div data-testid="box" style={{ overflowY: "auto" }}>
      {values === undefined ? null : (
        <ChoiceRows
          active={values[0]}
          labelOf={(value) => value}
          list={{ "aria-label": "Versions", ref: list }}
          mark="check"
          note={undefined}
          onChoose={() => {}}
          optionId={(value) => value}
          picked={() => false}
          values={values}
        />
      )}
    </div>
  );
}

test.each([
  ["grows from 51 options", numbered(51)],
  ["opens in a box that is scrolled", undefined],
])("a list of 101 options that %s leaves the reader where they are", (_, before) => {
  const view = render(<ScrolledChoices values={before} />);
  const box = screen.getByTestId("box");
  Object.defineProperty(box, "offsetHeight", { value: 288 });
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return new DOMRect(0, this.getAttribute("role") === "listbox" ? -box.scrollTop : 0, 294, 0);
  });
  try {
    box.scrollTop = 1_200;
    view.rerender(<ScrolledChoices values={numbered(101)} />);
    expect(box.scrollTop).toBe(1_200);
    expect(screen.getByRole("option", { name: "label-045" })).toBeTruthy();
    expect(screen.queryByRole("option", { name: "label-100" })).toBeNull();
  } finally {
    rect.mockRestore();
  }
});

test("an outside pointer press closes the popover", async () => {
  const user = userEvent.setup();
  const view = render(
    <>
      <Host options={["docs"]} />
      <button type="button">Elsewhere</button>
    </>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Labels" }));
    expect(screen.getByRole("listbox")).toBeTruthy();
    await user.click(screen.getByRole("option", { name: "docs" }));
    expect(screen.getByRole("listbox")).toBeTruthy();
    await user.click(screen.getByRole("button", { name: "Elsewhere" }));
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("optionLabel renders the row text and the search matches it while the value stays the key", async () => {
  const user = userEvent.setup();
  const changes: string[][] = [];
  const view = render(
    <MultiSelect
      emptyMessage="Nothing here."
      label="Status"
      onChange={(next) => changes.push(next)}
      onOpenChange={() => undefined}
      open
      optionLabel={(value) => (value === "in_progress" ? "In progress" : value)}
      options={["todo", "in_progress"]}
      searchLabel="Search statuses"
      selected={[]}
    />
  );
  try {
    const search = screen.getByRole("combobox", { name: "Search statuses" });
    await user.clear(search);
    await user.click(search);
    await user.paste("in prog");
    expect(screen.getAllByRole("option").map((option) => option.textContent)).toEqual([
      "In progress",
    ]);
    await user.click(screen.getByRole("option", { name: "In progress" }));
    expect(changes).toEqual([["in_progress"]]);
  } finally {
    view.unmount();
  }
});

test("a row's detail reads after its label and a comma, spoken with its own words when given", () => {
  const view = render(
    <MultiSelect
      emptyMessage="Nothing here."
      label="Labels"
      onChange={() => undefined}
      onOpenChange={() => undefined}
      open
      optionDetail={(value) => (value === "api" ? "3" : "1")}
      optionDetailLabel={(value) => (value === "api" ? "3 issues" : "1 issue")}
      options={["api", "docs"]}
      searchLabel="Search labels"
      selected={[]}
    />
  );
  try {
    expect(screen.getAllByRole("option").map((option) => option.textContent)).toEqual([
      "api3",
      "docs1",
    ]);
    expect(screen.getByRole("option", { name: "api, 3 issues" })).toBeDefined();
    expect(screen.getByRole("option", { name: "docs, 1 issue" })).toBeDefined();
  } finally {
    view.unmount();
  }
});

test("a single pick's listbox is not multiselectable, and only its current value's option is selected", async () => {
  const user = userEvent.setup();
  const view = render(<SingleHost initial="docs" options={["api", "docs", "frontend"]} />);
  try {
    const trigger = screen.getByRole("button", { name: pickNamed("Epic") });
    expect(trigger).toHaveTextContent("docs");
    await user.click(trigger);
    expect(screen.getByRole("listbox", { name: "Epic options" })).not.toHaveAttribute(
      "aria-multiselectable"
    );
    expect(screen.getByRole("option", { name: "docs" })).toHaveAttribute("aria-selected", "true");
    for (const name of ["api", "frontend"])
      expect(screen.getByRole("option", { name })).toHaveAttribute("aria-selected", "false");
    expect(screen.queryByRole("button", { name: "Clear epic" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("a single pick's trigger is named for its list and then for what it shows", () => {
  const view = render(
    <>
      <SingleHost initial="docs" options={["api", "docs"]} />
      <MultiSelect
        emptyMessage="Nothing here."
        label="Issue"
        mode="single"
        onOpenChange={() => undefined}
        onPick={() => undefined}
        open={false}
        options={["CORE-1"]}
        searchLabel="Search issues"
        triggerAriaLabel="Choose issue"
        value="CORE-1"
      >
        Issue: CORE-1
      </MultiSelect>
      <MultiSelect
        emptyMessage="Nothing here."
        label="Repository"
        mode="single"
        onOpenChange={() => undefined}
        onPick={() => undefined}
        open={false}
        options={["acme/widgets"]}
        searchLabel="Search repositories"
        triggerLook="bare"
        value="acme/widgets"
      >
        <span aria-hidden="true">acme/widgets</span>
        <span className="sr-only">acme/widgets, inherited</span>
      </MultiSelect>
      <MultiSelect
        emptyMessage="Nothing here."
        label="Project"
        mode="single"
        onOpenChange={() => undefined}
        onPick={() => undefined}
        open={false}
        options={["CORE"]}
        searchLabel="Search projects"
      />
    </>
  );
  try {
    const picked = screen.getByRole("button", { name: "Epic docs" });
    expect(picked).toHaveTextContent(/^docs$/);
    expect(picked).not.toHaveAccessibleDescription();
    expect(screen.getByRole("button", { name: "Choose issue Issue: CORE-1" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Repository acme/widgets, inherited" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Project" })).toHaveTextContent(/^Project$/);
  } finally {
    view.unmount();
  }
});

test("a single pick closes the list, puts the focus on its trigger and hands over one value", async () => {
  const user = userEvent.setup();
  const view = render(<SingleHost options={["api", "docs", "frontend"]} />);
  try {
    const trigger = screen.getByRole("button", { name: "Epic" });
    await user.click(trigger);
    await user.click(screen.getByRole("option", { name: "docs" }));
    expect(screen.getByTestId("handed").textContent).toBe("docs");
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    expect(trigger).toHaveAttribute("aria-expanded", "false");
    expect(trigger).toHaveFocus();
    expect(trigger).toHaveTextContent("docs");

    await user.keyboard("{Enter}");
    const search = screen.getByRole("combobox", { name: "Search epics" });
    expect(search).toHaveFocus();
    await user.keyboard("{ArrowDown}");
    expect(search).toHaveAttribute(
      "aria-activedescendant",
      screen.getByRole("option", { name: "frontend" }).id
    );
    await user.keyboard("{Enter}");
    expect(screen.getByTestId("handed").textContent).toBe("docs,frontend");
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    expect(trigger).toHaveFocus();
    expect(trigger).toHaveTextContent("frontend");
  } finally {
    view.unmount();
  }
});

test("Escape, Tab and an outside press close a single pick with nothing picked and its value kept", async () => {
  const user = userEvent.setup();
  const view = render(<SingleHost initial="api" options={["api", "docs"]} />);
  try {
    const trigger = screen.getByRole("button", { name: pickNamed("Epic") });
    await user.click(trigger);
    await user.keyboard("{ArrowDown}");
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    expect(trigger).toHaveFocus();

    for (const shift of [false, true]) {
      await user.click(trigger);
      await user.keyboard("{ArrowDown}");
      await user.tab({ shift });
      expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
      expect(trigger).toHaveFocus();
    }

    await user.click(trigger);
    await user.click(document.body);
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();

    expect(screen.getByTestId("handed").textContent).toBe("");
    expect(trigger).toHaveTextContent("api");
  } finally {
    view.unmount();
  }
});

test("Enter, Escape and Tab that end or move an IME composition leave a single pick open with nothing picked", async () => {
  const user = userEvent.setup();
  const view = render(<SingleHost initial="api" options={["api", "docs"]} />);
  try {
    const trigger = screen.getByRole("button", { name: pickNamed("Epic") });
    await user.click(trigger);
    const box = screen.getByRole("combobox", { name: "Search epics" });
    await user.keyboard("{ArrowDown}");
    for (const key of ["Enter", "Escape", "Tab"]) {
      pressInputMethodKey(box, key, COMPOSING);
      expect(screen.queryByRole("listbox"), `${key} composing`).toBeInTheDocument();
      expect(box, `${key} composing`).toHaveFocus();
    }
    expect(screen.getByTestId("handed").textContent).toBe("");

    await user.keyboard("{Enter}");
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    expect(screen.getByTestId("handed").textContent).toBe("docs");
  } finally {
    view.unmount();
  }
});

test("Enter, Escape and Tab that end an IME composition in Safari, at keyCode 229, leave a single pick open with nothing picked", async () => {
  const user = userEvent.setup();
  const view = render(<SingleHost initial="api" options={["api", "docs"]} />);
  try {
    await user.click(screen.getByRole("button", { name: pickNamed("Epic") }));
    const box = screen.getByRole("combobox", { name: "Search epics" });
    await user.keyboard("{ArrowDown}");
    for (const key of ["Enter", "Escape", "Tab"]) {
      pressInputMethodKey(box, key, KEY_CODE_229);
      expect(screen.queryByRole("listbox"), `${key} at keyCode 229`).not.toBeNull();
      expect(box, `${key} at keyCode 229`).toHaveFocus();
    }
    expect(screen.getByTestId("handed").textContent).toBe("");

    await user.keyboard("{Enter}");
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    expect(screen.getByTestId("handed").textContent).toBe("docs");
  } finally {
    view.unmount();
  }
});

function keepRemovedFocus(): () => void {
  let prototype: object | null = Object.getPrototypeOf(document);
  let accessor: PropertyDescriptor | undefined;
  while (prototype !== null && accessor === undefined) {
    accessor = Object.getOwnPropertyDescriptor(prototype, "activeElement");
    prototype = Object.getPrototypeOf(prototype);
  }
  const read = accessor?.get;
  if (read === undefined) throw new Error("expected document.activeElement to be an accessor");
  let last: Element | null = null;
  const note = (event: Event) => {
    if (event.target instanceof Element) last = event.target;
  };
  document.addEventListener("focus", note, true);
  Object.defineProperty(document, "activeElement", {
    configurable: true,
    get() {
      const focused: Element | null = read.call(document);
      return focused === document.body && last !== null && !last.isConnected ? last : focused;
    },
  });
  return () => {
    Reflect.deleteProperty(document, "activeElement");
    document.removeEventListener("focus", note, true);
  };
}

// If this test fails because it is brittle, delete it.
test("where the engine still names a removed text box focused, Tab out of it puts the focus on the trigger and a press outside leaves it where it landed", async () => {
  const user = userEvent.setup();
  const restore = keepRemovedFocus();
  const view = render(<SingleHost initial="api" options={["api", "docs"]} />);
  try {
    const trigger = screen.getByRole("button", { name: pickNamed("Epic") });
    for (const shift of [false, true]) {
      await user.click(trigger);
      expect(screen.getByRole("combobox", { name: "Search epics" })).toHaveFocus();
      await user.tab({ shift });
      expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
      expect(
        trigger,
        `${shift ? "Shift+Tab" : "Tab"} left the focus off the trigger`
      ).toHaveFocus();
    }

    await user.click(trigger);
    const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
    await user.click(elsewhere);
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    expect(elsewhere).toHaveFocus();
    expect(screen.getByTestId("handed").textContent).toBe("");
  } finally {
    view.unmount();
    restore();
  }
});

test("a single pick's text box narrows its options, and Enter over none picks nothing", async () => {
  const user = userEvent.setup();
  const view = render(<SingleHost options={["api", "docs", "frontend"]} />);
  try {
    await user.click(screen.getByRole("button", { name: "Epic" }));
    const search = screen.getByRole("combobox", { name: "Search epics" });
    await user.click(search);
    await user.paste("FRONT");
    expect(screen.getAllByRole("option").map((option) => option.textContent)).toEqual(["frontend"]);
    await user.clear(search);
    await user.click(search);
    await user.paste("zzz");
    expect(screen.queryAllByRole("option")).toHaveLength(0);
    expect(screen.getByText("Nothing here.")).toBeTruthy();
    await user.keyboard("{Enter}");
    expect(screen.getByTestId("handed").textContent).toBe("");
    expect(screen.getByRole("listbox", { name: "Epic options" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("a disabled option is listed first and held: no press, arrow or Enter picks it, and the search narrows it", async () => {
  const user = userEvent.setup();
  const nobody = { label: "Nobody", value: "" };
  const view = render(<SingleHost disabledOption={nobody} options={["api", "docs"]} />);
  try {
    await user.click(screen.getByRole("button", { name: "Epic" }));
    const search = screen.getByRole("combobox", { name: "Search epics" });
    const held = () => screen.getByRole("option", { name: "Nobody" });
    const option = (name: string) => screen.getByRole("option", { name });
    const rows = () => screen.getAllByRole("option").map((row) => row.textContent);
    expect(rows()).toEqual(["Nobody", "api", "docs"]);
    expect(held()).toHaveAttribute("aria-disabled", "true");
    expect(held()).toHaveAttribute("aria-selected", "false");
    expect(search).toHaveAttribute("aria-activedescendant", option("api").id);

    await user.click(held());
    expect(screen.getByTestId("handed").textContent).toBe("");
    expect(screen.getByRole("listbox", { name: "Epic options" })).toBeTruthy();
    expect(search).toHaveFocus();

    await user.keyboard("{ArrowUp}");
    expect(search).toHaveAttribute("aria-activedescendant", option("docs").id);
    await user.keyboard("{ArrowDown}");
    expect(search).toHaveAttribute("aria-activedescendant", option("api").id);

    await user.paste("DO");
    expect(rows()).toEqual(["docs"]);
    await user.clear(search);
    await user.paste("nob");
    expect(rows()).toEqual(["Nobody"]);
    await user.keyboard("{Enter}");
    expect(screen.getByTestId("handed").textContent).toBe("");
    expect(screen.getByRole("listbox", { name: "Epic options" })).toBeTruthy();
  } finally {
    view.unmount();
  }

  const picked = render(<SingleHost disabledOption={nobody} initial="" options={["api"]} />);
  try {
    await user.click(screen.getByRole("button", { name: pickNamed("Epic") }));
    expect(screen.getByRole("option", { name: "Nobody" })).toHaveAttribute("aria-selected", "true");
    expect(screen.getByRole("option", { name: "api" })).toHaveAttribute("aria-selected", "false");
  } finally {
    picked.unmount();
  }
});

test("the empty message is shown only when the search leaves no option, including the disabled option", async () => {
  const user = userEvent.setup();
  const view = render(
    <SingleHost disabledOption={{ label: "Nobody", value: "" }} options={["api", "docs"]} />
  );
  try {
    await user.click(screen.getByRole("button", { name: "Epic" }));
    const search = screen.getByRole("combobox", { name: "Search epics" });

    await user.paste("nob");
    expect(screen.getAllByRole("option").map((row) => row.textContent)).toEqual(["Nobody"]);
    expect(screen.queryByText("Nothing here.")).toBeNull();

    await user.clear(search);
    await user.paste("xyz");
    expect(screen.queryAllByRole("option")).toHaveLength(0);
    expect(screen.getByText("Nothing here.")).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("a single pick's onCreate row offers a text no option holds, and a taken one closes the list on the trigger", async () => {
  const user = userEvent.setup();
  const created: string[] = [];
  const view = render(
    <SingleHost
      onCreate={(value) => {
        created.push(value);
        return true;
      }}
      options={["api", "docs"]}
    />
  );
  try {
    const trigger = screen.getByRole("button", { name: "Epic" });
    await user.click(trigger);
    const search = screen.getByRole("combobox", { name: "Search epics" });
    await user.click(search);
    await user.paste("DOCS");
    expect(screen.getAllByRole("option").map((option) => option.textContent)).toEqual(["docs"]);
    await user.clear(search);
    await user.click(search);
    await user.paste(" urgent ");
    expect(screen.queryByText("Nothing here.")).toBeNull();
    expect(screen.getAllByRole("option").map((option) => option.textContent)).toEqual([
      '+Use "urgent"',
    ]);
    await user.click(screen.getByRole("option", { name: 'Use "urgent"' }));
    expect(created).toEqual(["urgent"]);
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    expect(trigger).toHaveFocus();
    expect(screen.getByTestId("closings").textContent).toBe("pick");
    expect(screen.getByTestId("handed").textContent).toBe("");

    await user.keyboard("{Enter}");
    await user.paste("ap");
    expect(screen.getAllByRole("option").map((option) => option.textContent)).toEqual([
      "api",
      '+Use "ap"',
    ]);
    await user.keyboard("{ArrowDown}");
    expect(screen.getByRole("combobox", { name: "Search epics" })).toHaveAttribute(
      "aria-activedescendant",
      screen.getByRole("option", { name: 'Use "ap"' }).id
    );
    await user.keyboard("{Enter}");
    expect(created).toEqual(["urgent", "ap"]);
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    expect(trigger).toHaveFocus();
    expect(screen.getByTestId("handed").textContent).toBe("");
  } finally {
    view.unmount();
  }
});

test("a single pick's onCreate row the host refuses leaves the list open with the text in its box", async () => {
  const user = userEvent.setup();
  const created: string[] = [];
  const view = render(
    <SingleHost
      onCreate={(value) => {
        created.push(value);
        return false;
      }}
      options={["api"]}
    />
  );
  try {
    await user.click(screen.getByRole("button", { name: "Epic" }));
    const search = screen.getByRole("combobox", { name: "Search epics" }) as HTMLInputElement;
    await user.click(search);
    await user.paste("not one");
    await user.keyboard("{Enter}");
    await user.click(screen.getByRole("option", { name: 'Use "not one"' }));
    expect(created).toEqual(["not one", "not one"]);
    expect(screen.getByRole("listbox", { name: "Epic options" })).toBeTruthy();
    expect(search.value).toBe("not one");
    expect(search).toHaveFocus();
    expect(screen.getByTestId("closings").textContent).toBe("");
    expect(screen.getByTestId("handed").textContent).toBe("");
  } finally {
    view.unmount();
  }
});

test.each([
  ["docs", ["api", "docs", "frontend"], "frontend"],
  ["frontend", ["FrontEnd", "frontend", "later"], "later"],
] as const)(
  "a single pick opens with its picked value %s active, so Enter keeps it and the arrows move on from it",
  async (initial, options, next) => {
    const user = userEvent.setup();
    const view = render(<SingleHost initial={initial} options={[...options]} />);
    try {
      const trigger = screen.getByRole("button", { name: pickNamed("Epic") });
      await user.click(trigger);
      expect(screen.getByRole("combobox", { name: "Search epics" })).toHaveAttribute(
        "aria-activedescendant",
        screen.getByRole("option", { name: initial }).id
      );
      await user.keyboard("{Enter}");
      expect(screen.getByTestId("handed").textContent).toBe(initial);
      expect(trigger).toHaveTextContent(initial);

      await user.click(trigger);
      await user.keyboard("{ArrowDown}");
      expect(screen.getByRole("combobox", { name: "Search epics" })).toHaveAttribute(
        "aria-activedescendant",
        screen.getByRole("option", { name: next }).id
      );
    } finally {
      view.unmount();
    }
  }
);

test.each([
  ["no choices", []],
  ["other choices", ["", "10"]],
] as const)(
  "a single pick keeps its missing opening value when late rows arrive among %s",
  async (_loading, options) => {
    const user = userEvent.setup();
    const view = render(
      <SingleHost
        initial="7"
        optionLabel={(value) => (value === "" ? "Current" : `v${value}`)}
        options={[...options]}
      />
    );
    try {
      await user.click(screen.getByRole("button", { name: pickNamed("Epic") }));
      const search = screen.getByRole("combobox", { name: "Search epics" });
      expect(screen.queryByRole("option", { name: "v7" })).toBeNull();
      view.rerender(
        <SingleHost
          initial="7"
          optionLabel={(value) => (value === "" ? "Current" : `v${value}`)}
          options={["", "10", "7"]}
        />
      );
      expect(search).toHaveAttribute(
        "aria-activedescendant",
        screen.getByRole("option", { name: "v7" }).id
      );
      await user.keyboard("{Enter}");
      expect(screen.getByTestId("handed").textContent).toBe("7");
    } finally {
      view.unmount();
    }
  }
);

test.each([
  ["a search", "1"],
  ["an arrow", "{ArrowDown}"],
])(
  "a single pick keeps the choice made by %s before its opening value arrives",
  async (_how, keys) => {
    const user = userEvent.setup();
    const view = render(<SingleHost initial="7" options={["", "10"]} />);
    try {
      await user.click(screen.getByRole("button", { name: pickNamed("Epic") }));
      const search = screen.getByRole("combobox", { name: "Search epics" });
      await user.keyboard(keys);
      expect(search).toHaveAttribute(
        "aria-activedescendant",
        screen.getByRole("option", { name: "10" }).id
      );
      view.rerender(<SingleHost initial="7" options={["", "11", "10", "7"]} />);
      expect(search).toHaveAttribute(
        "aria-activedescendant",
        screen.getByRole("option", { name: "10" }).id
      );
      await user.keyboard("{Enter}");
      expect(screen.getByTestId("handed").textContent).toBe("10");
    } finally {
      view.unmount();
    }
  }
);

test.each([
  ["multiple", "other-ann@example.com", 'Create "ann@example.com"'],
  ["multiple", "ann@example.com", "ann@example.com"],
  ["multiple", "ANN@example.com", "ANN@example.com"],
  ["single", "other-ann@example.com", 'Use "ann@example.com"'],
  ["single", "ann@example.com", "ann@example.com"],
  ["single", "ANN@example.com", "ANN@example.com"],
] as const)(
  "a typed %s choice keeps its identity when late results include %s",
  async (mode, returned, active) => {
    const user = userEvent.setup();
    const created: string[] = [];
    const onCreate = (value: string) => {
      created.push(value);
      return true;
    };
    const view = render(
      mode === "single" ? (
        <SingleHost onCreate={onCreate} options={[]} />
      ) : (
        <Host onCreate={onCreate} options={[]} />
      )
    );
    try {
      await user.click(screen.getByRole("button", { name: mode === "single" ? "Epic" : "Labels" }));
      const search = screen.getByRole("combobox");
      await user.paste("ann@example.com");
      expect(search).toHaveAttribute(
        "aria-activedescendant",
        screen.getByRole("option", {
          name: mode === "single" ? 'Use "ann@example.com"' : 'Create "ann@example.com"',
        }).id
      );
      view.rerender(
        mode === "single" ? (
          <SingleHost onCreate={onCreate} options={["joann@example.com", returned]} />
        ) : (
          <Host onCreate={onCreate} options={["joann@example.com", returned]} />
        )
      );
      expect(search).toHaveAttribute(
        "aria-activedescendant",
        screen.getByRole("option", { name: active }).id
      );
      await user.keyboard("{Enter}");
      if (returned === "other-ann@example.com") {
        expect(created).toEqual(["ann@example.com"]);
        expect(screen.getByTestId(mode === "single" ? "handed" : "selected").textContent).toBe("");
      } else {
        expect(created).toEqual([]);
        expect(screen.getByTestId(mode === "single" ? "handed" : "selected").textContent).toBe(
          returned
        );
      }
    } finally {
      view.unmount();
    }
  }
);

function openedAsClicked(active: string): void {
  const search = screen.getByRole("combobox", { name: "Search epics" });
  expect(search).toHaveFocus();
  expect((search as HTMLInputElement).value).toBe("");
  expect(search).toHaveAttribute(
    "aria-activedescendant",
    screen.getByRole("option", { name: active }).id
  );
}

test.each([
  ["ArrowDown", "{ArrowDown}"],
  ["Alt+ArrowDown", "{Alt>}{ArrowDown}{/Alt}"],
  ["ArrowUp", "{ArrowUp}"],
])("%s on the closed trigger opens the list as a click does", async (_name, keys) => {
  const user = userEvent.setup();
  const view = render(<SingleHost initial="docs" options={["api", "docs", "frontend"]} />);
  try {
    const trigger = screen.getByRole("button", { name: pickNamed("Epic") });
    act(() => trigger.focus());
    await user.keyboard(keys);
    expect(trigger).toHaveAttribute("aria-expanded", "true");
    openedAsClicked("docs");
  } finally {
    view.unmount();
  }
});

test.each(["Alt", "Control", "Meta"])(
  "an arrow or Enter with %s is left to the text box of the open list",
  async (modifier) => {
    const user = userEvent.setup();
    const view = render(<SingleHost initial="docs" options={["api", "docs", "frontend"]} />);
    try {
      await user.click(screen.getByRole("button", { name: pickNamed("Epic") }));
      for (const key of ["ArrowDown", "ArrowUp", "Enter"]) {
        await user.keyboard(`{${modifier}>}{${key}}{/${modifier}}`);
        openedAsClicked("docs");
      }
      await user.keyboard("{ArrowDown}");
      openedAsClicked("frontend");
    } finally {
      view.unmount();
    }
  }
);

test("a character typed on the closed trigger opens the list with it in the search, the options narrowed by it", async () => {
  const user = userEvent.setup();
  const queries: string[] = [];
  const view = render(
    <SingleHost
      onQueryChange={(query) => queries.push(query)}
      options={["api", "docs", "frontend"]}
    />
  );
  try {
    const trigger = screen.getByRole("button", { name: "Epic" });
    act(() => trigger.focus());
    await user.keyboard("p");
    const search = screen.getByRole("combobox", { name: "Search epics" }) as HTMLInputElement;
    expect(search).toHaveFocus();
    expect(search.value).toBe("p");
    expect([search.selectionStart, search.selectionEnd]).toEqual([1, 1]);
    expect(screen.getAllByRole("option").map((option) => option.textContent)).toEqual(["api"]);
    await user.keyboard("i");
    expect(search.value).toBe("pi");
    expect(queries).toEqual(["p", "pi"]);

    await user.keyboard("{Escape}");
    expect(trigger).toHaveFocus();
    await user.keyboard("{Shift>}D{/Shift}");
    expect((screen.getByRole("combobox", { name: "Search epics" }) as HTMLInputElement).value).toBe(
      "D"
    );
    expect(screen.getAllByRole("option").map((option) => option.textContent)).toEqual([
      "docs",
      "frontend",
    ]);
    expect(screen.getByTestId("handed").textContent).toBe("");
  } finally {
    view.unmount();
  }
});

test("Space on the closed trigger still opens the list with an empty search", async () => {
  const user = userEvent.setup();
  const view = render(<SingleHost initial="docs" options={["api", "docs", "frontend"]} />);
  try {
    const trigger = screen.getByRole("button", { name: pickNamed("Epic") });
    act(() => trigger.focus());
    await user.keyboard("f");
    expect((screen.getByRole("combobox", { name: "Search epics" }) as HTMLInputElement).value).toBe(
      "f"
    );
    await user.keyboard("{Escape}");
    expect(trigger).toHaveFocus();
    await user.keyboard(" ");
    openedAsClicked("docs");
    expect(screen.getAllByRole("option")).toHaveLength(3);
  } finally {
    view.unmount();
  }
});

test("a disabled or busy trigger opens on none of the keys that open an enabled one", async () => {
  const user = userEvent.setup();
  const keys = ["{ArrowDown}", "{Alt>}{ArrowDown}{/Alt}", "{ArrowUp}", "d"];
  const view = render(<SingleHost options={["api", "docs"]} />);
  try {
    const trigger = screen.getByRole("button", { name: "Epic" });
    for (const state of [{ ariaDisabled: true }, { disabled: true }]) {
      view.rerender(<SingleHost {...state} options={["api", "docs"]} />);
      for (const key of keys) {
        act(() => trigger.focus());
        await user.keyboard(key);
        expect(screen.queryByRole("listbox"), key).not.toBeInTheDocument();
        expect(trigger, key).toHaveAttribute("aria-expanded", "false");
      }
    }

    view.rerender(<SingleHost options={["api", "docs"]} />);
    for (const key of keys) {
      act(() => trigger.focus());
      await user.keyboard(key);
      expect(screen.queryByRole("listbox"), key).toBeInTheDocument();
      await user.keyboard("{Escape}");
    }
  } finally {
    view.unmount();
  }
});

test("every close tells the host what closed the list: a pick, Escape, Tab, a press outside, the trigger", async () => {
  const user = userEvent.setup();
  const view = render(<SingleHost initial="api" options={["api", "docs"]} />);
  try {
    const trigger = screen.getByRole("button", { name: pickNamed("Epic") });
    await user.click(trigger);
    await user.click(screen.getByRole("option", { name: "docs" }));
    await user.click(trigger);
    await user.keyboard("{Escape}");
    await user.click(trigger);
    await user.tab();
    await user.click(trigger);
    await user.click(document.body);
    await user.click(trigger);
    await user.click(trigger);
    expect(screen.getByTestId("closings").textContent).toBe("pick,escape,tab,press,trigger");
  } finally {
    view.unmount();
  }
});

test("the trigger names the open list's panel, the host's marks are on the trigger and the text box, and focusOnOpen false leaves the focus", async () => {
  const user = userEvent.setup();
  const view = render(
    <SingleHost
      focusOnOpen={false}
      marks={{ search: { "data-test-search": "" }, trigger: { "data-test-trigger": "" } }}
      options={["api", "docs"]}
    />
  );
  try {
    const trigger = screen.getByRole("button", { name: "Epic" });
    expect(trigger).toHaveAttribute("data-test-trigger", "");
    expect(trigger).not.toHaveAttribute("aria-controls");
    await user.click(trigger);
    expect(trigger).toHaveFocus();
    const panel = panelOf(trigger);
    const search = screen.getByRole("combobox", { name: "Search epics" });
    expect(search).toHaveAttribute("data-test-search", "");
    expect(panel.contains(search)).toBe(true);
    expect(panel.contains(screen.getByRole("listbox", { name: "Epic options" }))).toBe(true);
  } finally {
    view.unmount();
  }
});

test("a close the host makes while the focus is outside the list leaves the focus there", async () => {
  const user = userEvent.setup();
  const view = render(<SingleHost options={["api", "docs"]} />);
  try {
    await user.click(screen.getByRole("button", { name: "Epic" }));
    const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
    act(() => elsewhere.focus());
    await user.keyboard("{Enter}");
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    expect(elsewhere).toHaveFocus();
  } finally {
    view.unmount();
  }
});

function OpenHost({
  dropPicked = false,
  onCreate,
  options,
  pickedFirst = false,
}: {
  dropPicked?: boolean;
  onCreate?: (value: string) => void;
  options: string[];
  pickedFirst?: boolean;
}) {
  const [selected, setSelected] = useState<string[]>([]);
  const ordered = pickedFirst
    ? [...options].sort(
        (left, right) =>
          Number(selected.includes(right)) - Number(selected.includes(left)) ||
          left.localeCompare(right)
      )
    : options;
  return (
    <>
      <MultiSelect
        emptyMessage="Nothing here."
        label="Labels"
        onChange={setSelected}
        onCreate={onCreate}
        onOpenChange={() => undefined}
        open
        options={dropPicked ? ordered.filter((option) => !selected.includes(option)) : ordered}
        searchLabel="Search labels"
        selected={selected}
      />
      <output data-testid="selected">{selected.join(",")}</output>
    </>
  );
}

test("a keyboard press of Clear, by Enter or Space, empties the pick and the focus stays in the search box", async () => {
  const user = userEvent.setup();
  const view = render(<OpenHost options={["api", "docs"]} />);
  try {
    const search = screen.getByRole("combobox", { name: "Search labels" });
    expect(search).toHaveFocus();
    for (const key of ["{Enter}", " "]) {
      await user.keyboard("{Enter}");
      expect(screen.getByTestId("selected").textContent).toBe("api");
      screen.getByRole("button", { name: "Clear labels" }).focus();
      expect(screen.getByRole("button", { name: "Clear labels" })).toHaveFocus();
      await user.keyboard(key);
      expect(screen.getByTestId("selected").textContent).toBe("");
      expect(screen.queryByRole("button", { name: "Clear labels" })).not.toBeInTheDocument();
      expect(search).toHaveFocus();
    }
  } finally {
    view.unmount();
  }
});

test("a keyboard press of the Create row makes the value and the focus stays in the search box", async () => {
  const user = userEvent.setup();
  const created: string[] = [];
  const view = render(<OpenHost onCreate={(value) => created.push(value)} options={["docs"]} />);
  try {
    const search = screen.getByRole("combobox", { name: "Search labels" });
    await user.click(search);
    await user.paste("urgent");
    screen.getByRole("option", { name: 'Create "urgent"' }).focus();
    expect(screen.getByRole("option", { name: 'Create "urgent"' })).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(created).toEqual(["urgent"]);
    expect(screen.queryByRole("option", { name: /Create/ })).not.toBeInTheDocument();
    expect(search).toHaveFocus();
  } finally {
    view.unmount();
  }
});

function dropFocusOnMove(parent: HTMLElement): void {
  const { appendChild, insertBefore } = parent;
  const blurMoved = (node: Node) => {
    const focused = document.activeElement;
    if (node.parentNode === parent && focused instanceof HTMLElement && node.contains(focused)) {
      focused.blur();
    }
  };
  parent.insertBefore = <T extends Node>(node: T, child: Node | null): T => {
    blurMoved(node);
    return insertBefore.call(parent, node, child) as T;
  };
  parent.appendChild = <T extends Node>(node: T): T => {
    blurMoved(node);
    return appendChild.call(parent, node) as T;
  };
}

// If this test fails because it is brittle, delete it.
test("a focused row that moves as the reader unpicks it keeps the focus", async () => {
  const user = userEvent.setup();
  const view = render(<OpenHost options={["api", "bug", "docs"]} pickedFirst />);
  try {
    dropFocusOnMove(screen.getByRole("listbox", { name: "Labels options" }));
    await user.keyboard("{Enter}");
    await user.keyboard("{ArrowDown}");
    await user.keyboard("{Enter}");
    expect(screen.getByTestId("selected").textContent).toBe("api,bug");
    const api = screen.getByRole("option", { name: "api" });
    expect(screen.getAllByRole("option")[0], "the picked rows are not drawn first").toBe(api);
    api.focus();
    await user.click(api);
    expect(screen.getByTestId("selected").textContent).toBe("bug");
    expect(screen.getAllByRole("option")[1], "the unpicked row did not move").toBe(api);
    expect(api, "React keeps a moved row's focus, and the row lost it").toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a focused row that stays in its place as it is pressed keeps the focus", async () => {
  const user = userEvent.setup();
  const view = render(<OpenHost options={["api", "bug", "docs"]} />);
  try {
    const bug = screen.getByRole("option", { name: "bug" });
    bug.focus();
    await user.keyboard("{Enter}");
    expect(screen.getByTestId("selected").textContent).toBe("bug");
    expect(screen.getAllByRole("option")[1], "the picked row left its place").toBe(bug);
    expect(bug, "the row stayed in its place, and its pick took the focus off it").toHaveFocus();
    await user.keyboard(" ");
    expect(screen.getByTestId("selected").textContent).toBe("");
    expect(bug, "the row stayed in its place, and its unpick took the focus off it").toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a focused row that its pick takes off the page gives the focus to the search box", async () => {
  const user = userEvent.setup();
  const view = render(<OpenHost dropPicked options={["api", "bug", "docs"]} />);
  try {
    const search = screen.getByRole("combobox", { name: "Search labels" });
    const bug = screen.getByRole("option", { name: "bug" });
    bug.focus();
    await user.keyboard("{Enter}");
    expect(screen.getByTestId("selected").textContent).toBe("bug");
    expect(bug.isConnected, "the picked row is still on the page").toBe(false);
    expect(
      search,
      "the pick took the row off the page, and the focus did not go to the search box"
    ).toHaveFocus();
  } finally {
    view.unmount();
  }
});

// If this test fails because it is brittle, delete it.
test("where the engine still names a removed row focused, a focused row that its pick takes off the page gives the focus to the search box", async () => {
  const user = userEvent.setup();
  const restore = keepRemovedFocus();
  const view = render(<OpenHost dropPicked options={["api", "bug", "docs"]} />);
  try {
    const search = screen.getByRole("combobox", { name: "Search labels" });
    const bug = screen.getByRole("option", { name: "bug" });
    bug.focus();
    await user.keyboard("{Enter}");
    expect(screen.getByTestId("selected").textContent).toBe("bug");
    expect(bug.isConnected, "the picked row is still on the page").toBe(false);
    expect(
      search,
      "the engine still named the removed row focused, and the focus did not go to the search box"
    ).toHaveFocus();
  } finally {
    view.unmount();
    restore();
  }
});

function LaterHost({ answers }: { readonly answers: (() => void)[] }) {
  const [selected, setSelected] = useState<string[]>([]);
  return (
    <MultiSelect
      emptyMessage="Nothing here."
      label="Labels"
      onChange={(next) => answers.push(() => setSelected(next))}
      onOpenChange={() => undefined}
      open
      options={["api", "bug", "docs"].filter((option) => !selected.includes(option))}
      searchLabel="Search labels"
      selected={selected}
    />
  );
}

test("a focused row that the host's later answer to its pick takes off the page gives the focus to the search box in the commit of that answer", async () => {
  const user = userEvent.setup();
  const answers: (() => void)[] = [];
  const view = render(<LaterHost answers={answers} />);
  try {
    const search = screen.getByRole("combobox", { name: "Search labels" });
    const bug = screen.getByRole("option", { name: "bug" });
    bug.focus();
    await user.keyboard("{Enter}");
    expect(answers.length, "the pick was not handed to the host").toBe(1);
    expect(bug, "the press's own commit took the focus off the row it kept").toHaveFocus();
    act(() => answers.shift()?.());
    expect(bug.isConnected, "the answer did not take the row off the page").toBe(false);
    expect(
      search,
      "the answer took the row off the page, and the focus did not go to the search box"
    ).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a press of a row the focus is not on, which its pick takes off the page, leaves the focus where it is", async () => {
  const user = userEvent.setup();
  const view = render(<OpenHost dropPicked options={["api", "bug", "docs"]} />);
  try {
    const search = screen.getByRole("combobox", { name: "Search labels" });
    expect(search).toHaveFocus();
    const bug = screen.getByRole("option", { name: "bug" });
    await user.click(bug);
    expect(screen.getByTestId("selected").textContent).toBe("bug");
    expect(bug.isConnected, "the picked row is still on the page").toBe(false);
    expect(search, "a pointer press of a row took the focus out of the search box").toHaveFocus();

    screen.getByRole("option", { name: "api" }).focus();
    view.rerender(<OpenHost dropPicked options={["bug", "docs"]} />);
    expect(
      document.body,
      "new options took the focused row away, and its focus did not fall to the page's body"
    ).toHaveFocus();
    const docs = screen.getByRole("option", { name: "docs" });
    // A click with no pointer press before it: user-event has no form for it.
    fireEvent.click(docs);
    expect(screen.getByTestId("selected").textContent).toBe("bug,docs");
    expect(docs.isConnected, "the picked row is still on the page").toBe(false);
    expect(
      document.body,
      "a press of a row the focus was not on moved the focus off the page's body"
    ).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a single pick tells its host where a focus arriving on its trigger came from, and not of the focus its list hands back", async () => {
  const user = userEvent.setup();
  const arrivals: string[] = [];
  const view = render(
    <SingleHost
      onTriggerFocus={(from) => arrivals.push(from?.textContent ?? "nowhere")}
      options={["Lease", "Mirror"]}
    />
  );
  try {
    const trigger = screen.getByRole("button", { name: pickNamed("Epic") });
    act(() => screen.getByRole("button", { name: "Elsewhere" }).focus());
    await user.tab({ shift: true });
    expect(trigger).toHaveFocus();
    expect(arrivals).toEqual(["Elsewhere"]);

    await user.keyboard("{Enter}");
    expect(screen.getByRole("combobox", { name: "Search epics" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(trigger).toHaveFocus();
    await user.keyboard("{Enter}");
    await user.tab();
    expect(trigger).toHaveFocus();
    await user.keyboard("{Enter}");
    await user.keyboard("{ArrowDown}{Enter}");
    expect(trigger).toHaveFocus();
    expect(screen.getByTestId("handed").textContent).toBe("Mirror");
    await user.click(trigger);
    await user.click(trigger);
    expect(trigger).toHaveAttribute("aria-expanded", "false");
    expect(trigger).toHaveFocus();
    expect(arrivals).toEqual(["Elsewhere"]);

    act(() => screen.getByRole("button", { name: "Elsewhere" }).focus());
    await user.click(trigger);
    expect(arrivals).toEqual(["Elsewhere", "Elsewhere"]);
  } finally {
    view.unmount();
  }
});

test("on the new issue page an open list and each of its parts take that page's colours", async () => {
  const user = userEvent.setup();
  const seen: Record<string, Record<string, boolean | string | null | undefined>> = {};
  for (const page of ["the issue page", "another page"]) {
    const view = render(
      page === "the issue page" ? (
        <NoTooltips>
          <Host options={["Bug", "Docs"]} />
        </NoTooltips>
      ) : (
        <Host options={["Bug", "Docs"]} />
      )
    );
    try {
      await user.click(screen.getByRole("button", { name: /^Labels/ }));
      const row = screen.getByRole("option", { name: "Bug" });
      await user.click(row);
      const list = screen.getByRole("listbox");
      const search = screen.getByRole("combobox");
      const clear = screen.getByRole("button", { name: /^Clear/ });
      const panel = list.closest("[data-anchored-panel]");
      const head = search.closest("label");
      const foot = clear.parentElement;
      const parts = { clear, foot, head, panel, row, search, tick: row.firstElementChild };
      seen[page] = {
        ...Object.fromEntries(
          Object.entries(parts).map(([name, part]) => [name, part?.getAttribute("data-palette")])
        ),
        inThePanelItself: [head, list, foot].every((part) => part?.parentElement === panel),
      };
    } finally {
      view.unmount();
    }
  }
  const allTake = (palette: string | null) => ({
    clear: palette,
    foot: palette,
    head: palette,
    inThePanelItself: true,
    panel: palette,
    row: palette,
    search: palette,
    tick: palette,
  });
  expect(seen).toEqual({ "another page": allTake(null), "the issue page": allTake("page") });
});

const LEVEL_KEYS: Readonly<Record<string, string>> = { low: "2", mid: "1", top: "0" };

function KeyedMenu({
  follows = () => true,
  givesClose,
  onPick = () => undefined,
  restore,
}: {
  follows?: (open: boolean) => boolean;
  givesClose?: (close: () => void) => void;
  onPick?: (value: string) => void;
  restore?: (card: HTMLElement | null) => HTMLElement | false | null;
}) {
  const [open, setOpen] = useState(false);
  const [value, setValue] = useState("mid");
  const [card, setCard] = useState<HTMLElement | null>(null);
  useEffect(() => givesClose?.(() => setOpen(false)), [givesClose]);
  return (
    // biome-ignore lint/a11y/noNoninteractiveTabindex: the card of a board takes the focus itself.
    <article aria-label="Card" ref={setCard} tabIndex={0}>
      <MultiSelect
        emptyMessage="Nothing here."
        menuKeys
        label="Level"
        mode="single"
        onOpenChange={(next) => {
          if (follows(next)) setOpen(next);
        }}
        onPick={(picked) => {
          onPick(picked);
          setValue(picked);
        }}
        open={open}
        options={["none", "top", "mid", "low"]}
        optionShortcut={(option) => LEVEL_KEYS[option]}
        restoreFocusTo={restore === undefined ? undefined : () => restore(card)}
        searchLabel="Search levels"
        value={value}
      />
      <button onClick={() => setOpen(true)} type="button">
        Open by key
      </button>
    </article>
  );
}

function keyedMenu(props: Parameters<typeof KeyedMenu>[0] = {}) {
  const picks: string[] = [];
  render(<KeyedMenu onPick={(picked) => picks.push(picked)} {...props} />);
  return {
    card: screen.getByRole("article", { name: "Card" }),
    picks,
    trigger: screen.getByRole("button", { name: pickNamed("Level") }),
    user: userEvent.setup(),
  };
}

const levelBox = () => screen.getByRole("combobox", { name: "Search levels" });
const markedLevel = () =>
  document.getElementById(levelBox().getAttribute("aria-activedescendant") ?? "");

test("an option's key picks it at once as a click does, and stands at the row's end outside its name", async () => {
  const { picks, trigger, user } = keyedMenu();
  await user.click(trigger);
  expect(markedLevel()).toBe(screen.getByRole("option", { name: "mid" }));
  expect(
    screen
      .getAllByRole("option")
      .map((option) => [option.textContent, option.getAttribute("aria-keyshortcuts")])
  ).toEqual([
    ["none", null],
    ["top0", "0"],
    ["mid1", "1"],
    ["low2", "2"],
  ]);
  let clicks = 0;
  screen.getByRole("option", { name: "top" }).addEventListener("click", () => (clicks += 1));
  await user.keyboard("0");
  expect(picks).toEqual(["top"]);
  expect(clicks).toBe(1);
  expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
  expect(trigger).toHaveFocus();

  await user.click(trigger);
  await user.keyboard("lo");
  expect(levelBox()).toHaveValue("lo");
  await user.keyboard("0");
  expect(levelBox()).toHaveValue("lo");
  expect(picks).toEqual(["top"]);
  await user.keyboard("2");
  expect(picks).toEqual(["top", "low"]);
});

test("a held key picks once, and neither the control nor the page hears its repeats", async () => {
  const { picks, trigger, user } = keyedMenu();
  const heard: string[] = [];
  const onPage = ({ key }: KeyboardEvent) => heard.push(key);
  const repeats = (key: string, code = `Digit${key}`) => {
    for (let at = 0; at < 4; at += 1) {
      fireEvent.keyDown(document.activeElement as Element, { code, key, repeat: true });
    }
  };
  await user.click(trigger);
  window.addEventListener("keydown", onPage);
  try {
    await user.keyboard("{0>}");
    repeats("0");
    repeats(")", "Digit0");
    expect(picks).toEqual(["top"]);
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    expect(trigger).toHaveFocus();
    await user.keyboard("{/0}{2>}");
    repeats("2");
    expect(markedLevel()).toBe(screen.getByRole("option", { name: "low" }));
    expect(levelBox()).toHaveValue("");
    expect(picks).toEqual(["top"]);
    await user.keyboard("{/2}");
    heard.length = 0;
    await user.keyboard("{Enter>}");
    repeats("Enter");
    await user.keyboard("{/Enter}");
    expect(picks).toEqual(["top", "low"]);
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    expect(heard).toEqual(["Enter"]);
    await user.keyboard("j");
    expect(levelBox()).toHaveValue("j");
  } finally {
    window.removeEventListener("keydown", onPage);
  }
});

test("a held key that has picked types nothing into the text box that gets the focus, and one that has picked nothing goes on in the next box", async () => {
  const box = document.createElement("input");
  document.body.append(box);
  const passes = (key: string, repeat: boolean) =>
    fireEvent.keyDown(document.activeElement as Element, { code: `Digit${key}`, key, repeat });
  try {
    const { picks, trigger, user } = keyedMenu({ restore: () => box });
    await user.click(trigger);
    await user.keyboard("{0>}");
    expect(picks).toEqual(["top"]);
    expect(box).toHaveFocus();
    expect(passes("0", true)).toBe(false);
    await user.keyboard("{/0}");
    expect(passes("0", false)).toBe(true);
    expect(passes("0", true)).toBe(true);
    await user.keyboard("{/0}");

    await user.click(trigger);
    await user.keyboard("lo{0>}");
    expect(picks).toEqual(["top"]);
    expect(passes("0", true)).toBe(false);
    expect(levelBox()).toHaveValue("lo");
    act(() => box.focus());
    expect(passes("0", true)).toBe(true);
  } finally {
    box.remove();
  }
});

test.each([COMPOSING, KEY_CODE_229])(
  "a key that an input method takes (%o) picks nothing",
  async (mark) => {
    const { picks, trigger, user } = keyedMenu();
    await user.click(trigger);
    pressInputMethodKey(levelBox(), "0", mark);
    expect(picks).toEqual([]);
    expect(screen.getByRole("listbox")).toBeInTheDocument();
  }
);

test("Home and End move the mark and write nothing, and with a modifier the text box keeps them", async () => {
  const { picks, trigger, user } = keyedMenu();
  await user.click(trigger);
  await user.keyboard("{End}");
  expect(markedLevel()).toBe(screen.getByRole("option", { name: "low" }));
  await user.keyboard("{Home}");
  expect(markedLevel()).toBe(screen.getByRole("option", { name: "none" }));
  for (const modifier of ["Shift", "Control", "Alt", "Meta"]) {
    await user.keyboard(`{${modifier}>}{End}{/${modifier}}`);
    expect(markedLevel()).toBe(screen.getByRole("option", { name: "none" }));
  }
  for (const modifier of ["Control", "Alt", "Meta"]) {
    await user.keyboard(`{${modifier}>}0{/${modifier}}`);
  }
  expect(picks).toEqual([]);
});

test.each([
  ["a pick by key", "0"],
  ["a pick by Enter", "{ArrowUp}{Enter}"],
  ["Escape", "{Escape}"],
  ["Tab", "{Tab}"],
])("%s gives the focus back to what restoreFocusTo names", async (_how, keys) => {
  const { card, user } = keyedMenu({ restore: (named) => named });
  act(() => card.focus());
  await user.click(screen.getByRole("button", { name: "Open by key" }));
  expect(levelBox()).toHaveFocus();
  await user.keyboard(keys);
  expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
  expect(card).toHaveFocus();
});

test.each(["outside", "on the control"])(
  "a press %s closes the list and gives the focus back to what restoreFocusTo names",
  async (where) => {
    const { card, picks, trigger, user } = keyedMenu({ restore: (named) => named });
    await user.click(screen.getByRole("button", { name: "Open by key" }));
    await user.click(where === "outside" ? document.body : trigger);
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    expect(card).toHaveFocus();
    expect(picks).toEqual([]);
  }
);

test.each([
  ["a pick by key", "0"],
  ["a pick by Enter", "{Enter}"],
  ["a pick by press", "row"],
  ["Escape", "{Escape}"],
  ["Tab", "{Tab}"],
  ["a press outside", "outside"],
  ["a press on the control", "control"],
  ["the page", "page"],
])("%s asks restoreFocusTo once, whatever it answers", async (_how, way) => {
  const asked: unknown[] = [];
  for (const answer of [(card: HTMLElement | null) => card, () => false as const, () => null]) {
    let closes: () => void = () => undefined;
    asked.length = 0;
    const { trigger, user } = keyedMenu({
      givesClose: (close) => {
        closes = close;
      },
      restore: (card) => {
        asked.push(answer(card));
        return answer(card);
      },
    });
    for (const time of [1, 2]) {
      await user.click(trigger);
      expect(asked).toHaveLength(time - 1);
      if (way === "row") await user.click(screen.getByRole("option", { name: "low" }));
      else if (way === "outside") await user.click(document.body);
      else if (way === "control") await user.click(trigger);
      else if (way === "page") act(() => closes());
      else await user.keyboard(way);
      expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
      expect(asked).toHaveLength(time);
    }
    cleanup();
  }
});

test("the control takes the focus when restoreFocusTo names nothing that can take it", async () => {
  const gone = document.createElement("button");
  for (const restore of [() => null, () => gone]) {
    const { trigger, user } = keyedMenu({ restore });
    await user.click(trigger);
    await user.keyboard("{Escape}");
    expect(trigger).toHaveFocus();
    cleanup();
  }
});

test("a pick arms its focus for the element that gets it back and for the control, and Escape arms neither", async () => {
  const armed: boolean[][] = [];
  const read = () => [card, trigger].map((element) => causedByReader(element));
  const { card, trigger, user } = keyedMenu({
    onPick: () => armed.push(read()),
    restore: (named) => named,
  });
  await user.click(trigger);
  await user.keyboard("{Escape}");
  expect(read()).toEqual([false, false]);
  await user.click(trigger);
  await user.keyboard("0");
  await user.click(trigger);
  await user.keyboard("{End}{Enter}");
  await user.click(trigger);
  await user.click(screen.getByRole("option", { name: "none" }));
  expect(armed).toEqual([
    [true, true],
    [true, true],
    [true, true],
  ]);
});

function PageWithOpener({ opened }: { opened: () => void }) {
  useKeymap("global", [
    {
      effect: "moves the reader",
      id: "open-other",
      inEditable: true,
      keys: "p",
      label: "Open the other list",
      run: opened,
      when: () => !(document.activeElement instanceof HTMLInputElement),
    },
    { effect: "moves nothing", id: "plain", keys: "l", label: "A key of the page", run: opened },
  ]);
  return <KeyedMenu />;
}

test.each(["2", "l"])(
  "a page that does not open the list for %s finds it on its value when it opens it later",
  async (key) => {
    let refuses = true;
    const { trigger, user } = keyedMenu({ follows: () => !refuses });
    act(() => trigger.focus());
    await user.keyboard(key);
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    refuses = false;
    await user.click(screen.getByRole("button", { name: "Open by key" }));
    expect(levelBox()).toHaveValue("");
    expect(markedLevel()).toBe(screen.getByRole("option", { name: "mid" }));
  }
);

test("a list that the page keeps open after a pick keeps the focus, and gives it back once the page closes it", async () => {
  let closes: () => void = () => undefined;
  const { card, picks, user } = keyedMenu({
    follows: (next) => next,
    givesClose: (close) => {
      closes = close;
    },
    restore: (named) => named,
  });
  await user.click(screen.getByRole("button", { name: "Open by key" }));
  await user.keyboard("0");
  expect(picks).toEqual(["top"]);
  expect(levelBox()).toHaveFocus();
  await user.keyboard("2");
  expect(picks).toEqual(["top", "low"]);
  expect(levelBox()).toHaveFocus();
  act(() => closes());
  expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
  expect(card).toHaveFocus();
});

test("a page's key that acts on a list's control reaches the page there, and every other letter opens the list with it", async () => {
  let opened = 0;
  render(
    <KeymapProvider>
      <PageWithOpener opened={() => (opened += 1)} />
    </KeymapProvider>
  );
  const user = userEvent.setup();
  const trigger = screen.getByRole("button", { name: pickNamed("Level") });
  act(() => trigger.focus());
  await user.keyboard("p");
  expect(opened).toBe(1);
  expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
  await user.keyboard("l");
  expect(opened).toBe(1);
  expect(levelBox()).toHaveValue("l");
  await user.keyboard("p");
  expect(opened).toBe(1);
  expect(levelBox()).toHaveValue("lp");
});
