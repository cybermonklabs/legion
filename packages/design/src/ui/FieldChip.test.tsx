import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { FieldChip } from "./FieldChip";

test("a field chip is named by its field and then its value, and a press opens it", () => {
  const press = mock(() => {});
  render(<FieldChip field="Owner" label="BET and LINUX controllers" onClick={press} />);
  fireEvent.click(screen.getByRole("button", { name: "Owner BET and LINUX controllers" }));
  expect(press).toHaveBeenCalledTimes(1);
});
