import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import { Priority, Urgency } from "./Priority";

test.each([
  [0, "P0"],
  [1, "P1"],
  [2, "P2"],
  [3, "P3"],
  [null, "No priority"],
] as const)("%s draws neutral priority words (%s) without urgency", (level, word) => {
  const { container } = render(<Priority value={{ level }} />);
  expect(screen.getByText(word).closest(".text-danger")).toBeNull();
  expect(container.querySelector(".text-danger")).toBeNull();
  expect(container.textContent).toBe(word);
});

test.each([
  ["blocking", "Blocking", true],
  ["high", "High", false],
  ["medium", "Medium", false],
  ["low", "Low", false],
] as const)("%s urgency follows the level and only Blocking is red", (urgency, word, danger) => {
  render(<Priority value={{ level: 0, urgency }} />);
  const level = screen.getByText("P0");
  const urgencyWord = screen.getByText(word);
  expect(level.closest(".text-danger")).toBeNull();
  expect(level.compareDocumentPosition(urgencyWord) & Node.DOCUMENT_POSITION_FOLLOWING).toBe(
    Node.DOCUMENT_POSITION_FOLLOWING
  );
  expect(urgencyWord.closest(".text-danger") !== null).toBe(danger);
});

test.each([
  ["blocking", "Blocking", "text-page-failed"],
  ["high", "High", "text-page-ink"],
  ["medium", "Medium", "text-page-muted"],
  ["low", "Low", "text-page-muted"],
] as const)(
  "in the page's palette %s urgency is the word %s, named as an urgency, in %s",
  (urgency, word, tone) => {
    render(<Urgency named palette="page" value={urgency} />);
    const mark = screen.getByRole("img", { name: `Urgency: ${word}` });
    expect(mark.textContent).toBe(word);
    expect(mark.classList.contains(tone)).toBe(true);
  }
);

test("an inherited priority names its source without replacing the level", () => {
  render(<Priority value={{ level: 2, inheritedFrom: "CORE-42" }} />);
  const level = screen.getByText("P2");
  const source = screen.getByText(/CORE-42/);
  expect(level.compareDocumentPosition(source) & Node.DOCUMENT_POSITION_FOLLOWING).toBe(
    Node.DOCUMENT_POSITION_FOLLOWING
  );
});

test("a fixed priority column keeps the level and accessible source, not another urgency word", () => {
  render(<Priority compact value={{ level: 1, inheritedFrom: "CORE-42", urgency: "blocking" }} />);
  const level = screen.getByRole("img", { name: "P1 · from CORE-42" });
  expect(level.textContent).toBe("P1");
  expect(screen.queryByText("Blocking")).toBeNull();
});
