import { expect, test } from "bun:test";
import { act, createEvent, fireEvent, render, screen } from "@testing-library/react";
import type { MouseEvent } from "react";
import { Tab, TabList, TabPanel, Tabs } from "./index";

const tab = (name: string) => screen.getByRole("tab", { name });
const selected = () =>
  screen.getAllByRole("tab").filter((each) => each.getAttribute("aria-selected") === "true");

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
  expect(press("j")).toEqual(["Overview", false]);
  for (const modifier of ["altKey", "ctrlKey", "metaKey", "shiftKey"]) {
    expect(press("ArrowRight", { [modifier]: true }), modifier).toEqual(["Overview", false]);
  }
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

test("the Tab key stops once, at the tab that had the focus last, and at another tab once that one is selected", () => {
  render(<Three />);
  const stops = () =>
    screen.getAllByRole("tab").flatMap((each) => (each.tabIndex === 0 ? [each.textContent] : []));
  expect(stops()).toEqual(["Overview"]);
  act(() => tab("Overview").focus());
  fireEvent.keyDown(tab("Overview"), { key: "ArrowRight" });
  expect(stops()).toEqual(["Notes"]);
  act(() => tab("Notes").blur());
  expect(stops()).toEqual(["Notes"]);
  fireEvent.click(tab("Files"));
  expect(stops()).toEqual(["Files"]);
});

test("the Tab key stops at the selected tab once the tab that had the focus last is gone", () => {
  const Sections = ({ names }: { names: readonly string[] }) => (
    <Tabs value="Comments">
      <TabList aria-label="Sections">
        {names.map((name) => (
          <Tab key={name} value={name}>
            {name}
          </Tab>
        ))}
      </TabList>
    </Tabs>
  );
  const { rerender } = render(<Sections names={["Comments", "Pinned"]} />);
  act(() => tab("Pinned").focus());
  expect([tab("Comments").tabIndex, tab("Pinned").tabIndex]).toEqual([-1, 0]);
  rerender(<Sections names={["Comments"]} />);
  expect(tab("Comments").tabIndex).toBe(0);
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
