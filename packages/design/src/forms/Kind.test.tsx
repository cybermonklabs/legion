import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import { KIND_SIGNS, type KindName } from "../ui/kind-signs";
import { Kind } from "./Kind";

test("a kind stands in its own colour and its word is read once", () => {
  const { container } = render(
    <Kind value={{ kind: "question", word: "question", dataAttributes: { "data-word": "" } }} />
  );
  expect(container.textContent).toBe("question");
  expect(container.querySelector("[data-word]")?.textContent).toBe("question");
  expect(container.querySelector('svg[data-sign="question"]')?.getAttribute("aria-hidden")).toBe(
    "true"
  );
  expect(screen.queryByRole("img")).toBeNull();
  expect(container.querySelector(".text-page-question")).not.toBeNull();
});

test("a quiet kind keeps its sign and word and drops its colour", () => {
  const { container } = render(<Kind quiet value={{ kind: "question", word: "question" }} />);
  expect(container.textContent).toBe("question");
  expect(container.querySelector(".text-page-question")).toBeNull();
  expect(container.querySelector(".text-page-quiet")).not.toBeNull();
});

test("a sign without its word is an image with the word as its name", () => {
  const { container } = render(<Kind markOnly value={{ kind: "document", word: "Document" }} />);
  expect(screen.getByRole("img", { name: "Document" }).getAttribute("data-sign")).toBe("document");
  expect(container.textContent).toBe("");
});

test.each([
  ["question", "M8 1 L15 8 L8 15 L1 8 Z"],
  ["requirement", "M3 1 h10 v14 l-5 -4 l-5 4 Z"],
] as const)("the sign of a %s keeps its shape", (kind, shape) => {
  const { container } = render(<Kind markOnly value={{ kind, word: kind }} />);
  expect(container.querySelector("path")?.getAttribute("d")).toBe(shape);
});

test("each kind has a sign of its own", () => {
  const kinds = Object.keys(KIND_SIGNS) as KindName[];
  const drawn = kinds.map((kind) => {
    const { container } = render(<Kind markOnly value={{ kind, word: kind }} />);
    return container.querySelector("path")?.getAttribute("d");
  });
  expect(new Set(drawn).size).toBe(kinds.length);
  expect(drawn).not.toContain(null);
});
