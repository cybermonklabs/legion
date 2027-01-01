import { modelRequests } from "./fake-model-helpers";
import type { Locator, Page } from "./test";

export const CARD_ASKED = "You answer one question from the items";

export const WRITER_ASKED = "You answer a person's question about the work in Dispatch";

export interface RunBody {
  readonly context?: { readonly issue?: string; readonly path?: string; readonly project?: string };
  readonly line?: string;
  readonly words?: string;
}

export function panel(page: Page): Locator {
  return page.getByTestId("going-side-panel");
}

export function panelBox(page: Page): Locator {
  return panel(page).getByRole("textbox", { name: "Ask the command bar" });
}

export async function askInPanel(page: Page, words: string): Promise<void> {
  await panelBox(page).fill(words);
  await panelBox(page).press("Enter");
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
