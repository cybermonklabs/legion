import { expect, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import type { KeyboardEvent, ReactNode } from "react";
import { Button, Chip, SegmentedControl, ToggleIconButton } from "./index";

type Hear = (event: KeyboardEvent) => void;

const CONTROLS: Readonly<Record<string, (hear: Hear) => ReactNode>> = {
  button: (hear) => <Button onKeyDown={hear}>Press</Button>,
  chip: (hear) => <Chip label="Press" onKeyDown={hear} />,
  "part of a segmented control": (hear) => (
    <SegmentedControl
      label="Section"
      onChange={() => {}}
      onKeyDown={hear}
      parts={[
        { label: "All", value: "all" },
        { label: "Press", value: "mine" },
      ]}
      value="all"
    />
  ),
  "toggle icon button": (hear) => (
    <ToggleIconButton icon="pin" label="Press" onKeyDown={hear} pressed={false} />
  ),
};

for (const [name, control] of Object.entries(CONTROLS)) {
  test(`a ${name} stops the repeats of a held Enter alone, after its caller heard them`, () => {
    const heard: string[] = [];
    render(
      control(({ defaultPrevented, key, repeat }) =>
        heard.push(`${key} ${repeat ? "again" : "first"} ${defaultPrevented ? "stopped" : "free"}`)
      )
    );
    const button = screen.getByRole("button", { name: "Press" });
    const goesOn = (key: string, repeat: boolean) => fireEvent.keyDown(button, { key, repeat });
    expect(goesOn("Enter", false)).toBe(true);
    expect(goesOn("Enter", true)).toBe(false);
    expect(goesOn(" ", true)).toBe(true);
    expect(heard).toEqual(["Enter first free", "Enter again free", "  again free"]);
  });
}
