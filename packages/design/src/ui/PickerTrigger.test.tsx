import { afterEach, expect, test } from "bun:test";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { PickerFace } from "./PickerFace";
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

test.each(["fill", "content"] as const)(
  "the trigger of a Select with sizing %s has the box, the cut words and the arrow of a PickerTrigger",
  (sizing) => {
    render(
      <>
        <PickerTrigger aria-label="Own" sizing={sizing} wordsTitle="openai/model-a">
          openai/model-a
        </PickerTrigger>
        <Select>
          <SelectTrigger aria-label="List" sizing={sizing} wordsTitle="openai/model-a">
            openai/model-a
          </SelectTrigger>
        </Select>
      </>
    );
    const own = screen.getByRole("button", { name: "Own" });
    const trigger = screen.getByRole("combobox", { name: "List" });
    expect(trigger.innerHTML).toBe(own.innerHTML);
    expect([...trigger.classList]).toEqual([...own.classList]);
  }
);

test("a face on a ground of its own draws the ground under the cut words and leaves the arrow beside it", () => {
  const view = render(
    <PickerTrigger look="bare">
      <PickerFace wordsLook="bg-surface-hover" wordsTitle="sjawhar/legion, inherited">
        sjawhar/legion
      </PickerFace>
    </PickerTrigger>
  );
  const words = screen.getByTitle("sjawhar/legion, inherited");
  expect(words.textContent).toBe("sjawhar/legion");
  expect(words.classList.contains("truncate")).toBe(true);
  expect(words.classList.contains("bg-surface-hover")).toBe(true);
  expect(view.container.querySelectorAll("svg").length).toBe(1);
  expect(words.querySelector("svg")).toBeNull();
});

test.each(["plain", "bare", "head"] as const)(
  "a %s trigger shows what it is given, with no arrow, cut or tooltip of its own",
  (look) => {
    render(
      <PickerTrigger look={look} wordsId="shown">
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

test.each(["field", "compact", "plain", "bare", "head"] as const)(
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

test("a Select's button of another look takes no tooltip and no width, because it would drop both", () => {
  const given = { render: <PickerTrigger look="head" /> };
  // @ts-expect-error the button it draws does not cut its words
  const titled = <SelectTrigger {...given} wordsTitle="P1" />;
  expect(titled.props).toEqual({ ...given, wordsTitle: "P1" });
  // @ts-expect-error the button it draws has the width of its words
  const sized = <SelectTrigger {...given} sizing="content" />;
  expect(sized.props).toEqual({ ...given, sizing: "content" });
});
