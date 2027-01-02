import { expect, test } from "bun:test";
import { render } from "@testing-library/react";
import { Skeleton } from "./Skeleton";

test("a grey bar is as tall as the line it stands for, and a screen reader hears nothing of it", () => {
  const { container } = render(
    <>
      <Skeleton />
      <Skeleton className="w-2/3" line="title" />
    </>
  );
  const [words, title] = container.children;
  expect(words?.classList.contains("h-4")).toBe(true);
  expect(title?.classList.contains("h-7")).toBe(true);
  expect(title?.classList.contains("w-2/3")).toBe(true);
  expect([words, title].map((bar) => bar?.getAttribute("aria-hidden"))).toEqual(["true", "true"]);
});
