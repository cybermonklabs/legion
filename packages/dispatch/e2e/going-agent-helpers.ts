import { modelRequests } from "./fake-model-helpers";
import { expect, type Locator, type Page } from "./test";

export const CARD_ASKED = "You answer one question from the items";

export const WRITER_ASKED = "You answer a person's question about the work in Dispatch";

/** Text that is not words in a step a person reads: a brace, bracket or angle bracket, a JSON
 *  key, a snake_case name, an upper-case code such as MODEL_REFUSED, a camelCase name such as a
 *  tool's (searchIssues), an API path, an HTTP status, or a numbered marker such as "(1)". */
export const NOT_WORDS =
  /[{}[\]<>]|"\w+"\s*:|\b[a-z]+_[a-z_]+\b|\b[A-Z][A-Z0-9]*_[A-Z0-9_]+\b|\b[a-z]+[A-Z][A-Za-z0-9]*\b|\/api\/|\b[1-5]\d\d\b|\(\d+\)/u;

export interface RunBody {
  readonly context?: { readonly issue?: string; readonly path?: string; readonly project?: string };
  readonly line?: string;
  readonly words?: string;
}

export async function familyOf(what: Locator): Promise<string> {
  return what.evaluate((node) => getComputedStyle(node).fontFamily.replaceAll('"', ""));
}

export function panel(page: Page): Locator {
  return page.getByTestId("going-side-panel");
}

export function startedRuns(page: Page): RunBody[] {
  const bodies: RunBody[] = [];
  page.on("request", (request) => {
    if (request.method() === "POST" && new URL(request.url()).pathname === "/api/v2/going-runs") {
      bodies.push(request.postDataJSON() as RunBody);
    }
  });
  return bodies;
}

export async function writerCalls(words: string): Promise<string[]> {
  return (await modelRequests())
    .filter(
      (request) =>
        request.text.includes(WRITER_ASKED) && request.text.includes(`Question: ${words}\n`)
    )
    .map((request) => request.text);
}

export function cardReply(answer: string): string {
  return JSON.stringify({ answer, block: { kind: "none" } });
}

export async function openedSteps(run: Locator): Promise<string> {
  const steps = run.locator("[data-plan-steps]").last();
  const fold = steps.getByRole("button").first();
  await expect(fold, "the steps, folded once the run has its answer").toHaveAttribute(
    "aria-expanded",
    "false"
  );
  await fold.click();
  await expect(fold, "the steps after a click").toHaveAttribute("aria-expanded", "true");
  const list = steps.locator("[data-plan-done-steps]");
  await expect(list.locator("li").first(), "a step, opened again").toBeVisible();
  return list.innerText();
}
