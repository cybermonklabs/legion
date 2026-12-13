/**
 * A call into a page whose argument and answer cross as JSON text, for a tree that crosses
 * between a row and its page: a document an editor takes or holds, say.
 *
 * Playwright serializes an evaluate argument in a form of its own, at about five JSON levels for
 * each tree node. Chromium refuses a DevTools message nested past its limit with
 * `{"error":{"code":-32700,"message":"JSON: stack limit exceeded …"}}`, an answer that carries no
 * message id, so the call it was sent for gets no answer although the page is idle, and waits out
 * whatever deadline it has. A plain nested object argument was answered at 98 levels and not at
 * 99 (Chromium 156). A string is one level however deep the tree it holds, so the tree goes over
 * as its `JSON.stringify` text. The answer comes back through the same serializer
 * (`serializeAsCallArgument` in Playwright 1.64.1's utility script), so the page writes it as
 * text too.
 *
 * The page function is a function, which Playwright sends with the call, and never source text
 * the page builds one from with `new Function` or `eval`: Dispatch's CSP refuses eval.
 */

import type { Locator } from "@playwright/test";

/** `pageFunction`'s answer, run in the page on the element `target` finds. The function is given
 *  `value` as its `JSON.stringify` text (`null`'s where `value` is undefined), parses that text
 *  with `JSON.parse` where it reads it, and returns its answer as `JSON.stringify`'s text, which
 *  this parses back. Like the function `Locator.evaluate` takes, it runs in the page, so it reads
 *  nothing from the module that writes it. */
export async function evaluateAsJsonText<Result>(
  target: Locator,
  pageFunction: (element: HTMLElement | SVGElement, text: string) => string,
  value?: unknown
): Promise<Result> {
  const answer = await target.evaluate(pageFunction, JSON.stringify(value ?? null));
  return JSON.parse(answer) as Result;
}
