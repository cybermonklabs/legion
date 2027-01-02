import { expect, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { CardHeader, Row } from "./index";

const nothing = () => {};

const BUTTONS: Readonly<Record<string, ReactNode>> = {
  "the head's Pin": (
    <CardHeader actions={{ pin: { label: "Pin", onPress: nothing, pressed: false } }} />
  ),
  "the head's Un-snooze": (
    <CardHeader
      actions={{
        snooze: {
          hint: "Un-snooze",
          press: { name: "Un-snooze", onPress: nothing },
          until: "cleared",
          word: "Un-snooze",
        },
      }}
    />
  ),
  "the fold of a row": (
    <Row fold={{ expanded: false, label: "Unfold", onToggle: nothing }} title="Requirement" />
  ),
};

for (const [name, drawn] of Object.entries(BUTTONS)) {
  test(`${name} stops the repeats of a held Enter alone`, () => {
    render(drawn);
    const button = screen.getByRole("button");
    const goesOn = (key: string, repeat: boolean) => fireEvent.keyDown(button, { key, repeat });
    expect(goesOn("Enter", false)).toBe(true);
    expect(goesOn("Enter", true)).toBe(false);
    expect(goesOn(" ", true)).toBe(true);
  });
}
