import { expect, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import type { KeyboardEvent } from "react";
import { Checkbox } from "./Checkbox";
import { Radio, RadioGroup } from "./Radio";
import { Switch } from "./Switch";

type Heard = [where: string, prevented: boolean];

const choices = {
  checkbox: (onKeyDown?: (event: KeyboardEvent) => void) => (
    <Checkbox label="Notify" onKeyDown={onKeyDown} />
  ),
  radio: (onKeyDown?: (event: KeyboardEvent) => void) => (
    <RadioGroup label="Urgency">
      <Radio label="Notify" onKeyDown={onKeyDown} value="notify" />
    </RadioGroup>
  ),
  switch: (onKeyDown?: (event: KeyboardEvent) => void) => (
    <Switch label="Notify" onKeyDown={onKeyDown} />
  ),
};

for (const role of ["checkbox", "radio", "switch"] as const) {
  test(`every handler of the page hears Ctrl+Enter and Cmd+Enter on a ${role} not prevented, the key is prevented after them, and Enter or Space alone is left as it was`, () => {
    const heard: Heard[] = [];
    const hear = (where: string) => (event: { defaultPrevented: boolean }) =>
      void heard.push([where, event.defaultPrevented]);
    const onDocument = hear("document");
    const onWindow = hear("window");
    document.addEventListener("keydown", onDocument);
    window.addEventListener("keydown", onWindow);
    try {
      render(
        <form aria-label="Page" onKeyDown={hear("form")}>
          {choices[role](hear("control"))}
        </form>
      );
      const choice = screen.getByRole(role, { name: "Notify" });
      for (const held of [{ ctrlKey: true }, { metaKey: true }]) {
        heard.length = 0;
        expect(fireEvent.keyDown(choice, { ...held, key: "Enter" })).toBe(false);
        expect(heard).toEqual([
          ["control", false],
          ["form", false],
          ["document", false],
          ["window", false],
        ]);
      }
      for (const key of ["Enter", " "]) {
        heard.length = 0;
        const allowed = fireEvent.keyDown(choice, { key });
        expect(heard.at(-1)).toEqual(["window", !allowed]);
      }
    } finally {
      document.removeEventListener("keydown", onDocument);
      window.removeEventListener("keydown", onWindow);
    }
  });

  test(`a send key on a ${role} that the page stops leaves the next key alone`, () => {
    render(
      <form aria-label="Page" onKeyDown={(event) => event.stopPropagation()}>
        {choices[role]()}
        <input aria-label="Name" />
      </form>
    );
    const choice = screen.getByRole(role, { name: "Notify" });
    fireEvent.keyDown(choice, { ctrlKey: true, key: "Enter" });
    expect(fireEvent.keyDown(document.body, { key: "Enter" })).toBe(true);
    fireEvent.keyDown(choice, { ctrlKey: true, key: "Enter" });
    expect(fireEvent.keyDown(screen.getByLabelText("Name"), { key: "a" })).toBe(true);
    expect(fireEvent.keyDown(choice, { key: " " })).toBe(true);
  });
}
