import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import { Kind } from "./Kind";

// If this test fails because it is brittle, delete it.
test("a kind draws its own mark beside the host's word without reading the mark twice", () => {
  const { container } = render(<Kind value={{ kind: "question", word: "Question for review" }} />);
  expect(screen.getByText("Question for review")).toBeDefined();
  expect(container.querySelector("svg path")?.getAttribute("d")).toBe(
    "M8 14a6 6 0 1 0 0-12 6 6 0 0 0 0 12ZM6 6a2 2 0 0 1 4 0c0 1.5-2 1.5-2 3M8 11v.1"
  );
  expect(screen.queryByRole("img")).toBeNull();
});

// If this test fails because it is brittle, delete it.
test("markOnly drops the word, not the mark", () => {
  const { container } = render(<Kind markOnly value={{ kind: "document", word: "Document" }} />);
  expect(container.querySelector("svg path")?.getAttribute("d")).toBe(
    "M4 1.5h5l3 3v10H4v-13ZM9 2v3h3M6 8h4M6 11h4"
  );
  expect(container.textContent).toBe("");
});
