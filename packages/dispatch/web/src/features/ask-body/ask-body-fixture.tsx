import { expect } from "bun:test";
import type { Ask } from "@legion/contracts";
import type { ReactNode } from "react";
import type { AgentNames } from "../conversation/CachedAuthor";
import { answeredAsk } from "../inbox/ask-card-fixture";
import { useAskAnswerForm } from "../inbox/useAskAnswerForm";
import { AskBody } from "./AskBody";
import type { AskFrame } from "./AskCompletionCard";
import { type AskTextRenderer, markdownText } from "./ask-text";

export const refuse = (): Promise<never> =>
  Promise.reject(new Error("the ask body sent a request"));

export const ASKER = { id: "carol", kind: "user" } as const;

export function openAsk(overrides: Partial<Ask> = {}): Ask {
  return answeredAsk({ answer: null, author: ASKER, state: "open", ...overrides });
}

export function Body({
  agentNames = "live",
  ask,
  frame = "card",
  framed = false,
  kindWords = false,
  renderText = markdownText,
  rewrite = refuse,
}: {
  agentNames?: AgentNames;
  ask: Ask;
  frame?: AskFrame;
  framed?: boolean;
  kindWords?: boolean;
  renderText?: AskTextRenderer;
  rewrite?: Parameters<typeof AskBody>[0]["rewrite"];
}): ReactNode {
  const form = useAskAnswerForm({
    ask,
    getAskThread: refuse,
    readThread: false,
  });
  return (
    <AskBody
      agentNames={agentNames}
      ask={ask}
      documentLink
      form={form}
      frame={frame}
      framed={framed}
      kindWords={kindWords}
      renderText={renderText}
      rewrite={rewrite}
    />
  );
}

export function bodyOf(container: HTMLElement): HTMLElement {
  const bodies = container.querySelectorAll<HTMLElement>("[data-ask-body]");
  expect(bodies).toHaveLength(1);
  const body = bodies[0];
  if (body === undefined) throw new Error("no ask body was drawn");
  return body;
}
