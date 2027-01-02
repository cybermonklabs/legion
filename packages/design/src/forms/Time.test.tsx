import { expect, test } from "bun:test";
import { render } from "@testing-library/react";
import { TooltipsOff } from "../ui/TooltipsOff";
import { Time } from "./Time";

const value = {
  relative: "8 minutes ago",
  compact: "8m",
  full: "21 December 2026, 10:00 UTC",
  dateTime: "2026-12-21T10:00:00Z",
};

test("Time shows relative words in a keyboard-reachable time element with a machine date", () => {
  const { container } = render(<Time value={value} />);
  const time = container.querySelector("time");
  expect(time?.textContent).toBe("8 minutes ago");
  expect(time?.getAttribute("datetime")).toBe("2026-12-21T10:00:00Z");
  expect(time?.tabIndex).toBe(0);
});

test("compact Time shortens the words without dropping the machine date", () => {
  const { container } = render(<Time compact value={value} />);
  const time = container.querySelector("time");
  expect(time?.textContent).toBe("8m");
  expect(time?.getAttribute("datetime")).toBe("2026-12-21T10:00:00Z");
});

test("without tooltips the exact time remains available with compact fallback wording", () => {
  const { container } = render(
    <TooltipsOff>
      <Time compact value={{ relative: "yesterday", full: "20 December 2026" }} />
    </TooltipsOff>
  );
  const time = container.querySelector("time");
  expect(time?.textContent).toBe("yesterday");
  expect(time?.hasAttribute("datetime")).toBe(false);
  expect(time?.getAttribute("aria-description")).toBe("20 December 2026");
  expect(time?.hasAttribute("aria-label")).toBe(false);
});

test("a time with no full date is plain words: no stop, no description, no tooltip", () => {
  const { container } = render(
    <Time value={{ relative: "1 Jan", dateTime: "2027-01-01T10:00:00Z" }} />
  );
  const time = container.querySelector("time");
  expect(time?.textContent).toBe("1 Jan");
  expect(time?.getAttribute("datetime")).toBe("2027-01-01T10:00:00Z");
  expect(time?.hasAttribute("tabindex")).toBe(false);
  expect(time?.hasAttribute("aria-description")).toBe(false);
});
