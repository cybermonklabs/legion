import { expect, mock, test } from "bun:test";
// biome-ignore lint/style/noRestrictedImports: choosing a value in the browser's native date and time controls sends a change event.
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { DateMentionPicker } from "./DateMentionPicker";

test("submitting noon on a skipped local day shows the unavailable-time error", async () => {
  const previousZone = process.env.TZ;
  const anchor = document.body.appendChild(document.createElement("button"));
  const onPick = mock(() => true);
  process.env.TZ = "Pacific/Apia";

  try {
    const user = userEvent.setup();
    render(<DateMentionPicker onClose={() => {}} request={{ anchor, focus: anchor, onPick }} />);
    const dialog = within(await screen.findByRole("dialog", { name: "Pick a date" }));
    const day = dialog.getByLabelText("Date", { exact: true });
    const time = dialog.getByLabelText("Time", { exact: true });
    fireEvent.change(day, { target: { value: "2011-12-30" } });
    fireEvent.change(time, { target: { value: "12:00" } });
    expect(day).toHaveValue("2011-12-30");
    expect(time).toHaveValue("12:00");

    await user.click(dialog.getByRole("button", { name: "Insert date" }));

    expect(onPick).not.toHaveBeenCalled();
    expect(dialog.getByRole("alert")).toHaveTextContent(
      "This time does not occur on the selected date."
    );
  } finally {
    if (previousZone === undefined) delete process.env.TZ;
    else process.env.TZ = previousZone;
    cleanup();
    anchor.remove();
  }
});
