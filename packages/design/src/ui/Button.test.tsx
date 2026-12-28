import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { Button } from "./Button";
import { TooltipsOff } from "./TooltipsOff";

test("a button is a native button of type button that runs its press", () => {
  const press = mock(() => {});
  render(<Button onClick={press}>Accept</Button>);
  const button = screen.getByRole("button", { name: "Accept" });
  expect(button.getAttribute("type")).toBe("button");
  fireEvent.click(button);
  expect(press).toHaveBeenCalledTimes(1);
});

test("a compact secondary press stays on its original focus target while stopping", () => {
  const view = render(<Button variant="secondary-compact">Stop</Button>);
  const button = screen.getByRole("button", { name: "Stop" });
  button.focus();
  view.rerender(
    <Button variant="secondary-compact" busy="Stopping…">Stop</Button>
  );
  expect(document.activeElement).toBe(button);
  expect(screen.getByRole("button", { name: "Stopping…" })).toBe(button);
  expect(button.hasAttribute("disabled")).toBe(false);
});

test("a refused button keeps its label and Tab stop, says why, and a press does nothing", () => {
  const press = mock(() => {});
  render(
    <form onSubmit={press}>
      <Button
        aria-describedby="hint"
        onClick={press}
        refused="Checks have not passed"
        type="submit"
      >
        Merge
      </Button>
      <p id="hint">Merges into main</p>
    </form>
  );
  const button = screen.getByRole("button", { name: "Merge" });
  expect(button.getAttribute("aria-disabled")).toBe("true");
  expect(button.hasAttribute("disabled")).toBe(false);
  expect(button.tabIndex).toBe(0);
  const [hint, reason] = (button.getAttribute("aria-describedby") ?? "").split(" ");
  expect(hint).toBe("hint");
  expect(document.getElementById(reason ?? "")?.textContent).toBe("Checks have not passed");
  fireEvent.click(button);
  expect(press).not.toHaveBeenCalled();
});

test("a refusal uses the existing explanation, stays focusable and reports its blocked press", () => {
  const refused = mock(() => {});
  const sent = mock(() => {});
  const view = render(
    <form onSubmit={sent}>
      <p id="blocked">Pick a recipient.</p>
      <Button
        onRefusedPress={refused}
        refusalShownBy="blocked"
        refused="Pick a recipient."
        type="submit"
      >
        Send
      </Button>
    </form>
  );
  const button = screen.getByRole("button", { name: "Send" });
  button.focus();
  fireEvent.click(button);
  expect(document.activeElement).toBe(button);
  expect(button.title).toBe("Pick a recipient.");
  expect(button.getAttribute("aria-describedby")).toBe("blocked");
  expect(screen.getAllByText("Pick a recipient.")).toHaveLength(1);
  expect(refused).toHaveBeenCalledTimes(1);
  expect(sent).not.toHaveBeenCalled();
  view.rerender(
    <form onSubmit={sent}>
      <p id="blocked">Pick a recipient.</p>
      <Button busy="Sending…" onRefusedPress={refused} refused="Pick a recipient." type="submit">
        Send
      </Button>
    </form>
  );
  expect(screen.getByRole("button", { name: "Sending…" })).toBe(button);
  expect(document.activeElement).toBe(button);
  expect(button.getAttribute("aria-busy")).toBe("true");
  fireEvent.click(button);
  expect(refused).toHaveBeenCalledTimes(1);
  expect(sent).not.toHaveBeenCalled();
});

test("on-page refusal exposes a description without a hover title", () => {
  render(
    <TooltipsOff>
      <Button refused="Waiting for access.">Review</Button>
    </TooltipsOff>
  );
  const button = screen.getByRole("button", { name: "Review" });
  expect(button.hasAttribute("title")).toBe(false);
  const reason = button.getAttribute("aria-describedby");
  expect(document.getElementById(reason ?? "")?.textContent).toBe("Waiting for access.");
});

test("a pending button keeps its label, is busy, and a press does nothing", () => {
  const press = mock(() => {});
  render(
    <Button onClick={press} pending>
      Save
    </Button>
  );
  const button = screen.getByRole("button", { name: "Save" });
  expect(button.getAttribute("aria-busy")).toBe("true");
  expect(button.getAttribute("aria-disabled")).toBe("true");
  fireEvent.click(button);
  expect(press).not.toHaveBeenCalled();
});

test("a button draws its icon before its label, hidden from assistive technology", () => {
  render(<Button icon="order">Order</Button>);
  const button = screen.getByRole("button", { name: "Order" });
  const icon = button.firstElementChild;
  expect(icon?.getAttribute("data-icon")).toBe("order");
  expect(icon?.getAttribute("aria-hidden")).toBe("true");
});
