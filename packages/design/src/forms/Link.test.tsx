import { expect, test } from "bun:test";
import { render, screen, within } from "@testing-library/react";
import { Link } from "./Link";

test("a link uses a native anchor, preserving its destination and rich children", () => {
  render(
    <Link href="/issues/CORE-42#notes">
      Read the <strong>release notes</strong>
    </Link>
  );
  const link = screen.getByRole("link", { name: "Read the release notes" });
  expect(link.localName).toBe("a");
  expect(link.getAttribute("href")).toBe("/issues/CORE-42#notes");
  expect(within(link).getByText("release notes").localName).toBe("strong");
  expect(link.tabIndex).toBe(0);
});
