import { expect, test } from "bun:test";
import { act, createEvent, fireEvent, render, screen } from "@testing-library/react";
import type { MouseEvent } from "react";
import { Tab, TabList, TabPanel, Tabs } from "./index";

const tab = (name: string) => screen.getByRole("tab", { name });
const selected = () =>
  screen.getAllByRole("tab").filter((each) => each.getAttribute("aria-selected") === "true");

const stops = () =>
  screen.getAllByRole("tab").flatMap((each) => (each.tabIndex === 0 ? [each.textContent] : []));

function Three({ onPress, tabId }: { onPress?: () => void; tabId?: string }) {
  return (
    <Tabs defaultValue="overview">
      <TabList aria-label="Sections">
        <Tab id={tabId} onClick={onPress} value="overview">
          Overview
        </Tab>
        <Tab value="notes">Notes</Tab>
        <Tab value="files">Files</Tab>
      </TabList>
      <TabPanel value="overview">About the project</TabPanel>
      <TabPanel value="notes">Notes for the next review</TabPanel>
    </Tabs>
  );
}

test("the arrows go round the tabs, Home and End go to the ends, and a key with a modifier stays the browser's", () => {
  render(<Three />);
  act(() => tab("Overview").focus());
  const press = (key: string, modifier = {}) => {
    const from = document.activeElement ?? document.body;
    const event = createEvent.keyDown(from, { key, ...modifier });
    fireEvent(from, event);
    return [document.activeElement?.textContent, event.defaultPrevented];
  };
  expect(press("ArrowLeft")).toEqual(["Files", true]);
  expect(press("ArrowRight")).toEqual(["Overview", true]);
  expect(press("End")).toEqual(["Files", true]);
  expect(press("Home")).toEqual(["Overview", true]);
  expect(press("Home")).toEqual(["Overview", true]);
  expect(press("j")).toEqual(["Overview", false]);
  for (const modifier of ["altKey", "ctrlKey", "metaKey", "shiftKey"]) {
    expect(press("ArrowRight", { [modifier]: true }), modifier).toEqual(["Overview", false]);
  }
});

test("a tab's panel is a Tab stop unless the page says otherwise", () => {
  render(
    <>
      <Tabs value="overview">
        <TabPanel value="overview">Words alone</TabPanel>
      </Tabs>
      <Tabs value="overview">
        <TabPanel tabIndex={-1} value="overview">
          A form with its own stops
        </TabPanel>
      </Tabs>
    </>
  );
  expect(screen.getAllByRole("tabpanel").map((panel) => panel.tabIndex)).toEqual([0, -1]);
});

test("a key that the page has handled on a tab does not move the focus again", () => {
  render(
    <Tabs value="overview">
      <TabList aria-label="Sections">
        <Tab onKeyDown={(event) => event.preventDefault()} value="overview">
          Overview
        </Tab>
        <Tab value="notes">Notes</Tab>
      </TabList>
    </Tabs>
  );
  act(() => tab("Overview").focus());
  fireEvent.keyDown(tab("Overview"), { key: "ArrowRight" });
  expect(document.activeElement).toBe(tab("Overview"));
});

test("the Tab key stops once, at the tab that has the focus, and at the selected tab once the focus has left the list", () => {
  render(<Three />);
  expect(stops()).toEqual(["Overview"]);
  act(() => tab("Overview").focus());
  fireEvent.keyDown(tab("Overview"), { key: "ArrowRight" });
  expect(stops()).toEqual(["Notes"]);
  fireEvent.keyDown(tab("Notes"), { key: "ArrowRight" });
  expect(stops()).toEqual(["Files"]);
  act(() => tab("Files").blur());
  expect(stops()).toEqual(["Overview"]);
  fireEvent.click(tab("Files"));
  expect(stops()).toEqual(["Files"]);
});

function Sections({ names, value }: { names: readonly string[]; value: string }) {
  return (
    <Tabs value={value}>
      <TabList aria-label="Sections">
        {names.map((name) => (
          <Tab key={name} value={name}>
            {name}
          </Tab>
        ))}
      </TabList>
    </Tabs>
  );
}

test("the Tab key stops at the selected tab once the tab that had the focus last is gone, also when that tab comes back", () => {
  const { rerender } = render(<Sections names={["Comments", "Pinned"]} value="Comments" />);
  act(() => tab("Pinned").focus());
  expect(stops()).toEqual(["Pinned"]);
  rerender(<Sections names={["Comments"]} value="Comments" />);
  expect(stops()).toEqual(["Comments"]);
  rerender(<Sections names={["Comments", "Pinned"]} value="Comments" />);
  expect(stops()).toEqual(["Comments"]);
});

test("the Tab key stops at a tab that the page selects, whatever tab was pressed under the same selection before", () => {
  const names = ["Comments", "Pinned"];
  const { rerender } = render(<Sections names={names} value="Comments" />);
  act(() => tab("Pinned").focus());
  rerender(<Sections names={names} value="Pinned" />);
  expect(stops()).toEqual(["Pinned"]);
  rerender(<Sections names={names} value="Comments" />);
  expect(stops()).toEqual(["Comments"]);
});

test("the Tab key stops at the first tab while the selected tab is not in the list", () => {
  const { rerender } = render(<Sections names={["Comments", "Pinned"]} value="Pinned" />);
  act(() => tab("Pinned").focus());
  rerender(<Sections names={["Comments", "History"]} value="Pinned" />);
  expect(stops()).toEqual(["Comments"]);
  rerender(<Sections names={["Overview", "Comments", "History"]} value="Pinned" />);
  expect(stops()).toEqual(["Overview"]);
  rerender(<Sections names={["Overview", "Comments", "Pinned"]} value="Pinned" />);
  expect(stops()).toEqual(["Pinned"]);
});

test("the Tab key stops at the first tab of a list that is drawn without the selected one", () => {
  render(<Sections names={["Comments", "History"]} value="Pinned" />);
  expect(stops()).toEqual(["Comments"]);
});

test("Space presses a tab once, when the key goes down, however long it is held", () => {
  let presses = 0;
  render(<Three onPress={() => presses++} />);
  fireEvent.click(tab("Notes"));
  act(() => tab("Overview").focus());
  fireEvent.keyDown(tab("Overview"), { key: " " });
  expect(selected()).toEqual([tab("Overview")]);
  fireEvent.keyDown(tab("Overview"), { key: " ", repeat: true });
  fireEvent.keyUp(tab("Overview"), { key: " " });
  expect(presses).toBe(1);
});

for (const [refused, props] of [
  ["whose press the caller prevents", { onClick: (event: MouseEvent) => event.preventDefault() }],
  ["with aria-disabled", { "aria-disabled": true }],
] as const) {
  test(`a tab ${refused} is not selected by a press or by Space, and nobody is told`, () => {
    const told: string[] = [];
    render(
      <Tabs defaultValue="overview" onValueChange={(value) => told.push(value)}>
        <TabList aria-label="Sections">
          <Tab value="overview">Overview</Tab>
          <Tab {...props} value="notes">
            Notes
          </Tab>
        </TabList>
      </Tabs>
    );
    const names = () => selected().map((each) => each.textContent);
    fireEvent.click(tab("Notes"));
    expect([names(), told]).toEqual([["Overview"], []]);
    fireEvent.keyDown(tab("Notes"), { key: " " });
    expect([names(), told]).toEqual([["Overview"], []]);
  });
}

test("a caller that holds the value hears of each other tab that is pressed, and the selection stays its own", () => {
  const heard: string[] = [];
  render(
    <Tabs onValueChange={(value) => heard.push(value)} value="overview">
      <TabList aria-label="Sections">
        <Tab value="overview">Overview</Tab>
        <Tab value="notes">Notes</Tab>
      </TabList>
    </Tabs>
  );
  fireEvent.click(tab("Overview"));
  fireEvent.click(tab("Notes"));
  expect(heard).toEqual(["notes"]);
  expect(selected()).toEqual([tab("Overview")]);
});

test("only the selected tab's panel is drawn, named by its tab, whose id a caller may choose", () => {
  render(<Three tabId="project-overview-tab" />);
  const overview = screen.getByRole("tabpanel", { name: "Overview" });
  expect(overview.getAttribute("aria-labelledby")).toBe("project-overview-tab");
  expect(tab("Overview").getAttribute("aria-controls")).toBe(overview.id);
  fireEvent.click(tab("Notes"));
  const notes = screen.getByRole("tabpanel", { name: "Notes" });
  expect(screen.getAllByRole("tabpanel")).toEqual([notes]);
  expect(tab("Notes").getAttribute("aria-controls")).toBe(notes.id);
  expect(tab("Overview").hasAttribute("aria-controls")).toBe(false);
});

test("an inert tab names its panel and is no stop of the keys", () => {
  render(
    <Tabs value="notes">
      <TabList aria-label="Row">
        <Tab value="overview">Overview</Tab>
        <Tab value="files">Files</Tab>
        <Tab inert value="notes">
          Notes
        </Tab>
      </TabList>
      <TabPanel value="notes">Words</TabPanel>
    </Tabs>
  );
  expect(screen.getByRole("tabpanel", { name: "Notes" }).textContent).toBe("Words");
  expect(tab("Overview").getAttribute("tabindex")).toBe("0");
  tab("Overview").focus();
  fireEvent.keyDown(tab("Overview"), { key: "End" });
  expect(document.activeElement).toBe(tab("Files"));
  fireEvent.keyDown(tab("Files"), { key: "ArrowRight" });
  expect(document.activeElement).toBe(tab("Overview"));
});

function OneLine({ names, value }: { names: readonly string[]; value: string }) {
  return (
    <Tabs value={value}>
      <TabList aria-label="Row" oneLine>
        {names.map((name) => (
          <Tab key={name} value={name}>
            {name}
          </Tab>
        ))}
      </TabList>
    </Tabs>
  );
}

/** A row 100 px wide whose tabs stand side by side, each `width` px; it overflows while
 *  `overflows` says so. Returns what puts the real geometry back. */
function rowGeometry(read: () => { readonly overflows: boolean; readonly width: number }) {
  const realRect = HTMLElement.prototype.getBoundingClientRect;
  HTMLElement.prototype.getBoundingClientRect = function (this: HTMLElement) {
    const list = this.closest<HTMLElement>('[role="tablist"]');
    if (list === this) return new DOMRect(0, 0, 100, 44);
    if (list === null || this.getAttribute("role") !== "tab") return realRect.call(this);
    const at = [...list.querySelectorAll('[role="tab"]')].indexOf(this);
    return new DOMRect(at * read().width - list.scrollLeft, 0, read().width, 44);
  };
  const sizes = ["clientWidth", "scrollWidth"].map((name) => [
    name,
    Object.getOwnPropertyDescriptor(HTMLElement.prototype, name),
  ]) as [string, PropertyDescriptor | undefined][];
  Object.defineProperty(HTMLElement.prototype, "clientWidth", {
    configurable: true,
    get: () => 100,
  });
  Object.defineProperty(HTMLElement.prototype, "scrollWidth", {
    configurable: true,
    get(this: HTMLElement) {
      const { overflows, width } = read();
      return overflows ? this.querySelectorAll('[role="tab"]').length * width : 100;
    },
  });
  return () => {
    HTMLElement.prototype.getBoundingClientRect = realRect;
    for (const [name, size] of sizes) {
      if (size === undefined)
        delete (HTMLElement.prototype as unknown as Record<string, unknown>)[name];
      else Object.defineProperty(HTMLElement.prototype, name, size);
    }
  };
}

test("a one-line list that overflows brings its selected tab into sight again when a tab joins or the tabs grow, and not once the reader has scrolled it by hand; a list with room is left alone", () => {
  const observed = new Set<Element>();
  let resized = () => {};
  const realObserver = globalThis.ResizeObserver;
  globalThis.ResizeObserver = class {
    constructor(callback: ResizeObserverCallback) {
      resized = () => callback([], this);
    }
    observe(element: Element) {
      observed.add(element);
    }
    unobserve() {}
    disconnect() {
      observed.clear();
    }
  };
  let width = 20;
  let overflows = true;
  const restore = rowGeometry(() => ({ overflows, width }));
  try {
    const view = render(<OneLine names={["a", "b", "c"]} value="c" />);
    const row = screen.getByRole("tablist", { name: "Row" });
    expect(row.scrollLeft, "the selected tab stands in sight").toBe(0);

    width = 50;
    act(resized);
    expect(row.scrollLeft, "the tabs grew").toBe(50);

    view.rerender(<OneLine names={["a", "b", "joined", "c"]} value="c" />);
    expect(observed.has(tab("joined")), "the joined tab is watched").toBe(true);
    act(resized);
    expect(row.scrollLeft, "a tab joined before the selected one").toBe(100);

    row.scrollLeft = 0;
    fireEvent.scroll(row);
    width = 60;
    act(resized);
    expect(row.scrollLeft, "the reader scrolled the row by hand").toBe(0);

    view.rerender(<OneLine names={["a", "b", "joined", "c"]} value="b" />);
    expect(row.scrollLeft, "a tab selected after the scroll by hand").toBe(20);
    width = 70;
    act(resized);
    expect(row.scrollLeft, "the tabs grew after the new selection").toBe(40);

    overflows = false;
    row.scrollLeft = 0;
    fireEvent.scroll(row);
    view.rerender(<OneLine names={["a", "b", "joined", "c"]} value="c" />);
    expect(row.scrollLeft, "a list with room, selected past its right edge").toBe(0);
    act(resized);
    expect(row.scrollLeft, "a list with room, grown").toBe(0);
  } finally {
    globalThis.ResizeObserver = realObserver;
    restore();
  }
});

test("a tab that the focus reaches in a one-line list that overflows stands whole in the row", () => {
  const restore = rowGeometry(() => ({ overflows: true, width: 40 }));
  try {
    render(<OneLine names={["a", "b", "c", "d"]} value="a" />);
    const row = screen.getByRole("tablist", { name: "Row" });
    act(() => tab("a").focus());
    expect(row.scrollLeft, "the selected tab stands whole").toBe(0);
    fireEvent.keyDown(tab("a"), { key: "ArrowRight" });
    fireEvent.keyDown(tab("b"), { key: "ArrowRight" });
    expect(document.activeElement).toBe(tab("c"));
    expect(row.scrollLeft, "c, cut at the right edge, stands whole").toBe(20);
    fireEvent.keyDown(tab("c"), { key: "ArrowRight" });
    expect(row.scrollLeft, "d stands whole").toBe(60);
    fireEvent.keyDown(tab("d"), { key: "Home" });
    expect(row.scrollLeft, "a, out at the left, stands whole").toBe(0);
  } finally {
    restore();
  }
});
