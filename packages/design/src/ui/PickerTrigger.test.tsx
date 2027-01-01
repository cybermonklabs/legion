import { afterEach, expect, test } from "bun:test";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { Combobox, ComboboxTrigger } from "./Combobox";
import { PickerTrigger } from "./PickerTrigger";
import { Select, SelectTrigger } from "./Select";
import { TooltipsOff } from "./TooltipsOff";

afterEach(cleanup);

test("a trigger cuts a long value and keeps the whole of it in a tooltip, and where tooltips are off it shows the whole value", () => {
  const trigger = (
    <PickerTrigger wordsId="shown" wordsTitle="Version 2 - the plan after review">
      Version 2 - the plan after review
    </PickerTrigger>
  );
  const view = render(trigger);
  const cut = screen.getByText("Version 2 - the plan after review");
  expect(cut.id).toBe("shown");
  expect(cut.title).toBe("Version 2 - the plan after review");
  expect(cut.classList.contains("truncate")).toBe(true);
  view.unmount();

  render(<TooltipsOff>{trigger}</TooltipsOff>);
  const whole = screen.getByText("Version 2 - the plan after review");
  expect(whole.hasAttribute("title")).toBe(false);
  expect(whole.classList.contains("truncate")).toBe(false);
});

test.each([
  [
    "Select",
    <Select key="select">
      <SelectTrigger aria-label="List" sizing="content" wordsTitle="openai/model-a">
        openai/model-a
      </SelectTrigger>
    </Select>,
  ],
  [
    "Combobox",
    <Combobox items={["openai/model-a"]} key="combobox">
      <ComboboxTrigger aria-label="List" wordsTitle="openai/model-a">
        openai/model-a
      </ComboboxTrigger>
    </Combobox>,
  ],
])("the trigger of a %s has the box, the cut words and the arrow of a PickerTrigger", (_, list) => {
  render(
    <>
      <PickerTrigger aria-label="Own" sizing="content" wordsTitle="openai/model-a">
        openai/model-a
      </PickerTrigger>
      {list}
    </>
  );
  const own = screen.getByRole("button", { name: "Own" });
  const trigger = document.querySelector<HTMLElement>('[aria-label="List"]');
  expect(trigger?.innerHTML).toBe(own.innerHTML);
  const box = [...own.classList].filter((name) => name !== "max-w-full");
  expect([...(trigger?.classList ?? [])]).toEqual(expect.arrayContaining(box));
});

test.each(["plain", "bare", "head", "head-tight"] as const)(
  "a %s trigger shows what it is given, with no arrow, cut or tooltip of its own",
  (look) => {
    render(
      <PickerTrigger look={look} wordsId="shown" wordsTitle="P1, from the epic">
        <b>P1</b>
      </PickerTrigger>
    );
    const trigger = screen.getByRole("button", { name: "P1" });
    expect(trigger.querySelector("svg")).toBeNull();
    const words = document.getElementById("shown");
    expect(words?.innerHTML).toBe("<b>P1</b>");
    expect(words?.hasAttribute("title")).toBe(false);
    expect(words?.classList.contains("truncate")).toBe(false);
  }
);

test.each(["field", "compact", "plain", "bare", "head", "head-tight"] as const)(
  "a %s trigger that is disabled says so, takes no press and no focus",
  (look) => {
    let presses = 0;
    render(
      <PickerTrigger disabled look={look} onClick={() => (presses += 1)}>
        Labels
      </PickerTrigger>
    );
    const trigger = screen.getByRole("button", { name: "Labels" });
    expect(trigger.hasAttribute("disabled")).toBe(true);
    expect(trigger.getAttribute("aria-disabled")).toBe("true");
    fireEvent.click(trigger);
    expect(presses).toBe(0);
  }
);

test("a held trigger stays a Tab stop, and the key that is held down on it presses once", () => {
  const keys: string[] = [];
  render(
    <PickerTrigger aria-disabled onKeyDown={(event) => keys.push(event.key)}>
      Labels
    </PickerTrigger>
  );
  const trigger = screen.getByRole("button", { name: "Labels" });
  expect(trigger.hasAttribute("disabled")).toBe(false);
  expect(trigger.getAttribute("aria-disabled")).toBe("true");
  expect(fireEvent.keyDown(trigger, { key: "Enter" })).toBe(true);
  expect(fireEvent.keyDown(trigger, { key: "Enter", repeat: true })).toBe(false);
  expect(keys).toEqual(["Enter", "Enter"]);
});
