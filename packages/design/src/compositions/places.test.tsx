import { expect, mock, spyOn, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { type ActionValue, type NoticeValue, PlaceActions, PlaceStatusMessage } from "./places";

test("PlaceActions renders buttons and copy controls in the supplied order", async () => {
  const press = mock(() => {});
  const actions: readonly ActionValue[] = [
    { kind: "button", label: "Assign", icon: "assign", onPress: press, variant: "primary" },
    { kind: "copy", label: "Copy issue key", text: "CORE-42" },
  ];
  const writeText = spyOn(navigator.clipboard, "writeText").mockResolvedValue(undefined);
  try {
    render(<PlaceActions actions={actions} />);
    const assign = screen.getByRole("button", { name: "Assign" });
    const copy = screen.getByRole("button", { name: "Copy issue key" });
    expect(screen.getAllByRole("button")).toEqual([assign, copy]);
    expect(assign.tabIndex).toBe(0);
    expect(copy.tabIndex).toBe(0);
    expect(assign.querySelector("svg")?.getAttribute("data-icon")).toBe("assign");
    expect(assign.classList.contains("bg-primary")).toBe(true);
    fireEvent.click(assign);
    expect(press).toHaveBeenCalledTimes(1);
    fireEvent.click(copy);
    expect(await screen.findByText("Copied to the clipboard")).toBeDefined();
    expect(copy.querySelector("svg")?.getAttribute("data-icon")).toBe("check");
    expect(writeText.mock.calls).toEqual([["CORE-42"]]);
    expect(press).toHaveBeenCalledTimes(1);
  } finally {
    writeText.mockRestore();
  }
});

test("a pending place action stays busy and does not press again", () => {
  const press = mock(() => {});
  const { rerender } = render(
    <PlaceActions actions={[{ kind: "button", label: "Save", onPress: press, pending: true }]} />
  );
  const button = screen.getByRole("button", { name: "Save" });
  expect(button.getAttribute("aria-busy")).toBe("true");
  expect(button.getAttribute("aria-disabled")).toBe("true");
  fireEvent.click(button);
  expect(press).not.toHaveBeenCalled();

  rerender(<PlaceActions actions={[{ kind: "button", label: "Save", onPress: press }]} />);
  expect(screen.getByRole("button", { name: "Save" })).toBe(button);
  expect(button.getAttribute("aria-busy")).toBeNull();
  fireEvent.click(button);
  expect(press).toHaveBeenCalledTimes(1);
});

test("a disabled place action cannot press even without a refusal", () => {
  const press = mock(() => {});
  render(
    <PlaceActions actions={[{ kind: "button", label: "Remove", onPress: press, disabled: true }]} />
  );
  const button = screen.getByRole("button", { name: "Remove" });
  expect(button.hasAttribute("disabled") || button.getAttribute("aria-disabled") === "true").toBe(
    true
  );
  fireEvent.click(button);
  expect(press).not.toHaveBeenCalled();
});

test("a refusal explains why a place action will not press without dropping its Tab stop", () => {
  const press = mock(() => {});
  render(
    <PlaceActions
      actions={[
        {
          kind: "button",
          label: "Merge",
          onPress: press,
          refusal: "The required checks have not passed",
        },
      ]}
    />
  );
  const button = screen.getByRole("button", {
    name: "Merge",
    description: "The required checks have not passed",
  });
  expect(button.getAttribute("aria-disabled")).toBe("true");
  expect(button.hasAttribute("disabled")).toBe(false);
  expect(button.tabIndex).toBe(0);
  fireEvent.click(button);
  expect(press).not.toHaveBeenCalled();
});

test("a status message uses the host's words and requested announcement role", () => {
  render(<PlaceStatusMessage message={{ word: "Saved", role: "status", tone: "success" }} />);
  const status = screen.getByRole("status");
  expect(status.textContent).toBe("Saved");
  expect(status.classList.contains("text-success")).toBe(true);
  expect(screen.queryByRole("button")).toBeNull();
});

test("a notice can report failure and offer a working recovery action", () => {
  const retry = mock(() => {});
  const notice = {
    words: "Could not save",
    tone: "danger",
    action: { kind: "button", label: "Retry save", onPress: retry },
  } satisfies NoticeValue;
  render(
    <PlaceStatusMessage
      message={{ word: notice.words, tone: notice.tone, action: notice.action, role: "alert" }}
    />
  );
  expect(screen.getByRole("alert").textContent).toBe("Could not save");
  fireEvent.click(screen.getByRole("button", { name: "Retry save" }));
  expect(retry).toHaveBeenCalledTimes(1);
});

test("a status message discloses detail only on request", async () => {
  const detail = "A newer edit changed the same record. Refresh before you retry.";
  render(<PlaceStatusMessage message={{ word: "Changed elsewhere", detail }} />);
  expect(screen.queryByText(detail)).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Details: Changed elsewhere" }));
  expect(await screen.findByText(detail)).toBeDefined();
});
