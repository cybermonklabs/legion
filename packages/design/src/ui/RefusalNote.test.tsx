import { expect, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { RefusalNote, type RefusalNoteProps } from "./index";

const pressed: string[] = [];
const press = (label: string) => ({ label, onPress: () => pressed.push(label) });

test.each([
  ["link", undefined],
  ["button", undefined],
  ["link", "page"],
  ["button", "page"],
] as const)(
  "with a %s to discard, in the palette %s, the words alone are the alert and both presses act",
  (look, palette) => {
    pressed.length = 0;
    render(
      <RefusalNote
        alert
        discard={{ ...press("Discard"), look }}
        palette={palette}
        retry={press("Retry")}
        words="Could not save."
      />
    );
    const alert = screen.getByRole("alert");
    expect(alert.textContent?.startsWith("Could not save.")).toBe(true);
    expect(alert.tagName).toBe(palette === "page" ? "P" : "DIV");
    for (const name of ["Retry", "Discard"]) fireEvent.click(screen.getByRole("button", { name }));
    expect(pressed).toEqual(["Retry", "Discard"]);
  }
);

test("a note that is no alert says nothing by itself, and one without a retry offers none", () => {
  render(<RefusalNote words="Could not save." />);
  expect(screen.queryByRole("alert")).toBeNull();
  expect(screen.queryByRole("button")).toBeNull();
});

test("the same words refused again are a new alert", () => {
  const note = (times: number): RefusalNoteProps => ({
    alert: true,
    palette: "page",
    times,
    words: "Could not save.",
  });
  const view = render(<RefusalNote {...note(1)} />);
  const first = screen.getByRole("alert");
  view.rerender(<RefusalNote {...note(2)} />);
  expect(screen.getByRole("alert")).not.toBe(first);
});
