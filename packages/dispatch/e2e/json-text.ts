import type { Locator } from "@playwright/test";

export async function evaluateAsJsonText<Result>(
  target: Locator,
  pageFunction: (element: HTMLElement | SVGElement, text: string) => string,
  value?: unknown
): Promise<Result> {
  const answer = await target.evaluate(pageFunction, JSON.stringify(value ?? null));
  return JSON.parse(answer) as Result;
}
